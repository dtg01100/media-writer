use anyhow::{Context, Result};
use serde::{Deserialize, Serialize};
use std::collections::{HashMap, HashSet, VecDeque};
use std::fs;
use std::os::unix::fs as unix_fs;
use std::path::{Component, Path, PathBuf};

/// Suffix appended to a path whose user-modified value is being displaced by
/// the target image's default, so the displaced value is preserved beside it
/// rather than discarded (ROADMAP.md's decision log: "target defaults win,
/// user value kept as `.rebase-old` sidecar"). Shared with
/// [`crate::etc_conflict`], which applies the same convention on the
/// `bootc switch` route.
pub const REBASE_OLD_SUFFIX: &str = ".rebase-old";

/// Result of reading a file for 3-way merge. None means the file does not exist
/// in that version.
#[derive(Debug)]
pub struct MergeContext {
    pub old_default: Option<Vec<u8>>,
    pub current: Option<Vec<u8>>,
    pub new_default: Option<Vec<u8>>,
}

/// Recorded entry from scanning a directory tree: either a regular file
/// (with its content hash-ish) or a symlink target.
#[derive(Debug)]
enum DirEntry {
    File,
    Symlink(String),
}

/// Perform a 3-way /etc merge following the algorithm used by
/// bootc's composefs finalize logic:
///
/// For each file/symlink in the union of (old_default, current, new_default):
///   - If current == old_default: take new_default (upstream update wins)
///   - Otherwise: keep current (user customization wins)
///
/// Symlinks: if the user hasn't changed the target, take upstream's target.
/// Permissions and xattrs are preserved from the chosen source.
pub fn merge_etc_files(
    old_default_dir: &Path,
    current_dir: &Path,
    new_default_dir: &Path,
    output_dir: &Path,
) -> Result<Vec<String>> {
    merge_etc_files_with_overrides(
        old_default_dir,
        current_dir,
        new_default_dir,
        output_dir,
        None,
    )
}

/// Same as [`merge_etc_files`], but accepts per-path override decisions from
/// an interactive Config Drift Review (issue #15). See [`EtcDriftManifest`]
/// for the override semantics; `merge_etc_files` is just this function
/// called with `overrides: None`.
pub fn merge_etc_files_with_overrides(
    old_default_dir: &Path,
    current_dir: &Path,
    new_default_dir: &Path,
    output_dir: &Path,
    overrides: Option<&EtcDriftManifest>,
) -> Result<Vec<String>> {
    merge_etc_files_with_policy(
        old_default_dir,
        current_dir,
        new_default_dir,
        output_dir,
        &MergePolicy {
            overrides,
            identity: IdentityMergePolicy::SourceFirst,
        },
    )
}

/// Which side wins when an identity-DB entry (same account name) exists on
/// both sides of the merge.
///
/// Within one base family the source's numbering is the numbering every
/// file under `/var` already carries, so the source wins and the target's
/// new accounts are appended ([`IdentityMergePolicy::SourceFirst`], the
/// long-standing rule). Across families the target's numbering is the one
/// its own services, sysusers.d and policy expect; there the target wins
/// and the source's extra accounts are appended, and
/// [`crate::cross_family`] renumbers `/var` to match
/// ([`IdentityMergePolicy::TargetFirst`]). Password databases
/// (`shadow`/`gshadow`) are always source-first regardless: the target's
/// factory copy holds locked placeholders, and taking it would lock root
/// out.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum IdentityMergePolicy {
    SourceFirst,
    TargetFirst,
}

/// Everything that steers one `/etc` merge beyond the three trees.
#[derive(Debug, Clone, Copy)]
pub struct MergePolicy<'a> {
    /// Per-path override decisions — see [`EtcDriftManifest`].
    pub overrides: Option<&'a EtcDriftManifest>,
    /// Identity-DB precedence — see [`IdentityMergePolicy`].
    pub identity: IdentityMergePolicy,
}

/// One path's presence across the three merge inputs, and whether the user
/// changed it relative to the source's factory copy — the same judgement
/// [`merge_etc_files_with_policy`] makes for each path, exposed so a policy
/// can be planned over the trees before the merge runs. Pure data.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct EtcPathState {
    pub path: String,
    pub in_source_default: bool,
    pub in_current: bool,
    pub in_target_default: bool,
    /// `current` differs from the source default (added, deleted, edited,
    /// or kind-changed). Always true for a path only the user has.
    pub user_modified: bool,
}

/// Read the three trees and describe every path in their union — see
/// [`EtcPathState`].
pub fn etc_path_states(
    old_default_dir: &Path,
    current_dir: &Path,
    new_default_dir: &Path,
) -> Result<Vec<EtcPathState>> {
    let old_entries = collect_relative_entries(old_default_dir)?;
    let cur_entries = collect_relative_entries(current_dir)?;
    let new_entries = collect_relative_entries(new_default_dir)?;
    let mut all_paths: Vec<String> = old_entries
        .keys()
        .chain(cur_entries.keys())
        .chain(new_entries.keys())
        .cloned()
        .collect();
    all_paths.sort();
    all_paths.dedup();
    Ok(all_paths
        .into_iter()
        .map(|path| {
            let old_entry = old_entries.get(&path);
            let cur_entry = cur_entries.get(&path);
            EtcPathState {
                in_source_default: old_entry.is_some(),
                in_current: cur_entry.is_some(),
                in_target_default: new_entries.contains_key(&path),
                user_modified: user_modified_at(
                    old_entry,
                    cur_entry,
                    old_default_dir,
                    current_dir,
                    &path,
                ),
                path,
            }
        })
        .collect())
}

/// Decide whether the user has modified `rel_path` relative to the source's
/// factory. If old==cur in *both type and content*, the user didn't touch
/// it; otherwise (added, deleted, edited, kind change) they did.
fn user_modified_at(
    old_entry: Option<&DirEntry>,
    cur_entry: Option<&DirEntry>,
    old_default_dir: &Path,
    current_dir: &Path,
    rel_path: &str,
) -> bool {
    match (old_entry, cur_entry) {
        (Some(DirEntry::File), Some(DirEntry::File)) => {
            read_file_at(old_default_dir, rel_path) != read_file_at(current_dir, rel_path)
        }
        (Some(DirEntry::Symlink(o)), Some(DirEntry::Symlink(c))) => o != c,
        (None, Some(_)) => true,    // user added
        (Some(_), None) => true,    // user deleted
        (Some(_), Some(_)) => true, // type change (file↔symlink) by user
        (None, None) => false,
    }
}

/// The first proper ancestor of `rel_path` that is a symlink under `root`.
fn symlinked_ancestor(root: &Path, rel_path: &str) -> Option<String> {
    let rel = Path::new(rel_path);
    let mut ancestors: Vec<&Path> = rel
        .ancestors()
        .skip(1)
        .filter(|a| !a.as_os_str().is_empty())
        .collect();
    ancestors.reverse();
    ancestors
        .into_iter()
        .find(|a| {
            root.join(a)
                .symlink_metadata()
                .is_ok_and(|m| m.file_type().is_symlink())
        })
        .map(|a| a.display().to_string())
}

/// The general form of [`merge_etc_files`]: the 3-way rule, per-path
/// overrides, and the identity-DB precedence all come from `policy`.
pub fn merge_etc_files_with_policy(
    old_default_dir: &Path,
    current_dir: &Path,
    new_default_dir: &Path,
    output_dir: &Path,
    policy: &MergePolicy<'_>,
) -> Result<Vec<String>> {
    let mut carried_paths = Vec::new();
    let overrides = policy.overrides;
    fs::create_dir_all(output_dir)?;

    // Collect all paths relative to their roots (files + symlinks).
    let old_entries = collect_relative_entries(old_default_dir)?;
    let cur_entries = collect_relative_entries(current_dir)?;
    let new_entries = collect_relative_entries(new_default_dir)?;

    let mut all_paths: Vec<String> = old_entries
        .keys()
        .chain(cur_entries.keys())
        .chain(new_entries.keys())
        .cloned()
        .collect();
    all_paths.sort();
    all_paths.dedup();

    let displaced = displaced_target_accounts(current_dir, new_default_dir);
    let mut skipped_under: std::collections::BTreeMap<String, usize> = Default::default();
    for rel_path in &all_paths {
        // Paths sort parents first. When the merged tree already holds a
        // symlink where this path needs a directory (Ubuntu's real
        // /etc/ssl/certs under fedora-bootc's ssl/certs -> ../pki/tls/certs),
        // the target's layout wins and the path below it cannot be written.
        if let Some(link) = symlinked_ancestor(output_dir, rel_path) {
            *skipped_under.entry(link).or_insert(0) += 1;
            continue;
        }
        let old_entry = old_entries.get(rel_path);
        let cur_entry = cur_entries.get(rel_path);
        let new_entry = new_entries.get(rel_path);

        // Decide whether the user has modified this path relative to the
        // source's factory. If old==cur in *both type and content*, the user
        // didn't touch it — the 3-way result is whatever `new` provides
        // (including type changes like symlink→file across image lineages).
        // Otherwise the user's version wins.
        let user_modified =
            user_modified_at(old_entry, cur_entry, old_default_dir, current_dir, rel_path);

        // A drift-review decision for this path overrides the default rule:
        // `Some(false)` forces the target's new default even if the user
        // modified the path (`forced_default`); `Some(true)` forces keeping
        // current. `None` (no decision, or an identity-DB path — see
        // `EtcDriftManifest::decision_for`) falls back to `user_modified`.
        let decision = overrides.and_then(|m| m.decision_for(rel_path));
        let (chosen_entry, forced_default): (Option<&DirEntry>, bool) = match decision {
            Some(true) => (cur_entry, false),
            Some(false) => (new_entry, true),
            None => (if user_modified { cur_entry } else { new_entry }, false),
        };
        let from_cur = match decision {
            Some(true) => true,
            Some(false) => false,
            None => user_modified,
        };
        if from_cur && cur_entry.is_some() {
            carried_paths.push(rel_path.clone());
        }

        // When a path the user genuinely changed is force-defaulted, keep
        // their version around instead of silently discarding it — mirrors
        // the `.rebase-old` sidecar convention already documented for
        // cross-base /etc conflicts (see ROADMAP.md's decision log).
        if forced_default
            && user_modified
            && let Some(cur) = cur_entry
        {
            write_rebase_old_sidecar(cur, current_dir, output_dir, rel_path)?;
        }

        match (chosen_entry, cur_entry, new_entry) {
            (Some(DirEntry::Symlink(target)), _, _) => {
                let dest = output_dir.join(rel_path);
                if let Some(parent) = dest.parent() {
                    fs::create_dir_all(parent)
                        .with_context(|| format!("creating {}", parent.display()))?;
                }
                if dest.exists() || dest.is_symlink() {
                    let _ = fs::remove_file(&dest);
                }
                std::os::unix::fs::symlink(target, &dest)
                    .with_context(|| format!("failed to create symlink: {}", dest.display()))?;
            }
            (Some(DirEntry::File), _, _) => {
                // File merge path — also covers cross-image preservation
                // for files that existed in source factory but the target
                // image doesn't ship.
                let old = read_file_at(old_default_dir, rel_path);
                let cur = read_file_at(current_dir, rel_path);
                let new = read_file_at(new_default_dir, rel_path);

                let chosen = if forced_default {
                    // Drift-review override: take the target's new default
                    // outright, bypassing the normal 3-way rule. Identity-DB
                    // paths never reach this branch (`decision_for` excludes
                    // them), so the union-merge safety net below still
                    // applies to them unconditionally.
                    new.clone()
                } else if is_identity_db(rel_path) {
                    // Line-merge identity DBs (passwd/shadow/group/gshadow/sub{uid,gid}):
                    // start with the source's live file (preserves accumulated user
                    // state), then append entries from the target whose first colon-
                    // delimited key (username/groupname) isn't already present. This
                    // covers two failure modes the plain 3-way rule mishandles:
                    //   1. Bluefin uses dbus-broker so its passwd has no `messagebus`
                    //      user; Dakota uses classic dbus and needs it. Without this,
                    //      dbus.service fails with "Unknown user 'messagebus'" 217/USER
                    //      and the whole bus/polkit/logind/sshd stack cascade-fails.
                    //   2. The reverse: target's factory file would otherwise drop
                    //      every system user the source had accumulated (e.g. polkitd).
                    // machine-id keeps current verbatim (identity preservation).
                    merge_identity_db_displacing(
                        rel_path,
                        cur.as_deref(),
                        new.as_deref(),
                        policy.identity,
                        &displaced,
                    )
                } else {
                    choose_merged_content(&MergeContext {
                        old_default: old,
                        current: cur,
                        new_default: new,
                    })
                };

                if let Some(content) = chosen {
                    let dest = output_dir.join(rel_path);
                    if let Some(parent) = dest.parent() {
                        fs::create_dir_all(parent)
                            .with_context(|| format!("creating {}", parent.display()))?;
                    }
                    fs::write(&dest, &content).with_context(|| {
                        format!("failed to write merged file: {}", dest.display())
                    })?;

                    // Preserve xattrs and permissions from the best available source.
                    // A forced-default path prefers the target's own metadata over
                    // the user's stale file; otherwise prefer current, then
                    // new_default, then old_default.
                    let xattr_src = if forced_default && new_default_dir.join(rel_path).exists() {
                        new_default_dir.join(rel_path)
                    } else if current_dir.join(rel_path).exists() {
                        current_dir.join(rel_path)
                    } else if new_default_dir.join(rel_path).exists() {
                        new_default_dir.join(rel_path)
                    } else {
                        old_default_dir.join(rel_path)
                    };
                    copy_file_metadata(&xattr_src, &dest)?;
                }
            }
            (None, _, _) => {
                // Dropped on purpose: 3-way result is "absent" (e.g. user
                // didn't modify and new image doesn't ship it; or user
                // deleted and image agreed; or a forced-default override and
                // the target doesn't ship this path either).
            }
        }
    }

    for (link, count) in &skipped_under {
        eprintln!(
            "[etc] skipped {count} path(s) under {link}: a symlink in the target's /etc, not a directory"
        );
    }
    Ok(carried_paths)
}

