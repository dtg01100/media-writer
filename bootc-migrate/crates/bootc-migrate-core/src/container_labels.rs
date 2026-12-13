//! Stale SELinux labels on carried podman containers (#167 D6).
//!
//! podman records an SELinux mount and process label for each container
//! when it creates it, and passes them as `context=` mount options when the
//! container starts. On a source with SELinux (Bluefin) every container has
//! them. A target with SELinux disabled (Dakota) cannot mount with them:
//! `podman start` fails with "failed to mount shm tmpfs …: invalid
//! argument", so every distrobox breaks after the migration, while a
//! container created on the target runs.
//!
//! The labels live in two places, and both are cleared:
//! - podman's database, `db.sql` (SQLite): `ContainerConfig.JSON` has
//!   `MountLabel` and `ProcessLabel`;
//! - containers/storage's `<driver>-containers/containers.json`: each
//!   record's `flags` has `MountLabel` and `ProcessLabel`;
//! - containers/storage's `<driver>-layers/layers.json` (and
//!   `volatile-layers.json`): each container's read-write layer has a
//!   `mountlabel`, which the overlay mount passes as `context=`.
//!
//! Only a host with SELinux disabled is changed; with SELinux enabled the
//! labels are right. The older BoltDB database (`bolt_state.db`) is reported,
//! not changed. The JSON edits are pure functions, table-tested apart from
//! the file and database I/O.
//!
//! The repair runs as root on the target, and every path in a user's storage
//! is writable by that user. So a storage root and each file in it must be a
//! real directory or regular file; a symbolic link is refused at every level.
//! The work on a user's storage then runs with the user's own file access
//! ([`as_owner`]): the kernel refuses what the user may not touch, a new file
//! belongs to the user without a `chown`, and a user cannot make root change
//! an inode outside their storage.

use anyhow::{Context, Result, anyhow, bail};
use serde_json::Value;
use sqlite::{Connection, State, Type};
use std::fs;
use std::io::Write;
use std::os::unix::fs::{MetadataExt, OpenOptionsExt};
use std::path::{Path, PathBuf};

const LABEL_KEYS: [&str; 2] = ["MountLabel", "ProcessLabel"];

/// Clears the labels in one storage JSON file: the new text and how many
/// records changed, or `None` when nothing changed.
type ClearFn = fn(&str) -> Option<(String, usize)>;

/// One podman container storage and who owns it.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ContainerStorage {
    /// The storage root (podman's `graphroot`).
    pub graphroot: PathBuf,
    /// Its owner: 0 for the system storage.
    pub uid: u32,
}

/// The system storage and each user's rootless storage that exists under
/// `root`. `homes` are the users' home directories as `/etc/passwd` names
/// them; they are looked up under `root`.
pub fn container_storages(root: &Path, homes: &[(PathBuf, u32)]) -> Vec<ContainerStorage> {
    let mut out = Vec::new();
    let system = root.join("var/lib/containers/storage");
    if is_real_dir(&system) {
        out.push(ContainerStorage {
            graphroot: system,
            uid: 0,
        });
    }
    for (home, uid) in homes {
        let rel = home.strip_prefix("/").unwrap_or(home);
        let mut graphroot = root.join(rel);
        let mut real = is_real_dir(&graphroot);
        for component in [".local", "share", "containers", "storage"] {
            if !real {
                break;
            }
            graphroot.push(component);
            real = is_real_dir(&graphroot);
        }
        if real {
            out.push(ContainerStorage {
                graphroot,
                uid: *uid,
            });
        }
    }
    out
}

/// True when `path` names a directory: unlike `Path::is_dir`, a symbolic
/// link to a directory is refused.
fn is_real_dir(path: &Path) -> bool {
    fs::symlink_metadata(path).is_ok_and(|m| m.file_type().is_dir())
}

/// True when `path` names a regular file: a symbolic link is refused.
fn is_real_file(path: &Path) -> bool {
    fs::symlink_metadata(path).is_ok_and(|m| m.file_type().is_file())
}

