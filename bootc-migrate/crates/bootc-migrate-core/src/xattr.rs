use anyhow::{Context, Result};
use rustix::fs::XattrFlags;
use rustix::io::Errno;
use std::ffi::CString;
use std::ffi::OsStr;
use std::fs;
use std::io::{Read, Write};
use std::os::unix::fs as unix_fs;
use std::os::unix::fs::MetadataExt;
use std::path::{Path, PathBuf};
use std::sync::Mutex;
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};

use rayon::iter::{IntoParallelIterator, ParallelIterator};

/// Initial buffer size for xattr name lists and values; grown on `ERANGE`.
const XATTR_BUF_INIT: usize = 256;

/// Copy a file preserving all extended attributes (SELinux, capabilities, user.*).
/// Tries a FICLONE reflink first — on btrfs/xfs a multi-GB tree copy becomes
/// metadata-only — and falls back to a plain copy when the clone fails
/// (cross-device, tmpfs, filesystem without reflink). Same bytes either way;
/// xattrs and permissions are applied after, on both paths.
pub fn copy_file_with_xattrs(src: &Path, dst: &Path) -> Result<()> {
    copy_file_with_xattrs_using(src, dst, try_reflink_paths)
}

/// Non-generic shim over the generic [`crate::reflink::reflink`] so it fits
/// the `fn(&Path, &Path)` slot in [`copy_file_with_xattrs_using`].
fn try_reflink_paths(src: &Path, dst: &Path) -> Result<()> {
    crate::reflink::reflink(src, dst)
}

/// The plain read/write fallback when FICLONE is unavailable.
fn plain_file_copy(src: &Path, dst: &Path) -> Result<()> {
    let mut src_file = fs::File::open(src)
        .with_context(|| format!("failed to open src for xattr copy: {}", src.display()))?;
    let mut dst_file = fs::File::create(dst)
        .with_context(|| format!("failed to create dst for xattr copy: {}", dst.display()))?;

    let mut buffer = [0u8; 65536];
    loop {
        let n = src_file.read(&mut buffer)?;
        if n == 0 {
            break;
        }
        dst_file.write_all(&buffer[..n])?;
    }
    Ok(())
}

/// [`copy_file_with_xattrs`] with the clone step injectable, so tests pin
/// the try-reflink-then-fallback order deterministically on any filesystem.
fn copy_file_with_xattrs_using(
    src: &Path,
    dst: &Path,
    try_reflink: fn(&Path, &Path) -> Result<()>,
) -> Result<()> {
    if is_nocow(src) {
        // btrfs takes NOCOW only on an empty file, and a clone of a NOCOW
        // file into a COW one is refused, so create, flag, then write.
        fs::File::create(dst)
            .with_context(|| format!("failed to create dst for xattr copy: {}", dst.display()))?;
        set_nocow(dst);
        plain_file_copy(src, dst)?;
    } else if try_reflink(src, dst).is_err() {
        plain_file_copy(src, dst)?;
    }

    // Ownership first: chown clears setuid/setgid bits and file
    // capabilities, so it must precede the xattr and mode copies below.
    preserve_owner(src, dst)?;

    // Copy extended attributes from src to dst
    copy_xattrs(src, dst)?;

    // Copy permissions
    let metadata = src.metadata()?;
    let mode = unix_fs::PermissionsExt::mode(&metadata.permissions());
    let mut perms = fs::metadata(dst)?.permissions();
    unix_fs::PermissionsExt::set_mode(&mut perms, mode);
    fs::set_permissions(dst, perms)?;

    // Times last: nothing after this point mutates mtime.
    preserve_times(src, dst)?;

    Ok(())
}

/// Whether `path` has btrfs's NOCOW inode flag (`chattr +C`). Swapfiles
/// need it (btrfs refuses `swapon` on a copy-on-write file), and VM image or
/// database directories carry it so new files inherit it. An unsupported
/// filesystem or ioctl reads as "not set".
fn is_nocow(path: &Path) -> bool {
    fs::File::open(path)
        .ok()
        .and_then(|f| rustix::fs::ioctl_getflags(&f).ok())
        .is_some_and(|flags| flags.contains(rustix::fs::IFlags::NOCOW))
}

/// Set NOCOW on `path`, an empty file or a directory not yet populated.
/// Best effort: a destination that cannot take the flag (not btrfs) keeps
/// the copy, as with the other metadata the copier cannot carry.
fn set_nocow(path: &Path) {
    let Ok(f) = fs::File::open(path) else { return };
    if let Ok(flags) = rustix::fs::ioctl_getflags(&f) {
        let _ = rustix::fs::ioctl_setflags(&f, flags | rustix::fs::IFlags::NOCOW);
    }
}

/// Copy ownership from `src` to `dst` without following symlinks (either
/// side gets its own identity, never its target's). A no-op the kernel
/// accepts when the ids already match, so unprivileged copies of one's own
/// files keep working; production runs as root.
fn preserve_owner(src: &Path, dst: &Path) -> Result<()> {
    use std::os::unix::fs::MetadataExt;
    let meta =
        fs::symlink_metadata(src).with_context(|| format!("failed to stat {}", src.display()))?;
    rustix::fs::chownat(
        rustix::fs::CWD,
        dst,
        Some(rustix::fs::Uid::from_raw(meta.uid())),
        Some(rustix::fs::Gid::from_raw(meta.gid())),
        rustix::fs::AtFlags::SYMLINK_NOFOLLOW,
    )
    .with_context(|| format!("failed to set ownership on {}", dst.display()))?;
    Ok(())
}

/// Copy atime+mtime from `src` to `dst` without following symlinks.
/// Directories must call this AFTER populating: adding entries bumps mtime.
fn preserve_times(src: &Path, dst: &Path) -> Result<()> {
    let meta =
        fs::symlink_metadata(src).with_context(|| format!("failed to stat {}", src.display()))?;
    let times = rustix::fs::Timestamps {
        last_access: timespec(meta.accessed()?),
        last_modification: timespec(meta.modified()?),
    };
    rustix::fs::utimensat(
        rustix::fs::CWD,
        dst,
        &times,
        rustix::fs::AtFlags::SYMLINK_NOFOLLOW,
    )
    .with_context(|| format!("failed to set times on {}", dst.display()))?;
    Ok(())
}

fn timespec(t: std::time::SystemTime) -> rustix::fs::Timespec {
    let d = t.duration_since(std::time::UNIX_EPOCH).unwrap_or_default();
    rustix::fs::Timespec {
        tv_sec: d.as_secs() as i64,
        tv_nsec: d.subsec_nanos() as i64,
    }
}

