//! Host-side ComposeFS storage preparation: how much room the migration
//! needs, and the ext4 loopback store that XFS (no fs-verity) and btrfs on
//! dm-crypt (fs-verity fails, #431) require.
//!
//! Split out of `migration::mod` (#176) so the migration root asks for
//! prepared storage through one call instead of carrying sizing arithmetic
//! and `mkfs`/`mount` invocations inline.
//!
//! The sizing and filesystem-selection *decisions* are pure functions with
//! their own tests. That split is not cosmetic here: the loopback size
//! formula has been wrong three separate times (#42), each time in a way no
//! unit test could have caught because the arithmetic was welded to the
//! commands that acted on it.

use anyhow::{Context, Result, anyhow};
use std::fs;
use std::path::Path;
use std::process::Command;

use super::MountGuard;
use crate::preflight::PreflightReport;

const GIB: u64 = 1024 * 1024 * 1024;
const COMPOSEFS_STORE_PATH: &str = "/sysroot/composefs";
const COMPOSEFS_LOOPBACK_IMAGE_PATH: &str = "/sysroot/composefs-loopback.ext4";
/// Two expanded copies of the target image: the ComposeFS store and podman
/// storage used by the Phase 4/5 fallback. Each is about 2.5× the compressed
/// registry size.
const TARGET_STORAGE_MULTIPLIER: u64 = 5;
/// Temporary room for dracut and other boot-artifact work under `/var/tmp`.
const INITRD_HEADROOM_BYTES: u64 = 5 * GIB;

/// Whether this root filesystem needs the ext4 loopback store.
///
/// btrfs and ext4 support fs-verity, which `cfs pull` requires; XFS does not
/// (as of kernel 6.12), so its composefs store lives in a loopback image.
///
/// btrfs on dm-crypt (LUKS, the Bluefin ISO's "encrypt my data") supports
/// fs-verity, but a store written there fails verification: E2E runs on
/// kernels 7.2.5, 7.3.4 and 7.3.8 logged "fs-verity ... FILE CORRUPTED" on
/// fresh composefs objects with no btrfs checksum error, and the migration's
/// integrity check refused (#431, tuna-os/media-writer#185). It happened with
/// every btrfs layout on LUKS and not without LUKS, and it still happened
/// with each object written back (fdatasync) before verity was enabled. An
/// ext4 loopback on the same LUKS device verified every object. So btrfs on
/// dm-crypt also gets the loopback.
///
/// An unknown filesystem is treated as verity-capable — the pull will fail
/// loudly rather than this silently building a loopback nobody asked for.
pub fn needs_loopback(fs_type: Option<&str>, on_dm_crypt: bool) -> bool {
    match fs_type.unwrap_or("unknown") {
        "xfs" => true,
        "btrfs" => on_dm_crypt,
        _ => false,
    }
}

/// Whether `lsblk -nso TYPE <device>` output, which lists the device and
/// every device below it, has a dm-crypt layer.
pub fn lsblk_types_include_crypt(lsblk_types: &str) -> bool {
    lsblk_types.lines().any(|t| t.trim() == "crypt")
}

/// Whether the filesystem at /sysroot sits on dm-crypt. A btrfs subvolume
/// mount names its source `/dev/...[/subvol]`; the bracket is not the device.
fn sysroot_on_dm_crypt() -> bool {
    let Some(source) = Command::new("findmnt")
        .args(["-n", "-o", "SOURCE", "/sysroot"])
        .output()
        .ok()
        .map(|o| String::from_utf8_lossy(&o.stdout).trim().to_string())
    else {
        return false;
    };
    let device = source.split_once('[').map_or(source.as_str(), |(d, _)| d);
    Command::new("lsblk")
        .args(["-n", "-s", "-o", "TYPE", device])
        .output()
        .ok()
        .is_some_and(|o| lsblk_types_include_crypt(&String::from_utf8_lossy(&o.stdout)))
}

/// Whether this host's composefs store lives in the ext4 loopback image.
/// Only btrfs needs the dm-crypt probe.
fn host_needs_loopback(fs_type: Option<&str>) -> bool {
    needs_loopback(fs_type, fs_type == Some("btrfs") && sysroot_on_dm_crypt())
}