/// Preserve the user's pre-override version of `rel_path` as a
/// `<rel_path>.rebase-old` sidecar in `output_dir`, before a drift-review
/// override replaces the merged result with the target's default. Mirrors
/// the `.rebase-old` convention already documented for cross-base /etc
/// conflicts (ROADMAP.md's decision log: "target defaults win, user value
/// kept as `.rebase-old` sidecar").
fn write_rebase_old_sidecar(
    cur_entry: &DirEntry,
    current_dir: &Path,
    output_dir: &Path,
    rel_path: &str,
) -> Result<()> {
    let sidecar_rel = format!("{rel_path}{REBASE_OLD_SUFFIX}");
    let dest = output_dir.join(&sidecar_rel);
    if let Some(parent) = dest.parent() {
        fs::create_dir_all(parent)?;
    }
    match cur_entry {
        DirEntry::Symlink(target) => {
            if dest.exists() || dest.is_symlink() {
                let _ = fs::remove_file(&dest);
            }
            std::os::unix::fs::symlink(target, &dest).with_context(|| {
                format!(
                    "failed to write .rebase-old symlink sidecar: {}",
                    dest.display()
                )
            })?;
        }
        DirEntry::File => {
            let src = current_dir.join(rel_path);
            let content = fs::read(&src).with_context(|| {
                format!("failed to read {} for .rebase-old sidecar", src.display())
            })?;
            fs::write(&dest, &content).with_context(|| {
                format!("failed to write .rebase-old sidecar: {}", dest.display())
            })?;
            copy_file_metadata(&src, &dest)?;
        }
    }
    Ok(())
}

/// How a path under live `/etc` differs from the OSTree factory default
/// (issue #15's "Config Drift Review" categorization: Added/Modified/Removed,
/// plus the symlink↔file type-change case `mergetc`'s own 3-way merge
/// already treats specially — see `merge_etc_files`'s `user_modified` logic).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum DriftKind {
    /// Present in live `/etc`, absent from the factory default.
    Added,
    /// Present in both, content or symlink target differs.
    Modified,
    /// Present in the factory default, absent from live `/etc`.
    Removed,
    /// Present in both but as different types (file vs symlink).
    TypeChanged,
}

/// One path's drift entry, relative to `/etc`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct EtcDriftEntry {
    pub path: String,
    pub kind: DriftKind,
}

/// Per-path override decisions produced by the interactive "Config Drift
/// Review" checklist (issue #15). Maps a path relative to `/etc` (matching
/// [`EtcDriftEntry::path`]) to the user's decision for that path:
///
/// - `true`  — keep the current (live) version. This is a no-op relative to
///   `merge_etc_files`'s normal 3-way rule for a path the user actually
///   modified, but for a path the user did *not* modify it pins the current
///   version instead of upgrading to the target's new default.
/// - `false` — take the target image's new default instead, even if the
///   normal 3-way rule would otherwise have kept the user's version. If the
///   user's version genuinely differed, it is preserved next to the merged
///   output as a `<path>.rebase-old` sidecar instead of being discarded.
///
/// Paths absent from `decisions` are not overridden: `merge_etc_files`
/// falls back to its normal rule for them, so an empty or missing manifest
/// reproduces today's default behavior exactly (see `default_for_drift`).
///
/// Identity-DB files (passwd/shadow/group/gshadow/sub{uid,gid}/machine-id)
/// are never overridden even if present in `decisions` — see
/// [`EtcDriftManifest::decision_for`]. Replacing them outright with a
/// target's factory copy can strand local accounts, so they always go
/// through `merge_identity_db`'s union-merge regardless of the drift-review
/// choice.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct EtcDriftManifest {
    pub decisions: HashMap<String, bool>,
}

impl EtcDriftManifest {
    /// Build the manifest matching today's default merge behavior: every
    /// drift entry pre-selected "keep current" (checked). Applying this
    /// manifest without the user changing anything is a no-op relative to
    /// not supplying a manifest at all — matching issue #15's requirement
    /// that behavior doesn't silently change for anyone who doesn't
    /// interact with the review screen.
    pub fn default_for_drift(drift: &[EtcDriftEntry]) -> Self {
        let decisions = drift.iter().map(|e| (e.path.clone(), true)).collect();
        Self { decisions }
    }

    /// Parse a manifest from its JSON representation. Pure — no I/O; callers
    /// do their own file reading (see `bootc-migrate`'s CLI wiring).
    pub fn parse(json: &str) -> Result<Self> {
        serde_json::from_str(json).context("failed to parse etc-drift manifest JSON")
    }

    /// Serialize to pretty JSON.
    pub fn to_json(&self) -> Result<String> {
        serde_json::to_string_pretty(self).context("failed to serialize etc-drift manifest")
    }

    /// The effective override decision for `rel_path`, or `None` if the
    /// path isn't in the manifest or is an identity-DB file (see the struct
    /// docs — those are never overridden).
    fn decision_for(&self, rel_path: &str) -> Option<bool> {
        if is_identity_db(rel_path) {
            return None;
        }
        self.decisions.get(rel_path).copied()
    }
}

/// Diff the OSTree factory default `/etc` against live `/etc` (issue #15).
/// Pure and read-only — computes what a "Config Drift Review" screen would
/// show, without touching the 3-way merge's `new_default` (target image)
/// side at all: this is specifically the *user's own* drift, independent of
/// which target they migrate to.
pub fn diff_etc_factory_vs_live(factory_dir: &Path, live_dir: &Path) -> Result<Vec<EtcDriftEntry>> {
    let factory_entries = collect_relative_entries(factory_dir)?;
    let live_entries = collect_relative_entries(live_dir)?;

    let mut all_paths: Vec<&String> = factory_entries.keys().chain(live_entries.keys()).collect();
    all_paths.sort();
    all_paths.dedup();

    let mut drift = Vec::new();
    for rel_path in all_paths {
        let factory = factory_entries.get(rel_path);
        let live = live_entries.get(rel_path);
        let kind = match (factory, live) {
            (None, Some(_)) => Some(DriftKind::Added),
            (Some(_), None) => Some(DriftKind::Removed),
            (Some(DirEntry::File), Some(DirEntry::File)) => {
                if read_file_at(factory_dir, rel_path) != read_file_at(live_dir, rel_path) {
                    Some(DriftKind::Modified)
                } else {
                    None
                }
            }
            (Some(DirEntry::Symlink(f)), Some(DirEntry::Symlink(l))) => {
                if f != l {
                    Some(DriftKind::Modified)
                } else {
                    None
                }
            }
            (Some(_), Some(_)) => Some(DriftKind::TypeChanged),
            (None, None) => None,
        };
        if let Some(kind) = kind {
            drift.push(EtcDriftEntry {
                path: rel_path.clone(),
                kind,
            });
        }
    }
    Ok(drift)
}

/// Password databases keep the source's entries first whatever the policy:
/// the target's factory copy holds locked placeholders, so letting it win
/// would lock root (and every carried account) out on first boot.
fn is_password_db(rel_path: &str) -> bool {
    matches!(rel_path, "shadow" | "shadow-" | "gshadow" | "gshadow-")
}

/// Union-merge an identity-DB file by colon-delimited first field.
/// With [`IdentityMergePolicy::SourceFirst`], `current` lines come first
/// (verbatim, preserving order and state) and any line from `new` whose
/// first field isn't already represented gets appended; `TargetFirst`
/// swaps the two roles except for the password databases (see
/// [`is_password_db`]). machine-id is opaque — return current as-is.
#[cfg(test)]
pub(crate) fn merge_identity_db(
    rel_path: &str,
    current: Option<&[u8]>,
    new: Option<&[u8]>,
    policy: IdentityMergePolicy,
) -> Option<Vec<u8>> {
    merge_identity_db_displacing(rel_path, current, new, policy, &HashSet::new())
}

/// The lowest and one past the highest id of a person's account.
const HUMAN_IDS: std::ops::Range<u32> = 1000..65534;

/// Target-only accounts and groups whose person-range id a source account
/// or group already holds. ubuntu-bootc ships a `ubuntu` user and group at
/// 1000, the id Bluefin's first user holds: merged target-first, the image's
/// line came first, so the user's files showed as `ubuntu`'s and the
/// first-boot check found no `/home/ubuntu`. The person on the source keeps
/// the id; the image's account is left out of every identity database.
pub fn displaced_target_accounts(current_dir: &Path, target_dir: &Path) -> HashSet<String> {
    let mut displaced = HashSet::new();
    for file in ["passwd", "group"] {
        let read = |dir: &Path| fs::read_to_string(dir.join(file)).unwrap_or_default();
        let (current, target) = (read(current_dir), read(target_dir));
        let parse = |text: &str| -> Vec<(String, u32)> {
            text.lines()
                .filter_map(|line| {
                    let mut f = line.split(':');
                    let name = f.next()?.trim();
                    let id = f.nth(1)?.trim().parse().ok()?;
                    (!name.is_empty() && !name.starts_with('#')).then(|| (name.to_string(), id))
                })
                .collect()
        };
        let current = parse(&current);
        let names: HashSet<&str> = current.iter().map(|(n, _)| n.as_str()).collect();
        let ids: HashSet<u32> = current
            .iter()
            .map(|(_, id)| *id)
            .filter(|id| HUMAN_IDS.contains(id))
            .collect();
        for (name, id) in parse(&target) {
            if !names.contains(name.as_str()) && ids.contains(&id) {
                displaced.insert(name);
            }
        }
    }
    displaced
}

