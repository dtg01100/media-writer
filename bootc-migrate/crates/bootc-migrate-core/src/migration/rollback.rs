//! Subcommand & library helper to automate return to the original OSTree deployment (issue #26).
//!
//! Re-orders UEFI `BootOrder` so the OSTree shim/GRUB boot entry takes priority over systemd-boot.
//! Does not delete the composefs deployment — just changes the default boot entry.

use super::shim_chain;
use anyhow::{Context, Result, bail};
use std::path::Path;
use std::process::Command;

/// Where the migrated system keeps its own copy of the migration binary
/// for `rollback`: `bootc-migrate`, or `bootc-rebase` when that ran the
/// migration (both have `rollback`). The target image ships neither, and
/// the copy the user ran is wherever they ran it from (or, on a read-only
/// `/usr`, gone), so Phase 4 puts one here, in the `/var` the new system
/// mounts.
pub const ROLLBACK_BIN_DIR: &str = "/var/lib/bootc-migrate/bin";

/// `<ROLLBACK_BIN_DIR>/<file name of binary>`.
pub fn rollback_binary_for(binary: &Path) -> std::path::PathBuf {
    let name = binary
        .file_name()
        .unwrap_or_else(|| std::ffi::OsStr::new("bootc-migrate"));
    Path::new(ROLLBACK_BIN_DIR).join(name)
}

/// Copy `binary` to `dest` (the staged [`rollback_binary_for`]) through a
/// temporary file and a rename, mode 0755. Copying a file onto itself is a
/// no-op.
pub fn stage_rollback_binary(binary: &Path, dest: &Path) -> Result<()> {
    use std::os::unix::fs::PermissionsExt;
    if std::fs::canonicalize(binary).ok() == std::fs::canonicalize(dest).ok() && dest.exists() {
        return Ok(());
    }
    let dir = dest
        .parent()
        .with_context(|| format!("{} has no parent directory", dest.display()))?;
    std::fs::create_dir_all(dir).with_context(|| format!("failed to create {}", dir.display()))?;
    let tmp = dir.join(".bootc-migrate.tmp");
    std::fs::copy(binary, &tmp)
        .with_context(|| format!("failed to copy {} to {}", binary.display(), tmp.display()))?;
    std::fs::set_permissions(&tmp, std::fs::Permissions::from_mode(0o755))
        .with_context(|| format!("failed to make {} executable", tmp.display()))?;
    std::fs::rename(&tmp, dest)
        .with_context(|| format!("failed to move {} to {}", tmp.display(), dest.display()))?;
    Ok(())
}

/// Check prerequisites for rolling back to OSTree.
pub fn verify_rollback_prerequisites() -> Result<()> {
    // 1. UEFI firmware check
    if !Path::new("/sys/firmware/efi").exists() {
        bail!("rollback requires UEFI firmware.");
    }

    // 2. Commit check: /sysroot/ostree (or /ostree) must exist
    if !Path::new("/sysroot/ostree").exists() && !Path::new("/ostree").exists() {
        bail!(
            "/sysroot/ostree not found — commit has already removed the OSTree deployment. \
             Rollback is not possible after commit."
        );
    }

    // 3. Booted state check: must currently be booted into composefs deployment
    let cmdline = std::fs::read_to_string("/proc/cmdline").unwrap_or_default();
    if !crate::composefs_karg::present(&cmdline) {
        bail!("already booted on OSTree — nothing to rollback.");
    }

    // 4. OSTree BLS entry check: /boot/loader/entries/ostree-*.conf must exist
    let bls_dir = Path::new("/boot/loader/entries");
    let has_ostree_bls = if bls_dir.is_dir() {
        std::fs::read_dir(bls_dir)
            .ok()
            .map(|entries| {
                entries.flatten().any(|e| {
                    let name = e.file_name().to_string_lossy().into_owned();
                    name.starts_with("ostree-") && name.ends_with(".conf")
                })
            })
            .unwrap_or(false)
    } else {
        false
    };

    if !has_ostree_bls {
        bail!("No OSTree BLS entry found under /boot/loader/entries/ostree-*.conf.");
    }

    Ok(())
}