/// A `ContainerConfig.JSON` value with its labels cleared, or `None` when it
/// has none to clear (or is not JSON, which is left alone).
pub fn clear_config_labels(json: &str) -> Option<String> {
    let mut value: Value = serde_json::from_str(json).ok()?;
    let obj = value.as_object_mut()?;
    let mut changed = false;
    for key in LABEL_KEYS {
        if obj
            .get(key)
            .and_then(Value::as_str)
            .is_some_and(|label| !label.is_empty())
        {
            obj.remove(key);
            changed = true;
        }
    }
    changed.then(|| value.to_string())
}

/// A `containers.json` with the labels removed from every record's
/// `flags`, and how many records changed; `None` when nothing changed.
pub fn clear_storage_labels(json: &str) -> Option<(String, usize)> {
    let mut value: Value = serde_json::from_str(json).ok()?;
    let mut changed = 0;
    for record in value.as_array_mut()? {
        let Some(flags) = record.get_mut("flags").and_then(Value::as_object_mut) else {
            continue;
        };
        let before = flags.len();
        for key in LABEL_KEYS {
            flags.remove(key);
        }
        if flags.len() != before {
            changed += 1;
        }
    }
    (changed > 0).then(|| (value.to_string(), changed))
}

/// A `layers.json` with `mountlabel` removed from every record, and how many
/// records changed; `None` when nothing changed.
pub fn clear_layer_labels(json: &str) -> Option<(String, usize)> {
    let mut value: Value = serde_json::from_str(json).ok()?;
    let mut changed = 0;
    for record in value.as_array_mut()? {
        let Some(obj) = record.as_object_mut() else {
            continue;
        };
        if obj
            .get("mountlabel")
            .and_then(Value::as_str)
            .is_some_and(|label| !label.is_empty())
        {
            obj.remove("mountlabel");
            changed += 1;
        }
    }
    (changed > 0).then(|| (value.to_string(), changed))
}

/// What one storage needed and what was done.
#[derive(Debug, Default, Clone, PartialEq, Eq)]
pub struct StorageOutcome {
    /// Containers whose podman record had labels.
    pub db_containers: usize,
    /// Containers whose storage record had labels.
    pub storage_containers: usize,
    /// Layers whose storage record had a mount label.
    pub storage_layers: usize,
    /// A BoltDB database that was not changed.
    pub bolt_db: Option<PathBuf>,
}

impl StorageOutcome {
    pub fn changed(&self) -> bool {
        self.db_containers + self.storage_containers + self.storage_layers > 0
    }
}

/// Clear the labels in one storage. With `dry_run`, count only.
///
/// A user's storage is the user's to write, so any name in it can be a link
/// that the user put there. The work runs with the owner's file access
/// ([`as_owner`]): the kernel refuses what the owner may not touch, and a
/// file made here belongs to the owner without a `chown`.
pub fn clear_storage(storage: &ContainerStorage, dry_run: bool) -> Result<StorageOutcome> {
    as_owner(storage, || clear_storage_as_caller(storage, dry_run))
}