/// Nominal size, in GB, for the ext4 loopback composefs store.
///
/// Sizing this off the *source* ostree repo alone badly undersizes it: Phase 2
/// pulls the *target* image into this same loopback regardless of whether
/// Phase 1's reflink import (the only thing the repo size measures) runs at
/// all. With `--skip-import`, or a small source migrating to a much larger
/// target, the old fixed 10-30 GB clamp left no room for the pull and
/// ENOSPC'd mid-Phase-2 (#42).
///
/// The image is sparse — ext4 allocates blocks on demand — so a generous
/// nominal size costs nothing until used. It is bounded by what the
/// underlying filesystem actually has, not by an arbitrary ceiling.
pub fn loopback_size_gb(ostree_repo_bytes: u64, composefs_free_bytes: u64) -> u64 {
    let ostree_gb = ostree_repo_bytes as f64 / 1e9;
    let free_gb = composefs_free_bytes as f64 / 1e9;
    let desired_gb = (ostree_gb * 1.5 + 25.0).ceil() as u64;
    let max_gb = ((free_gb * 0.9) as u64).max(30);
    desired_gb.clamp(30, max_gb)
}

/// Bytes of free space the migration needs on the root filesystem.
///
/// The source repository contribution depends on whether Phase 1 can reflink
/// its objects. The target contributes two expanded copies: one in the
/// ComposeFS store and one in podman storage for the Phase 4/5 fallback.
/// Finally, keep fixed headroom for the initrd rebuild under `/var/tmp`.
pub fn required_free_bytes(
    ostree_repo_bytes: u64,
    target_compressed_bytes: u64,
    reflink_available: bool,
) -> u64 {
    let source_multiplier: f64 = if reflink_available { 1.1 } else { 1.5 };
    let source_bytes = (ostree_repo_bytes as f64 * source_multiplier) as u64;
    source_bytes
        .saturating_add(target_compressed_bytes.saturating_mul(TARGET_STORAGE_MULTIPLIER))
        .saturating_add(INITRD_HEADROOM_BYTES)
}

/// Return allocated bytes for a path, or `None` when it cannot be measured.
fn du_allocated_bytes(path: &str) -> Option<u64> {
    let output = Command::new("/usr/bin/du")
        .args(["-s", "--block-size=1", path])
        .output()
        .ok()?;
    if !output.status.success() {
        return None;
    }
    String::from_utf8_lossy(&output.stdout)
        .split_whitespace()
        .next()?
        .parse()
        .ok()
}

/// Return bytes in a btrfs directory that are not shared with another path.
fn btrfs_exclusive_bytes(path: &str) -> Option<u64> {
    let output = Command::new("btrfs")
        .args(["filesystem", "du", "-s", "--raw", path])
        .output()
        .ok()?;
    if !output.status.success() {
        return None;
    }
    parse_btrfs_exclusive_bytes(&String::from_utf8_lossy(&output.stdout))
}

fn parse_btrfs_exclusive_bytes(output: &str) -> Option<u64> {
    let mut lines = output.lines();
    lines.find(|line| {
        let mut fields = line.split_whitespace();
        fields.next() == Some("Total") && fields.next() == Some("Exclusive")
    })?;
    lines.find_map(|line| {
        let mut fields = line.split_whitespace();
        fields.next()?.parse::<u64>().ok()?;
        fields.next()?.parse().ok()
    })
}

fn reusable_composefs_store_bytes_for(
    uses_loopback: bool,
    loopback_image_bytes: Option<u64>,
    store_bytes: Option<u64>,
) -> u64 {
    if uses_loopback {
        loopback_image_bytes.or(store_bytes).unwrap_or(0)
    } else {
        store_bytes.unwrap_or(0)
    }
}

fn uses_btrfs_exclusive_measurement(fs_type: Option<&str>, reflink_available: bool) -> bool {
    fs_type == Some("btrfs") && reflink_available
}

