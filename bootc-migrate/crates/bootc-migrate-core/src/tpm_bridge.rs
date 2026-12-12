//! Keep TPM2 auto-unlock working across the switch to systemd-boot (#167 B4).
//!
//! A Bluefin LUKS root that unlocks with the TPM (`ujust
//! setup-luks-tpm-unlock`) has a TPM2 key slot bound to PCR 7. Shim measures
//! its own state into PCR 7 and systemd-boot does not, so after the
//! migration that slot no longer unseals and the first boot would ask for a
//! passphrase the user may not remember.
//!
//! The hand-over, so that no boot asks:
//! 1. During the migration, while the source still boots through shim and
//!    its slot unseals, add a temporary TPM2 slot bound to no PCRs
//!    (`systemd-cryptenroll --unlock-tpm2-device=auto --tpm2-pcrs=`). The
//!    first boot of the target unlocks with it.
//! 2. A one-shot unit on the target enrolls a new slot bound to PCR 7 as
//!    systemd-boot leaves it, unlocking with the temporary slot, and then
//!    wipes only the temporary slot. The source's slot stays, so a boot back
//!    to the source still unlocks. When a step fails, the unit keeps the
//!    temporary slot and its record and tries again on the next boot: the
//!    disk never loses its working unlock.
//!
//! The temporary slot unseals for any boot chain until the first boot of the
//! target replaces it. That is the window this trades for no prompt.

use anyhow::{Context, Result, anyhow, bail};
use std::collections::BTreeSet;
use std::os::unix::fs::PermissionsExt;
use std::path::Path;
use std::process::Command;

/// Under the target's `/etc`: one `<LUKS UUID> <temporary key slot>
/// [enrolled]` line per disk. `enrolled` records that the PCR 7 slot is
/// already added and only the wipe of the temporary slot is left, so a
/// retry never enrolls a second PCR 7 slot. The unit runs while the file
/// exists and removes it when every disk has its new slot.
pub const BRIDGE_STATE_REL: &str = "bootc-migrate/tpm-bridge";
/// Under the target's `/etc`: the script the unit runs.
pub const BRIDGE_SCRIPT_REL: &str = "bootc-migrate/tpm-reenroll.sh";
pub const BRIDGE_UNIT: &str = "bootc-migrate-tpm-reenroll.service";

/// The key slots of the `systemd-tpm2` tokens in `cryptsetup luksDump
/// --dump-json-metadata` output.
pub fn tpm2_keyslots(luks_json: &str) -> BTreeSet<String> {
    let Ok(value) = serde_json::from_str::<serde_json::Value>(luks_json) else {
        return BTreeSet::new();
    };
    let Some(tokens) = value.get("tokens").and_then(|t| t.as_object()) else {
        return BTreeSet::new();
    };
    tokens
        .values()
        .filter(|t| t.get("type").and_then(|v| v.as_str()) == Some("systemd-tpm2"))
        .flat_map(|t| {
            t.get("keyslots")
                .and_then(|k| k.as_array())
                .into_iter()
                .flatten()
                .filter_map(|s| s.as_str().map(str::to_string))
        })
        .collect()
}

/// Whether `slot` is the temporary, boot-chain-unbound key slot the
/// migration adds, per `luks_json`: the slot still exists in the LUKS
/// keyslot table, a `systemd-tpm2` token points at it, and that token has
/// an empty `tpm2-pcrs` list with no signed-PCR-policy or pcrlock fields.
/// A slot bound to PCRs, to a signed policy or to a pcrlock policy, one no
/// token names, or one that is gone is not ours to wipe.
pub fn is_unbound_tpm2_slot(luks_json: &str, slot: &str) -> bool {
    let Ok(value) = serde_json::from_str::<serde_json::Value>(luks_json) else {
        return false;
    };
    let exists = value
        .get("keyslots")
        .and_then(|k| k.as_object())
        .is_some_and(|slots| slots.contains_key(slot));
    let Some(tokens) = value.get("tokens").and_then(|t| t.as_object()) else {
        return false;
    };
    exists
        && tokens.values().any(|t| {
            t.get("type").and_then(|v| v.as_str()) == Some("systemd-tpm2")
                && t.get("keyslots")
                    .and_then(|k| k.as_array())
                    .is_some_and(|slots| slots.iter().any(|s| s.as_str() == Some(slot)))
                && t.get("tpm2-pcrs")
                    .and_then(|p| p.as_array())
                    .is_some_and(|pcrs| pcrs.is_empty())
                && !has_policy_binding(t)
        })
}