/// Union-merge an identity database by its first colon-delimited field,
/// as the policy orders the two sides, leaving out every line of `new`
/// whose key is in `displaced` (see [`displaced_target_accounts`]).
pub(crate) fn merge_identity_db_displacing(
    rel_path: &str,
    current: Option<&[u8]>,
    new: Option<&[u8]>,
    policy: IdentityMergePolicy,
    displaced: &HashSet<String>,
) -> Option<Vec<u8>> {
    let kept;
    let new = match new {
        Some(bytes) if !displaced.is_empty() && rel_path != "machine-id" => {
            let text = std::str::from_utf8(bytes).ok()?;
            kept = text
                .lines()
                .filter(|line| !displaced.contains(line.split(':').next().unwrap_or("")))
                .map(|line| format!("{line}\n"))
                .collect::<String>();
            Some(kept.as_bytes())
        }
        other => other,
    };
    if rel_path == "machine-id" {
        return current
            .map(|s| s.to_vec())
            .or_else(|| new.map(|s| s.to_vec()));
    }
    let (first, second) = match policy {
        IdentityMergePolicy::TargetFirst if !is_password_db(rel_path) => (new, current),
        _ => (current, new),
    };
    let first_text = match first {
        Some(c) => std::str::from_utf8(c).ok()?,
        None => return second.map(|s| s.to_vec()),
    };
    let second_text = match second {
        Some(n) => std::str::from_utf8(n).ok()?,
        None => return Some(first_text.as_bytes().to_vec()),
    };
    Some(union_by_first_field(first_text, second_text).into_bytes())
}

/// The union of two colon-delimited tables keyed by their first field:
/// every line of `first` verbatim, then each line of `second` whose key
/// `first` lacks.
pub fn union_by_first_field(first: &str, second: &str) -> String {
    let key_of = |line: &str| line.split(':').next().unwrap_or("").to_string();
    let mut keys: std::collections::HashSet<String> = std::collections::HashSet::new();
    let mut out = String::with_capacity(first.len() + second.len());
    for line in first.lines() {
        if !line.is_empty() {
            keys.insert(key_of(line));
        }
        out.push_str(line);
        out.push('\n');
    }
    for line in second.lines() {
        if line.is_empty() {
            continue;
        }
        let k = key_of(line);
        if !keys.contains(&k) {
            out.push_str(line);
            out.push('\n');
            keys.insert(k);
        }
    }
    out
}

/// Identity-database files whose contents accumulate system state and must
/// never be replaced by the target image's factory copy during /etc merge.
///
/// Public so [`crate::etc_conflict`] can hold the same paths exempt on the
/// `bootc switch` route, where no union-merge is available to rescue them
/// (see issue #80) — one list, so the two routes cannot drift apart.
pub fn is_identity_db(rel_path: &str) -> bool {
    matches!(
        rel_path,
        "passwd"
            | "passwd-"
            | "shadow"
            | "shadow-"
            | "group"
            | "group-"
            | "gshadow"
            | "gshadow-"
            | "subuid"
            | "subuid-"
            | "subgid"
            | "subgid-"
            | "machine-id"
    )
}

/// Walk `etc_dir` and remove any symlink whose target doesn't exist in the
/// system the deployment will boot. A symlink is read as the *logical* path
/// it names on the booted system (`/etc/<dir>/<target>` for a relative
/// target, the target itself when absolute), and that path is looked up:
///   - under `target_root` when it points under `/usr/*` (the new image's
///     read-only root)
///   - under the merged `etc_dir` itself when it points under `/etc/*`
///     (something another merge step may or may not have produced)
///   - nowhere, when it points anywhere else (`/var`, `/run`): those are
///     populated at boot, so the link is kept
///
/// A relative target is never resolved against the staged deployment
/// directory on disk: that directory holds `etc` alone, so
/// `/etc/os-release -> ../usr/lib/os-release` would look dangling there
/// while being the most ordinary symlink an image ships (bootc-migrate#257
/// pruned openSUSE's `os-release`, `localtime` and `termcap` that way).
///
/// Why prune at all: the 3-way merge brings forward enablement symlinks
/// from the source OS's /etc —
/// `/etc/systemd/system/dbus.service → /usr/lib/systemd/system/dbus-broker.service`
/// (target lacks dbus-broker) or `/etc/pam.d/password-auth → /etc/authselect/password-auth`
/// (target doesn't use authselect). Either kind leaves systemd or PAM
/// reporting "No such file or directory" after pivot.
pub fn prune_dangling_symlinks(etc_dir: &Path, target_root: &Path) -> Result<usize> {
    let mut removed = 0usize;
    prune_recursive(etc_dir, etc_dir, target_root, &mut removed)?;
    Ok(removed)
}

/// Legacy name retained so existing call sites keep working. Same behavior
/// as `prune_dangling_symlinks` now — the implementation no longer restricts
/// to `/usr/*` targets.
#[allow(dead_code)]
pub fn prune_dangling_usr_symlinks(etc_dir: &Path, target_root: &Path) -> Result<usize> {
    prune_dangling_symlinks(etc_dir, target_root)
}

/// The kernel's own limit on symlink hops during a single path lookup (`MAXSYMLINKS`).
const MAX_SYMLINK_HOPS: usize = 40;

/// The absolute path a symlink at `/etc/<link_rel>` names on the booted
/// system: `target` itself when absolute, else `target` applied to the
/// link's directory with `.` and `..` folded lexically. Pure so it is
/// table-tested.
pub fn logical_symlink_target(link_rel: &Path, target: &Path) -> PathBuf {
    let link = Path::new("/etc").join(link_rel);
    let base = if target.is_absolute() {
        PathBuf::from("/")
    } else {
        link.parent().unwrap_or(Path::new("/")).to_path_buf()
    };
    let mut out: Vec<std::ffi::OsString> = Vec::new();
    for comp in base.components().chain(target.components()) {
        match comp {
            Component::RootDir | Component::Prefix(_) | Component::CurDir => {}
            Component::ParentDir => {
                out.pop();
            }
            Component::Normal(n) => out.push(n.to_os_string()),
        }
    }
    let mut p = PathBuf::from("/");
    for n in out {
        p.push(n);
    }
    p
}

/// Where a logical absolute path is looked up on disk before the boot, or
/// `None` when it cannot be checked (populated at runtime).
fn on_disk_location(logical: &Path, etc_root: &Path, target_root: &Path) -> Option<PathBuf> {
    if let Ok(usr_rel) = logical.strip_prefix("/usr") {
        Some(target_root.join("usr").join(usr_rel))
    } else if let Ok(etc_rel) = logical.strip_prefix("/etc") {
        Some(etc_root.join(etc_rel))
    } else {
        None
    }
}

#[derive(Debug)]
enum PathStep {
    CurDir,
    ParentDir,
    Normal(std::ffi::OsString),
}

/// Prepend the raw components of `path` to `pending` in walk order without
/// folding `..`, preserving a trailing directory requirement (`/` or `/.`).
fn push_path_front(pending: &mut VecDeque<PathStep>, path: &Path) {
    let bytes = path.as_os_str().as_encoded_bytes();
    if bytes.ends_with(b"/") || bytes.ends_with(b"/.") {
        pending.push_front(PathStep::CurDir);
    }
    for comp in path.components().rev() {
        match comp {
            Component::RootDir | Component::Prefix(_) => {}
            Component::CurDir => pending.push_front(PathStep::CurDir),
            Component::ParentDir => pending.push_front(PathStep::ParentDir),
            Component::Normal(name) => pending.push_front(PathStep::Normal(name.to_os_string())),
        }
    }
}

/// Whether the symlink at `/etc/<link_rel>` with raw `target` resolves to an
/// existing entry on the booted system. Returns `Ok(())` when the target is
/// present (or lands under a runtime-populated root like `/var` or `/run`), or
/// `Err(missing)` naming the physical path where resolution failed.
///
/// Every symlink hop is followed through the deployment (the merged etc and
/// the target's /usr), never through the running host: Ubuntu's `/etc/vtrgb ->
/// /etc/alternatives/vtrgb -> /usr/share/console-setup/vtrgb` resolves on
/// Ubuntu, but `fs::metadata` followed the last hop on the Fedora host and
/// pruned it, with 121 CA links in /etc/ssl/certs (nightly 47648068625).
///
/// The path is walked one component at a time for the same reason: a
/// symlinked *directory* in the middle would otherwise be resolved by the
/// kernel against the host `/`, so `/etc/foo ->
/// /etc/alternatives/jre/bin/java` with `/etc/alternatives/jre ->
/// /usr/lib/jvm/x` was pruned when the host lacked that JVM, though the
/// target image had it.
///
/// `..` (`ParentDir`) is resolved *physically* during the walk — popping the
/// already-resolved `present` path rather than folding lexically beforehand —
/// so `/etc/foo -> /etc/alternatives/jre/../lib/x` follows `jre` to
/// `/usr/lib/jvm/x` and then pops to `/usr/lib/jvm/lib/x`, matching the
/// kernel instead of `/etc/alternatives/lib/x`.
fn present_on_booted_system(
    link_rel: &Path,
    target: &Path,
    etc_root: &Path,
    target_root: &Path,
) -> std::result::Result<(), PathBuf> {
    let link = Path::new("/etc").join(link_rel);
    if target.as_os_str().is_empty() {
        return Err(link);
    }

    let mut present = if target.is_absolute() {
        PathBuf::from("/")
    } else {
        // `prune_recursive` only descends into real directories (`ft.is_dir()`
        // does not follow symlinks), so the link's parent under `/etc` is
        // already a resolved physical directory.
        link.parent().unwrap_or(Path::new("/")).to_path_buf()
    };
    let mut present_is_dir = true;
    let mut pending = VecDeque::new();
    push_path_front(&mut pending, target);
    let mut hops = 0usize;

    while let Some(step) = pending.pop_front() {
        match step {
            PathStep::CurDir => {
                if !present_is_dir {
                    return Err(present.join("."));
                }
            }
            PathStep::ParentDir => {
                if !present_is_dir {
                    return Err(present.join(".."));
                }
                // `PathBuf::pop` on `/` is a no-op, matching POSIX `/.. == /`.
                present.pop();
                present_is_dir = true;
            }
            PathStep::Normal(name) => {
                if !present_is_dir {
                    return Err(present.join(&name));
                }
                let candidate = present.join(&name);
                let Some(on_disk) = on_disk_location(&candidate, etc_root, target_root) else {
                    // Populated at boot (/var, /run): assume it exists.
                    return Ok(());
                };
                match fs::symlink_metadata(&on_disk) {
                    Err(_) => return Err(candidate),
                    Ok(meta) if meta.file_type().is_symlink() => {
                        hops += 1;
                        if hops > MAX_SYMLINK_HOPS {
                            return Err(candidate);
                        }
                        let Ok(next_target) = fs::read_link(&on_disk) else {
                            return Err(candidate);
                        };
                        if next_target.as_os_str().is_empty() {
                            return Err(candidate);
                        }
                        if next_target.is_absolute() {
                            present = PathBuf::from("/");
                        }
                        // For a relative target, `present` is already the
                        // resolved physical parent directory of `candidate`.
                        present_is_dir = true;
                        push_path_front(&mut pending, &next_target);
                    }
                    Ok(meta) => {
                        present = candidate;
                        present_is_dir = meta.is_dir();
                    }
                }
            }
        }
    }
    Ok(())
}

fn prune_recursive(
    dir: &Path,
    etc_root: &Path,
    target_root: &Path,
    removed: &mut usize,
) -> Result<()> {
    for entry in fs::read_dir(dir)? {
        let entry = entry?;
        let path = entry.path();
        let ft = entry.file_type()?;
        if ft.is_symlink() {
            let target = match fs::read_link(&path) {
                Ok(t) => t,
                Err(_) => continue,
            };
            let link_rel = path.strip_prefix(etc_root).unwrap_or(&path);
            if let Err(missing) = present_on_booted_system(link_rel, &target, etc_root, target_root)
            {
                eprintln!(
                    "[phase4] pruning dangling /etc symlink: {} -> {} ({} is absent)",
                    path.display(),
                    target.display(),
                    missing.display()
                );
                fs::remove_file(&path).with_context(|| {
                    format!("failed to remove dangling symlink {}", path.display())
                })?;
                *removed += 1;
            }
        } else if ft.is_dir() {
            prune_recursive(&path, etc_root, target_root, removed)?;
        }
    }
    Ok(())
}

