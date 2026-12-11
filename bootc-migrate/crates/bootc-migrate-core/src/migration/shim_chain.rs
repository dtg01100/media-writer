//! The Secure Boot chain of a target image that ships its own shim (#167 C2).
//!
//! Dakota signs systemd-boot and its kernel with its own key, not with a key
//! that the firmware `db` trusts. With Secure Boot on, the firmware refuses
//! that systemd-boot, so the migration must not make it the first boot entry
//! as is. Dakota ships Fedora's Microsoft-signed shim and MokManager for this
//! case (`/usr/lib/dakota/secure-boot`, set up on an installed Dakota by
//! `dakota-secure-boot enroll`). The migration puts the same chain on the
//! ESP: `\EFI\<dir>\shimx64.efi` -> `\EFI\<dir>\grubx64.efi` (the signed
//! systemd-boot, the name shim launches) -> the signed kernel, and queues the
//! image's key for enrollment in the MOK list. The first start of the target
//! then shows MokManager once, where the user confirms the key.
//!
//! Dakota's `dakota-secure-boot-update.service` keeps the chain up to date
//! after that: it refreshes the ESP copies when `\EFI\dakota\shimx64.efi`
//! exists, which is what the migration installs.

use anyhow::{Context, Result, bail};
use std::io::Write as _;
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};

/// Where a target image keeps its Secure Boot chain, and how it puts the
/// chain on the ESP.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct ShimLayout {
    /// Directory in the image with `shimx64.efi`, `mmx64.efi` and the key.
    pub image_dir: &'static str,
    /// The key's file name in `image_dir`, in DER form.
    pub cert: &'static str,
    /// Directory under `\EFI` on the ESP.
    pub esp_dir: &'static str,
    /// Label of the firmware boot entry.
    pub label: &'static str,
    /// The MokManager password. The image's own enroll tool uses the same
    /// one, so its documentation applies.
    pub mok_password: &'static str,
}

/// The images whose Secure Boot chain the migration knows.
pub const SHIM_LAYOUTS: &[ShimLayout] = &[ShimLayout {
    image_dir: "usr/lib/dakota/secure-boot",
    cert: "dakota-secure-boot.der",
    esp_dir: "dakota",
    label: "Dakota",
    mok_password: "dakota",
}];

/// The signed systemd-boot that `bootctl install` prefers when an image
/// ships one.
pub const SIGNED_SYSTEMD_BOOT: &str = "/usr/lib/systemd/boot/efi/systemd-bootx64.efi.signed";
/// The unsigned systemd-boot every image with systemd-boot ships.
pub const SYSTEMD_BOOT: &str = "/usr/lib/systemd/boot/efi/systemd-bootx64.efi";

impl ShimLayout {
    /// `/usr/lib/<os>/secure-boot/<name>`: the in-image path of a file.
    pub fn image_file(&self, name: &str) -> PathBuf {
        Path::new("/").join(self.image_dir).join(name)
    }

    /// The firmware loader path of the shim: `\EFI\dakota\shimx64.efi`.
    pub fn loader(&self) -> String {
        format!("\\EFI\\{}\\shimx64.efi", self.esp_dir)
    }

    /// Whether an archive-relative image path is this layout's shim.
    pub fn owns(&self, logical_path: &str) -> bool {
        logical_path
            .trim_start_matches("./")
            .trim_start_matches('/')
            .strip_prefix(self.image_dir)
            .is_some_and(|rest| rest.starts_with('/'))
    }
}

/// The layout whose shim is in the mounted image, if any.
pub fn find_in_mount(mount_path: &Path) -> Option<&'static ShimLayout> {
    SHIM_LAYOUTS.iter().find(|layout| {
        mount_path
            .join(layout.image_dir)
            .join("shimx64.efi")
            .is_file()
    })
}

/// The layout that owns an archive-relative image path, if any.
pub fn layout_for_path(logical_path: &str) -> Option<&'static ShimLayout> {
    SHIM_LAYOUTS.iter().find(|layout| layout.owns(logical_path))
}

/// The ESP files of the chain: (source in image, destination below the ESP).
/// The `\EFI\BOOT` copies are the removable-media fallback for firmware that
/// loses its boot entries; shim there launches `grubx64.efi` next to it.
pub fn esp_files(layout: &ShimLayout, systemd_boot: &Path) -> Vec<(PathBuf, PathBuf)> {
    let shim = layout.image_file("shimx64.efi");
    let mok_manager = layout.image_file("mmx64.efi");
    let mut files = Vec::new();
    for dir in [format!("EFI/{}", layout.esp_dir), "EFI/BOOT".to_string()] {
        let dir = PathBuf::from(dir);
        let shim_name = if dir.ends_with("BOOT") {
            "BOOTX64.EFI"
        } else {
            "shimx64.efi"
        };
        files.push((shim.clone(), dir.join(shim_name)));
        files.push((mok_manager.clone(), dir.join("mmx64.efi")));
        files.push((systemd_boot.to_path_buf(), dir.join("grubx64.efi")));
    }
    files
}

/// What `mokutil --test-key` said about a key.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum MokState {
    /// The key is in the MOK list already; shim trusts it.
    Enrolled,
    /// The key is queued; MokManager asks to confirm it on the next start.
    Queued,
}