/// Whether a `systemd-tpm2` token binds its slot to boot state through a
/// field an empty `tpm2-pcrs` list does not show: a signed PCR policy
/// (`tpm2_pubkey`, `tpm2_pubkey_pcrs`, `tpm2_pubkey_ref`) or a pcrlock
/// policy (`tpm2_pcrlock`, `tpm2_pcrlock_nv`). systemd writes these names
/// with underscores; matching the families instead of a fixed list also
/// catches a field a later version adds. A field that is absent, `null`,
/// `false`, or empty does not bind the slot.
fn has_policy_binding(token: &serde_json::Value) -> bool {
    token.as_object().is_some_and(|fields| {
        fields.iter().any(|(key, value)| {
            let family = key.to_ascii_lowercase().replace('-', "_");
            (family.starts_with("tpm2_pubkey") || family.starts_with("tpm2_pcrlock"))
                && is_set_field(value)
        })
    })
}

fn is_set_field(value: &serde_json::Value) -> bool {
    match value {
        serde_json::Value::Null => false,
        serde_json::Value::Bool(set) => *set,
        serde_json::Value::String(text) => !text.is_empty(),
        serde_json::Value::Array(items) => !items.is_empty(),
        serde_json::Value::Object(fields) => !fields.is_empty(),
        serde_json::Value::Number(_) => true,
    }
}

/// The one key slot that `after` has and `before` does not.
pub fn new_tpm2_keyslot(before: &str, after: &str) -> Option<String> {
    let before = tpm2_keyslots(before);
    let added: Vec<String> = tpm2_keyslots(after)
        .into_iter()
        .filter(|s| !before.contains(s))
        .collect();
    match added.as_slice() {
        [one] => Some(one.clone()),
        _ => None,
    }
}

/// The script the one-shot unit runs on the target.
pub fn render_script() -> String {
    format!(
        r#"#!/bin/sh
# bootc-migrate: replace the temporary TPM2 key slot that the migration added
# with one bound to PCR 7 as this boot chain measures it (#167 B4).
state=/etc/{BRIDGE_STATE_REL}
[ -f "$state" ] || exit 0
left=$(mktemp)
while read -r uuid slot enrolled; do
    [ -n "$uuid" ] || continue
    dev=/dev/disk/by-uuid/$uuid
    if [ "$enrolled" != enrolled ]; then
        if ! systemd-cryptenroll --unlock-tpm2-device=auto --tpm2-device=auto --tpm2-pcrs=7 "$dev"; then
            echo "bootc-migrate: could not add a TPM2 key slot bound to PCR 7 on $dev; temporary slot $slot stays, and the next boot tries again" >&2
            echo "$uuid $slot" >> "$left"
            continue
        fi
        enrolled=enrolled
    fi
    if systemd-cryptenroll --wipe-slot="$slot" "$dev"; then
        echo "bootc-migrate: $dev unlocks with a TPM2 key slot bound to PCR 7; temporary slot $slot removed"
    else
        echo "bootc-migrate: could not remove the temporary TPM2 slot $slot on $dev; it stays, and the next boot retries the removal only" >&2
        echo "$uuid $slot $enrolled" >> "$left"
    fi
done < "$state"
if [ -s "$left" ]; then
    cat "$left" > "$state"
    rm -f "$left"
    exit 1
fi
rm -f "$left" "$state"
"#
    )
}