/// Run `work` with the file access of the storage's owner.
///
/// Root takes the owner's identity on a thread of its own. Linux keeps
/// credentials per thread and the thread ends with them, so nothing is
/// restored. Only the effective ids change: they decide file access and the
/// owner of new files, and the real uid stays root, so the owner cannot
/// signal the thread. Without root, only the caller's own storage is
/// accepted.
fn as_owner<T: Send>(
    storage: &ContainerStorage,
    work: impl FnOnce() -> Result<T> + Send,
) -> Result<T> {
    let me = rustix::process::geteuid();
    if storage.uid == me.as_raw() {
        return work();
    }
    if !me.is_root() {
        bail!(
            "{} belongs to uid {}: only root can change it",
            storage.graphroot.display(),
            storage.uid
        );
    }
    let dir = fs::metadata(&storage.graphroot)
        .with_context(|| format!("statting {}", storage.graphroot.display()))?;
    if dir.uid() != storage.uid {
        bail!(
            "{} does not belong to uid {}: left alone",
            storage.graphroot.display(),
            storage.uid
        );
    }
    let uid = rustix::fs::Uid::from_raw(storage.uid);
    // The group of a directory that the user owns is a group the user is in.
    let gid = rustix::fs::Gid::from_raw(dir.gid());
    std::thread::scope(|scope| {
        scope
            .spawn(move || {
                // The groups first: changing them needs the privilege that
                // the change of uid gives up.
                rustix::thread::set_thread_groups(&[])
                    .and_then(|()| {
                        rustix::thread::set_thread_res_gid(None::<rustix::fs::Gid>, gid, None)
                    })
                    .and_then(|()| {
                        rustix::thread::set_thread_res_uid(None::<rustix::fs::Uid>, uid, None)
                    })
                    .with_context(|| format!("taking the identity of uid {}", uid.as_raw()))?;
                work()
            })
            .join()
            .map_err(|_| anyhow!("the label pass on a user's storage panicked"))?
    })
}

fn clear_storage_as_caller(storage: &ContainerStorage, dry_run: bool) -> Result<StorageOutcome> {
    let mut outcome = StorageOutcome::default();
    // The graphroot is inside a user's home; a symlink could point root at
    // a directory that user does not own.
    if !is_real_dir(&storage.graphroot) {
        return Ok(outcome);
    }
    for db in [
        storage.graphroot.join("db.sql"),
        storage.graphroot.join("libpod/db.sql"),
    ] {
        if is_real_file(&db) {
            outcome.db_containers += clear_database(&db, dry_run)?;
        }
    }
    let bolt = storage.graphroot.join("libpod/bolt_state.db");
    if is_real_file(&bolt) {
        outcome.bolt_db = Some(bolt);
    }
    let Ok(entries) = fs::read_dir(&storage.graphroot) else {
        return Ok(outcome);
    };
    for entry in entries.flatten() {
        if !entry.file_type().is_ok_and(|t| t.is_dir()) {
            continue; // file_type() does not follow symlinks
        }
        let name = entry.file_name().to_string_lossy().into_owned();
        let (files, clear): (&[&str], ClearFn) = if name.ends_with("-containers") {
            (&["containers.json"], clear_storage_labels)
        } else if name.ends_with("-layers") {
            (&["layers.json", "volatile-layers.json"], clear_layer_labels)
        } else {
            continue;
        };
        for file in files {
            let path = entry.path().join(file);
            // A user can replace the file with a symlink to any path. Only a
            // regular file is read and replaced.
            if !is_real_file(&path) {
                continue;
            }
            let Ok(text) = fs::read_to_string(&path) else {
                continue;
            };
            if let Some((new, count)) = clear(&text) {
                if name.ends_with("-layers") {
                    outcome.storage_layers += count;
                } else {
                    outcome.storage_containers += count;
                }
                if !dry_run {
                    replace_keeping_mode(&path, new.as_bytes())?;
                }
            }
        }
    }
    Ok(outcome)
}