/// Bytes in the ComposeFS store that a retry can reuse or reclaim.
fn reusable_composefs_store_bytes(fs_type: Option<&str>, reflink_available: bool) -> u64 {
    let uses_loopback = host_needs_loopback(fs_type);
    // Phase 0 runs before the loopback (XFS, or btrfs on dm-crypt) is
    // mounted. After a reboot, the store directory is therefore empty while its allocated data remains in
    // this sparse backing file. Measuring the file avoids missing that data;
    // measuring only one source also avoids counting a mounted image twice.
    let loopback_image_bytes = uses_loopback
        .then(|| du_allocated_bytes(COMPOSEFS_LOOPBACK_IMAGE_PATH))
        .flatten();
    // A measured loopback image already accounts for its mounted store. Avoid
    // walking every object in that mount just to discard the second result.
    let store_bytes = if loopback_image_bytes.is_none() {
        if uses_btrfs_exclusive_measurement(fs_type, reflink_available) {
            // Phase 1 may reflink source OSTree objects into the store. Those
            // extents remain allocated by the source repo, so only count
            // extents exclusive to the store as reusable target data.
            btrfs_exclusive_bytes(COMPOSEFS_STORE_PATH)
        } else {
            du_allocated_bytes(COMPOSEFS_STORE_PATH)
        }
    } else {
        None
    };
    reusable_composefs_store_bytes_for(uses_loopback, loopback_image_bytes, store_bytes)
}

/// Free space the check may count, adding target data an earlier, interrupted
/// run left and that the next run can reuse or reclaim.
///
/// The ComposeFS store is content-addressed, and Phase 2 refreshes the target
/// image in podman storage in place. On XFS, or btrfs on dm-crypt, an
/// unmounted loopback image is removed after this check, so its allocated
/// blocks become available before the retry needs them. The credit is capped at the target's share of the
/// requirement; leftovers never pay for the source repository or initrd.
pub fn usable_free_bytes(
    free: u64,
    reusable_target_bytes: u64,
    target_compressed_bytes: u64,
) -> u64 {
    let target_share = target_compressed_bytes.saturating_mul(TARGET_STORAGE_MULTIPLIER);
    free.saturating_add(reusable_target_bytes.min(target_share))
}

/// Bytes of target data an earlier run left: the ComposeFS store and target
/// image in podman storage. Best effort: an unmeasured part counts as nothing.
fn reusable_target_bytes(
    target_image: &str,
    fs_type: Option<&str>,
    reflink_available: bool,
) -> u64 {
    let store = reusable_composefs_store_bytes(fs_type, reflink_available);
    let podman_image = target_image
        .strip_prefix("docker://")
        .unwrap_or(target_image);
    let image = Command::new("podman")
        .args(["image", "inspect", "--format", "{{.Size}}", podman_image])
        .output()
        .ok()
        .filter(|o| o.status.success())
        .and_then(|o| {
            String::from_utf8_lossy(&o.stdout)
                .trim()
                .parse::<u64>()
                .ok()
        })
        .unwrap_or(0);
    store.saturating_add(image)
}

/// Whether Phase 1 can reflink source objects into the ComposeFS store.
///
/// A loopback store is ext4 on its own image: a reflink from the host
/// filesystem into it fails and the import falls back to a full copy, so the
/// host's reflink support does not count (btrfs on dm-crypt, #431).
fn store_reflink_available(reflink_available: bool, uses_loopback: bool) -> bool {
    reflink_available && !uses_loopback
}

pub fn check_free_space(
    reflink_available: bool,
    target_image: &str,
    fs_type: Option<&str>,
) -> Result<()> {
    let ostree_repo = "/sysroot/ostree/repo";
    if !Path::new(ostree_repo).exists() {
        return Ok(());
    }

    let du = Command::new("/usr/bin/du")
        .args(["-sb", ostree_repo])
        .output()
        .context("failed to run du")?;
    let du_stdout = String::from_utf8_lossy(&du.stdout);
    let ostree_size: u64 = du_stdout
        .split_whitespace()
        .next()
        .and_then(|s| s.parse().ok())
        .unwrap_or(0);

    let target_size = crate::registry::image_compressed_size(target_image)
        .with_context(|| format!("failed to determine the size of target image {target_image}"))?;
    let free = crate::preflight::get_free_space(COMPOSEFS_STORE_PATH)
        .or_else(|_| crate::preflight::get_free_space("/sysroot"))?;
    let reflink_available =
        store_reflink_available(reflink_available, host_needs_loopback(fs_type));
    let needed = required_free_bytes(ostree_size, target_size, reflink_available);
    let reusable = reusable_target_bytes(target_image, fs_type, reflink_available);
    let free_after_credit = usable_free_bytes(free, reusable, target_size);
    let credited = free_after_credit.saturating_sub(free);

    println!(
        "Free space check: ostree repo = {:.2} GB, target image = {:.2} GB compressed, free = {:.2} GB, needed ≈ {:.2} GB (reflink: {})",
        ostree_size as f64 / 1e9,
        target_size as f64 / 1e9,
        free as f64 / 1e9,
        needed as f64 / 1e9,
        reflink_available,
    );
    if credited > 0 {
        println!(
            "Free space check: an earlier run left {:.2} GB of target data; crediting {:.2} GB for this retry.",
            reusable as f64 / 1e9,
            credited as f64 / 1e9,
        );
    }

    if free_after_credit < needed {
        return Err(anyhow!(
            "Insufficient free space: need ~{:.2} GB, have {:.2} GB after counting {:.2} GB of reusable target data. Free up space or use a larger disk.",
            needed as f64 / 1e9,
            free_after_credit as f64 / 1e9,
            credited as f64 / 1e9,
        ));
    }
    Ok(())
}

