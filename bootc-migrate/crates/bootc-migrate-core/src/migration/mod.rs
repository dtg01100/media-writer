pub mod boot;
mod boot_deployments;
pub mod bootloader;
pub mod deploy;
pub mod deploy_layout;
pub mod etc_transition;
pub mod host_storage;
pub mod image_access;
pub mod import;
pub mod initrd;
pub mod kernel_options;
pub mod lifecycle;
pub mod mount;
pub mod os_release;
pub mod pull;
pub mod rollback;
pub mod seal;
pub mod shim_chain;
pub mod target_compat;
pub mod var_layout;

pub use boot::migrate_bootloader_standalone;
pub use boot::phase5_setup_bootloader;
pub use deploy::phase4_stage_deploy;
pub use import::phase1_import_objects;
pub use pull::{PulledImage, phase2_pull_image};
pub use rollback::run_rollback;
pub use seal::phase3_create_image;

pub use boot::find_esp_or_mount;
// Public API: bootc-rebase constructs this as `migration::SleepGuard`.
pub use lifecycle::SleepGuard;

pub(crate) use lifecycle::{MigrationLifecycle, acquire_lock};
pub(crate) use mount::{MountGuard, PodmanImageMount};
pub(crate) use seal::{build_origin_content, patch_boot_digest_in_content};

use crate::VerityDigest;
use crate::preflight::PreflightReport;
use crate::registry::extract_files_via_registry;
use anyhow::{Context, Result, anyhow, bail};
use kernel_options::get_kernel_options;
use os_release::{bls_entry_filename, bls_entry_title, read_os_release};
use std::fs;
use std::path::{Path, PathBuf};
use std::process::Command;
use tempfile::TempDir;

// ---- Public API ----

/// What steers Phase 4's `/etc` merge beyond the three trees, decided by the
/// caller before anything is staged.
#[derive(Debug, Clone, Copy, Default)]
pub struct EtcPolicy<'a> {
    /// The interactive Config Drift Review's per-path decisions (issue
    /// #15's "Phase 0.5"), if the caller ran that review; `None` falls back
    /// to the default 3-way `/etc` merge behavior unconditionally.
    pub overrides: Option<&'a crate::mergetc::EtcDriftManifest>,
    /// `--accept-cross-base` (bootc-migrate#256): lets Phase 4 apply the
    /// cross-family `/etc` policy when the mounted target turns out to be
    /// from another OS family. Without it such a target is refused there
    /// (the early [`crate::cross_family::gate`] refuses sooner when the
    /// registry scan can see it).
    pub accept_cross_base: bool,
}

/// Why the OSTree -> composefs migration refuses a legacy BIOS host, or
/// `None` when it may go on (tuna-os/media-writer#167 C3).
///
/// On BIOS the migration can only add a composefs entry to the source's own
/// GRUB. A composefs target such as Dakota ships no GRUB and no bootupd, so
/// nothing would ever update that GRUB again, and the user is left on a
/// boot path that no image maintains. Refuse before anything changes;
/// `--force` keeps the old GRUB2-only behaviour for those who want it. The
/// OSTree -> OSTree re-base (`bootc-rebase`) is not affected: there the
/// target keeps GRUB and bootupd.
pub(crate) fn legacy_bios_refusal(is_uefi: bool, force: bool) -> Option<&'static str> {
    (!is_uefi && !force).then_some(
        "This computer starts with legacy BIOS, not UEFI. The migration to a \
         composefs image needs UEFI: the target boots with systemd-boot, and it \
         ships no GRUB to keep a BIOS boot working after updates. Nothing was \
         changed. Switch the firmware to UEFI mode and install again, or pass \
         --force to add a GRUB2-only entry that no image will update.",
    )
}

