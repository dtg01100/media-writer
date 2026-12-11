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

use anyhow::{Context, Result};
use serde_json::Value;
use sqlite::{Connection, State, Type};
use std::fs;
use std::os::unix::fs::MetadataExt;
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
    if system.is_dir() {
        out.push(ContainerStorage {
            graphroot: system,
            uid: 0,
        });
    }
    for (home, uid) in homes {
        let rel = home.strip_prefix("/").unwrap_or(home);
        let graphroot = root.join(rel).join(".local/share/containers/storage");
        if graphroot.is_dir() {
            out.push(ContainerStorage {
                graphroot,
                uid: *uid,
            });
        }
    }
    out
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
pub fn clear_storage(storage: &ContainerStorage, dry_run: bool) -> Result<StorageOutcome> {
    let mut outcome = StorageOutcome::default();
    for db in [
        storage.graphroot.join("db.sql"),
        storage.graphroot.join("libpod/db.sql"),
    ] {
        if db.is_file() {
            outcome.db_containers += clear_database(&db, dry_run)?;
        }
    }
    let bolt = storage.graphroot.join("libpod/bolt_state.db");
    if bolt.is_file() {
        outcome.bolt_db = Some(bolt);
    }
    let Ok(entries) = fs::read_dir(&storage.graphroot) else {
        return Ok(outcome);
    };
    for entry in entries.flatten() {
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
                    replace_keeping_owner(&path, new.as_bytes())?;
                }
            }
        }
    }
    Ok(outcome)
}

/// Clear the labels in a podman SQLite database; the number of containers
/// changed.
fn clear_database(db: &Path, dry_run: bool) -> Result<usize> {
    let owner = fs::metadata(db).with_context(|| format!("statting {}", db.display()))?;
    let conn = Connection::open(db).with_context(|| format!("opening {}", db.display()))?;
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
    // SQLite may leave -wal, -shm or -journal files that root now owns; the
    // user's podman must be able to open them.
    for suffix in ["-wal", "-shm", "-journal"] {
        let mut side = db.as_os_str().to_owned();
        side.push(suffix);
        let side = PathBuf::from(side);
        if side.exists() {
            rustix::fs::chown(
                &side,
                Some(rustix::fs::Uid::from_raw(owner.uid())),
                Some(rustix::fs::Gid::from_raw(owner.gid())),
            )
            .with_context(|| format!("chowning {}", side.display()))?;
        }
    }
    Ok(updates.len())
}

/// Write `bytes` over `path` atomically, with the old file's owner and mode.
fn replace_keeping_owner(path: &Path, bytes: &[u8]) -> Result<()> {
    let meta = fs::metadata(path).with_context(|| format!("statting {}", path.display()))?;
    let tmp = path.with_extension("json.bootc-migrate-tmp");
    fs::write(&tmp, bytes).with_context(|| format!("writing {}", tmp.display()))?;
    fs::set_permissions(&tmp, meta.permissions())?;
    rustix::fs::chown(
        &tmp,
        Some(rustix::fs::Uid::from_raw(meta.uid())),
        Some(rustix::fs::Gid::from_raw(meta.gid())),
    )
    .with_context(|| format!("chowning {}", tmp.display()))?;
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

        let storages = container_storages(root, &[(PathBuf::from("/var/home/u"), 1000)]);
        assert_eq!(storages.len(), 2, "{storages:?}");
        let user = &storages[1];
        assert_eq!(user.uid, 1000);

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
}