/// Clear the labels in a podman SQLite database; the number of containers
/// changed. SQLite makes its -wal, -shm and -journal files as the caller,
/// which [`as_owner`] makes the storage's owner.
fn clear_database(db: &Path, dry_run: bool) -> Result<usize> {
    let owner = fs::symlink_metadata(db).with_context(|| format!("statting {}", db.display()))?;
    anyhow::ensure!(
        owner.file_type().is_file(),
        "{} is not a regular file",
        db.display()
    );
    let conn = Connection::open(db).with_context(|| format!("opening {}", db.display()))?;
    // A user could swap the database for a symlink between the stat and the
    // open. Refuse a file that is not the one that was checked.
    let opened = fs::metadata(db).with_context(|| format!("statting {}", db.display()))?;
    anyhow::ensure!(
        (opened.dev(), opened.ino()) == (owner.dev(), owner.ino()),
        "{} changed while it was being opened",
        db.display()
    );
    // podman (Go database/sql) stores the JSON as a BLOB; older rows or
    // other writers may use TEXT. Read either, and write back the same type.
    let rows: Vec<(String, String, bool)> = {
        let mut stmt = conn
            .prepare("SELECT ID, JSON FROM ContainerConfig")
            .with_context(|| format!("reading ContainerConfig in {}", db.display()))?;
        let mut rows = Vec::new();
        while stmt.next()? == State::Row {
            let id: String = stmt.read(0)?;
            let (json, blob) = match stmt.column_type(1)? {
                Type::String => (stmt.read::<String, _>(1)?, false),
                Type::Binary => (
                    String::from_utf8_lossy(&stmt.read::<Vec<u8>, _>(1)?).into_owned(),
                    true,
                ),
                _ => (String::new(), false),
            };
            rows.push((id, json, blob));
        }
        rows
    };
    let updates: Vec<(String, String, bool)> = rows
        .into_iter()
        .filter_map(|(id, json, blob)| clear_config_labels(&json).map(|new| (id, new, blob)))
        .collect();
    if !dry_run && !updates.is_empty() {
        conn.execute("BEGIN IMMEDIATE")?;
        let mut update = conn
            .prepare("UPDATE ContainerConfig SET JSON = ?1 WHERE ID = ?2")
            .with_context(|| format!("updating ContainerConfig in {}", db.display()))?;
        for (id, json, blob) in &updates {
            if *blob {
                update.bind((1, json.as_bytes()))?;
            } else {
                update.bind((1, json.as_str()))?;
            }
            update.bind((2, id.as_str()))?;
            update.next()?;
            update.reset()?;
        }
        drop(update);
        conn.execute("COMMIT")?;
    }
    drop(conn);
    Ok(updates.len())
}