/// Copy all extended attributes from `src` to `dst` (follows symlinks).
///
/// Shared by [`copy_file_with_xattrs`] and the `/etc` merge in
/// [`crate::mergetc`]. Best-effort: a destination filesystem without xattr
/// support (`ENOTSUP`, e.g. a FAT32 ESP) is silently tolerated; other set
/// failures are logged but do not abort the copy.
pub fn copy_xattrs(src: &Path, dst: &Path) -> Result<()> {
    let Some(names) = list_xattr_names(src)? else {
        return Ok(());
    };

    // The kernel returns names as a NUL-separated list.
    for name_bytes in names.split(|b| *b == 0) {
        if name_bytes.is_empty() {
            continue;
        }
        let name = CString::new(name_bytes)?;
        let Some(value) = get_xattr_value(src, &name)? else {
            continue;
        };

        match rustix::fs::setxattr(dst, name.as_c_str(), &value, XattrFlags::empty()) {
            Ok(()) => {}
            // ENOTSUP is expected on filesystems without xattr support (FAT32 ESP).
            Err(Errno::NOTSUP) => {}
            Err(e) => eprintln!(
                "Warning: failed to set xattr '{}' on {}: {}",
                String::from_utf8_lossy(name_bytes),
                dst.display(),
                e
            ),
        }
    }

    Ok(())
}

/// Return the NUL-separated list of xattr names on `path`, or `None` when the
/// file has no xattrs or the filesystem doesn't support them.
fn list_xattr_names(path: &Path) -> Result<Option<Vec<u8>>> {
    let mut buf = vec![0u8; XATTR_BUF_INIT];
    loop {
        match rustix::fs::listxattr(path, &mut buf[..]) {
            Ok(0) => return Ok(None),
            Ok(n) => {
                buf.truncate(n);
                return Ok(Some(buf));
            }
            Err(Errno::RANGE) => buf.resize(buf.len() * 2, 0),
            Err(Errno::NOTSUP) | Err(Errno::NODATA) => return Ok(None),
            Err(e) => return Err(e).context("listxattr failed"),
        }
    }
}

/// Read the value of a single xattr, or `None` if it vanished or is unreadable.
fn get_xattr_value(path: &Path, name: &CString) -> Result<Option<Vec<u8>>> {
    let mut buf = vec![0u8; XATTR_BUF_INIT];
    loop {
        match rustix::fs::getxattr(path, name.as_c_str(), &mut buf[..]) {
            Ok(n) => {
                buf.truncate(n);
                return Ok(Some(buf));
            }
            Err(Errno::RANGE) => buf.resize(buf.len() * 2, 0),
            Err(Errno::NODATA) | Err(Errno::NOTSUP) => return Ok(None),
            Err(e) => return Err(e).context("getxattr failed"),
        }
    }
}

/// Default upper bound for tree-copy workers. Creating files takes the
/// parent directory's lock and, on btrfs, write locks in the one subvolume
/// tree, so more threads contend instead of helping. Measured on a 12-CPU
/// host (see `bench_parallel_vs_serial_copy`): btrfs on LUKS was fastest at
/// 4 workers (1.65x) and slower than serial at 12 (0.67x); ext4 gave 3.4x
/// at 4 and 2.8x at 12.
const DEFAULT_MAX_COPY_WORKERS: usize = 4;
/// Upper bound for [`COPY_JOBS_ENV`].
const MAX_COPY_WORKERS: usize = 16;

/// Environment override for the tree-copy worker count, 1 to 16. `1`
/// selects the serial walker, the escape hatch if a parallel copy
/// misbehaves on a host.
pub const COPY_JOBS_ENV: &str = "BOOTC_MIGRATE_COPY_JOBS";

/// The worker count for tree copies on this host: [`COPY_JOBS_ENV`] when it
/// holds a positive integer, else the available parallelism, capped at
/// [`DEFAULT_MAX_COPY_WORKERS`].
pub fn copy_workers() -> usize {
    let avail = std::thread::available_parallelism().map_or(1, |n| n.get());
    workers_from(std::env::var(COPY_JOBS_ENV).ok().as_deref(), avail)
}

/// Pure part of [`copy_workers`].
fn workers_from(env: Option<&str>, available: usize) -> usize {
    match env.and_then(|v| v.trim().parse::<usize>().ok()) {
        Some(n) if n >= 1 => n.min(MAX_COPY_WORKERS),
        _ => available.clamp(1, DEFAULT_MAX_COPY_WORKERS),
    }
}

/// Watches one subtree while a copy walks it, so a caller that needs the
/// identity of every entry there does not walk the tree a second time.
///
/// Every entry under `<src>/<subdir>` (that directory included) is
/// `lstat`ed and handed to `sink` as `(path relative to src, metadata)`, one
/// batch per directory. The tap stays on the filesystem of
/// `<src>/<subdir>`: a directory on another device is reported but not
/// entered. An entry that cannot be `lstat`ed is left out. Nothing is
/// reported when `<src>/<subdir>` is not a directory. An error from `sink`
/// fails the copy.
pub struct CopyTap<'a> {
    pub subdir: &'a OsStr,
    pub sink: &'a (dyn Fn(Vec<(PathBuf, fs::Metadata)>) -> Result<()> + Sync),
}

impl std::fmt::Debug for CopyTap<'_> {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("CopyTap")
            .field("subdir", &self.subdir)
            .finish_non_exhaustive()
    }
}

/// Where a directory of the walk stands relative to the tap.
#[derive(Debug, Clone, Copy)]
enum TapState {
    /// Not watched.
    Off,
    /// The copy root: only the child named `subdir` starts the tap.
    Root,
    /// Inside the watched subtree, on device `dev`.
    In(u64),
}

/// The tap record for `entry` (if any) and the state its own children get.
fn tap_entry(
    entry: &fs::DirEntry,
    rel: &Path,
    tap: Option<&CopyTap>,
    state: TapState,
) -> (Option<(PathBuf, fs::Metadata)>, TapState) {
    let Some(tap) = tap else {
        return (None, TapState::Off);
    };
    let watched_dev = match state {
        TapState::Off => return (None, TapState::Off),
        TapState::Root if entry.file_name() != tap.subdir => return (None, TapState::Off),
        TapState::Root => None,
        TapState::In(dev) => Some(dev),
    };
    let Ok(meta) = entry.metadata() else {
        return (None, TapState::Off);
    };
    if watched_dev.is_none() && !meta.is_dir() {
        return (None, TapState::Off);
    }
    let dev = watched_dev.unwrap_or(meta.dev());
    let child = if meta.is_dir() && meta.dev() == dev {
        TapState::In(dev)
    } else {
        TapState::Off
    };
    (Some((rel.join(entry.file_name()), meta)), child)
}

/// Copy a directory tree recursively, preserving extended attributes on all files.
pub fn copy_dir_all_with_xattrs(src: impl AsRef<Path>, dst: impl AsRef<Path>) -> Result<()> {
    copy_dir_all_with_xattrs_jobs(src.as_ref(), dst.as_ref(), copy_workers(), None, None)
        .map(|_| ())
}