/// Copy extended attributes and permissions from src file to dst file (no data copy).
pub(crate) fn copy_file_metadata(src: &Path, dst: &Path) -> Result<()> {
    // Copy permissions
    if let Ok(meta) = fs::metadata(src) {
        let mode = unix_fs::PermissionsExt::mode(&meta.permissions());
        let mut perms = fs::metadata(dst)?.permissions();
        unix_fs::PermissionsExt::set_mode(&mut perms, mode);
        let _ = fs::set_permissions(dst, perms);
    }
    // Copy xattrs (SELinux labels, capabilities) via the shared helper.
    crate::xattr::copy_xattrs(src, dst)?;
    Ok(())
}

pub(crate) fn read_file_at(base: &Path, rel_path: &str) -> Option<Vec<u8>> {
    let full = base.join(rel_path);
    // Use symlink_metadata to avoid following symlinks.
    match fs::symlink_metadata(&full) {
        Ok(meta) if meta.is_file() => fs::read(&full).ok(),
        _ => None,
    }
}

/// Core 3-way merge decision. Public so unit tests can exercise it directly.
pub fn choose_merged_content(ctx: &MergeContext) -> Option<Vec<u8>> {
    match (&ctx.old_default, &ctx.current, &ctx.new_default) {
        // File exists in all three. If the user left it untouched (old == cur),
        // take the target's version; otherwise the user changed it, so keep
        // theirs (last-writer-wins on a genuine three-way conflict).
        (Some(old), Some(cur), Some(new)) => {
            if old == cur {
                Some(new.clone())
            } else {
                Some(cur.clone())
            }
        }
        // File in old and current, absent in new.
        // ComposeFS 3-way merge (bootc etc-merge crate) semantic:
        // - If old==cur (user didn't touch it), the diff is empty for this
        //   file and merge uses the new target's version — which doesn't
        //   have it, so the file is dropped. This correctly removes
        //   source-specific system files like sshd_config.d/40-redhat-*
        //   that would break the target.
        // - If old!=cur (user modified the file), the diff captures the
        //   user's change and merge applies it to new. Since new doesn't
        //   have the file, the user's version is kept.
        (Some(old), Some(cur), None) => {
            if old == cur {
                None
            } else {
                Some(cur.clone())
            }
        }
        // File only in current (user-added file)
        (None, Some(cur), None) => Some(cur.clone()),
        // File in new only (upstream-added file)
        (None, None, Some(new)) => Some(new.clone()),
        // File in old and new, not in current (user deleted it)
        (Some(_old), None, Some(_new)) => None,
        // File only in old (deleted upstream, also deleted by user) — drop
        (Some(_old), None, None) => None,
        // File in current and new but never in old (unusual): keep current.
        (None, Some(cur), Some(_new)) => Some(cur.clone()),
        _ => None,
    }
}

/// Collect relative paths for files AND symlinks under a directory tree.
fn collect_relative_entries(root: &Path) -> Result<HashMap<String, DirEntry>> {
    let mut entries = HashMap::new();
    if !root.exists() {
        return Ok(entries);
    }
    collect_entries_recursive(root, root, &mut entries)?;
    Ok(entries)
}