/// Write `bytes` over `path` atomically, with the old file's mode. The new
/// file belongs to the caller, which [`as_owner`] makes the storage's owner.
/// A name that waits at the temporary path is removed, not written through:
/// `create_new` does not follow a link.
fn replace_keeping_mode(path: &Path, bytes: &[u8]) -> Result<()> {
    let meta =
        fs::symlink_metadata(path).with_context(|| format!("statting {}", path.display()))?;
    anyhow::ensure!(
        meta.file_type().is_file(),
        "{} is not a regular file",
        path.display()
    );
    let tmp = path.with_extension("json.bootc-migrate-tmp");
    // Unlinks a planted symlink, never its target. O_EXCL then refuses a new
    // one, and the new file's mode is set on the open descriptor.
    match fs::remove_file(&tmp) {
        Ok(()) => {}
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {}
        Err(e) => return Err(e).with_context(|| format!("removing {}", tmp.display())),
    }
    let mut file = fs::OpenOptions::new()
        .write(true)
        .create_new(true)
        .custom_flags(rustix::fs::OFlags::NOFOLLOW.bits() as i32)
        .mode(0o600)
        .open(&tmp)
        .with_context(|| format!("creating {}", tmp.display()))?;
    file.write_all(bytes)
        .with_context(|| format!("writing {}", tmp.display()))?;
    file.set_permissions(meta.permissions())?;
    drop(file);
    fs::rename(&tmp, path).with_context(|| format!("replacing {}", path.display()))?;
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn config_labels_are_cleared_and_everything_else_kept() {
        let cases: [(&str, &str, bool); 4] = [
            (
                "labelled",
                r#"{"ID":"a","MountLabel":"system_u:object_r:container_file_t:s0:c1,c2","ProcessLabel":"system_u:system_r:container_t:s0:c1,c2","Name":"box"}"#,
                true,
            ),
            ("no labels", r#"{"ID":"a","Name":"box"}"#, false),
            (
                "empty labels",
                r#"{"ID":"a","MountLabel":"","ProcessLabel":""}"#,
                false,
            ),
            ("not JSON", "not json", false),
        ];
        for (name, json, changed) in cases {
            let out = clear_config_labels(json);
            assert_eq!(out.is_some(), changed, "{name}");
            if let Some(out) = out {
                let v: Value = serde_json::from_str(&out).unwrap();
                assert!(v.get("MountLabel").is_none(), "{name}");
                assert!(v.get("ProcessLabel").is_none(), "{name}");
                assert_eq!(v["Name"], "box", "{name}");
            }
        }
    }

    #[test]
    fn storage_labels_are_removed_from_each_record() {
        let json = r#"[
            {"id":"a","flags":{"MountLabel":"m","ProcessLabel":"p","other":1}},
            {"id":"b","flags":{"other":2}},
            {"id":"c"}
        ]"#;
        let (out, count) = clear_storage_labels(json).unwrap();
        assert_eq!(count, 1);
        let v: Value = serde_json::from_str(&out).unwrap();
        assert_eq!(v[0]["flags"], serde_json::json!({"other": 1}));
        assert_eq!(v[1]["flags"], serde_json::json!({"other": 2}));
        assert!(clear_storage_labels(r#"[{"id":"b","flags":{}}]"#).is_none());
        assert!(clear_storage_labels("{}").is_none());
    }

    #[test]
    fn layer_mount_labels_are_removed() {
        let json = r#"[{"id":"rw","mountlabel":"system_u:object_r:container_file_t:s0:c1,c2","parent":"x"},{"id":"ro"}]"#;
        let (out, count) = clear_layer_labels(json).unwrap();
        assert_eq!(count, 1);
        let v: Value = serde_json::from_str(&out).unwrap();
        assert!(v[0].get("mountlabel").is_none());
        assert_eq!(v[0]["parent"], "x");
        assert!(clear_layer_labels(r#"[{"id":"ro"}]"#).is_none());
    }

    #[test]
    fn clears_a_real_database_and_storage_file_in_place() {
        let dir = tempfile::tempdir().unwrap();
        let root = dir.path();
        let graphroot = root.join("var/home/u/.local/share/containers/storage");
        fs::create_dir_all(graphroot.join("overlay-containers")).unwrap();
        fs::create_dir_all(graphroot.join("overlay-layers")).unwrap();
        fs::write(
            graphroot.join("overlay-layers/layers.json"),
            r#"[{"id":"rw","mountlabel":"m"},{"id":"ro"}]"#,
        )
        .unwrap();
        fs::create_dir_all(root.join("var/lib/containers/storage")).unwrap();
        let conn = Connection::open(graphroot.join("db.sql")).unwrap();
        conn.execute(
            "CREATE TABLE ContainerConfig(ID TEXT PRIMARY KEY, Name TEXT, PodID TEXT, JSON TEXT NOT NULL)",
        )
        .unwrap();
        conn.execute(
            r#"INSERT INTO ContainerConfig VALUES ('a','box',NULL,'{"ID":"a","MountLabel":"m","ProcessLabel":"p"}')"#,
        )
        .unwrap();
        conn.execute(r#"INSERT INTO ContainerConfig VALUES ('b','new',NULL,'{"ID":"b"}')"#)
            .unwrap();
        // podman writes the JSON as a BLOB.
        let mut insert = conn
            .prepare("INSERT INTO ContainerConfig VALUES ('c','blob',NULL,?1)")
            .unwrap();
        insert
            .bind((
                1,
                br#"{"ID":"c","MountLabel":"m","ProcessLabel":"p"}"#.as_slice(),
            ))
            .unwrap();
        assert_eq!(insert.next().unwrap(), State::Done);
        drop(insert);
        drop(conn);
        fs::write(
            graphroot.join("overlay-containers/containers.json"),
            r#"[{"id":"a","flags":{"MountLabel":"m","ProcessLabel":"p"}}]"#,
        )
        .unwrap();

        // The storage is this user's: the files above are.
        let me = rustix::process::geteuid().as_raw();
        let storages = container_storages(root, &[(PathBuf::from("/var/home/u"), me)]);
        assert_eq!(storages.len(), 2, "{storages:?}");
        let user = &storages[1];
        assert_eq!(user.uid, me);

        let dry = clear_storage(user, true).unwrap();
        assert_eq!((dry.db_containers, dry.storage_containers), (2, 1));
        let done = clear_storage(user, false).unwrap();
        assert_eq!((done.db_containers, done.storage_containers), (2, 1));
        let again = clear_storage(user, false).unwrap();
        assert!(!again.changed(), "a second pass changes nothing");

        let conn = Connection::open(graphroot.join("db.sql")).unwrap();
        let mut query = conn
            .prepare("SELECT JSON FROM ContainerConfig WHERE ID='a'")
            .unwrap();
        assert_eq!(query.next().unwrap(), State::Row);
        let json: String = query.read(0).unwrap();
        assert!(!json.contains("MountLabel"), "{json}");
        drop(query);
        let mut query = conn
            .prepare("SELECT typeof(JSON), JSON FROM ContainerConfig WHERE ID='c'")
            .unwrap();
        assert_eq!(query.next().unwrap(), State::Row);
        let kind: String = query.read(0).unwrap();
        let blob: Vec<u8> = query.read(1).unwrap();
        assert_eq!(kind, "blob", "the BLOB row stays a BLOB");
        assert!(!String::from_utf8(blob).unwrap().contains("MountLabel"));
        drop(query);
        drop(conn);
        assert_eq!(done.storage_layers, 1);
        let layers = fs::read_to_string(graphroot.join("overlay-layers/layers.json")).unwrap();
        assert!(!layers.contains("mountlabel"), "{layers}");
        let storage =
            fs::read_to_string(graphroot.join("overlay-containers/containers.json")).unwrap();
        assert!(!storage.contains("MountLabel"), "{storage}");
    }

    #[test]
    fn symlinked_storage_roots_are_refused() {
        let dir = tempfile::tempdir().unwrap();
        let root = dir.path();
        let outside = root.join("outside");
        fs::create_dir_all(outside.join("overlay-containers")).unwrap();
        fs::write(
            outside.join("overlay-containers/containers.json"),
            r#"[{"id":"a","flags":{"MountLabel":"m"}}]"#,
        )
        .unwrap();
        let home = root.join("var/home/u");
        fs::create_dir_all(home.join(".local/share/containers")).unwrap();
        std::os::unix::fs::symlink(&outside, home.join(".local/share/containers/storage")).unwrap();
        let me = rustix::process::geteuid().as_raw();
        assert!(
            container_storages(root, &[(PathBuf::from("/var/home/u"), me)]).is_empty(),
            "a symlinked storage root is not a storage"
        );

        // A caller that hands over the symlink anyway changes nothing.
        let storage = ContainerStorage {
            graphroot: home.join(".local/share/containers/storage"),
            uid: me,
        };
        let outcome = clear_storage(&storage, false).unwrap();
        assert!(!outcome.changed(), "{outcome:?}");
        assert!(
            fs::read_to_string(outside.join("overlay-containers/containers.json"))
                .unwrap()
                .contains("MountLabel")
        );
    }

    #[test]
    fn symlinked_files_inside_a_storage_are_refused() {
        let dir = tempfile::tempdir().unwrap();
        let graphroot = dir.path().join("storage");
        fs::create_dir_all(graphroot.join("overlay-containers")).unwrap();
        fs::create_dir_all(graphroot.join("overlay-layers")).unwrap();
        let outside = dir.path().join("outside");
        fs::create_dir_all(outside.join("overlay-containers")).unwrap();
        fs::write(
            outside.join("overlay-containers/containers.json"),
            r#"[{"id":"a","flags":{"MountLabel":"m"}}]"#,
        )
        .unwrap();
        let victim = dir.path().join("victim.json");
        fs::write(&victim, r#"[{"id":"a","flags":{"MountLabel":"m"}}]"#).unwrap();
        std::os::unix::fs::symlink(
            &victim,
            graphroot.join("overlay-containers/containers.json"),
        )
        .unwrap();
        std::os::unix::fs::symlink(&victim, graphroot.join("overlay-layers/layers.json")).unwrap();
        std::os::unix::fs::symlink(&victim, graphroot.join("db.sql")).unwrap();
        std::os::unix::fs::symlink(&outside, graphroot.join("btrfs-containers")).unwrap();

        let storage = ContainerStorage {
            graphroot,
            uid: rustix::process::geteuid().as_raw(),
        };
        let outcome = clear_storage(&storage, false).unwrap();
        assert!(!outcome.changed(), "{outcome:?}");
        assert!(
            fs::read_to_string(&victim).unwrap().contains("MountLabel"),
            "a symlinked file is not changed through its link"
        );
    }

    #[test]
    fn replacing_a_file_does_not_follow_a_planted_temp_symlink() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join("layers.json");
        fs::write(&path, "old").unwrap();
        let victim = dir.path().join("victim");
        fs::write(&victim, "secret").unwrap();
        std::os::unix::fs::symlink(&victim, path.with_extension("json.bootc-migrate-tmp")).unwrap();
        replace_keeping_mode(&path, b"new").unwrap();
        assert_eq!(fs::read_to_string(&path).unwrap(), "new");
        assert_eq!(fs::read_to_string(&victim).unwrap(), "secret");

        // A symlink at the file itself is refused, not rewritten through it.
        let link = dir.path().join("link.json");
        std::os::unix::fs::symlink(&victim, &link).unwrap();
        assert!(replace_keeping_mode(&link, b"new").is_err());
        assert_eq!(fs::read_to_string(&victim).unwrap(), "secret");
    }

    /// A storage with one labelled record in `containers.json`.
    fn labelled_storage(root: &Path, uid: u32) -> (ContainerStorage, PathBuf) {
        let graphroot = root.join("storage");
        fs::create_dir_all(graphroot.join("overlay-containers")).unwrap();
        let json = graphroot.join("overlay-containers/containers.json");
        fs::write(&json, r#"[{"id":"a","flags":{"MountLabel":"m"}}]"#).unwrap();
        (ContainerStorage { graphroot, uid }, json)
    }

    #[test]
    fn a_link_at_the_temporary_name_is_not_written_through() {
        let dir = tempfile::tempdir().unwrap();
        let me = rustix::process::geteuid().as_raw();
        let (storage, json) = labelled_storage(dir.path(), me);
        let elsewhere = dir.path().join("elsewhere");
        fs::write(&elsewhere, "keep").unwrap();
        let tmp = json.with_extension("json.bootc-migrate-tmp");
        std::os::unix::fs::symlink(&elsewhere, &tmp).unwrap();

        let done = clear_storage(&storage, false).unwrap();

        assert_eq!(done.storage_containers, 1);
        assert_eq!(fs::read_to_string(&elsewhere).unwrap(), "keep");
        assert!(!fs::read_to_string(&json).unwrap().contains("MountLabel"));
        assert!(fs::symlink_metadata(&json).unwrap().is_file());
        assert!(fs::symlink_metadata(&tmp).is_err(), "the link is gone");
    }

    #[test]
    fn the_storage_of_another_user_is_not_changed_without_root() {
        let me = rustix::process::geteuid();
        if me.is_root() {
            // Root takes the other user's identity; that needs a second
            // account and runs in the E2E, not here.
            return;
        }
        let dir = tempfile::tempdir().unwrap();
        let (storage, json) = labelled_storage(dir.path(), me.as_raw() + 1);

        let err = clear_storage(&storage, false).unwrap_err();

        assert!(err.to_string().contains("only root"), "{err:#}");
        assert!(fs::read_to_string(&json).unwrap().contains("MountLabel"));
    }
}