pub fn render_unit() -> String {
    format!(
        "[Unit]\n\
         Description=bootc-migrate: TPM2 disk unlock for the new boot chain\n\
         ConditionPathExists=/etc/{BRIDGE_STATE_REL}\n\
         After=cryptsetup.target local-fs.target\n\
         \n\
         [Service]\n\
         Type=oneshot\n\
         StandardOutput=journal+console\n\
         ExecStart=/bin/sh /etc/{BRIDGE_SCRIPT_REL}\n\
         \n\
         [Install]\n\
         WantedBy=multi-user.target\n"
    )
}

/// Write the state, the script and the enabled unit into `etc_dir`.
pub fn install(etc_dir: &Path, entries: &[(String, String)]) -> Result<()> {
    let dir = etc_dir.join("bootc-migrate");
    std::fs::create_dir_all(&dir)?;
    let state: String = entries
        .iter()
        .map(|(uuid, slot)| format!("{uuid} {slot}\n"))
        .collect();
    std::fs::write(etc_dir.join(BRIDGE_STATE_REL), state)?;
    let script = etc_dir.join(BRIDGE_SCRIPT_REL);
    std::fs::write(&script, render_script())?;
    std::fs::set_permissions(&script, std::fs::Permissions::from_mode(0o755))?;
    let units = etc_dir.join("systemd/system");
    let wants = units.join("multi-user.target.wants");
    std::fs::create_dir_all(&wants)?;
    std::fs::write(units.join(BRIDGE_UNIT), render_unit())?;
    let link = wants.join(BRIDGE_UNIT);
    if std::fs::symlink_metadata(&link).is_ok() {
        std::fs::remove_file(&link)?;
    }
    std::os::unix::fs::symlink(format!("../{BRIDGE_UNIT}"), &link)
        .with_context(|| format!("failed to enable {BRIDGE_UNIT}"))?;
    Ok(())
}

/// The LUKS metadata JSON of `dev` (`cryptsetup luksDump
/// --dump-json-metadata`). Shared with the rollback path, which must read
/// the same metadata the bridge used to add a slot.
pub fn luks_json(dev: &str) -> Result<String> {
    let out = Command::new("cryptsetup")
        .args(["luksDump", "--dump-json-metadata", dev])
        .output()
        .with_context(|| format!("running cryptsetup luksDump {dev}"))?;
    if !out.status.success() {
        bail!("cryptsetup luksDump {dev} failed");
    }
    Ok(String::from_utf8_lossy(&out.stdout).into_owned())
}

/// Add the temporary TPM2 slot on each device, appending the
/// `(LUKS UUID, slot)` of each to `entries` as it goes, so a later failure
/// can wipe the earlier ones.
fn add_temporary_slots(devices: &[String], entries: &mut Vec<(String, String)>) -> Result<()> {
    for dev in devices {
        let uuid = Command::new("cryptsetup")
            .args(["luksUUID", dev])
            .output()
            .ok()
            .filter(|o| o.status.success())
            .map(|o| String::from_utf8_lossy(&o.stdout).trim().to_string())
            .ok_or_else(|| anyhow!("cannot read the LUKS UUID of {dev}"))?;
        let before = luks_json(dev)?;
        let status = Command::new("systemd-cryptenroll")
            .args([
                "--unlock-tpm2-device=auto",
                "--tpm2-device=auto",
                "--tpm2-pcrs=",
                dev,
            ])
            .status()
            .context("running systemd-cryptenroll")?;
        if !status.success() {
            bail!("systemd-cryptenroll could not add a temporary TPM2 slot on {dev}");
        }
        let slot = new_tpm2_keyslot(&before, &luks_json(dev)?).ok_or_else(|| {
            anyhow!(
                "a temporary TPM2 slot was added on {dev} but its number cannot be \n\
                     identified; wipe it by hand (systemd-cryptenroll --wipe-slot=<n> {dev}) \n\
                     before continuing"
            )
        })?;
        println!(
            "[tpm] {dev}: temporary TPM2 key slot {slot} for the first boot of the new system"
        );
        entries.push((uuid, slot));
    }
    Ok(())
}