/// Running totals reported by [`copy_dir_all_with_xattrs_progress`].
#[derive(Debug, Default, Clone, Copy, PartialEq, Eq)]
pub struct CopyCounts {
    /// Regular files and symlinks copied so far (directories excluded).
    pub files: u64,
    /// Bytes of regular-file content copied so far.
    pub bytes: u64,
    /// Special files skipped so far (sockets, devices, overlay whiteouts).
    pub specials_skipped: u64,
}

/// What the Nth skipped special file (1-based) prints.
#[derive(Debug, PartialEq, Eq)]
enum SpecialNotice {
    /// Full `skipping … at <path>` line.
    Full,
    /// Running tally line.
    Tally,
    /// Nothing — the tally covers it.
    Silent,
}

/// Throttle for skip warnings: full lines for the first 10, then a tally
/// every 1000. A live /var holds hundreds of thousands of overlay whiteouts;
/// one line each buries the log it is trying to inform.
fn special_notice(n: u64) -> SpecialNotice {
    if n <= 10 {
        SpecialNotice::Full
    } else if n.is_multiple_of(1000) {
        SpecialNotice::Tally
    } else {
        SpecialNotice::Silent
    }
}

/// Print the warning that [`special_notice`] selects for the Nth skip.
fn warn_special(n: u64, path: &Path) {
    match special_notice(n) {
        SpecialNotice::Full => {
            eprintln!("Warning: skipping special file at {:?}", path);
        }
        SpecialNotice::Tally => {
            eprintln!(
                "Warning: …{} special files skipped so far \
                 (sockets, devices, overlay whiteouts)",
                n
            );
        }
        SpecialNotice::Silent => {}
    }
}

/// Copy a directory tree like [`copy_dir_all_with_xattrs`], calling
/// `progress` with cumulative [`CopyCounts`] so multi-GB copies (a live
/// `/var`) can show movement instead of silence. The callback runs on the
/// calling thread about four times a second, and once more with the final
/// totals; it decides its own throttle.
pub fn copy_dir_all_with_xattrs_progress(
    src: impl AsRef<Path>,
    dst: impl AsRef<Path>,
    progress: &mut dyn FnMut(CopyCounts),
) -> Result<CopyCounts> {
    copy_dir_all_with_xattrs_jobs(
        src.as_ref(),
        dst.as_ref(),
        copy_workers(),
        Some(progress),
        None,
    )
}

/// How often the calling thread samples the counters for `progress`.
const PROGRESS_INTERVAL: std::time::Duration = std::time::Duration::from_millis(250);

/// Copy a tree with `jobs` workers. `jobs == 1` runs the serial walker;
/// more runs the parallel one on a private pool of that size. Both give the
/// same tree: the tests and the benchmark compare them. `tap` reports one
/// subtree's identity on the way (see [`CopyTap`]).
pub fn copy_dir_all_with_xattrs_jobs(
    src: &Path,
    dst: &Path,
    jobs: usize,
    progress: Option<&mut dyn FnMut(CopyCounts)>,
    tap: Option<&CopyTap>,
) -> Result<CopyCounts> {
    let root_state = if tap.is_some() {
        TapState::Root
    } else {
        TapState::Off
    };
    let walk = Walk {
        tap,
        rel: Path::new(""),
    };
    if jobs <= 1 {
        let mut ctx = CopyCtx {
            progress,
            counts: CopyCounts::default(),
        };
        copy_dir_all_inner(src, dst, walk, root_state, &mut ctx)?;
        return Ok(ctx.counts);
    }

    let pool = rayon::ThreadPoolBuilder::new()
        .num_threads(jobs)
        .thread_name(|i| format!("bm-copy-{i}"))
        // The walk recurses once per directory level, and a worker that
        // waits on a subtree can run stolen work on top of its stack.
        .stack_size(16 << 20)
        .build()
        .context("failed to start the tree-copy worker pool")?;
    let ctx = ParCtx::default();
    let run = |ctx: &ParCtx| {
        if let Err(e) = par_copy_dir(src, dst, walk, root_state, ctx) {
            ctx.fail(e);
        }
    };

    match progress {
        None => pool.install(|| run(&ctx)),
        Some(cb) => std::thread::scope(|s| {
            let (tx, rx) = std::sync::mpsc::channel::<()>();
            let (ctx, pool, run) = (&ctx, &pool, &run);
            s.spawn(move || {
                pool.install(|| run(ctx));
                let _ = tx.send(());
            });
            // A disconnect without a send means the worker panicked; the
            // scope re-raises that panic when it joins.
            while let Err(std::sync::mpsc::RecvTimeoutError::Timeout) =
                rx.recv_timeout(PROGRESS_INTERVAL)
            {
                cb(ctx.counts());
            }
            cb(ctx.counts());
        }),
    }
    ctx.into_result()
}

/// The tap and the current directory's path relative to the copy root.
#[derive(Debug, Clone, Copy)]
struct Walk<'a> {
    tap: Option<&'a CopyTap<'a>>,
    rel: &'a Path,
}

/// Shared state of a parallel copy: atomic counters and every error seen.
#[derive(Debug, Default)]
struct ParCtx {
    files: AtomicU64,
    bytes: AtomicU64,
    specials: AtomicU64,
    /// Set by the first error. Workers stop taking new entries, so a
    /// failed copy ends soon instead of walking the rest of the tree.
    failed: AtomicBool,
    errors: Mutex<Vec<anyhow::Error>>,
}

impl ParCtx {
    fn counts(&self) -> CopyCounts {
        CopyCounts {
            files: self.files.load(Ordering::Relaxed),
            bytes: self.bytes.load(Ordering::Relaxed),
            specials_skipped: self.specials.load(Ordering::Relaxed),
        }
    }

    fn fail(&self, e: anyhow::Error) {
        self.failed.store(true, Ordering::Relaxed);
        self.errors
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .push(e);
    }

    fn failed(&self) -> bool {
        self.failed.load(Ordering::Relaxed)
    }

    /// The totals, or every collected error. One error comes back as it
    /// was; more come back as the first, with the others in its context.
    fn into_result(self) -> Result<CopyCounts> {
        let counts = self.counts();
        let mut errors = self
            .errors
            .into_inner()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        if errors.is_empty() {
            return Ok(counts);
        }
        let first = errors.remove(0);
        if errors.is_empty() {
            return Err(first);
        }
        let others: Vec<String> = errors.iter().map(|e| format!("{e:#}")).collect();
        Err(first.context(format!(
            "{} more error(s) in the same copy: {}",
            others.len(),
            others.join("; ")
        )))
    }
}