/// Substrings that identify the pre-migration OSTree/GRUB boot entry — the
/// rollback escape hatch this module exists to restore. Matched
/// case-insensitively against an entry's label and its loader path.
///
/// Shared with [`crate::boot_cleanup`], which must never let a boot-entry
/// cleanup delete the very entry `run_rollback` would re-order back to the
/// front; both therefore have to agree on what "the rollback entry" is.
pub const OSTREE_ROLLBACK_MARKERS: &[&str] = &["fedora", "shim", "efi\\fedora", "grub"];

/// Whether an entry's label (and loader path, when it has one) identifies
/// it as the OSTree/GRUB rollback entry.
pub fn is_ostree_rollback_entry(label: &str, loader_path: Option<&str>) -> bool {
    let haystack = match loader_path {
        Some(p) => format!("{label} {p}"),
        None => label.to_string(),
    }
    .to_ascii_lowercase();
    OSTREE_ROLLBACK_MARKERS.iter().any(|m| haystack.contains(m))
}

/// Parse output of `efibootmgr` or `efibootmgr -v` to locate the OSTree/Fedora boot entry ID.
/// Searches for lines starting with `BootXXXX` matching any of
/// [`OSTREE_ROLLBACK_MARKERS`].
pub fn parse_ostree_boot_entry_id(efibootmgr_output: &str) -> Option<String> {
    for line in efibootmgr_output.lines() {
        let line_trim = line.trim();
        if let Some(rest) = line_trim.strip_prefix("Boot")
            && rest.len() >= 4
            && rest[..4].chars().all(|c| c.is_ascii_hexdigit())
        {
            let id = &rest[..4];
            let line_lower = line_trim[8..].to_ascii_lowercase();
            // The target's own shim (#167 C2) names "shim" too, and is not
            // the way back.
            let target_shim = super::shim_chain::SHIM_LAYOUTS
                .iter()
                .any(|layout| line_lower.contains(&format!("\\efi\\{}\\", layout.esp_dir)));
            if !target_shim
                && OSTREE_ROLLBACK_MARKERS
                    .iter()
                    .any(|m| line_lower.contains(m))
            {
                return Some(id.to_string());
            }
        }
    }
    None
}

/// Parse current `BootOrder: XXXX,YYYY,...` line from `efibootmgr` output.
pub fn parse_boot_order(efibootmgr_output: &str) -> Option<String> {
    parse_nvram_scalar(efibootmgr_output, "BootOrder:")
}

/// Parse the `BootCurrent: XXXX` line from `efibootmgr` output — the entry
/// the running system actually booted from, which no cleanup may delete.
pub fn parse_boot_current(efibootmgr_output: &str) -> Option<String> {
    parse_nvram_scalar(efibootmgr_output, "BootCurrent:")
}

fn parse_nvram_scalar(efibootmgr_output: &str, key: &str) -> Option<String> {
    for line in efibootmgr_output.lines() {
        let line_trim = line.trim();
        if let Some(value) = line_trim.strip_prefix(key) {
            return Some(value.trim().to_string());
        }
    }
    None
}

/// Build new `BootOrder` putting `target_id` first.
pub fn build_new_boot_order(current_order: &str, target_id: &str) -> String {
    let mut ids: Vec<String> = vec![target_id.to_string()];
    for id in current_order.split(',') {
        let id_trim = id.trim();
        if !id_trim.is_empty() && !id_trim.eq_ignore_ascii_case(target_id) {
            ids.push(id_trim.to_string());
        }
    }
    ids.join(",")
}

/// The note for a target whose signing key is still in the MOK list after a
/// rollback (#474). Removing the key needs a MokManager confirmation on the
/// next start, and the user may come back to the target later, so rollback
/// tells them how instead of removing it.
///
/// `test_key_output` is what `mokutil --ignore-keyring --test-key` said;
/// `None` means the key file is absent or mokutil is missing, and then there
/// is nothing to say and nothing to fail the rollback over. Its exit codes
/// differ between versions, so its message decides, not its status.
pub fn mok_rollback_note(
    layout: &shim_chain::ShimLayout,
    key_present: bool,
    test_key_output: Option<&str>,
) -> Option<String> {
    if !key_present {
        return None;
    }
    if !test_key_output.is_some_and(shim_chain::test_key_says_enrolled) {
        return None;
    }
    let cert = layout.image_file(layout.cert);
    Some(format!(
        "Secure Boot: {}'s signing key is still in the MOK list, so shim on this \
         computer still trusts software signed by {}. To remove it, run `sudo mokutil \
         --delete {}` before you reboot. The next start then shows the blue MokManager \
         screen once: choose \"Delete MOK\" and confirm.",
        layout.label,
        layout.label,
        cert.display()
    ))
}