/// Add the temporary slots and arm the unit in the staged `etc_dir`. On a
/// failure, the slots already added are wiped again. If a wipe fails, the
/// error names the leftover slot and the command that removes it, so an
/// unbound slot is never left behind silently.
pub fn bridge_and_stage(etc_dir: &Path, devices: &[String]) -> Result<usize> {
    let mut entries: Vec<(String, String)> = Vec::new();
    let result =
        add_temporary_slots(devices, &mut entries).and_then(|()| install(etc_dir, &entries));
    if let Err(e) = result {
        let mut stuck = Vec::new();
        for (uuid, slot) in &entries {
            let dev = format!("/dev/disk/by-uuid/{uuid}");
            let ok = Command::new("systemd-cryptenroll")
                .args([format!("--wipe-slot={slot}"), dev.clone()])
                .status()
                .is_ok_and(|s| s.success());
            if !ok {
                stuck.push((uuid.clone(), slot.clone()));
            }
        }
        // #460: install() writes the state file before it enables the unit,
        // so a failure after the write leaves a state file naming slots this
        // cleanup already wiped. A later rollback would then read it and name
        // slot numbers that are gone — or worse, hold a different key. Keep
        // only the slots that are still on disk.
        let state = etc_dir.join(BRIDGE_STATE_REL);
        let left: String = stuck
            .iter()
            .map(|(uuid, slot)| format!("{uuid} {slot}\n"))
            .collect();
        let _ = if left.is_empty() {
            std::fs::remove_file(&state)
        } else {
            std::fs::write(&state, left)
        };
        if stuck.is_empty() {
            return Err(e);
        }
        let cmds: Vec<String> = stuck
            .iter()
            .map(|(uuid, slot)| {
                format!("systemd-cryptenroll --wipe-slot={slot} /dev/disk/by-uuid/{uuid}")
            })
            .collect();
        return Err(e.context(format!(
            "a temporary TPM2 slot with no PCR binding could not be removed; run: {}",
            cmds.join("; ")
        )));
    }
    Ok(entries.len())
}

#[cfg(test)]
mod tests {
    use super::*;

    const BEFORE: &str = r#"{"keyslots":{"0":{},"1":{}},"tokens":{"0":{"type":"systemd-tpm2","keyslots":["1"],"tpm2-pcrs":[7]}}}"#;
    const AFTER: &str = r#"{"keyslots":{"0":{},"1":{},"2":{}},"tokens":{"0":{"type":"systemd-tpm2","keyslots":["1"],"tpm2-pcrs":[7]},"1":{"type":"systemd-tpm2","keyslots":["2"],"tpm2-pcrs":[]}}}"#;

    /// `AFTER`, with `extra` fields added to the token that names the
    /// temporary slot 2.
    fn after_with(extra: &str) -> String {
        format!(
            r#"{{"keyslots":{{"0":{{}},"1":{{}},"2":{{}}}},"tokens":{{"0":{{"type":"systemd-tpm2","keyslots":["1"],"tpm2-pcrs":[7]}},"1":{{"type":"systemd-tpm2","keyslots":["2"],"tpm2-pcrs":[],{extra}}}}}}}"#
        )
    }

    #[test]
    fn finds_the_added_tpm2_slot() {
        assert_eq!(tpm2_keyslots(BEFORE), BTreeSet::from(["1".to_string()]));
        assert_eq!(new_tpm2_keyslot(BEFORE, AFTER), Some("2".to_string()));
        assert_eq!(new_tpm2_keyslot(AFTER, AFTER), None);
        assert_eq!(
            new_tpm2_keyslot("not json", AFTER),
            None,
            "two new slots are ambiguous"
        );
    }