/// Whether `mokutil --test-key` output says the key is enrolled. mokutil's
/// exit codes differ between versions, so match its message, as
/// `dakota-secure-boot` does.
pub fn test_key_says_enrolled(output: &str) -> bool {
    output.contains("already enrolled")
}

/// Queue `cert` for MOK enrollment, unless it is enrolled already. Also
/// makes MokManager wait for a key press instead of continuing the boot
/// after 10 seconds without enrolling.
pub fn queue_mok_enrollment(cert: &Path, password: &str) -> Result<MokState> {
    let cert_arg = cert
        .to_str()
        .context("the Secure Boot key path is not UTF-8")?;
    // --ignore-keyring: test the MOK list itself, not the kernel keyring.
    let test = Command::new("mokutil")
        .args(["--ignore-keyring", "--test-key", cert_arg])
        .output()
        .context("failed to run mokutil --test-key")?;
    let said = format!(
        "{}{}",
        String::from_utf8_lossy(&test.stdout),
        String::from_utf8_lossy(&test.stderr)
    );
    if test_key_says_enrolled(&said) {
        return Ok(MokState::Enrolled);
    }

    let mut import = Command::new("mokutil")
        .args(["--ignore-keyring", "--import", cert_arg])
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .context("failed to run mokutil --import")?;
    // mokutil asks for the password twice.
    if let Some(mut stdin) = import.stdin.take() {
        write!(stdin, "{password}\n{password}\n")
            .context("failed to give mokutil the MOK password")?;
    }
    let out = import
        .wait_with_output()
        .context("failed to wait for mokutil --import")?;
    if !out.status.success() {
        bail!(
            "mokutil --import {} failed: {}{}",
            cert.display(),
            String::from_utf8_lossy(&out.stdout).trim(),
            String::from_utf8_lossy(&out.stderr).trim()
        );
    }
    match Command::new("mokutil").args(["--timeout", "-1"]).status() {
        Ok(status) if status.success() => {}
        _ => eprintln!(
            "[secure-boot] Warning: could not make MokManager wait for a key press; \
             press a key within 10 seconds when it appears."
        ),
    }
    Ok(MokState::Queued)
}

/// The steps the user takes in MokManager, printed when the key is queued.
pub fn mok_instructions(layout: &ShimLayout) -> String {
    format!(
        "Secure Boot: the next start shows a blue \"Perform MOK management\" screen once. \
         Press a key, then choose \"Enroll MOK\", \"Continue\", \"Yes\", type the password \
         \"{}\", and choose \"Reboot\". This lets the firmware trust {}'s signing key.",
        layout.mok_password, layout.label
    )
}

#[cfg(test)]
mod tests {
    use super::*;

    const DAKOTA: &ShimLayout = &SHIM_LAYOUTS[0];

    #[test]
    fn the_layout_owns_only_its_own_directory() {
        assert!(DAKOTA.owns("usr/lib/dakota/secure-boot/shimx64.efi"));
        assert!(DAKOTA.owns("./usr/lib/dakota/secure-boot/shimx64.efi"));
        assert!(!DAKOTA.owns("usr/lib/dakota/secure-bootx/shimx64.efi"));
        assert!(!DAKOTA.owns("usr/lib/bootupd/updates/EFI/fedora/shimx64.efi"));
        assert_eq!(
            layout_for_path("usr/lib/dakota/secure-boot/shimx64.efi"),
            Some(DAKOTA)
        );
    }

    #[test]
    fn the_loader_is_the_shim_in_its_esp_directory() {
        assert_eq!(DAKOTA.loader(), "\\EFI\\dakota\\shimx64.efi");
    }

    /// shim launches `grubx64.efi` next to itself, so systemd-boot goes there
    /// in both directories, and the removable-media copy of shim is
    /// `BOOTX64.EFI`.
    #[test]
    fn the_esp_gets_shim_mokmanager_and_systemd_boot_in_both_directories() {
        let sd = Path::new(SIGNED_SYSTEMD_BOOT);
        let files = esp_files(DAKOTA, sd);
        let dests: Vec<String> = files
            .iter()
            .map(|(_, d)| d.to_string_lossy().into_owned())
            .collect();
        assert_eq!(
            dests,
            [
                "EFI/dakota/shimx64.efi",
                "EFI/dakota/mmx64.efi",
                "EFI/dakota/grubx64.efi",
                "EFI/BOOT/BOOTX64.EFI",
                "EFI/BOOT/mmx64.efi",
                "EFI/BOOT/grubx64.efi",
            ]
        );
        assert_eq!(files[2].0, sd);
        assert_eq!(
            files[0].0,
            Path::new("/usr/lib/dakota/secure-boot/shimx64.efi")
        );
    }

    #[test]
    fn the_mount_probe_finds_the_shim() {
        let root = tempfile::tempdir().unwrap();
        assert_eq!(find_in_mount(root.path()), None);
        let dir = root.path().join("usr/lib/dakota/secure-boot");
        std::fs::create_dir_all(&dir).unwrap();
        std::fs::write(dir.join("shimx64.efi"), b"MZ").unwrap();
        assert_eq!(find_in_mount(root.path()), Some(DAKOTA));
    }

    #[test]
    fn test_key_output_is_matched_by_message() {
        assert!(test_key_says_enrolled("/tmp/k.der is already enrolled\n"));
        assert!(!test_key_says_enrolled("/tmp/k.der is not enrolled\n"));
        assert!(!test_key_says_enrolled(""));
    }
}