/// Print [`mok_rollback_note`] for each layout whose key is still enrolled.
/// A missing mokutil or an absent key prints nothing.
fn print_mok_rollback_notes() {
    for layout in shim_chain::SHIM_LAYOUTS {
        let cert = layout.image_file(layout.cert);
        let key_present = cert.exists();
        let test_key_output = if key_present {
            Command::new("mokutil")
                .args(["--ignore-keyring", "--test-key"])
                .arg(&cert)
                .output()
                .ok()
                // mokutil's exit codes differ between versions, so read the
                // message even when it exits non-zero.
                .map(|out| {
                    format!(
                        "{}{}",
                        String::from_utf8_lossy(&out.stdout),
                        String::from_utf8_lossy(&out.stderr)
                    )
                })
        } else {
            None
        };
        if let Some(note) = mok_rollback_note(layout, key_present, test_key_output.as_deref()) {
            println!("{note}");
        }
    }
}

/// Execute rollback: re-orders UEFI BootOrder to prioritize OSTree deployment.
pub fn run_rollback(reboot: bool, dry_run: bool) -> Result<()> {
    if !dry_run {
        verify_rollback_prerequisites()?;
        // Going back on purpose: stop queuing the target's Secure Boot key.
        super::shim_chain::disarm_requeue();
    }

    if dry_run {
        println!("*** DRY RUN MODE — no changes will be made ***");
    }

    println!("Checking UEFI NVRAM boot entries...");

    wipe_open_tpm_slots(Path::new("/sysroot/state/deploy"), dry_run);

    let output = Command::new("efibootmgr")
        .arg("-v")
        .output()
        .context("failed to invoke efibootmgr")?;

    if !output.status.success() {
        bail!(
            "efibootmgr failed: {}",
            String::from_utf8_lossy(&output.stderr).trim()
        );
    }

    let txt = String::from_utf8_lossy(&output.stdout);
    let target_id = parse_ostree_boot_entry_id(&txt);

    let target_id = match target_id {
        Some(id) => id,
        None => {
            println!("No existing Fedora entry found in NVRAM; attempting to re-register...");
            if !dry_run {
                let status = Command::new("efibootmgr")
                    .args([
                        "--create",
                        "--label",
                        "Fedora",
                        "--loader",
                        "\\EFI\\fedora\\shimx64.efi",
                    ])
                    .status()
                    .context("failed to execute efibootmgr --create")?;
                if !status.success() {
                    bail!("Failed to re-register Fedora boot entry in UEFI NVRAM via efibootmgr.");
                }
            } else {
                println!(
                    "[DRY RUN] Would execute: efibootmgr --create --label Fedora --loader \\EFI\\fedora\\shimx64.efi"
                );
            }
            "0000".to_string()
        }
    };

    let current_order = parse_boot_order(&txt).unwrap_or_default();
    let new_order = build_new_boot_order(&current_order, &target_id);

    println!("Reordering UEFI BootOrder to prioritize entry {target_id} (Fedora/OSTree)...");
    if dry_run {
        println!("[DRY RUN] Would execute: efibootmgr --bootorder {new_order}");
    } else {
        let status = Command::new("efibootmgr")
            .args(["--bootorder", &new_order])
            .status()
            .context("failed to execute efibootmgr --bootorder")?;
        if !status.success() {
            bail!("Failed to set UEFI BootOrder via efibootmgr.");
        }
        println!("Successfully set UEFI BootOrder to: {new_order}");
    }

    print_mok_rollback_notes();

    if reboot {
        println!("Triggering reboot into OSTree deployment...");
        if dry_run {
            println!("[DRY RUN] Would execute: systemctl reboot");
        } else {
            let status = Command::new("systemctl")
                .arg("reboot")
                .status()
                .context("failed to execute systemctl reboot")?;
            if !status.success() {
                bail!("Failed to trigger systemctl reboot.");
            }
        }
    } else {
        println!(
            "Reboot now to return to Bluefin OSTree. \
             Run bootc-migrate commit when ready to finalize."
        );
    }

    Ok(())
}