    #[test]
    fn only_the_unbound_temporary_slot_is_wipeable() {
        // The migration's temporary slot: exists, a systemd-tpm2 token names
        // it, and that token has an empty tpm2-pcrs list.
        assert!(is_unbound_tpm2_slot(AFTER, "2"));
        // A slot bound to PCRs is not ours to wipe (the source's slot, or the
        // PCR 7 slot the first-boot unit enrolls).
        assert!(!is_unbound_tpm2_slot(AFTER, "1"));
        // A slot no token names.
        assert!(!is_unbound_tpm2_slot(AFTER, "0"));
        // A slot that is gone from the keyslot table.
        let gone = r#"{"keyslots":{"0":{}},"tokens":{"0":{"type":"systemd-tpm2","keyslots":["1"],"tpm2-pcrs":[]}}}"#;
        assert!(!is_unbound_tpm2_slot(gone, "1"));
        // #514: a signed PCR policy or a pcrlock policy also has an empty
        // tpm2-pcrs list, but it binds the slot to boot state, so the slot
        // is not ours to wipe.
        for extra in [
            r#""tpm2_pubkey":"cHVia2V5""#,
            r#""tpm2_pubkey_pcrs":[7]"#,
            r#""tpm2_pubkey_ref":"/etc/tpm2/pubkey.pem""#,
            r#""tpm2_pcrlock":true"#,
            r#""tpm2_pcrlock_nv":"cGl2""#,
            r#""tpm2-pubkey-pcrs":[7]"#,
        ] {
            assert!(
                !is_unbound_tpm2_slot(&after_with(extra), "2"),
                "{extra} binds the slot to boot state"
            );
        }
        // A policy field that is explicitly off, or empty, binds nothing.
        assert!(is_unbound_tpm2_slot(
            &after_with(r#""tpm2_pcrlock":false,"tpm2_pubkey_pcrs":[]"#),
            "2"
        ));
        // A token of another type does not count.
        let other = r#"{"keyslots":{"0":{},"1":{}},"tokens":{"0":{"type":" passphrase","keyslots":["1"],"tpm2-pcrs":[]}}}"#;
        assert!(!is_unbound_tpm2_slot(other, "1"));
        // Unparseable metadata is never wipeable.
        assert!(!is_unbound_tpm2_slot("not json", "1"));
    }

    #[test]
    fn the_unit_replaces_only_the_temporary_slot_and_retries_on_failure() {
        let script = render_script();
        assert!(script.contains("--tpm2-pcrs=7"));
        assert!(script.contains("--wipe-slot=\"$slot\""));
        assert!(
            !script.contains("--wipe-slot=tpm2"),
            "the source's slot stays"
        );
        assert!(
            script.contains("exit 1"),
            "a failure keeps the state for the next boot"
        );
        // The enroll and the wipe are separate steps: a retry that only has
        // the wipe left must not enroll another PCR 7 slot.
        assert!(script.contains("[ \"$enrolled\" != enrolled ]"));
        assert!(script.contains("echo \"$uuid $slot $enrolled\" >> \"$left\""));
        assert!(
            !script.contains("--tpm2-pcrs=7 \"$dev\" \\\\"),
            "the enroll is not chained into the wipe with &&"
        );
        let unit = render_unit();
        assert!(unit.contains(&format!("ConditionPathExists=/etc/{BRIDGE_STATE_REL}")));
    }

    #[test]
    fn install_writes_state_script_and_enabled_unit() {
        let dir = tempfile::tempdir().unwrap();
        let etc = dir.path();
        install(etc, &[("uuid-1".into(), "2".into())]).unwrap();
        assert_eq!(
            std::fs::read_to_string(etc.join(BRIDGE_STATE_REL)).unwrap(),
            "uuid-1 2\n"
        );
        assert!(etc.join(BRIDGE_SCRIPT_REL).is_file());
        assert_eq!(
            std::fs::read_link(
                etc.join("systemd/system/multi-user.target.wants")
                    .join(BRIDGE_UNIT)
            )
            .unwrap(),
            Path::new(&format!("../{BRIDGE_UNIT}"))
        );
    }
}