fn collect_entries_recursive(
    dir: &Path,
    root: &Path,
    entries: &mut HashMap<String, DirEntry>,
) -> Result<()> {
    for entry in fs::read_dir(dir)? {
        let entry = entry?;
        let path = entry.path();
        let rel = path
            .strip_prefix(root)
            .unwrap_or(&path)
            .to_string_lossy()
            .to_string();
        let ft = entry.file_type()?;

        if ft.is_dir() {
            collect_entries_recursive(&path, root, entries)?;
        } else if ft.is_symlink() {
            let target = fs::read_link(&path)?.to_string_lossy().to_string();
            entries.insert(rel, DirEntry::Symlink(target));
        } else if ft.is_file() {
            entries.insert(rel, DirEntry::File);
        }
        // Skip special files.
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use tempfile::tempdir;

    #[test]
    fn target_account_on_the_persons_id_is_left_out() {
        // Bluefin -> ubuntu-bootc: the image's `ubuntu` user and group sit
        // on 1000, which Bluefin's first user holds.
        let cur = tempdir().unwrap();
        let new = tempdir().unwrap();
        let write = |dir: &Path, name: &str, text: &str| fs::write(dir.join(name), text).unwrap();
        write(
            cur.path(),
            "passwd",
            "root:x:0:0::/root:/bin/bash\nrealuser:x:1000:1000::/var/home/realuser:/bin/bash\n",
        );
        write(cur.path(), "group", "root:x:0:\nrealuser:x:1000:\n");
        write(
            cur.path(),
            "shadow",
            "root:!::::::\nrealuser:$6$h:1::::::\n",
        );
        write(
            new.path(),
            "passwd",
            "root:x:0:0::/root:/bin/bash\nubuntu:x:1000:1000::/home/ubuntu:/bin/bash\nguest:x:1001:1001::/home/guest:/bin/bash\n_apt:x:42:65534::/nonexistent:/usr/sbin/nologin\n",
        );
        write(
            new.path(),
            "group",
            "root:x:0:\nubuntu:x:1000:\nguest:x:1001:\n",
        );
        write(
            new.path(),
            "shadow",
            "root:*::::::\nubuntu:!::::::\n_apt:*::::::\n",
        );

        let displaced = displaced_target_accounts(cur.path(), new.path());
        assert_eq!(displaced, HashSet::from(["ubuntu".to_string()]));
        for (file, kept) in [
            ("passwd", vec!["realuser", "guest", "_apt"]),
            ("group", vec!["realuser", "guest"]),
            ("shadow", vec!["realuser", "_apt"]),
        ] {
            let merged = merge_identity_db_displacing(
                file,
                Some(&fs::read(cur.path().join(file)).unwrap()),
                Some(&fs::read(new.path().join(file)).unwrap()),
                IdentityMergePolicy::TargetFirst,
                &displaced,
            )
            .unwrap();
            let merged = String::from_utf8(merged).unwrap();
            assert!(
                !merged.lines().any(|l| l.starts_with("ubuntu:")),
                "{file}: {merged}"
            );
            for name in kept {
                assert!(
                    merged.lines().any(|l| l.starts_with(&format!("{name}:"))),
                    "{file} lost {name}: {merged}"
                );
            }
        }
    }

    #[test]
    fn merge_passwd_preserves_current_and_adds_target_only_users() {
        // Source (Bluefin) uses dbus-broker → no `messagebus` user in its passwd.
        // Target (Dakota) uses classic dbus → has `messagebus`. Result must contain
        // every current user (root, polkitd, sshd) AND the target-only `messagebus`,
        // otherwise dbus.service 217/USERs at start.
        let old = tempdir().unwrap();
        let cur = tempdir().unwrap();
        let new = tempdir().unwrap();
        let out = tempdir().unwrap();

        let bluefin = "root:x:0:0::/root:/bin/bash\npolkitd:x:973:973::/:/usr/sbin/nologin\nsshd:x:74:74::/usr/share/empty.sshd:/sbin/nologin\n";
        fs::write(old.path().join("passwd"), bluefin).unwrap();
        fs::write(cur.path().join("passwd"), bluefin).unwrap();
        let dakota =
            "root:x:0:0::/root:/bin/bash\nmessagebus:x:81:81::/run/dbus:/usr/sbin/nologin\n";
        fs::write(new.path().join("passwd"), dakota).unwrap();

        merge_etc_files(old.path(), cur.path(), new.path(), out.path()).unwrap();
        let merged = fs::read_to_string(out.path().join("passwd")).unwrap();
        assert!(
            merged.contains("messagebus:"),
            "messagebus must be added from target: {merged}"
        );
        assert!(
            merged.contains("polkitd:"),
            "polkitd from current must survive: {merged}"
        );
        assert!(
            merged.contains("sshd:"),
            "sshd from current must survive: {merged}"
        );
        // Current entries appear before any new-only additions.
        let msg_idx = merged.find("messagebus:").unwrap();
        let polk_idx = merged.find("polkitd:").unwrap();
        assert!(polk_idx < msg_idx);
    }

    #[test]
    fn merge_symlink_to_file_type_change_takes_new() {
        // Regression: Bluefin's /etc/pam.d/password-auth is a symlink
        // → /etc/authselect/password-auth. Dakota ships it as a regular file.
        // The user didn't modify it (old==cur), so the merge MUST take new
        // (the regular file). Previously the dispatcher unconditionally kept
        // the cur symlink, leaving PAM broken and sshd disconnecting.
        let old = tempdir().unwrap();
        let cur = tempdir().unwrap();
        let new = tempdir().unwrap();
        let out = tempdir().unwrap();
        std::os::unix::fs::symlink(
            "/etc/authselect/password-auth",
            old.path().join("password-auth"),
        )
        .unwrap();
        std::os::unix::fs::symlink(
            "/etc/authselect/password-auth",
            cur.path().join("password-auth"),
        )
        .unwrap();
        fs::write(
            new.path().join("password-auth"),
            b"auth required pam_unix.so\n",
        )
        .unwrap();

        merge_etc_files(old.path(), cur.path(), new.path(), out.path()).unwrap();

        let dest = out.path().join("password-auth");
        let meta = fs::symlink_metadata(&dest).unwrap();
        assert!(
            meta.is_file(),
            "result must be a regular file, not a symlink"
        );
        let content = fs::read(&dest).unwrap();
        assert!(
            content.starts_with(b"auth"),
            "content must come from new image: {:?}",
            content
        );
    }

    #[test]
    fn merge_file_to_symlink_type_change_takes_new() {
        // Mirror of the above: source had a regular file, target ships it
        // as a symlink. User unchanged → take new (symlink).
        let old = tempdir().unwrap();
        let cur = tempdir().unwrap();
        let new = tempdir().unwrap();
        let out = tempdir().unwrap();
        fs::write(old.path().join("nsswitch.conf"), b"factory\n").unwrap();
        fs::write(cur.path().join("nsswitch.conf"), b"factory\n").unwrap();
        std::os::unix::fs::symlink("/usr/etc/nsswitch.conf", new.path().join("nsswitch.conf"))
            .unwrap();

        merge_etc_files(old.path(), cur.path(), new.path(), out.path()).unwrap();

        let dest = out.path().join("nsswitch.conf");
        let meta = fs::symlink_metadata(&dest).unwrap();
        assert!(meta.file_type().is_symlink(), "result must be a symlink");
        let target = fs::read_link(&dest).unwrap();
        assert_eq!(target.to_string_lossy(), "/usr/etc/nsswitch.conf");
    }

    #[test]
    fn merge_user_changed_file_to_symlink_keeps_user_symlink() {
        // User replaced a regular file with a symlink. Target still has the
        // factory file. The user's modification wins (keep cur symlink).
        let old = tempdir().unwrap();
        let cur = tempdir().unwrap();
        let new = tempdir().unwrap();
        let out = tempdir().unwrap();
        fs::write(old.path().join("resolv.conf"), b"factory\n").unwrap();
        std::os::unix::fs::symlink(
            "/run/NetworkManager/resolv.conf",
            cur.path().join("resolv.conf"),
        )
        .unwrap();
        fs::write(new.path().join("resolv.conf"), b"factory\n").unwrap();

        merge_etc_files(old.path(), cur.path(), new.path(), out.path()).unwrap();

        let dest = out.path().join("resolv.conf");
        let meta = fs::symlink_metadata(&dest).unwrap();
        assert!(
            meta.file_type().is_symlink(),
            "user's symlink modification must survive"
        );
        assert_eq!(
            fs::read_link(&dest).unwrap().to_string_lossy(),
            "/run/NetworkManager/resolv.conf"
        );
    }

    #[test]
    fn merge_machine_id_takes_current_verbatim() {
        let old = tempdir().unwrap();
        let cur = tempdir().unwrap();
        let new = tempdir().unwrap();
        let out = tempdir().unwrap();
        fs::write(old.path().join("machine-id"), "OLD\n").unwrap();
        fs::write(cur.path().join("machine-id"), "CUR\n").unwrap();
        fs::write(new.path().join("machine-id"), "NEW\n").unwrap();
        merge_etc_files(old.path(), cur.path(), new.path(), out.path()).unwrap();
        assert_eq!(
            fs::read_to_string(out.path().join("machine-id")).unwrap(),
            "CUR\n"
        );
    }

    #[test]
    fn a_target_symlink_wins_over_a_live_directory_below_it() {
        let old = tempdir().unwrap();
        let cur = tempdir().unwrap();
        let new = tempdir().unwrap();
        let out = tempdir().unwrap();
        // Ubuntu: a real directory. fedora-bootc: a relative symlink.
        fs::create_dir_all(cur.path().join("ssl/certs")).unwrap();
        fs::write(cur.path().join("ssl/certs/ca-certificates.crt"), "ubuntu").unwrap();
        fs::create_dir_all(new.path().join("ssl")).unwrap();
        unix_fs::symlink("../pki/tls/certs", new.path().join("ssl/certs")).unwrap();
        merge_etc_files(old.path(), cur.path(), new.path(), out.path()).unwrap();
        assert_eq!(
            fs::read_link(out.path().join("ssl/certs")).unwrap(),
            Path::new("../pki/tls/certs")
        );
        assert_eq!(
            symlinked_ancestor(out.path(), "ssl/certs/x"),
            Some("ssl/certs".into())
        );
        assert_eq!(symlinked_ancestor(out.path(), "ssl/certs"), None);
    }

    #[test]
    fn prune_drops_dangling_usr_symlink() {
        let etc = tempdir().unwrap();
        let target = tempdir().unwrap();

        // /etc/systemd/system/dbus.service -> /usr/lib/systemd/system/dbus-broker.service
        // (target image has /usr/lib/systemd/system/dbus.service but NOT dbus-broker)
        fs::create_dir_all(etc.path().join("systemd/system")).unwrap();
        unix_fs::symlink(
            "/usr/lib/systemd/system/dbus-broker.service",
            etc.path().join("systemd/system/dbus.service"),
        )
        .unwrap();
        // Sibling symlink whose target DOES exist — must be preserved.
        unix_fs::symlink(
            "/usr/lib/systemd/system/getty@.service",
            etc.path().join("systemd/system/autovt@.service"),
        )
        .unwrap();

        fs::create_dir_all(target.path().join("usr/lib/systemd/system")).unwrap();
        fs::write(
            target.path().join("usr/lib/systemd/system/getty@.service"),
            "",
        )
        .unwrap();

        let removed = prune_dangling_usr_symlinks(etc.path(), target.path()).unwrap();
        assert_eq!(removed, 1);
        assert!(
            !etc.path().join("systemd/system/dbus.service").exists()
                && fs::symlink_metadata(etc.path().join("systemd/system/dbus.service")).is_err()
        );
        assert!(fs::symlink_metadata(etc.path().join("systemd/system/autovt@.service")).is_ok());
    }

    #[test]
    fn prune_drops_dangling_etc_symlink() {
        // Regression: Bluefin's PAM files are symlinks into
        // /etc/authselect/, which Dakota doesn't ship. Without pruning the
        // dangling link survives the merge and sshd's PAM stack fails to
        // load.
        let etc = tempdir().unwrap();
        let target = tempdir().unwrap();
        fs::create_dir_all(etc.path().join("pam.d")).unwrap();
        unix_fs::symlink(
            "/etc/authselect/password-auth",
            etc.path().join("pam.d/password-auth"),
        )
        .unwrap();

        let removed = prune_dangling_symlinks(etc.path(), target.path()).unwrap();
        assert_eq!(removed, 1);
        assert!(fs::symlink_metadata(etc.path().join("pam.d/password-auth")).is_err());
    }

    #[test]
    fn prune_keeps_etc_symlink_when_target_exists_in_merged_etc() {
        // /etc/foo → /etc/bar where /etc/bar exists in the merged etc — keep.
        let etc = tempdir().unwrap();
        let target = tempdir().unwrap();
        fs::write(etc.path().join("bar"), b"x").unwrap();
        unix_fs::symlink("/etc/bar", etc.path().join("foo")).unwrap();
        let removed = prune_dangling_symlinks(etc.path(), target.path()).unwrap();
        assert_eq!(removed, 0);
        assert!(fs::symlink_metadata(etc.path().join("foo")).is_ok());
    }

    /// Regression (bootc-migrate#257): a relative target is the path it
    /// names on the booted system, not a path inside the staged deployment
    /// directory (which holds `etc` alone). openSUSE's
    /// `/etc/os-release -> ../usr/lib/os-release` was pruned that way.
    #[test]
    fn prune_resolves_relative_targets_against_the_target_root() {
        let etc = tempdir().unwrap();
        let target = tempdir().unwrap();
        fs::create_dir_all(target.path().join("usr/lib")).unwrap();
        fs::write(target.path().join("usr/lib/os-release"), "ID=x\n").unwrap();
        fs::create_dir_all(target.path().join("usr/share/zoneinfo/Etc")).unwrap();
        fs::write(target.path().join("usr/share/zoneinfo/Etc/UTC"), "").unwrap();

        unix_fs::symlink("../usr/lib/os-release", etc.path().join("os-release")).unwrap();
        unix_fs::symlink(
            "../usr/share/zoneinfo/Etc/UTC",
            etc.path().join("localtime"),
        )
        .unwrap();
        // Nested link, two levels up, into /usr: kept when present.
        fs::create_dir_all(etc.path().join("ssl")).unwrap();
        unix_fs::symlink("../../usr/lib/os-release", etc.path().join("ssl/present")).unwrap();
        // Relative into /var: populated at boot, never pruned.
        unix_fs::symlink(
            "../../var/lib/ca-certificates/pem",
            etc.path().join("ssl/certs"),
        )
        .unwrap();
        // Relative into /usr that the target lacks: pruned.
        unix_fs::symlink("../usr/share/misc/termcap", etc.path().join("termcap")).unwrap();
        // Relative within /etc, present and absent.
        fs::write(etc.path().join("real.conf"), "").unwrap();
        unix_fs::symlink("real.conf", etc.path().join("alias.conf")).unwrap();
        unix_fs::symlink("./missing.conf", etc.path().join("broken.conf")).unwrap();

        let removed = prune_dangling_symlinks(etc.path(), target.path()).unwrap();
        assert_eq!(removed, 2, "termcap and broken.conf");
        for kept in [
            "os-release",
            "localtime",
            "ssl/present",
            "ssl/certs",
            "alias.conf",
        ] {
            assert!(
                fs::symlink_metadata(etc.path().join(kept)).is_ok(),
                "{kept} must survive"
            );
        }
        for gone in ["termcap", "broken.conf"] {
            assert!(
                fs::symlink_metadata(etc.path().join(gone)).is_err(),
                "{gone}"
            );
        }
    }

    /// Regression (nightly 47648068625, Bluefin to Ubuntu): a chain that ends
    /// in the target's /usr must be followed through the deployment. The
    /// host lacks /usr/share/console-setup, so following the last hop on the
    /// host pruned /etc/vtrgb and setvtrgb.service failed on first boot.
    #[test]
    fn prune_follows_each_hop_through_the_deployment() {
        let etc = tempdir().unwrap();
        let target = tempdir().unwrap();
        fs::create_dir_all(target.path().join("usr/share/no-such-host-dir")).unwrap();
        fs::write(target.path().join("usr/share/no-such-host-dir/vtrgb"), "").unwrap();
        fs::create_dir_all(target.path().join("usr/share/ca-certificates/mozilla")).unwrap();
        fs::write(
            target
                .path()
                .join("usr/share/ca-certificates/mozilla/Root.crt"),
            "",
        )
        .unwrap();
        fs::create_dir_all(etc.path().join("alternatives")).unwrap();
        fs::create_dir_all(etc.path().join("ssl/certs")).unwrap();
        // Ubuntu's alternatives chain, all absolute.
        unix_fs::symlink(
            "/usr/share/no-such-host-dir/vtrgb",
            etc.path().join("alternatives/vtrgb"),
        )
        .unwrap();
        unix_fs::symlink("/etc/alternatives/vtrgb", etc.path().join("vtrgb")).unwrap();
        // Ubuntu's CA links: hash -> pem (relative) -> /usr (absolute).
        unix_fs::symlink(
            "/usr/share/ca-certificates/mozilla/Root.crt",
            etc.path().join("ssl/certs/Root.pem"),
        )
        .unwrap();
        unix_fs::symlink("Root.pem", etc.path().join("ssl/certs/0123abcd.0")).unwrap();
        // A chain whose end the target lacks is still pruned.
        unix_fs::symlink("/usr/share/missing", etc.path().join("alternatives/gone")).unwrap();
        unix_fs::symlink("/etc/alternatives/gone", etc.path().join("gone")).unwrap();
        // A loop never resolves.
        unix_fs::symlink("loop-b", etc.path().join("loop-a")).unwrap();
        unix_fs::symlink("loop-a", etc.path().join("loop-b")).unwrap();

        prune_dangling_usr_symlinks(etc.path(), target.path()).unwrap();
        for kept in [
            "vtrgb",
            "alternatives/vtrgb",
            "ssl/certs/Root.pem",
            "ssl/certs/0123abcd.0",
        ] {
            assert!(
                fs::symlink_metadata(etc.path().join(kept)).is_ok(),
                "{kept} must survive"
            );
        }
        for gone in ["gone", "alternatives/gone", "loop-a", "loop-b"] {
            assert!(
                fs::symlink_metadata(etc.path().join(gone)).is_err(),
                "{gone} must be pruned"
            );
        }
    }

    /// Regression (#286): a symlinked *directory* in the middle of the named
    /// path must be followed through the deployment too. The kernel followed
    /// `/etc/alternatives/jre` against the host `/`, so a link below it was
    /// pruned when the host lacked that JVM though the target had it.
    #[test]
    fn prune_follows_intermediate_directory_symlinks_through_the_deployment() {
        let etc = tempdir().unwrap();
        let target = tempdir().unwrap();
        fs::create_dir_all(target.path().join("usr/lib/hive-286-no-such-host-dir/bin")).unwrap();
        fs::write(
            target
                .path()
                .join("usr/lib/hive-286-no-such-host-dir/bin/java"),
            "",
        )
        .unwrap();
        fs::create_dir_all(etc.path().join("alternatives")).unwrap();
        // The middle hop is a directory symlink into the target's /usr.
        unix_fs::symlink(
            "/usr/lib/hive-286-no-such-host-dir",
            etc.path().join("alternatives/jre"),
        )
        .unwrap();
        unix_fs::symlink("/etc/alternatives/jre/bin/java", etc.path().join("foo")).unwrap();
        // The same shape, but ending in a file the target lacks: pruned.
        unix_fs::symlink("/etc/alternatives/jre/bin/javac", etc.path().join("bar")).unwrap();

        prune_dangling_symlinks(etc.path(), target.path()).unwrap();

        for kept in ["foo", "alternatives/jre"] {
            assert!(
                fs::symlink_metadata(etc.path().join(kept)).is_ok(),
                "{kept} must survive"
            );
        }
        assert!(
            fs::symlink_metadata(etc.path().join("bar")).is_err(),
            "bar must be pruned"
        );
    }

    /// Regression (#297): `..` after a symlinked directory must resolve
    /// physically (through the symlink's target) rather than lexically.
    #[test]
    fn prune_resolves_parent_dir_physically_after_symlinked_directory() {
        let etc = tempdir().unwrap();
        let target = tempdir().unwrap();

        let usr_base = target.path().join("usr/lib/hive-297-no-such-host-dir");
        fs::create_dir_all(usr_base.join("jvm/x")).unwrap();
        fs::create_dir_all(usr_base.join("jvm/lib")).unwrap();
        fs::write(usr_base.join("jvm/lib/phys-only"), "").unwrap();
        unix_fs::symlink(
            "/usr/lib/hive-297-no-such-host-dir/jvm/x",
            usr_base.join("current"),
        )
        .unwrap();
        unix_fs::symlink(
            "/usr/lib/hive-297-no-such-host-dir/missing",
            usr_base.join("dangling-usr-dir"),
        )
        .unwrap();

        fs::create_dir_all(etc.path().join("alternatives/lib")).unwrap();
        fs::write(etc.path().join("alternatives/lib/lex-only"), "").unwrap();
        fs::write(etc.path().join("regular-file"), "").unwrap();
        fs::write(etc.path().join("real.conf"), "").unwrap();
        unix_fs::symlink(
            "/usr/lib/hive-297-no-such-host-dir/jvm/x",
            etc.path().join("alternatives/jre"),
        )
        .unwrap();
        unix_fs::symlink(
            "../../usr/lib/hive-297-no-such-host-dir/jvm/x",
            etc.path().join("alternatives/rel-jre"),
        )
        .unwrap();
        unix_fs::symlink(
            "/usr/lib/hive-297-no-such-host-dir/missing",
            etc.path().join("alternatives/dangling-dir"),
        )
        .unwrap();
        unix_fs::symlink(
            "/etc/alternatives/jre/../lib/phys-only",
            etc.path().join("chain"),
        )
        .unwrap();

        let cases = [
            // Physical path (/usr/lib/.../jvm/lib/phys-only) exists; lexical
            // (/etc/alternatives/lib/phys-only) does not.
            ("phys-kept", "/etc/alternatives/jre/../lib/phys-only", true),
            // Lexical path (/etc/alternatives/lib/lex-only) exists; physical
            // (/usr/lib/.../jvm/lib/lex-only) does not.
            (
                "lex-only-pruned",
                "/etc/alternatives/jre/../lib/lex-only",
                false,
            ),
            // Same divergence with a relative symlink target inside /etc/alternatives.
            ("alternatives/rel-phys-kept", "jre/../lib/phys-only", true),
            ("alternatives/rel-lex-pruned", "jre/../lib/lex-only", false),
            // Intermediate directory symlink itself has a relative target.
            (
                "rel-dir-link-phys-kept",
                "/etc/alternatives/rel-jre/../lib/phys-only",
                true,
            ),
            // Symlinked directory inside /usr followed by `..`.
            (
                "usr-dir-link-phys-kept",
                "/usr/lib/hive-297-no-such-host-dir/current/../lib/phys-only",
                true,
            ),
            // Multi-hop symlink whose intermediate target uses `..` after a symlinked dir.
            ("chain-kept", "/etc/chain", true),
            // Three `..` lexically reach `/` -> `/etc/real.conf` (exists),
            // physically reach `/usr/lib` -> `/usr/lib/etc/real.conf` (absent).
            (
                "depth-divergence-pruned",
                "/etc/alternatives/jre/../../../etc/real.conf",
                false,
            ),
            // Five `..` physically reach `/` -> `/etc/real.conf` (exists).
            (
                "depth-back-to-root-kept",
                "/etc/alternatives/jre/../../../../../etc/real.conf",
                true,
            ),
            // Trailing `..` after a dangling directory symlink in /usr (never
            // pruned itself, so order-independent): lexically resolves to an
            // existing directory, physically fails with ENOENT.
            (
                "dotdot-through-dangling-usr-pruned",
                "/usr/lib/hive-297-no-such-host-dir/dangling-usr-dir/..",
                false,
            ),
            // Trailing `..` after a dangling directory symlink in /etc.
            (
                "dotdot-through-dangling-pruned",
                "/etc/alternatives/dangling-dir/..",
                false,
            ),
            // `..` after a nonexistent directory: lexical `/etc/real.conf` exists,
            // physical lookup fails with ENOENT.
            (
                "nonexistent-parent-pruned",
                "/etc/no-such-dir/../real.conf",
                false,
            ),
            // `..` after a regular file: lexical `/etc/real.conf` exists,
            // physical lookup fails with ENOTDIR.
            (
                "file-parent-pruned",
                "/etc/regular-file/../real.conf",
                false,
            ),
            // Trailing slash on a regular file fails ENOTDIR; on a symlinked
            // directory succeeds.
            ("file-trailing-slash-pruned", "/etc/regular-file/", false),
            (
                "dir-link-trailing-slash-kept",
                "/etc/alternatives/jre/",
                true,
            ),
        ];

        for (link, link_target, _) in cases {
            unix_fs::symlink(link_target, etc.path().join(link)).unwrap();
        }

        prune_dangling_symlinks(etc.path(), target.path()).unwrap();

        for (link, link_target, want_kept) in cases {
            let exists = fs::symlink_metadata(etc.path().join(link)).is_ok();
            assert_eq!(
                exists, want_kept,
                "{link} -> {link_target}: expected kept={want_kept}, got kept={exists}"
            );
        }
        for fixture_link in ["alternatives/jre", "alternatives/rel-jre", "chain"] {
            assert!(
                fs::symlink_metadata(etc.path().join(fixture_link)).is_ok(),
                "{fixture_link} must survive"
            );
        }
        assert!(
            fs::symlink_metadata(etc.path().join("alternatives/dangling-dir")).is_err(),
            "alternatives/dangling-dir must be pruned"
        );
    }

    #[test]
    fn logical_symlink_target_table() {
        let cases = [
            ("os-release", "../usr/lib/os-release", "/usr/lib/os-release"),
            (
                "ssl/certs",
                "../../var/lib/ca-certificates/pem",
                "/var/lib/ca-certificates/pem",
            ),
            (
                "pam.d/login",
                "/etc/authselect/login",
                "/etc/authselect/login",
            ),
            ("alias.conf", "real.conf", "/etc/real.conf"),
            (
                "systemd/system/x.service",
                "./y.service",
                "/etc/systemd/system/y.service",
            ),
            // Escaping above the root clamps at the root.
            ("a", "../../../../usr/bin/sh", "/usr/bin/sh"),
        ];
        for (link, target, want) in cases {
            assert_eq!(
                logical_symlink_target(Path::new(link), Path::new(target)),
                PathBuf::from(want),
                "{link} -> {target}"
            );
        }
    }

    #[test]
    fn prune_ignores_non_usr_symlinks() {
        let etc = tempdir().unwrap();
        let target = tempdir().unwrap();
        // A symlink pointing outside /usr — leave alone even if dangling.
        unix_fs::symlink("/var/run/foo", etc.path().join("foo")).unwrap();
        let removed = prune_dangling_usr_symlinks(etc.path(), target.path()).unwrap();
        assert_eq!(removed, 0);
        assert!(fs::symlink_metadata(etc.path().join("foo")).is_ok());
    }

    // TDD tests for 3-way /etc merge.

    #[test]
    fn merge_unchanged_file_takes_new_default() {
        let ctx = MergeContext {
            old_default: Some(b"old-content".to_vec()),
            current: Some(b"old-content".to_vec()),
            new_default: Some(b"new-content".to_vec()),
        };
        let result = choose_merged_content(&ctx);
        assert_eq!(result, Some(b"new-content".to_vec()));
    }

    #[test]
    fn merge_user_modified_file_keeps_current() {
        let ctx = MergeContext {
            old_default: Some(b"old".to_vec()),
            current: Some(b"customized".to_vec()),
            new_default: Some(b"new".to_vec()),
        };
        let result = choose_merged_content(&ctx);
        assert_eq!(result, Some(b"customized".to_vec()));
    }

    #[test]
    fn merge_upstream_unchanged_user_changed_keeps_current() {
        let ctx = MergeContext {
            old_default: Some(b"same".to_vec()),
            current: Some(b"user-changed".to_vec()),
            new_default: Some(b"same".to_vec()),
        };
        let result = choose_merged_content(&ctx);
        assert_eq!(result, Some(b"user-changed".to_vec()));
    }

    #[test]
    fn merge_drops_source_system_file_when_target_lacks_it() {
        // ComposeFS 3-way merge: old==cur (user didn't touch it), new==None
        // (target doesn't ship it). Drop it — this is a source-specific system
        // file, not a user customization. E.g. sshd_config.d/40-redhat-*.
        let ctx = MergeContext {
            old_default: Some(b"source-system-file".to_vec()),
            current: Some(b"source-system-file".to_vec()),
            new_default: None,
        };
        let result = choose_merged_content(&ctx);
        assert_eq!(result, None);
    }

    #[test]
    fn merge_keeps_file_removed_upstream_when_modified() {
        let ctx = MergeContext {
            old_default: Some(b"removed".to_vec()),
            current: Some(b"removed-but-modified".to_vec()),
            new_default: None,
        };
        let result = choose_merged_content(&ctx);
        assert_eq!(result, Some(b"removed-but-modified".to_vec()));
    }

    #[test]
    fn merge_takes_new_file_from_upstream() {
        let ctx = MergeContext {
            old_default: None,
            current: None,
            new_default: Some(b"new-upstream-file".to_vec()),
        };
        let result = choose_merged_content(&ctx);
        assert_eq!(result, Some(b"new-upstream-file".to_vec()));
    }

    #[test]
    fn merge_keeps_user_added_file() {
        let ctx = MergeContext {
            old_default: None,
            current: Some(b"user-added".to_vec()),
            new_default: None,
        };
        let result = choose_merged_content(&ctx);
        assert_eq!(result, Some(b"user-added".to_vec()));
    }

    #[test]
    fn merge_honors_user_deletion_when_upstream_added() {
        let ctx = MergeContext {
            old_default: Some(b"old-file".to_vec()),
            current: None,
            new_default: Some(b"new-version".to_vec()),
        };
        let result = choose_merged_content(&ctx);
        assert_eq!(result, None);
    }

    #[test]
    fn merge_all_three_different_keeps_current() {
        let ctx = MergeContext {
            old_default: Some(b"v1".to_vec()),
            current: Some(b"v2-user".to_vec()),
            new_default: Some(b"v3-upstream".to_vec()),
        };
        let result = choose_merged_content(&ctx);
        assert_eq!(result, Some(b"v2-user".to_vec()));
    }

    #[test]
    fn merge_user_and_upstream_made_same_change() {
        let ctx = MergeContext {
            old_default: Some(b"orig".to_vec()),
            current: Some(b"both".to_vec()),
            new_default: Some(b"both".to_vec()),
        };
        let result = choose_merged_content(&ctx);
        assert_eq!(result, Some(b"both".to_vec()));
    }

    #[test]
    fn merge_preserves_symlinks() {
        // Symlinks in /etc must be preserved.
        let dir = tempdir().unwrap();
        let old = dir.path().join("old");
        let cur = dir.path().join("cur");
        let new = dir.path().join("new");
        let out = dir.path().join("out");

        fs::create_dir_all(&old).unwrap();
        fs::create_dir_all(&cur).unwrap();
        fs::create_dir_all(&new).unwrap();

        // Setup a symlink that exists unchanged in all three
        fs::write(old.join("target.txt"), b"target").unwrap();
        fs::write(cur.join("target.txt"), b"target").unwrap();
        fs::write(new.join("target.txt"), b"updated-target").unwrap();
        std::os::unix::fs::symlink("target.txt", old.join("link.txt")).unwrap();
        std::os::unix::fs::symlink("target.txt", cur.join("link.txt")).unwrap();
        std::os::unix::fs::symlink("target.txt", new.join("link.txt")).unwrap();

        merge_etc_files(&old, &cur, &new, &out).unwrap();

        // The symlink should be preserved
        let link_meta = fs::symlink_metadata(out.join("link.txt")).unwrap();
        assert!(
            link_meta.file_type().is_symlink(),
            "symlink should be preserved"
        );
        assert_eq!(
            fs::read_link(out.join("link.txt"))
                .unwrap()
                .to_string_lossy(),
            "target.txt",
            "unchanged symlink target should carry forward"
        );
    }

    #[test]
    fn merge_preserves_user_changed_symlink() {
        let dir = tempdir().unwrap();
        let old = dir.path().join("old");
        let cur = dir.path().join("cur");
        let new = dir.path().join("new");
        let out = dir.path().join("out");

        fs::create_dir_all(&old).unwrap();
        fs::create_dir_all(&cur).unwrap();
        fs::create_dir_all(&new).unwrap();

        // User changed the symlink target locally
        std::os::unix::fs::symlink("old-target", old.join("my.link")).unwrap();
        std::os::unix::fs::symlink("my-custom-target", cur.join("my.link")).unwrap();
        std::os::unix::fs::symlink("new-upstream-target", new.join("my.link")).unwrap();

        merge_etc_files(&old, &cur, &new, &out).unwrap();

        let link_target = fs::read_link(out.join("my.link")).unwrap();
        assert_eq!(
            link_target.to_string_lossy(),
            "my-custom-target",
            "user-changed symlink target should be kept"
        );
    }

    #[test]
    fn collect_relative_entries_includes_symlinks() {
        let dir = tempdir().unwrap();
        let root = dir.path().join("etc");
        fs::create_dir_all(&root).unwrap();
        fs::write(root.join("real.txt"), b"data").unwrap();
        std::os::unix::fs::symlink("real.txt", root.join("link.txt")).unwrap();

        let entries = collect_relative_entries(&root).unwrap();
        assert!(entries.contains_key("real.txt"), "should have real.txt");
        assert!(entries.contains_key("link.txt"), "should have link.txt");
        match entries.get("link.txt") {
            Some(DirEntry::Symlink(target)) => assert_eq!(target, "real.txt"),
            other => panic!("expected Symlink, got {other:?}"),
        }
    }

    #[test]
    fn merge_preserves_user_added_symlink() {
        let dir = tempdir().unwrap();
        let cur = dir.path().join("cur");
        let new = dir.path().join("new");
        let out = dir.path().join("out");

        fs::create_dir_all(&cur).unwrap();
        fs::create_dir_all(&new).unwrap();
        std::os::unix::fs::symlink("target-file", cur.join("custom.link")).unwrap();
        fs::write(cur.join("target-file"), b"data").unwrap();

        let old_empty = tempdir().unwrap();
        let result = merge_etc_files(old_empty.path(), &cur, &new, &out);
        assert!(result.is_ok(), "merge should succeed: {:?}", result.err());

        let link_target = fs::read_link(out.join("custom.link")).unwrap();
        assert_eq!(
            link_target.to_string_lossy(),
            "target-file",
            "user-added symlink should be preserved"
        );
    }

    #[test]
    fn merge_keeps_vendor_files_only_the_target_ships() {
        // The dakota:stable push of 2026-10-08: three /etc paths the source
        // never had, one of them a .wants symlink. Each must reach the
        // merged /etc whether or not the source carries a similarly named
        // unit of its own.
        let dir = tempdir().unwrap();
        let (old, cur, new, out) = (
            dir.path().join("old"),
            dir.path().join("cur"),
            dir.path().join("new"),
            dir.path().join("out"),
        );
        let wants = "systemd/system/timers.target.wants";
        for root in [&old, &cur, &new] {
            fs::create_dir_all(root.join(wants)).unwrap();
            fs::create_dir_all(root.join("security")).unwrap();
            fs::write(root.join("security/pwquality.conf"), b"x").unwrap();
        }
        let src_timer = "/usr/lib/systemd/system/bluefin-countme.timer";
        std::os::unix::fs::symlink(src_timer, cur.join(wants).join("bluefin-countme.timer"))
            .unwrap();
        let vendor_timer = "/usr/lib/systemd/system/projectbluefin-countme.timer";
        std::os::unix::fs::symlink(
            vendor_timer,
            new.join(wants).join("projectbluefin-countme.timer"),
        )
        .unwrap();
        fs::create_dir_all(new.join("ld.so.conf.d")).unwrap();
        fs::write(
            new.join("ld.so.conf.d/intel-vaapi-driver.conf"),
            b"/usr/lib64/x\n",
        )
        .unwrap();
        fs::create_dir_all(new.join("security/pwquality.conf.d")).unwrap();
        fs::write(
            new.join("security/pwquality.conf.d/10-pwquality.conf"),
            b"minlen = 8\n",
        )
        .unwrap();

        merge_etc_files(&old, &cur, &new, &out).unwrap();

        assert_eq!(
            fs::read_link(out.join(wants).join("projectbluefin-countme.timer")).unwrap(),
            Path::new(vendor_timer)
        );
        assert_eq!(
            fs::read_link(out.join(wants).join("bluefin-countme.timer")).unwrap(),
            Path::new(src_timer),
            "the source's own unit link is user state and is kept too"
        );
        assert!(out.join("ld.so.conf.d/intel-vaapi-driver.conf").is_file());
        assert!(
            out.join("security/pwquality.conf.d/10-pwquality.conf")
                .is_file()
        );
    }

    #[test]
    fn merge_etc_files_integration() {
        let dir = tempdir().unwrap();
        let old = dir.path().join("old");
        let cur = dir.path().join("cur");
        let new = dir.path().join("new");
        let out = dir.path().join("out");

        // Setup: file1 unchanged, file2 user-modified
        fs::create_dir_all(old.join("sub")).unwrap();
        fs::create_dir_all(cur.join("sub")).unwrap();
        fs::create_dir_all(new.join("sub")).unwrap();

        fs::write(old.join("unchanged.cfg"), b"orig").unwrap();
        fs::write(cur.join("unchanged.cfg"), b"orig").unwrap();
        fs::write(new.join("unchanged.cfg"), b"new-upstream").unwrap();

        fs::write(old.join("modified.cfg"), b"orig").unwrap();
        fs::write(cur.join("modified.cfg"), b"my-changes").unwrap();
        fs::write(new.join("modified.cfg"), b"new-upstream").unwrap();

        // sub/file3 is new upstream
        fs::write(new.join("sub/new-upstream.cfg"), b"brand-new").unwrap();

        // sub/file4 exists in source factory + live but not in target image.
        // old==cur (user didn't touch it) → composefs merge drops it.
        // This correctly removes source-specific system files like
        // sshd_config.d/40-redhat-crypto-policies.conf.
        fs::write(old.join("sub/removed.cfg"), b"stale").unwrap();
        fs::write(cur.join("sub/removed.cfg"), b"stale").unwrap();

        merge_etc_files(&old, &cur, &new, &out).unwrap();

        assert_eq!(
            fs::read_to_string(out.join("unchanged.cfg")).unwrap(),
            "new-upstream"
        );
        assert_eq!(
            fs::read_to_string(out.join("modified.cfg")).unwrap(),
            "my-changes"
        );
        assert_eq!(
            fs::read_to_string(out.join("sub/new-upstream.cfg")).unwrap(),
            "brand-new"
        );
        assert!(
            !out.join("sub/removed.cfg").exists(),
            "source-only system file with no user changes should be dropped"
        );
    }

    #[test]
    fn merge_keeps_user_created_unit_when_target_lacks_it() {
        // User-created file (only in cur, not in old or new). Must survive the
        // merge so that the sockets.target.wants symlink doesn't dangle post-pivot.
        // This matches the e2e-sshd.socket use case: injected into the live /etc
        // after OSTree install, not part of the OSTree factory default.
        let dir = tempdir().unwrap();
        let old = dir.path().join("old");
        let cur = dir.path().join("cur");
        let new = dir.path().join("new");
        let out = dir.path().join("out");
        for d in [&old, &cur, &new] {
            fs::create_dir_all(d.join("systemd/system")).unwrap();
        }
        let unit = "[Socket]\nListenStream=22\n";
        // Only in cur — user injected it into the live system.
        fs::write(cur.join("systemd/system/e2e-sshd.socket"), unit).unwrap();
        merge_etc_files(&old, &cur, &new, &out).unwrap();
        assert_eq!(
            fs::read_to_string(out.join("systemd/system/e2e-sshd.socket")).unwrap(),
            unit,
        );
    }

    // Config Drift Review (issue #15): diff_etc_factory_vs_live.

    #[test]
    fn drift_detects_added_file() {
        let factory = tempdir().unwrap();
        let live = tempdir().unwrap();
        fs::write(live.path().join("new.conf"), b"user-added").unwrap();
        let drift = diff_etc_factory_vs_live(factory.path(), live.path()).unwrap();
        assert_eq!(
            drift,
            vec![EtcDriftEntry {
                path: "new.conf".to_string(),
                kind: DriftKind::Added,
            }]
        );
    }

    #[test]
    fn drift_detects_removed_file() {
        let factory = tempdir().unwrap();
        let live = tempdir().unwrap();
        fs::write(factory.path().join("gone.conf"), b"factory-default").unwrap();
        let drift = diff_etc_factory_vs_live(factory.path(), live.path()).unwrap();
        assert_eq!(
            drift,
            vec![EtcDriftEntry {
                path: "gone.conf".to_string(),
                kind: DriftKind::Removed,
            }]
        );
    }

    #[test]
    fn drift_detects_modified_file() {
        let factory = tempdir().unwrap();
        let live = tempdir().unwrap();
        fs::write(factory.path().join("sshd_config"), b"factory").unwrap();
        fs::write(live.path().join("sshd_config"), b"user-edited").unwrap();
        let drift = diff_etc_factory_vs_live(factory.path(), live.path()).unwrap();
        assert_eq!(
            drift,
            vec![EtcDriftEntry {
                path: "sshd_config".to_string(),
                kind: DriftKind::Modified,
            }]
        );
    }

    #[test]
    fn drift_detects_modified_symlink_target() {
        let factory = tempdir().unwrap();
        let live = tempdir().unwrap();
        unix_fs::symlink(
            "/usr/lib/systemd/system/dbus-broker.service",
            factory.path().join("dbus.service"),
        )
        .unwrap();
        unix_fs::symlink(
            "/usr/lib/systemd/system/dbus.service",
            live.path().join("dbus.service"),
        )
        .unwrap();
        let drift = diff_etc_factory_vs_live(factory.path(), live.path()).unwrap();
        assert_eq!(
            drift,
            vec![EtcDriftEntry {
                path: "dbus.service".to_string(),
                kind: DriftKind::Modified,
            }]
        );
    }

    #[test]
    fn drift_detects_type_change() {
        let factory = tempdir().unwrap();
        let live = tempdir().unwrap();
        fs::write(factory.path().join("resolv.conf"), b"factory").unwrap();
        unix_fs::symlink(
            "/run/NetworkManager/resolv.conf",
            live.path().join("resolv.conf"),
        )
        .unwrap();
        let drift = diff_etc_factory_vs_live(factory.path(), live.path()).unwrap();
        assert_eq!(
            drift,
            vec![EtcDriftEntry {
                path: "resolv.conf".to_string(),
                kind: DriftKind::TypeChanged,
            }]
        );
    }

    #[test]
    fn drift_unchanged_file_produces_no_entry() {
        let factory = tempdir().unwrap();
        let live = tempdir().unwrap();
        fs::write(factory.path().join("same.conf"), b"identical").unwrap();
        fs::write(live.path().join("same.conf"), b"identical").unwrap();
        let drift = diff_etc_factory_vs_live(factory.path(), live.path()).unwrap();
        assert!(drift.is_empty());
    }

    #[test]
    fn drift_empty_both_sides() {
        let factory = tempdir().unwrap();
        let live = tempdir().unwrap();
        let drift = diff_etc_factory_vs_live(factory.path(), live.path()).unwrap();
        assert!(drift.is_empty());
    }

    #[test]
    fn drift_results_are_sorted_by_path() {
        let factory = tempdir().unwrap();
        let live = tempdir().unwrap();
        fs::write(live.path().join("zzz.conf"), b"a").unwrap();
        fs::write(live.path().join("aaa.conf"), b"b").unwrap();
        let drift = diff_etc_factory_vs_live(factory.path(), live.path()).unwrap();
        let paths: Vec<&str> = drift.iter().map(|e| e.path.as_str()).collect();
        assert_eq!(paths, vec!["aaa.conf", "zzz.conf"]);
    }

    // Config Drift Review manifest (issue #15): EtcDriftManifest.

    #[test]
    fn drift_manifest_json_round_trip() {
        let cases: Vec<(&str, EtcDriftManifest)> = vec![
            ("empty", EtcDriftManifest::default()),
            (
                "mixed",
                EtcDriftManifest {
                    decisions: HashMap::from([
                        ("sshd_config".to_string(), false),
                        ("motd".to_string(), true),
                    ]),
                },
            ),
        ];
        for (name, manifest) in cases {
            let json = manifest.to_json().unwrap();
            let parsed = EtcDriftManifest::parse(&json).unwrap();
            assert_eq!(parsed, manifest, "case {name}: round trip mismatch");
        }
    }

    #[test]
    fn drift_manifest_parse_rejects_malformed_json() {
        assert!(EtcDriftManifest::parse("not json").is_err());
    }

    #[test]
    fn drift_manifest_default_for_drift_keeps_everything_checked() {
        let drift = vec![
            EtcDriftEntry {
                path: "a.conf".to_string(),
                kind: DriftKind::Added,
            },
            EtcDriftEntry {
                path: "b.conf".to_string(),
                kind: DriftKind::Modified,
            },
            EtcDriftEntry {
                path: "c.conf".to_string(),
                kind: DriftKind::Removed,
            },
        ];
        let manifest = EtcDriftManifest::default_for_drift(&drift);
        for entry in &drift {
            assert_eq!(
                manifest.decisions.get(&entry.path),
                Some(&true),
                "{} should default to keep-current",
                entry.path
            );
        }
    }

    // Config Drift Review override wiring into the 3-way merge (issue #15).

    struct OverrideCase {
        name: &'static str,
        rel_path: &'static str,
        old: Option<&'static [u8]>,
        cur: Option<&'static [u8]>,
        new: Option<&'static [u8]>,
        decision: Option<bool>,
        expect_content: Option<&'static [u8]>,
        expect_sidecar: bool,
    }

    #[test]
    fn merge_honors_drift_review_overrides() {
        let cases = vec![
            OverrideCase {
                name: "override_take_default_replaces_user_change",
                rel_path: "sshd_config",
                old: Some(b"orig"),
                cur: Some(b"user-edit"),
                new: Some(b"target-default"),
                decision: Some(false),
                expect_content: Some(b"target-default"),
                expect_sidecar: true,
            },
            OverrideCase {
                name: "no_override_keeps_default_merge_behavior",
                rel_path: "other.conf",
                old: Some(b"orig"),
                cur: Some(b"user-edit"),
                new: Some(b"target-default"),
                decision: None,
                expect_content: Some(b"user-edit"),
                expect_sidecar: false,
            },
            OverrideCase {
                name: "override_keep_current_is_noop_when_user_modified",
                rel_path: "keep.conf",
                old: Some(b"orig"),
                cur: Some(b"user-edit"),
                new: Some(b"target-default"),
                decision: Some(true),
                expect_content: Some(b"user-edit"),
                expect_sidecar: false,
            },
            OverrideCase {
                name: "override_take_default_when_unchanged_writes_no_sidecar",
                rel_path: "unchanged.conf",
                old: Some(b"same"),
                cur: Some(b"same"),
                new: Some(b"target-default"),
                decision: Some(false),
                expect_content: Some(b"target-default"),
                expect_sidecar: false,
            },
            OverrideCase {
                name: "override_take_default_on_user_added_file_drops_it",
                rel_path: "user-added.conf",
                old: None,
                cur: Some(b"unit-file"),
                new: None,
                decision: Some(false),
                expect_content: None,
                expect_sidecar: true,
            },
            OverrideCase {
                name: "override_take_default_on_identity_db_is_ignored",
                rel_path: "passwd",
                old: Some(b"root:x:0:0::/root:/bin/bash\n"),
                cur: Some(
                    b"root:x:0:0::/root:/bin/bash\nuser1:x:1000:1000::/home/user1:/bin/bash\n",
                ),
                new: Some(b"root:x:0:0::/root:/bin/bash\n"),
                decision: Some(false),
                expect_content: Some(
                    b"root:x:0:0::/root:/bin/bash\nuser1:x:1000:1000::/home/user1:/bin/bash\n",
                ),
                expect_sidecar: false,
            },
        ];

        for case in cases {
            let old_dir = tempdir().unwrap();
            let cur_dir = tempdir().unwrap();
            let new_dir = tempdir().unwrap();
            let out_dir = tempdir().unwrap();

            if let Some(content) = case.old {
                fs::write(old_dir.path().join(case.rel_path), content).unwrap();
            }
            if let Some(content) = case.cur {
                fs::write(cur_dir.path().join(case.rel_path), content).unwrap();
            }
            if let Some(content) = case.new {
                fs::write(new_dir.path().join(case.rel_path), content).unwrap();
            }

            let manifest = case.decision.map(|decision| EtcDriftManifest {
                decisions: HashMap::from([(case.rel_path.to_string(), decision)]),
            });

            merge_etc_files_with_overrides(
                old_dir.path(),
                cur_dir.path(),
                new_dir.path(),
                out_dir.path(),
                manifest.as_ref(),
            )
            .unwrap_or_else(|e| panic!("case {}: merge failed: {e:#}", case.name));

            let out_path = out_dir.path().join(case.rel_path);
            match case.expect_content {
                Some(expected) => assert_eq!(
                    fs::read(&out_path).unwrap(),
                    expected,
                    "case {}: merged content mismatch",
                    case.name
                ),
                None => assert!(
                    !out_path.exists(),
                    "case {}: expected no output file, found one",
                    case.name
                ),
            }

            let sidecar = out_dir.path().join(format!("{}.rebase-old", case.rel_path));
            assert_eq!(
                sidecar.exists(),
                case.expect_sidecar,
                "case {}: .rebase-old sidecar presence mismatch",
                case.name
            );
            if case.expect_sidecar {
                assert_eq!(
                    fs::read(&sidecar).unwrap(),
                    case.cur.unwrap(),
                    "case {}: .rebase-old sidecar content mismatch",
                    case.name
                );
            }
        }
    }

    /// Cross-family identity precedence (bootc-migrate#256): the target's
    /// numbering wins for accounts both sides define, the source's extra
    /// accounts (every human user) are appended, and the password
    /// databases stay source-first so root keeps its password.
    #[test]
    fn identity_merge_policy_table() {
        let cur_passwd = "root:x:0:0::/root:/bin/bash\nwheel:x:10:10::/:/sbin/nologin\nrealuser:x:1000:1000::/var/home/realuser:/bin/bash\n";
        let new_passwd = "root:x:0:0::/root:/bin/bash\nwheel:x:997:997::/:/sbin/nologin\nchrony:x:499:499::/var/lib/chrony:/sbin/nologin\n";
        let cur_shadow = "root:$6$hash:19000:0:99999:7:::\nrealuser:$6$other:19000:0:99999:7:::\n";
        let new_shadow = "root:*:19000:0:99999:7:::\nchrony:!:19000::::::\n";
        let cases: &[(&str, &str, &str, IdentityMergePolicy, &str)] = &[
            (
                "passwd",
                cur_passwd,
                new_passwd,
                IdentityMergePolicy::SourceFirst,
                "root:x:0:0::/root:/bin/bash\nwheel:x:10:10::/:/sbin/nologin\nrealuser:x:1000:1000::/var/home/realuser:/bin/bash\nchrony:x:499:499::/var/lib/chrony:/sbin/nologin\n",
            ),
            (
                "passwd",
                cur_passwd,
                new_passwd,
                IdentityMergePolicy::TargetFirst,
                "root:x:0:0::/root:/bin/bash\nwheel:x:997:997::/:/sbin/nologin\nchrony:x:499:499::/var/lib/chrony:/sbin/nologin\nrealuser:x:1000:1000::/var/home/realuser:/bin/bash\n",
            ),
            // Passwords: source-first under both policies.
            (
                "shadow",
                cur_shadow,
                new_shadow,
                IdentityMergePolicy::TargetFirst,
                "root:$6$hash:19000:0:99999:7:::\nrealuser:$6$other:19000:0:99999:7:::\nchrony:!:19000::::::\n",
            ),
            (
                "gshadow",
                "root:::\nwheel:::realuser\n",
                "root:::\nwheel:::\nchrony:!::\n",
                IdentityMergePolicy::TargetFirst,
                "root:::\nwheel:::realuser\nchrony:!::\n",
            ),
            // machine-id is opaque under both.
            (
                "machine-id",
                "aaaa\n",
                "bbbb\n",
                IdentityMergePolicy::TargetFirst,
                "aaaa\n",
            ),
        ];
        for (path, cur, new, policy, want) in cases {
            let got = merge_identity_db(path, Some(cur.as_bytes()), Some(new.as_bytes()), *policy)
                .unwrap();
            assert_eq!(String::from_utf8(got).unwrap(), *want, "{path} {policy:?}");
        }
        // One side missing: the other is taken verbatim under either policy.
        for policy in [
            IdentityMergePolicy::SourceFirst,
            IdentityMergePolicy::TargetFirst,
        ] {
            assert_eq!(
                merge_identity_db("group", None, Some(b"g:x:1:\n"), policy).unwrap(),
                b"g:x:1:\n"
            );
            assert_eq!(
                merge_identity_db("group", Some(b"g:x:1:\n"), None, policy).unwrap(),
                b"g:x:1:\n"
            );
        }
    }

    /// `etc_path_states` must judge "user modified" exactly as the merge
    /// does, for every presence combination and both entry kinds.
    #[test]
    fn etc_path_states_table() {
        let old = tempdir().unwrap();
        let cur = tempdir().unwrap();
        let new = tempdir().unwrap();
        let w = |d: &tempfile::TempDir, p: &str, c: &str| {
            let full = d.path().join(p);
            fs::create_dir_all(full.parent().unwrap()).unwrap();
            fs::write(full, c).unwrap();
        };
        let l = |d: &tempfile::TempDir, p: &str, t: &str| {
            std::os::unix::fs::symlink(t, d.path().join(p)).unwrap();
        };
        w(&old, "same", "a");
        w(&cur, "same", "a");
        w(&new, "same", "b");
        w(&old, "edited", "a");
        w(&cur, "edited", "changed");
        w(&old, "deleted", "a");
        w(&new, "deleted", "a");
        w(&cur, "added/marker.conf", "x");
        w(&new, "target-only", "t");
        l(&old, "link", "a");
        l(&cur, "link", "a");
        l(&old, "relinked", "a");
        l(&cur, "relinked", "b");
        w(&old, "kind", "file");
        l(&cur, "kind", "elsewhere");

        let states = etc_path_states(old.path(), cur.path(), new.path()).unwrap();
        let by_path: HashMap<&str, &EtcPathState> =
            states.iter().map(|s| (s.path.as_str(), s)).collect();
        // (path, in_source, in_current, in_target, user_modified)
        let want = [
            ("same", true, true, true, false),
            ("edited", true, true, false, true),
            ("deleted", true, false, true, true),
            ("added/marker.conf", false, true, false, true),
            ("target-only", false, false, true, false),
            ("link", true, true, false, false),
            ("relinked", true, true, false, true),
            ("kind", true, true, false, true),
        ];
        assert_eq!(states.len(), want.len(), "{states:?}");
        for (p, s, c, t, m) in want {
            let st = by_path[p];
            assert_eq!(
                (
                    st.in_source_default,
                    st.in_current,
                    st.in_target_default,
                    st.user_modified
                ),
                (s, c, t, m),
                "{p}"
            );
        }
        // Sorted output, so plans and reports built on it are stable.
        let mut paths: Vec<&str> = states.iter().map(|s| s.path.as_str()).collect();
        let sorted = {
            let mut v = paths.clone();
            v.sort();
            v
        };
        assert_eq!(paths, sorted);
        paths.clear();
    }
}