/// The `(deploy dir name, LUKS UUID, temporary key slot)` triples in the
/// staged bridge state files under `deploy_root` — temporary TPM2 slots the
/// migration added and the target never removed because it never reached its
/// first boot.
fn open_tpm_slots(deploy_root: &Path) -> Vec<(String, String, String)> {
    let mut out = Vec::new();
    let Ok(entries) = std::fs::read_dir(deploy_root) else {
        return out;
    };
    for entry in entries.flatten() {
        let state = entry
            .path()
            .join("etc")
            .join(crate::tpm_bridge::BRIDGE_STATE_REL);
        let Ok(text) = std::fs::read_to_string(&state) else {
            continue;
        };
        for line in text.lines() {
            let mut it = line.split_whitespace();
            if let (Some(uuid), Some(slot)) = (it.next(), it.next()) {
                out.push((
                    entry.file_name().to_string_lossy().into_owned(),
                    uuid.to_string(),
                    slot.to_string(),
                ));
            }
        }
    }
    out
}

/// Remove the temporary TPM2 slots a rollback would otherwise leave on the
/// disk: a rollback before the target's first boot means the cleanup unit
/// never runs, so the slot with no PCR binding stays and the TPM would keep
/// releasing the disk key to any boot chain. A slot is wiped only when the
/// device's LUKS metadata proves it is still the migration's temporary slot:
/// the slot exists, a `systemd-tpm2` token points at it, and that token has
/// an empty `tpm2-pcrs` list with no signed-PCR-policy or pcrlock fields
/// (maintainer decision, PR #456 review; #514). If any check fails, or the
/// wipe fails, the slot stays and the warning names it with the exact
/// command that removes it.
fn wipe_open_tpm_slots(deploy_root: &Path, dry_run: bool) {
    for (deploy, uuid, slot) in open_tpm_slots(deploy_root) {
        let dev = format!("/dev/disk/by-uuid/{uuid}");
        if dry_run {
            println!(
                "[DRY RUN] Would remove the temporary TPM2 unlock key (slot {slot}) from \n\
                 {dev} if it is still the migration's slot: present, named by a \n\
                 systemd-tpm2 token, with no PCR binding, signed policy or pcrlock."
            );
            continue;
        }
        let is_ours = crate::tpm_bridge::luks_json(&dev)
            .map(|json| crate::tpm_bridge::is_unbound_tpm2_slot(&json, &slot))
            .unwrap_or(false);
        if is_ours {
            let ok = Command::new("systemd-cryptenroll")
                .args([format!("--wipe-slot={slot}"), dev.clone()])
                .status()
                .is_ok_and(|s| s.success());
            if ok {
                println!("Removed the temporary TPM2 unlock key (slot {slot}) from {dev}.");
                drop_state_line(deploy_root, &deploy, &uuid, &slot);
                continue;
            }
        }
        println!(
            "Warning: the migration staged a temporary TPM2 unlock key (slot {slot}) for \n\
             /dev/disk/by-uuid/{uuid} (under {deploy}), but on disk it is not provably \n\
             that slot: it is gone, no systemd-tpm2 token names it, or it is bound to \n\
             boot state (PCRs, a signed policy, or pcrlock). It was left in place. If \n\
             automatic unlock still works, nothing needs doing. To remove a slot you \n\
             know is not needed: \n\
             systemd-cryptenroll --wipe-slot={slot} /dev/disk/by-uuid/{uuid}"
        );
    }
}