/// Main migration entry point. Orchestrates all 5 phases.
pub fn run_migration(
    report: &PreflightReport,
    target_image: &str,
    dry_run: bool,
    skip_import: bool,
    bootloader: &str,
    force: bool,
    etc_policy: EtcPolicy<'_>,
) -> Result<()> {
    if let Some(reason) = legacy_bios_refusal(report.is_uefi, force) {
        bail!("{reason}");
    }
    // Gate the target loader before Phase 0 can create composefs state or
    // change the ESP. The registry scan is cached, so callers that already
    // performed the capability pass do not download the image twice.
    let use_systemd_boot = bootloader != "grub2"
        && report.is_uefi
        && report.nvram_writable
        && report.esp_ready_for_systemd_boot;
    if use_systemd_boot && report.secure_boot.enabled == Some(true) {
        println!("=== Secure Boot target-loader preflight ===");
        match crate::scan::scan_target_image(target_image) {
            Ok(caps) => {
                use crate::preflight::secure_boot::TargetBootloaderKind;
                // #167 C2: when the target ships its own shim, Phase 5
                // starts through it, so that is what the firmware checks.
                let shims: Vec<_> = caps
                    .target_bootloaders
                    .iter()
                    .filter(|l| {
                        l.kind == TargetBootloaderKind::Shim
                            && shim_chain::layout_for_path(&l.path).is_some()
                    })
                    .cloned()
                    .collect();
                if shims.is_empty() {
                    crate::preflight::secure_boot::enforce_target_bootloaders(
                        &report.secure_boot,
                        &caps.target_bootloaders,
                        TargetBootloaderKind::SystemdBoot,
                        force,
                    )?;
                } else {
                    crate::preflight::secure_boot::enforce_target_bootloaders(
                        &report.secure_boot,
                        &shims,
                        TargetBootloaderKind::Shim,
                        force,
                    )?;
                    // Phase 5 queues the target's key with mokutil.
                    if !force && Command::new("mokutil").arg("--version").output().is_err() {
                        bail!(
                            "Secure Boot is on, and the target starts through its own shim, \
                             whose key must be queued with mokutil. mokutil is not installed. \
                             Nothing has been changed."
                        );
                    }
                }
            }
            Err(error) => eprintln!(
                "[secure-boot] WARNING: could not inspect target image {target_image} before \
                 installing its systemd-boot loader: {error:#}"
            ),
        }
    }

    // #399: check the target's signature before anything changes on disk.
    let verified = if dry_run {
        println!("[DRY RUN] Would check the signature of {target_image}.");
        None
    } else {
        crate::image_signature::verify_target_image(target_image)?
    };

    // Hold the mutation guards for the whole run; a dry run holds none.
    let _lifecycle = MigrationLifecycle::acquire(dry_run)?;

    // Phase 3 compares the kernel's fs-verity reports with this point.
    if !dry_run {
        crate::kmsg::record_baseline();
    }

    // ---- Phase 0: preflight free-space check ----
    println!("=== Phase 0: Free-space check ===");
    if !dry_run {
        host_storage::check_free_space(
            report.supports_reflink,
            target_image,
            report.fs_type.as_deref(),
            !skip_import,
        )?;
    } else {
        println!("[DRY RUN] Would check free space on /sysroot/composefs.");
    }

    // ---- XFS / btrfs workaround: ensure composefs store supports fs-verity ----
    let _loopback_guard = host_storage::prepare_composefs_storage(report, dry_run)?;

    // ---- Phase 1: Import OSTree objects (optional / deletable) ----
    // Ensure composefs repository directory exists before any phase touches it.
    if !dry_run {
        fs::create_dir_all("/sysroot/composefs")
            .context("failed to create composefs repository directory")?;
    }

    if !skip_import {
        phase1_import_objects(report, dry_run)?;
    } else {
        println!("=== Phase 1: Skipped (--skip-import) ===");
    }

    // ---- Phase 2: Pull OCI image ----
    // The target bootc reads this store after reboot, so it chooses the
    // writer generation. Modern targets use composefs-rs directly; legacy
    // targets retain the CLI path. Keep the feature-off fallback for minimal
    // downstream builds that intentionally opt out of the native backend.
    #[cfg(feature = "composefs-native")]
    let store = crate::composefs::TargetStore::new(target_image);
    #[cfg(not(feature = "composefs-native"))]
    let store = crate::composefs::BootcCliStore::default();
    let pulled_image = phase2_pull_image(&store, target_image, verified.as_ref(), dry_run)?;

    // ---- Phase 3: Create and seal EROFS image ----
    let (verity, sealed_config) =
        phase3_create_image(&store, target_image, &pulled_image.config_digest, dry_run)?;

    // ---- Phase 4: Stage deployment state ----
    let deploy_dir = phase4_stage_deploy(
        &verity,
        target_image,
        &pulled_image,
        &sealed_config,
        dry_run,
        force,
        etc_policy,
    )?;

    // ---- Phase 5: Setup bootloader ----
    phase5_setup_bootloader(
        report,
        &verity,
        &pulled_image.image_reference,
        &sealed_config,
        dry_run,
        bootloader,
        force,
    )?;

    // #167 B4: keep TPM2 auto-unlock across the switch to systemd-boot.
    // With `--bootloader grub2` the shim stays and PCR 7 does not change, so
    // the bridge must not add a slot with no PCR binding.
    if !dry_run
        && use_systemd_boot
        && crate::preflight::readiness::tpm2_slots_need_reenrolling(report)
    {
        match crate::tpm_bridge::bridge_and_stage(
            &deploy_dir.join("etc"),
            &report.tpm2_unlocked_luks,
        ) {
            Ok(n) => println!(
                "[tpm] {n} disk(s) keep unlocking with the TPM; the first boot moves them to a key slot for the new boot chain."
            ),
            Err(e) => eprintln!(
                "Warning: could not prepare TPM2 unlock for the new system ({e:#}). \
                 The first boot asks for the disk passphrase."
            ),
        }
    }

    println!("\n=== MIGRATION COMPLETED ===");
    println!("Staged ComposeFS deployment: {}", verity.as_hex());
    let use_systemd_boot = bootloader != "grub2" && report.is_uefi && report.nvram_writable;
    if use_systemd_boot {
        println!("Primary bootloader: systemd-boot");
    } else {
        println!("Primary bootloader: GRUB2 (BLS Type 1)");
    }
    println!("Please reboot the system to finalize the transition.");
    println!("After successful boot, run 'bootc-migrate commit' to make composefs permanent.");
    // #167 C2: the MokManager walk-through is the last thing on screen.
    if let Ok(guide) = fs::read_to_string(shim_chain::GUIDE_FILE) {
        println!("\n{guide}");
    }
    if !dry_run {
        // Best-effort: a login reminder is a courtesy, not a migration
        // requirement — don't fail an otherwise-successful migration over it.
        if let Err(e) = crate::motd::write_migration_reminder(verity.as_hex()) {
            eprintln!("Warning: failed to write login reminder: {e:#}");
        }
    }
    Ok(())
}

#[cfg(test)]
mod legacy_bios_tests {
    use super::legacy_bios_refusal;

    #[test]
    fn legacy_bios_is_refused_unless_forced() {
        for (is_uefi, force, refused) in [
            (true, false, false),
            (true, true, false),
            (false, false, true),
            (false, true, false),
        ] {
            assert_eq!(
                legacy_bios_refusal(is_uefi, force).is_some(),
                refused,
                "is_uefi={is_uefi} force={force}"
            );
        }
    }
}