/// XFS does not support fs-verity (required by cfs pull), and btrfs on
/// dm-crypt fails verification (#431). On XFS, or btrfs on dm-crypt, create
/// a loopback ext4 image, mount it at /sysroot/composefs, and migrate the
/// composefs store onto it.
/// composefs repository metadata (`meta.json`) as written by `cfsctl init`:
/// format version 1 with sha512 fs-verity digests. Required by `bootc status`
/// and cfsctl; our hand-built loopback repo must carry it.
const COMPOSEFS_REPO_META_JSON: &str = "{\n  \"version\": 1,\n  \"algorithm\": \"fsverity-sha512-12\",\n  \"features\": {\n    \"compatible\": [],\n    \"read-only-compatible\": [],\n    \"incompatible\": []\n  }\n}\n";

pub(crate) fn prepare_composefs_storage(
    report: &PreflightReport,
    dry_run: bool,
) -> Result<Option<MountGuard>> {
    let fs_type = report.fs_type.as_deref();
    let on_dm_crypt = fs_type == Some("btrfs") && sysroot_on_dm_crypt();
    if dry_run {
        // Report against the same predicate a real run uses, so the dry run
        // cannot disagree with it.
        if needs_loopback(fs_type, on_dm_crypt) {
            println!("[DRY RUN] Would set up ext4 loopback at /sysroot/composefs for fs-verity.");
        }
        return Ok(None);
    }
    if needs_loopback(fs_type, on_dm_crypt) {
        let target = "/sysroot/composefs";
        let img_path = "/sysroot/composefs-loopback.ext4";

        // Don't recreate if already set up (e.g. re-run after crash).
        if Path::new(img_path).exists() {
            // Check if already mounted at target.
            let mount_out = Command::new("findmnt")
                .args(["-n", "-o", "SOURCE", target])
                .output()
                .ok();
            if let Some(out) = mount_out {
                let src = String::from_utf8_lossy(&out.stdout).trim().to_string();
                if src.contains("composefs-loopback") {
                    println!("ComposeFS loopback already active at {target} (source: {src}).");
                    return Ok(None);
                }
            }
            // Image exists but not mounted — remove stale and recreate.
            let _ = fs::remove_file(img_path);
        }

        // Sizing this off the *source* ostree repo alone badly undersizes it:
        // Phase 2 pulls the *target* image into this same loopback regardless
        // of whether Phase 1's reflink import (the only thing ostree_gb
        // actually measures) runs at all — with --skip-import, or a small
        // source migrating to a much larger target, the old 10-30 GB clamp
        // left no room for the pull and ENOSPC'd mid-Phase-2 (#42). The
        // loopback is a sparse file (ext4 allocates blocks on demand), so a
        // generous nominal size is free — bound only by what the underlying
        // filesystem actually has (composefs_free_bytes, already measured by
        // preflight), not by an arbitrary fixed ceiling.
        let size_gb = loopback_size_gb(report.ostree_repo_size_bytes, report.composefs_free_bytes);
        println!(
            "{} — setting up {size_gb} GB ext4 loopback for composefs verity support.",
            if on_dm_crypt {
                "btrfs on dm-crypt detected"
            } else {
                "XFS detected"
            },
        );
        if on_dm_crypt {
            // Copy-on-write fragments a loop image that is written in place;
            // the attribute must be set while the file is still empty.
            fs::File::create(img_path).context("failed to create the composefs loopback image")?;
            let _ = Command::new("chattr").args(["+C", img_path]).status();
        }

        // Create sparse file (ext4 will allocate blocks on demand).
        let status = Command::new("truncate")
            .args(["-s", &format!("{size_gb}G"), img_path])
            .status()
            .context("failed to truncate composefs loopback image")?;
        if !status.success() {
            return Err(anyhow!("truncate failed for composefs loopback image"));
        }

        // Format as ext4 with verity support.
        let status = Command::new("/usr/sbin/mkfs.ext4")
            .args(["-F", "-O", "verity", img_path])
            .status()
            .context("failed to format composefs loopback as ext4")?;
        if !status.success() {
            return Err(anyhow!("mkfs.ext4 failed for composefs loopback"));
        }

        // Mount.
        fs::create_dir_all(target).context("failed to create /sysroot/composefs")?;
        let status = Command::new("/usr/bin/mount")
            .args(["-o", "loop", img_path, target])
            .status()
            .context("failed to mount composefs loopback")?;
        if !status.success() {
            return Err(anyhow!("mount failed for composefs loopback"));
        }

        // Initialize the composefs repository metadata. Migration populates
        // objects/images/streams by hand; without meta.json `bootc status` and
        // cfsctl reject the repo ("must be initialized with `cfsctl init`").
        // Matches what `cfsctl init` writes (format v1, sha512 fs-verity).
        fs::write(
            Path::new(target).join("meta.json"),
            COMPOSEFS_REPO_META_JSON,
        )
        .context("failed to write composefs repo meta.json")?;

        println!("ComposeFS loopback mounted at {target} ({size_gb} GB ext4, fs-verity enabled).");
        Ok(Some(MountGuard::new(Path::new(target))))
    } else {
        Ok(None)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn btrfs_store_measurement_uses_exclusive_bytes_when_reflinked() {
        let cases = [
            ("btrfs with reflinks", Some("btrfs"), true, true),
            ("btrfs without reflinks", Some("btrfs"), false, false),
            ("xfs loopback", Some("xfs"), true, false),
            ("ext4", Some("ext4"), false, false),
            ("unknown filesystem", None, true, false),
        ];

        for (name, fs_type, reflink_available, expected) in cases {
            assert_eq!(
                uses_btrfs_exclusive_measurement(fs_type, reflink_available),
                expected,
                "{name}"
            );
        }
    }

    #[test]
    fn btrfs_exclusive_parser_returns_only_exclusive_bytes() {
        let cases = [
            (
                "shared Phase 1 extents",
                "Total  Exclusive  Set-shared  Filename\n7340032  0  7340032  /sysroot/composefs\n",
                Some(0),
            ),
            (
                "exclusive target extents",
                "Total  Exclusive  Set-shared  Filename\n7340032  1024  7340000  /sysroot/composefs\n",
                Some(1024),
            ),
            ("missing output", "", None),
            (
                "malformed total",
                "Total  Exclusive  Set-shared  Filename\n",
                None,
            ),
            (
                "malformed row",
                "Total  Exclusive  Set-shared  Filename\nwarning 1 ignored\n",
                None,
            ),
        ];

        for (name, output, expected) in cases {
            assert_eq!(parse_btrfs_exclusive_bytes(output), expected, "{name}");
        }
    }

    #[test]
    fn reusable_store_measurement_uses_xfs_image_without_double_counting() {
        let cases = [
            ("xfs backing image", true, Some(20), Some(5), 20),
            ("xfs directory fallback", true, None, Some(5), 5),
            ("native store", false, Some(20), Some(5), 5),
            ("unavailable measurements", true, None, None, 0),
        ];

        for (name, uses_loopback, image_bytes, store_bytes, expected) in cases {
            assert_eq!(
                reusable_composefs_store_bytes_for(uses_loopback, image_bytes, store_bytes),
                expected,
                "{name}"
            );
        }
    }

    #[test]
    fn loopback_measurement_counts_allocated_blocks_not_sparse_file_size() {
        const GIB: u64 = 1024 * 1024 * 1024;
        let image = tempfile::NamedTempFile::new().unwrap();
        image.as_file().set_len(GIB).unwrap();

        let allocated = du_allocated_bytes(image.path().to_str().unwrap()).unwrap();
        assert!(
            allocated < GIB,
            "sparse image has {allocated} allocated bytes despite a {GIB}-byte apparent size"
        );
    }

    #[test]
    fn interrupted_target_data_is_credited_up_to_the_target_share() {
        const GB: u64 = 1_000_000_000;
        let cases = [
            ("no leftovers", 31 * GB, 0, 4 * GB, 31 * GB),
            ("reused data", 31 * GB, 20 * GB, 4 * GB, 51 * GB),
            ("credit cap", 31 * GB, 50 * GB, 4 * GB, 51 * GB),
            ("empty disk", 0, 3 * GB, 4 * GB, 3 * GB),
            ("saturating addition", u64::MAX - 1, 10, 4 * GB, u64::MAX),
        ];

        for (name, free, reusable, target, expected) in cases {
            assert_eq!(
                usable_free_bytes(free, reusable, target),
                expected,
                "{name}"
            );
        }
    }

    #[test]
    fn loopback_store_for_xfs_and_for_btrfs_on_dm_crypt() {
        assert!(needs_loopback(Some("xfs"), false));
        assert!(!needs_loopback(Some("btrfs"), false));
        // #431: btrfs on LUKS fails fs-verity, so it gets the loopback too.
        assert!(needs_loopback(Some("btrfs"), true));
        assert!(!needs_loopback(Some("ext4"), false));
        assert!(!needs_loopback(Some("ext4"), true));
        // Unknown is treated as verity-capable on purpose: the pull fails
        // loudly rather than silently building a loopback nobody asked for.
        assert!(!needs_loopback(None, false));
        assert!(!needs_loopback(Some("unknown"), false));
        assert!(lsblk_types_include_crypt("crypt\npart\ndisk\n"));
        assert!(lsblk_types_include_crypt("lvm\ncrypt\npart\ndisk\n"));
        assert!(!lsblk_types_include_crypt("part\ndisk\n"));
    }

    /// #42 sized this wrong three times. The property that matters is that
    /// the result leaves room for the Phase-2 pull of the TARGET image, which
    /// the source repo size does not measure at all.
    #[test]
    fn loopback_sizing_table() {
        const GB: u64 = 1_000_000_000;

        // Tiny source, plenty of room: still gets the 25 GB headroom floor,
        // not something proportional to a small repo. This is the
        // --skip-import / small-source-to-large-target case that ENOSPC'd.
        assert_eq!(loopback_size_gb(GB, 500 * GB), 30);

        // Large source: scales with it (20 * 1.5 + 25 = 55).
        assert_eq!(loopback_size_gb(20 * GB, 500 * GB), 55);

        // Constrained filesystem: clamped to 90% of what is actually free,
        // never to a fixed ceiling.
        assert_eq!(loopback_size_gb(20 * GB, 50 * GB), 45);

        // Never below 30 GB even on a nearly full filesystem — a smaller
        // store cannot hold any realistic target image, so failing at mkfs
        // beats failing halfway through the pull.
        assert_eq!(loopback_size_gb(GB, 5 * GB), 30);
        assert_eq!(loopback_size_gb(0, 0), 30);
    }

    #[test]
    fn free_space_requirement_counts_target_copies_and_initrd_headroom() {
        const GB: u64 = 1_000_000_000;

        let cases = [
            // Reflink clones make the source contribution 1.1×.
            ("reflink", 100 * GB, 4 * GB, true, 130 * GB + 5 * GIB),
            // A full source copy raises only the source contribution to 1.5×.
            ("full copy", 100 * GB, 4 * GB, false, 170 * GB + 5 * GIB),
            // Even without a source import, the two target copies and dracut
            // headroom remain.
            ("target only", 0, 4 * GB, true, 20 * GB + 5 * GIB),
        ];

        for (name, source, target, reflink, expected) in cases {
            assert_eq!(
                required_free_bytes(source, target, reflink),
                expected,
                "{name}"
            );
        }

        assert!(
            required_free_bytes(100 * GB, 4 * GB, false)
                > required_free_bytes(100 * GB, 4 * GB, true),
            "no-reflink must always need more room"
        );
    }

    #[test]
    fn loopback_store_never_counts_host_reflinks() {
        // btrfs on dm-crypt reflinks, but its store is the ext4 loopback, so
        // Phase 1 copies in full and the estimate must use 1.5x (#431).
        assert!(!store_reflink_available(true, true));
        assert!(!store_reflink_available(false, true));
        assert!(store_reflink_available(true, false));
        assert!(!store_reflink_available(false, false));

        const GB: u64 = 1_000_000_000;
        assert_eq!(
            required_free_bytes(100 * GB, 4 * GB, store_reflink_available(true, true)),
            170 * GB + 5 * GIB,
        );
    }
}