/// Drop one `(uuid, slot)` line from the staged bridge state file, so a
/// second rollback does not act on a slot that is already gone. The file is
/// removed once its last line is gone.
fn drop_state_line(deploy_root: &Path, deploy: &str, uuid: &str, slot: &str) {
    let state = deploy_root
        .join(deploy)
        .join("etc")
        .join(crate::tpm_bridge::BRIDGE_STATE_REL);
    let Ok(text) = std::fs::read_to_string(&state) else {
        return;
    };
    let left: Vec<&str> = text
        .lines()
        .filter(|line| {
            let mut it = line.split_whitespace();
            !(it.next() == Some(uuid) && it.next() == Some(slot))
        })
        .collect();
    if left.is_empty() {
        let _ = std::fs::remove_file(&state);
    } else {
        let _ = std::fs::write(&state, format!("{}\n", left.join("\n")));
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn rollback_binary_is_staged_executable_and_idempotent() {
        use std::os::unix::fs::PermissionsExt;
        let dir = tempfile::tempdir().unwrap();
        let src = dir.path().join("bootc-migrate");
        std::fs::write(&src, b"#!/bin/sh\n").unwrap();
        let dest = dir.path().join("var/lib/bootc-migrate/bin/bootc-migrate");
        stage_rollback_binary(&src, &dest).unwrap();
        assert_eq!(std::fs::read(&dest).unwrap(), b"#!/bin/sh\n");
        let mode = std::fs::metadata(&dest).unwrap().permissions().mode();
        assert_eq!(mode & 0o777, 0o755);
        // Again, and from the staged copy itself.
        stage_rollback_binary(&src, &dest).unwrap();
        stage_rollback_binary(&dest, &dest).unwrap();
        assert_eq!(std::fs::read(&dest).unwrap(), b"#!/bin/sh\n");
        assert!(!dest.with_file_name(".bootc-migrate.tmp").exists());
        assert_eq!(
            rollback_binary_for(Path::new("/var/usrlocal/bin/bootc-rebase")),
            Path::new("/var/lib/bootc-migrate/bin/bootc-rebase")
        );
    }

    #[test]
    fn open_tpm_slots_finds_the_staged_bridge_state() {
        let dir = tempfile::tempdir().unwrap();
        let deploy = dir.path().join("state/deploy/0123abcd/etc/bootc-migrate");
        std::fs::create_dir_all(&deploy).unwrap();
        std::fs::write(deploy.join("tpm-bridge"), "uuid-1 2 enrolled\nuuid-2 3\n").unwrap();
        std::fs::create_dir_all(dir.path().join("state/deploy/deadbeef/etc")).unwrap();
        assert_eq!(
            open_tpm_slots(&dir.path().join("state/deploy")),
            vec![
                (
                    "0123abcd".to_string(),
                    "uuid-1".to_string(),
                    "2".to_string()
                ),
                (
                    "0123abcd".to_string(),
                    "uuid-2".to_string(),
                    "3".to_string()
                ),
            ]
        );
        assert!(open_tpm_slots(&dir.path().join("missing")).is_empty());
    }

    #[test]
    fn a_wiped_slot_leaves_the_staged_state_file() {
        let dir = tempfile::tempdir().unwrap();
        let etc = dir.path().join("state/deploy/0123abcd/etc/bootc-migrate");
        std::fs::create_dir_all(&etc).unwrap();
        let state = etc.join("tpm-bridge");
        std::fs::write(&state, "uuid-1 2 enrolled\nuuid-2 3\n").unwrap();

        // One line dropped, the other kept.
        drop_state_line(&dir.path().join("state/deploy"), "0123abcd", "uuid-1", "2");
        assert_eq!(std::fs::read_to_string(&state).unwrap(), "uuid-2 3\n");

        // The last line gone: the file itself goes, so a second rollback has
        // nothing left to act on.
        drop_state_line(&dir.path().join("state/deploy"), "0123abcd", "uuid-2", "3");
        assert!(!state.exists());

        // A missing file or deploy is a no-op, not a panic.
        drop_state_line(&dir.path().join("state/deploy"), "0123abcd", "uuid-9", "9");
        drop_state_line(&dir.path().join("state/deploy"), "nosuch", "uuid-2", "3");
    }

    #[test]
    fn test_parse_ostree_boot_entry_id() {
        let sample = "\
BootCurrent: 0001\n\
Timeout: 1 seconds\n\
BootOrder: 0001,0000,0002\n\
Boot0000* Fedora\tHD(1,GPT,123)/File(\\EFI\\fedora\\shimx64.efi)\n\
Boot0001* Linux Boot Manager\tHD(1,GPT,123)/File(\\EFI\\systemd\\systemd-bootx64.efi)\n\
";
        assert_eq!(parse_ostree_boot_entry_id(sample), Some("0000".to_string()));
    }

    /// #167 C2: with Secure Boot on, the target starts through its own shim,
    /// which a "shim" marker alone would take for the way back.
    #[test]
    fn the_targets_own_shim_is_not_the_rollback_entry() {
        let sample = "\
BootCurrent: 0000\n\
BootOrder: 0000,0003\n\
Boot0000* Dakota\tHD(1,GPT,123)/File(\\EFI\\dakota\\shimx64.efi)\n\
Boot0003* Fedora\tHD(1,GPT,123)/File(\\EFI\\fedora\\shimx64.efi)\n\
";
        assert_eq!(parse_ostree_boot_entry_id(sample), Some("0003".to_string()));
    }

    /// #474: the note appears only while the target's key is on disk and
    /// mokutil reports it enrolled; a missing key or an inconclusive test
    /// leaves the rollback silent.
    #[test]
    fn mok_rollback_note_needs_the_key_and_an_enrolled_test() {
        let layout = &shim_chain::SHIM_LAYOUTS[0];
        let cert = layout.image_file(layout.cert);
        let note = mok_rollback_note(layout, true, Some("... is already enrolled"))
            .expect("an enrolled key gets a note");
        assert!(note.contains("mokutil --delete"));
        assert!(note.contains(&cert.display().to_string()));
        assert!(note.contains(layout.label));

        assert_eq!(mok_rollback_note(layout, true, Some("not enrolled")), None);
        assert_eq!(
            mok_rollback_note(layout, false, Some("already enrolled")),
            None
        );
        assert_eq!(mok_rollback_note(layout, true, None), None);
    }

    #[test]
    fn test_parse_boot_order() {
        let sample = "\
BootCurrent: 0001\n\
Timeout: 1 seconds\n\
BootOrder: 0001,0000,0002\n\
";
        assert_eq!(parse_boot_order(sample), Some("0001,0000,0002".to_string()));
    }

    #[test]
    fn test_parse_boot_current() {
        let sample = "\
BootCurrent: 0001\n\
Timeout: 1 seconds\n\
BootOrder: 0001,0000,0002\n\
";
        assert_eq!(parse_boot_current(sample), Some("0001".to_string()));
        assert_eq!(parse_boot_current("BootOrder: 0001\n"), None);
    }

    #[test]
    fn test_build_new_boot_order() {
        assert_eq!(
            build_new_boot_order("0001,0000,0002", "0000"),
            "0000,0001,0002"
        );
        assert_eq!(build_new_boot_order("0000,0001", "0000"), "0000,0001");
        assert_eq!(build_new_boot_order("", "0000"), "0000");
    }

    #[test]
    fn is_ostree_rollback_entry_cases() {
        // (label, loader_path, expected) — the rollback entry has to be
        // recognizable from either half, since firmware labels vary.
        let cases: &[(&str, Option<&str>, bool)] = &[
            ("Fedora", Some("\\EFI\\fedora\\shimx64.efi"), true),
            // Label alone is generic, but the loader path names shim.
            ("UEFI OS", Some("\\EFI\\fedora\\shimx64.efi"), true),
            // Loader path alone is generic, but the label names GRUB.
            ("GRUB2 bootloader", Some("\\EFI\\BOOT\\BOOTX64.EFI"), true),
            // No loader path at all: label still decides.
            ("Fedora", None, true),
            // systemd-boot is the *migrated* entry, never the rollback one.
            (
                "Linux Boot Manager",
                Some("\\EFI\\systemd\\systemd-bootx64.efi"),
                false,
            ),
            (
                "Windows Boot Manager",
                Some("\\EFI\\Microsoft\\Boot\\bootmgfw.efi"),
                false,
            ),
            ("UEFI OS", Some("\\EFI\\BOOT\\BOOTX64.EFI"), false),
            // Case-insensitive on both halves.
            ("FEDORA LINUX", None, true),
        ];
        for (label, loader, expected) in cases {
            assert_eq!(
                is_ostree_rollback_entry(label, *loader),
                *expected,
                "label={label} loader={loader:?}"
            );
        }
    }
}