/// Parallel twin of [`copy_dir_all_inner`]. The directory gets its owner,
/// mode, NOCOW flag and xattrs before any child is created, its children
/// are copied in parallel, and its times are set after the last child.
fn par_copy_dir(src: &Path, dst: &Path, walk: Walk, state: TapState, ctx: &ParCtx) -> Result<()> {
    copy_dir_prelude(src, dst).with_context(|| format!("copying directory {}", src.display()))?;
    let _ = copy_xattrs(src, dst);
    let entries = fs::read_dir(src)
        .and_then(|rd| rd.collect::<std::io::Result<Vec<_>>>())
        .with_context(|| format!("reading directory {}", src.display()))?;

    let records: Vec<(PathBuf, fs::Metadata)> = entries
        .into_par_iter()
        .filter_map(|entry| {
            if ctx.failed() {
                return None;
            }
            par_copy_entry(&entry, dst, walk, state, ctx).unwrap_or_else(|e| {
                ctx.fail(e);
                None
            })
        })
        .collect();
    if let Some(tap) = walk.tap.filter(|_| !records.is_empty()) {
        (tap.sink)(records)?;
    }

    // A failed copy is abandoned: its times do not matter, the error does.
    if !ctx.failed() {
        preserve_times(src, dst).with_context(|| format!("copying directory {}", src.display()))?;
    }
    Ok(())
}

fn par_copy_entry(
    entry: &fs::DirEntry,
    dst: &Path,
    walk: Walk,
    state: TapState,
    ctx: &ParCtx,
) -> Result<Option<(PathBuf, fs::Metadata)>> {
    let path = entry.path();
    let dest_path = dst.join(entry.file_name());
    let ty = entry
        .file_type()
        .with_context(|| format!("reading the type of {}", path.display()))?;
    let (record, child_state) = tap_entry(entry, walk.rel, walk.tap, state);

    if ty.is_dir() {
        let rel = walk.rel.join(entry.file_name());
        let walk = Walk {
            tap: walk.tap,
            rel: &rel,
        };
        par_copy_dir(&path, &dest_path, walk, child_state, ctx)?;
    } else if ty.is_symlink() {
        copy_symlink(&path, &dest_path)?;
        ctx.files.fetch_add(1, Ordering::Relaxed);
    } else if ty.is_file() {
        let bytes = copy_regular(&path, &dest_path)?;
        ctx.files.fetch_add(1, Ordering::Relaxed);
        ctx.bytes.fetch_add(bytes, Ordering::Relaxed);
    } else {
        let n = ctx.specials.fetch_add(1, Ordering::Relaxed) + 1;
        warn_special(n, &path);
    }
    Ok(record)
}

/// Replace `dest_path` with a copy of the symlink `path`, owner and times
/// included.
fn copy_symlink(path: &Path, dest_path: &Path) -> Result<()> {
    if dest_path.exists() || dest_path.is_symlink() {
        let _ = fs::remove_file(dest_path);
    }
    (|| -> Result<()> {
        let link_target = fs::read_link(path)?;
        std::os::unix::fs::symlink(link_target, dest_path)?;
        // Unlike the /etc merge (which matches bootc-switch behavior),
        // a general tree copy preserves symlink ownership too: user
        // trees round-trip through backup/diff tooling that notices.
        preserve_owner(path, dest_path)?;
        preserve_times(path, dest_path)
    })()
    .with_context(|| format!("copying symlink {}", path.display()))
}

/// Replace `dest_path` with a copy of the regular file `path`; returns the
/// bytes copied. Hard links are not kept: each name becomes its own file.
fn copy_regular(path: &Path, dest_path: &Path) -> Result<u64> {
    if dest_path.exists() || dest_path.is_symlink() {
        let _ = fs::remove_file(dest_path);
    }
    copy_file_with_xattrs(path, dest_path)
        .with_context(|| format!("copying file {}", path.display()))?;
    Ok(fs::symlink_metadata(dest_path).map_or(0, |m| m.len()))
}

/// Shared recursion state of the serial walker: the optional progress
/// callback plus its cumulative counts.
struct CopyCtx<'a> {
    progress: Option<&'a mut dyn FnMut(CopyCounts)>,
    counts: CopyCounts,
}

impl CopyCtx<'_> {
    fn copied_file(&mut self, bytes: u64) {
        self.counts.files += 1;
        self.counts.bytes += bytes;
        if let Some(cb) = self.progress.as_deref_mut() {
            cb(self.counts);
        }
    }
}

/// The serial walker, used when one worker is asked for.
fn copy_dir_all_inner(
    src: &Path,
    dst: &Path,
    walk: Walk,
    state: TapState,
    ctx: &mut CopyCtx,
) -> Result<()> {
    // Errors name the path: a bare "Operation not permitted" from a
    // multi-gigabyte tree says nothing about where it stopped.
    copy_dir_prelude(src, dst).with_context(|| format!("copying directory {}", src.display()))?;
    let _ = copy_xattrs(src, dst);
    let mut records = Vec::new();
    for entry in
        fs::read_dir(src).with_context(|| format!("reading directory {}", src.display()))?
    {
        let entry = entry.with_context(|| format!("reading directory {}", src.display()))?;
        let path = entry.path();
        let dest_path = dst.join(entry.file_name());
        let ty = entry
            .file_type()
            .with_context(|| format!("reading the type of {}", path.display()))?;
        let (record, child_state) = tap_entry(&entry, walk.rel, walk.tap, state);
        records.extend(record);

        if ty.is_dir() {
            let rel = walk.rel.join(entry.file_name());
            let walk = Walk {
                tap: walk.tap,
                rel: &rel,
            };
            copy_dir_all_inner(&path, &dest_path, walk, child_state, ctx)?;
        } else if ty.is_symlink() {
            copy_symlink(&path, &dest_path)?;
            ctx.copied_file(0);
        } else if ty.is_file() {
            let bytes = copy_regular(&path, &dest_path)?;
            ctx.copied_file(bytes);
        } else {
            ctx.counts.specials_skipped += 1;
            warn_special(ctx.counts.specials_skipped, &path);
        }
    }
    if let Some(tap) = walk.tap.filter(|_| !records.is_empty()) {
        (tap.sink)(records)?;
    }
    // Directory times go last: populating entries bumps mtime, so setting
    // them any earlier would not survive the loop above.
    preserve_times(src, dst).with_context(|| format!("copying directory {}", src.display()))?;
    Ok(())
}

/// Create `dst` with the owner, mode and xattrs of `src`.
fn copy_dir_prelude(src: &Path, dst: &Path) -> Result<()> {
    fs::create_dir_all(dst)?;
    // Before any entry is created: files made in a NOCOW directory inherit
    // the flag, and a /var/swap directory needs its swapfile to.
    if is_nocow(src) {
        set_nocow(dst);
    }
    // Ownership before mode: chown clears setuid/setgid bits.
    preserve_owner(src, dst)?;
    // Preserve directory mode (umask would otherwise mask it to 755, which
    // breaks sshd StrictModes on dirs like /root/.ssh that must be 700).
    let src_meta = fs::metadata(src)?;
    let src_mode = unix_fs::PermissionsExt::mode(&src_meta.permissions());
    let mut dst_perms = fs::metadata(dst)?.permissions();
    unix_fs::PermissionsExt::set_mode(&mut dst_perms, src_mode);
    fs::set_permissions(dst, dst_perms)?;
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use tempfile::tempdir;

    // TDD tests for xattr-preserving copy.

    #[test]
    fn copy_file_with_xattrs_preserves_data() {
        let dir = tempdir().unwrap();
        let src = dir.path().join("src.txt");
        let dst = dir.path().join("dst.txt");

        fs::write(&src, b"hello xattr test").unwrap();
        copy_file_with_xattrs(&src, &dst).unwrap();

        assert_eq!(fs::read_to_string(&dst).unwrap(), "hello xattr test");
    }

    #[test]
    fn copy_file_with_xattrs_preserves_permissions() {
        use std::os::unix::fs::PermissionsExt;

        let dir = tempdir().unwrap();
        let src = dir.path().join("src.sh");
        let dst = dir.path().join("dst.sh");

        fs::write(&src, b"#!/bin/sh\necho hi").unwrap();
        let mut perms = fs::metadata(&src).unwrap().permissions();
        perms.set_mode(0o755);
        fs::set_permissions(&src, perms).unwrap();

        copy_file_with_xattrs(&src, &dst).unwrap();

        let dst_perms = fs::metadata(&dst).unwrap().permissions();
        assert_eq!(dst_perms.mode() & 0o777, 0o755);
    }

    #[test]
    fn copy_file_with_xattrs_handles_no_xattrs() {
        let dir = tempdir().unwrap();
        let src = dir.path().join("plain.txt");
        let dst = dir.path().join("copied.txt");

        fs::write(&src, b"no xattrs here").unwrap();
        // Should succeed even without any xattrs.
        copy_file_with_xattrs(&src, &dst).unwrap();
        assert!(dst.exists());
    }

    #[test]
    fn copy_dir_all_with_xattrs_preserves_symlinks() {
        let dir = tempdir().unwrap();
        let src_dir = dir.path().join("src");
        let dst_dir = dir.path().join("dst");

        fs::create_dir_all(&src_dir).unwrap();
        fs::write(src_dir.join("real.txt"), b"real").unwrap();
        std::os::unix::fs::symlink("real.txt", src_dir.join("link.txt")).unwrap();

        copy_dir_all_with_xattrs(&src_dir, &dst_dir).unwrap();

        assert!(dst_dir.join("real.txt").exists());
        let link_target = fs::read_link(dst_dir.join("link.txt")).unwrap();
        assert_eq!(link_target.to_string_lossy(), "real.txt");
    }

    #[test]
    fn copy_dir_all_with_xattrs_preserves_directory_mode() {
        // Regression: sshd StrictModes rejects authorized_keys when its parent
        // .ssh dir is anything looser than 700. The recursive copy must
        // propagate the source dir mode rather than inheriting umask 022.
        use std::os::unix::fs::PermissionsExt;

        let dir = tempdir().unwrap();
        let src_dir = dir.path().join("src");
        let dst_dir = dir.path().join("dst");
        let ssh = src_dir.join(".ssh");
        fs::create_dir_all(&ssh).unwrap();
        fs::set_permissions(&ssh, fs::Permissions::from_mode(0o700)).unwrap();
        fs::write(ssh.join("authorized_keys"), b"ssh-rsa AAA").unwrap();

        copy_dir_all_with_xattrs(&src_dir, &dst_dir).unwrap();

        let dst_ssh_mode = fs::metadata(dst_dir.join(".ssh"))
            .unwrap()
            .permissions()
            .mode();
        assert_eq!(
            dst_ssh_mode & 0o777,
            0o700,
            "dst .ssh must stay 700, got {:o}",
            dst_ssh_mode & 0o777
        );
    }

    #[test]
    fn copy_dir_all_with_xattrs_skips_special_files() {
        // Just verify it doesn't panic on an empty dir with no special files
        let dir = tempdir().unwrap();
        let src_dir = dir.path().join("src");
        let dst_dir = dir.path().join("dst");
        fs::create_dir_all(&src_dir).unwrap();
        fs::write(src_dir.join("f.txt"), b"data").unwrap();

        copy_dir_all_with_xattrs(&src_dir, &dst_dir).unwrap();
        assert!(dst_dir.join("f.txt").exists());
    }

    #[test]
    fn copy_file_tries_reflink_first() {
        use std::sync::atomic::{AtomicBool, Ordering};
        static CLONE_ATTEMPTED: AtomicBool = AtomicBool::new(false);
        fn stub_ok(src: &Path, dst: &Path) -> Result<()> {
            CLONE_ATTEMPTED.store(true, Ordering::SeqCst);
            plain_file_copy(src, dst)
        }

        let dir = tempdir().unwrap();
        let src = dir.path().join("src.txt");
        let dst = dir.path().join("dst.txt");
        fs::write(&src, b"clone me").unwrap();

        CLONE_ATTEMPTED.store(false, Ordering::SeqCst);
        copy_file_with_xattrs_using(&src, &dst, stub_ok).unwrap();

        assert!(CLONE_ATTEMPTED.load(Ordering::SeqCst));
        assert_eq!(fs::read(&dst).unwrap(), b"clone me");
    }

    #[test]
    fn copy_file_falls_back_when_reflink_fails() {
        fn stub_err(_src: &Path, _dst: &Path) -> Result<()> {
            anyhow::bail!("FICLONE unavailable here")
        }

        let dir = tempdir().unwrap();
        let src = dir.path().join("src.txt");
        let dst = dir.path().join("dst.txt");
        fs::write(&src, b"plain copy").unwrap();

        copy_file_with_xattrs_using(&src, &dst, stub_err).unwrap();

        assert_eq!(fs::read(&dst).unwrap(), b"plain copy");
    }

    #[test]
    fn special_notice_throttles_after_ten_then_tallies_per_thousand() {
        use SpecialNotice::{Full, Silent, Tally};
        for n in [1, 2, 10] {
            assert_eq!(special_notice(n), Full, "n={n}");
        }
        for n in [11, 12, 999, 1001, 1999] {
            assert_eq!(special_notice(n), Silent, "n={n}");
        }
        for n in [1000, 2000, 1_000_000] {
            assert_eq!(special_notice(n), Tally, "n={n}");
        }
    }

    #[test]
    fn copy_file_preserves_owner_and_mtime() {
        use std::os::unix::fs::MetadataExt;
        use std::time::{Duration, UNIX_EPOCH};
        let fixed = UNIX_EPOCH + Duration::from_secs(1_700_000_000);

        let dir = tempdir().unwrap();
        let src = dir.path().join("src.txt");
        let dst = dir.path().join("dst.txt");
        fs::write(&src, b"identity").unwrap();
        fs::File::options()
            .write(true)
            .open(&src)
            .unwrap()
            .set_modified(fixed)
            .unwrap();

        copy_file_with_xattrs(&src, &dst).unwrap();

        // Unprivileged runs only prove the own-uid path (a no-op chown the
        // kernel accepts); cross-uid preservation runs as root in
        // production and is asserted by the E2E ownership fixture.
        let (sm, dm) = (fs::metadata(&src).unwrap(), fs::metadata(&dst).unwrap());
        assert_eq!((dm.uid(), dm.gid()), (sm.uid(), sm.gid()));
        assert_eq!(dm.modified().unwrap(), fixed);
    }

    #[test]
    fn copy_tree_preserves_dir_mtime_after_populating() {
        use std::time::{Duration, UNIX_EPOCH};
        let fixed = UNIX_EPOCH + Duration::from_secs(1_600_000_000);

        let dir = tempdir().unwrap();
        let src_dir = dir.path().join("src");
        fs::create_dir_all(src_dir.join("sub")).unwrap();
        fs::write(src_dir.join("sub").join("f.txt"), b"x").unwrap();
        // Age the source dirs AFTER populating, like a real tree.
        for d in [&src_dir, &src_dir.join("sub")] {
            fs::File::open(d).unwrap().set_modified(fixed).unwrap();
        }
        let dst_dir = dir.path().join("dst");

        copy_dir_all_with_xattrs(&src_dir, &dst_dir).unwrap();

        // Directory times must be applied after the copy loop: setting them
        // earlier would not survive adding entries.
        assert_eq!(fs::metadata(&dst_dir).unwrap().modified().unwrap(), fixed);
        assert_eq!(
            fs::metadata(dst_dir.join("sub"))
                .unwrap()
                .modified()
                .unwrap(),
            fixed
        );
    }

    #[test]
    fn copy_tree_preserves_symlink_owner() {
        use std::os::unix::fs::MetadataExt;
        let dir = tempdir().unwrap();
        let src_dir = dir.path().join("src");
        let dst_dir = dir.path().join("dst");
        fs::create_dir_all(&src_dir).unwrap();
        fs::write(src_dir.join("target.txt"), b"t").unwrap();
        std::os::unix::fs::symlink("target.txt", src_dir.join("link")).unwrap();

        copy_dir_all_with_xattrs(&src_dir, &dst_dir).unwrap();

        let (sm, dm) = (
            fs::symlink_metadata(src_dir.join("link")).unwrap(),
            fs::symlink_metadata(dst_dir.join("link")).unwrap(),
        );
        assert_eq!((dm.uid(), dm.gid()), (sm.uid(), sm.gid()));
    }

    #[test]
    fn copy_dir_all_with_xattrs_progress_counts_files_and_bytes() {
        let dir = tempdir().unwrap();
        let src_dir = dir.path().join("src");
        let dst_dir = dir.path().join("dst");
        fs::create_dir_all(src_dir.join("sub")).unwrap();
        fs::write(src_dir.join("a.txt"), b"12345").unwrap();
        fs::write(src_dir.join("sub").join("b.txt"), b"1234567890").unwrap();
        std::os::unix::fs::symlink("a.txt", src_dir.join("link")).unwrap();

        let mut seen = Vec::new();
        let total =
            copy_dir_all_with_xattrs_progress(&src_dir, &dst_dir, &mut |c| seen.push(c)).unwrap();

        // Two files (5 + 10 bytes) plus one symlink; directories excluded.
        assert_eq!(
            total,
            CopyCounts {
                files: 3,
                bytes: 15,
                specials_skipped: 0
            }
        );
        assert_eq!(seen.last().copied(), Some(total));
        assert!(
            seen.windows(2)
                .all(|w| w[1].files >= w[0].files && w[1].bytes >= w[0].bytes),
            "progress must be cumulative, got {seen:?}"
        );
        assert!(dst_dir.join("a.txt").exists());
        assert!(dst_dir.join("link").is_symlink());
    }

    /// A NOCOW swapfile and a NOCOW directory keep the flag through the
    /// tree copy (btrfs refused `swapon` on a migrated Utah swapfile:
    /// "swapfile must not be copy-on-write"). Only btrfs has the flag, so on
    /// any other filesystem this test has nothing to check and returns.
    #[test]
    fn tree_copy_keeps_btrfs_nocow() {
        let dir = tempdir().unwrap();
        let src = dir.path().join("src");
        let swap = src.join("swap");
        fs::create_dir_all(&swap).unwrap();
        set_nocow(&swap);
        if !is_nocow(&swap) {
            eprintln!(
                "skipped: {} cannot take NOCOW (not btrfs)",
                dir.path().display()
            );
            return;
        }
        let swapfile = swap.join("swapfile");
        fs::File::create(&swapfile).unwrap();
        set_nocow(&swapfile);
        fs::write(&swapfile, vec![7u8; 1 << 20]).unwrap();
        let cow = src.join("cow.txt");
        fs::write(&cow, b"cow").unwrap();

        let dst = dir.path().join("dst");
        copy_dir_all_with_xattrs(&src, &dst).unwrap();

        assert!(is_nocow(&dst.join("swap")), "directory lost NOCOW");
        assert!(is_nocow(&dst.join("swap/swapfile")), "swapfile lost NOCOW");
        assert_eq!(
            fs::read(dst.join("swap/swapfile")).unwrap(),
            vec![7u8; 1 << 20]
        );
        assert!(
            !is_nocow(&dst.join("cow.txt")),
            "NOCOW leaked to a COW file"
        );
    }

    #[test]
    fn worker_count_table() {
        for (env, avail, want) in [
            (None, 1, 1),
            (None, 3, 3),
            (None, 64, DEFAULT_MAX_COPY_WORKERS),
            (Some("1"), 12, 1),
            (Some(" 6 "), 12, 6),
            (Some("400"), 12, MAX_COPY_WORKERS),
            (Some("0"), 12, DEFAULT_MAX_COPY_WORKERS),
            (Some("lots"), 2, 2),
            (Some(""), 3, 3),
        ] {
            assert_eq!(workers_from(env, avail), want, "env={env:?} avail={avail}");
        }
    }

    /// Everything a copy must carry, keyed by path relative to the root.
    /// atime is left out: reading the trees to compare them moves it.
    #[derive(Debug, PartialEq, Eq)]
    struct Snap {
        entries: std::collections::BTreeMap<std::path::PathBuf, SnapEntry>,
        /// Groups of names that share one inode (hard links), sorted.
        link_groups: Vec<Vec<std::path::PathBuf>>,
    }

    #[derive(Debug, PartialEq, Eq)]
    struct SnapEntry {
        kind: &'static str,
        mode: u32,
        uid: u32,
        gid: u32,
        mtime: (i64, i64),
        size: u64,
        content: Option<[u8; 32]>,
        link: Option<std::path::PathBuf>,
        xattrs: std::collections::BTreeMap<Vec<u8>, Vec<u8>>,
        nocow: bool,
    }

    fn snapshot(root: &Path) -> Snap {
        use sha2::Digest;
        use std::collections::BTreeMap;
        use std::os::unix::fs::{FileTypeExt, MetadataExt};
        let mut entries = BTreeMap::new();
        let mut inodes: BTreeMap<(u64, u64), Vec<std::path::PathBuf>> = BTreeMap::new();
        let mut stack = vec![root.to_path_buf()];
        while let Some(p) = stack.pop() {
            let m = fs::symlink_metadata(&p).unwrap();
            let ft = m.file_type();
            let rel = p.strip_prefix(root).unwrap().to_path_buf();
            let kind = if ft.is_dir() {
                for e in fs::read_dir(&p).unwrap() {
                    stack.push(e.unwrap().path());
                }
                "dir"
            } else if ft.is_symlink() {
                "symlink"
            } else if ft.is_file() {
                "file"
            } else if ft.is_fifo() {
                "fifo"
            } else {
                "other"
            };
            if kind == "file" {
                inodes
                    .entry((m.dev(), m.ino()))
                    .or_default()
                    .push(rel.clone());
            }
            let mut xattrs = BTreeMap::new();
            if kind != "symlink"
                && let Some(names) = list_xattr_names(&p).unwrap()
            {
                for n in names.split(|b| *b == 0).filter(|n| !n.is_empty()) {
                    let c = CString::new(n).unwrap();
                    if let Some(v) = get_xattr_value(&p, &c).unwrap() {
                        xattrs.insert(n.to_vec(), v);
                    }
                }
            }
            entries.insert(
                rel,
                SnapEntry {
                    kind,
                    mode: m.mode(),
                    uid: m.uid(),
                    gid: m.gid(),
                    mtime: (m.mtime(), m.mtime_nsec()),
                    size: if kind == "dir" { 0 } else { m.len() },
                    content: (kind == "file")
                        .then(|| sha2::Sha256::digest(fs::read(&p).unwrap()).into()),
                    link: (kind == "symlink").then(|| fs::read_link(&p).unwrap()),
                    xattrs,
                    nocow: matches!(kind, "file" | "dir") && is_nocow(&p),
                },
            );
        }
        let mut link_groups: Vec<_> = inodes
            .into_values()
            .filter(|g| g.len() > 1)
            .map(|mut g| {
                g.sort();
                g
            })
            .collect();
        link_groups.sort();
        Snap {
            entries,
            link_groups,
        }
    }

    /// Build a tree like a user's /var/home: many small files in nested
    /// directories, with xattrs, odd modes, symlinks, hard links, a FIFO
    /// (skipped), fixed times, and a NOCOW swap directory where the
    /// filesystem has the flag. Returns the number of regular files.
    fn generate_tree(root: &Path, dirs: usize, files_per_dir: usize) -> usize {
        use std::os::unix::fs::PermissionsExt;
        use std::time::{Duration, UNIX_EPOCH};
        let mut n = 0;
        fs::create_dir_all(root).unwrap();
        let mut all_dirs = vec![root.to_path_buf()];
        for d in 0..dirs {
            let dir = root
                .join(format!("d{:03}", d % 37))
                .join(format!("s{d:05}"));
            fs::create_dir_all(&dir).unwrap();
            for f in 0..files_per_dir {
                let path = dir.join(format!("f{f:04}"));
                let len = (d * 131 + f * 17) % 6000;
                let body: Vec<u8> = (0..len).map(|i| (i * 7 + d + f) as u8).collect();
                fs::write(&path, &body).unwrap();
                n += 1;
                if f % 5 == 0 {
                    let name = CString::new(format!("user.test{}", f % 3)).unwrap();
                    rustix::fs::setxattr(
                        &path,
                        name.as_c_str(),
                        format!("v{d}-{f}").as_bytes(),
                        XattrFlags::empty(),
                    )
                    .unwrap();
                }
                let mode = [0o644, 0o600, 0o755, 0o640][f % 4];
                fs::set_permissions(&path, fs::Permissions::from_mode(mode)).unwrap();
                if f % 11 == 0 {
                    std::os::unix::fs::symlink(format!("f{f:04}"), dir.join(format!("l{f:04}")))
                        .unwrap();
                }
                if f % 13 == 0 {
                    fs::hard_link(&path, dir.join(format!("h{f:04}"))).unwrap();
                }
            }
            if d % 7 == 0 {
                rustix::fs::mknodat(
                    rustix::fs::CWD,
                    dir.join("fifo"),
                    rustix::fs::FileType::Fifo,
                    rustix::fs::Mode::from_raw_mode(0o644),
                    0,
                )
                .unwrap();
            }
            fs::set_permissions(&dir, fs::Permissions::from_mode([0o755, 0o700][d % 2])).unwrap();
            all_dirs.push(dir);
        }
        let swap = root.join("swap");
        fs::create_dir_all(&swap).unwrap();
        set_nocow(&swap);
        let swapfile = swap.join("swapfile");
        fs::File::create(&swapfile).unwrap();
        set_nocow(&swapfile);
        fs::write(&swapfile, vec![7u8; 1 << 20]).unwrap();
        n += 1;
        all_dirs.push(swap);
        // Times last, deepest first, so populating never moves them again.
        let t = UNIX_EPOCH + Duration::from_secs(1_650_000_000);
        let mut stack = vec![root.to_path_buf()];
        let mut order = Vec::new();
        while let Some(p) = stack.pop() {
            for e in fs::read_dir(&p).unwrap() {
                let e = e.unwrap();
                let ft = e.file_type().unwrap();
                if ft.is_dir() {
                    stack.push(e.path());
                } else if ft.is_file() {
                    fs::File::options()
                        .write(true)
                        .open(e.path())
                        .unwrap()
                        .set_modified(t + Duration::from_nanos(123_456_789))
                        .unwrap();
                }
            }
            order.push(p);
        }
        for d in order.iter().rev() {
            fs::File::open(d).unwrap().set_modified(t).unwrap();
        }
        n
    }

    /// The source minus what a copy is documented to drop: special files
    /// and hard-link sharing (each name becomes its own file, as before).
    fn expected_from_source(mut src: Snap) -> Snap {
        src.entries
            .retain(|_, e| e.kind != "fifo" && e.kind != "other");
        src.link_groups.clear();
        src
    }

    /// The serial and the parallel walker produce the same tree, and both
    /// match the source in content, owner, mode, xattrs, mtime and NOCOW.
    #[test]
    fn parallel_copy_matches_serial_copy() {
        let dir = tempdir().unwrap();
        let src = dir.path().join("src");
        generate_tree(&src, 40, 25);
        let want = expected_from_source(snapshot(&src));

        let serial = dir.path().join("serial");
        let parallel = dir.path().join("parallel");
        let sc = copy_dir_all_with_xattrs_jobs(&src, &serial, 1, None, None).unwrap();
        let mut seen = Vec::new();
        let pc =
            copy_dir_all_with_xattrs_jobs(&src, &parallel, 4, Some(&mut |c| seen.push(c)), None)
                .unwrap();

        assert_eq!(sc, pc, "serial and parallel counts differ");
        assert!(
            sc.specials_skipped > 0,
            "the FIFOs must be counted as skipped"
        );
        assert_eq!(
            seen.last().copied(),
            Some(pc),
            "last progress call has the totals"
        );
        let (s, p) = (snapshot(&serial), snapshot(&parallel));
        assert_eq!(s, p, "serial and parallel trees differ");
        assert_eq!(p, want, "parallel tree differs from the source");
    }

    /// An error in one subtree fails the whole copy, names the path, and
    /// is not lost among the workers.
    #[test]
    fn parallel_copy_fails_on_an_error() {
        let dir = tempdir().unwrap();
        let src = dir.path().join("src");
        generate_tree(&src, 10, 5);
        let dst = dir.path().join("dst");
        // A file where the copy needs a directory: create_dir_all fails
        // there, for root too.
        fs::create_dir_all(dst.join("d003")).unwrap();
        fs::write(dst.join("d003").join("s00003"), b"in the way").unwrap();

        let err = copy_dir_all_with_xattrs_jobs(&src, &dst, 4, None, None).unwrap_err();
        assert!(
            format!("{err:#}").contains("s00003"),
            "error does not name the path: {err:#}"
        );
    }

    /// Benchmark: Phase 4's `/var` pass before and after, on a generated
    /// tree of many small files under `home/`. Before: the serial copy,
    /// then the serial walk for the identity manifest. After: the parallel
    /// copy that records the manifest on the same walk. It also times the
    /// parallel copy alone and the standalone parallel manifest walk.
    /// Run it on the filesystem to measure (btrfs for reflinks and NOCOW)
    /// by pointing TMPDIR there:
    ///
    /// ```text
    /// TMPDIR=/mnt/btrfs BENCH_DIRS=2000 BENCH_FILES_PER_DIR=100 \
    ///   cargo test --release -p bootc-migrate-core -- --ignored --nocapture bench_
    /// ```
    ///
    /// `BENCH_JOBS` sets the worker count. As root, it drops the page cache
    /// before each timed step, so each starts cold, as Phase 4 does on a
    /// real /var.
    #[test]
    #[ignore = "benchmark; run by hand"]
    fn bench_parallel_vs_serial_copy() {
        use crate::firstboot_repair::tests::{sorted_lines, write_identity_manifest_serial};
        use crate::firstboot_repair::{ManifestWriter, write_identity_manifest};
        let env = |k: &str, d: usize| {
            std::env::var(k)
                .ok()
                .and_then(|v| v.parse().ok())
                .unwrap_or(d)
        };
        let dirs = env("BENCH_DIRS", 1000);
        let per_dir = env("BENCH_FILES_PER_DIR", 100);
        let jobs = env("BENCH_JOBS", copy_workers());
        let dir = tempdir().unwrap();
        let var = dir.path().join("var");
        let files = generate_tree(&var.join("home"), dirs, per_dir);
        let out = |name: &str| dir.path().join(name);
        let timed = |f: &mut dyn FnMut()| {
            if rustix::process::geteuid().is_root() {
                rustix::fs::sync();
                let _ = fs::write("/proc/sys/vm/drop_caches", "3");
            }
            let t = std::time::Instant::now();
            f();
            t.elapsed().as_secs_f64()
        };

        // Before: serial copy, then a second serial walk for the manifest.
        let mut cs = CopyCounts::default();
        let t_serial_copy = timed(&mut || {
            cs = copy_dir_all_with_xattrs_jobs(&var, &out("serial"), 1, None, None).unwrap();
        });
        let t_serial_walk = timed(&mut || {
            write_identity_manifest_serial(&var, &out("serial.tsv"));
        });

        // After: one parallel walk copies and records the manifest.
        let mut cp = CopyCounts::default();
        let t_fused = timed(&mut || {
            let w = ManifestWriter::create(&out("fused.tsv"), &out("fused.tmp")).unwrap();
            let sink = |b: Vec<(PathBuf, fs::Metadata)>| w.push(&b);
            let tap = CopyTap {
                subdir: OsStr::new("home"),
                sink: &sink,
            };
            cp =
                copy_dir_all_with_xattrs_jobs(&var, &out("fused"), jobs, None, Some(&tap)).unwrap();
            w.finish().unwrap();
        });

        // The parts on their own.
        let t_par_copy = timed(&mut || {
            copy_dir_all_with_xattrs_jobs(&var, &out("parallel"), jobs, None, None).unwrap();
        });
        let t_par_walk = timed(&mut || {
            write_identity_manifest(&var, &out("parallel.tsv")).unwrap();
        });

        assert_eq!(cs, cp);
        let s = snapshot(&out("serial"));
        assert_eq!(s, snapshot(&out("fused")), "serial and fused trees differ");
        assert_eq!(
            s,
            snapshot(&out("parallel")),
            "serial and parallel trees differ"
        );
        assert_eq!(
            s,
            expected_from_source(snapshot(&var)),
            "copy differs from source"
        );
        let m = sorted_lines(&out("serial.tsv"));
        assert_eq!(m, sorted_lines(&out("fused.tsv")), "fused manifest differs");
        assert_eq!(
            m,
            sorted_lines(&out("parallel.tsv")),
            "parallel manifest differs"
        );

        let before = t_serial_copy + t_serial_walk;
        println!(
            "bench: {files} files, {} entries copied, {} specials skipped, {} manifest records, {jobs} workers, on {}",
            cs.files,
            cs.specials_skipped,
            m.len(),
            dir.path().display()
        );
        println!(
            "bench: copy serial {t_serial_copy:.2}s, parallel {t_par_copy:.2}s ({:.2}x)",
            t_serial_copy / t_par_copy
        );
        println!(
            "bench: manifest walk serial {t_serial_walk:.2}s, parallel {t_par_walk:.2}s ({:.2}x)",
            t_serial_walk / t_par_walk
        );
        println!(
            "bench: copy + manifest before {before:.2}s, after (one parallel walk) {t_fused:.2}s, speedup {:.2}x",
            before / t_fused
        );
    }
}
