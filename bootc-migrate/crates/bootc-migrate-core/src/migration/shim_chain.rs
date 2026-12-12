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

/// Where the migration keeps what the re-queue unit needs.
pub const STATE_DIR: &str = "/var/lib/bootc-migrate/secure-boot";
/// Present while the target's key still has to be enrolled. Holds how many
/// times the re-queue unit queued it again.
pub const REQUEUE_MARKER: &str = "/var/lib/bootc-migrate/secure-boot/requeue";
/// Written while the migration runs, read by the end-of-migration summary.
pub const GUIDE_FILE: &str = "/run/bootc-migrate/mok-guide.txt";
/// How many times a missed enrollment is queued again.
pub const REQUEUE_LIMIT: u32 = 3;
const REQUEUE_UNIT: &str = "bootc-migrate-mok-requeue.service";

/// The MokManager screens the user sees, drawn as they look, with what to
/// choose on each (#167 C2). Printed at the end of the migration and shown
/// on the TUI's last screen.
pub fn mok_guide(layout: &ShimLayout) -> String {
    let pw = layout.mok_password;
    let name = layout.label;
    let dir = layout.esp_dir;
    let cert = layout.cert;
    format!(
        r#"Secure Boot: approve {name}'s key once, on the next start
-------------------------------------------------------------------
The firmware does not know {name}'s signing key yet. On the next start a
blue screen asks you to approve it. This happens once. Use the arrow keys
and Enter.

 1. +------- Perform MOK management -------+
    |  Continue boot                       |
    |  Enroll MOK                          |  <- choose "Enroll MOK"
    |  Enroll key from disk                |
    |  Enroll hash from disk               |
    +--------------------------------------+

 2. +------------ [Enroll MOK] ------------+
    |  View key 0                          |
    |  Continue                            |  <- choose "Continue"
    +--------------------------------------+

 3. +-------- Enroll the key(s)? ----------+
    |  No                                  |
    |  Yes                                 |  <- choose "Yes"
    +--------------------------------------+

 4.   Password:                               <- type  {pw}  and press Enter
                                                 (the screen shows nothing
                                                 while you type)

 5. +------- Perform MOK management -------+
    |  Reboot                              |  <- choose "Reboot"
    |  ...                                 |
    +--------------------------------------+

The computer then starts {name}.

If you miss the screen or choose "Continue boot", nothing breaks. An
ERROR box says "Verification failed: (0x1A) Security Violation", and the
blue screen may show again without "Enroll MOK". Press Enter on each of
them, and the computer starts the old system. The screen with "Enroll MOK"
comes back on the next restart, up to {REQUEUE_LIMIT} times. Restart and
follow the steps above. You can also choose "Enroll key from disk" on the
blue screen and pick the file EFI/{dir}/{cert},
then continue from step 2.
"#
    )
}

/// The one-line form, for logs.
pub fn mok_instructions(layout: &ShimLayout) -> String {
    format!(
        "Secure Boot: the next start shows a blue \"Perform MOK management\" screen once. \
         Choose \"Enroll MOK\", \"Continue\", \"Yes\", type the password \"{}\", and choose \
         \"Reboot\". This lets the firmware trust {}'s signing key.",
        layout.mok_password, layout.label
    )
}

/// The script the re-queue unit runs on every boot while [`REQUEUE_MARKER`]
/// exists. A missed MokManager screen drops the queued key, shim then
/// cannot start systemd-boot, and the firmware starts the old system. This
/// queues the key again, so the screen comes back on the next restart. It
/// stops when the key is enrolled, when the target's entry is no longer
/// first in BootOrder (the user went back with `rollback`), or after
/// [`REQUEUE_LIMIT`] tries.
pub fn requeue_script(layout: &ShimLayout) -> String {
    let pw = layout.mok_password;
    let cert = format!("{STATE_DIR}/{}", layout.cert);
    let loader = format!("\\efi\\{}\\shimx64.efi", layout.esp_dir);
    format!(
        r#"#!/bin/bash
# Written by bootc-migrate (#167 C2). Queues the new system's Secure Boot key
# again after a missed MokManager screen.
set -u
export LC_ALL=C
marker={REQUEUE_MARKER}
cert={cert}
[ -f "$marker" ] || exit 0
if mokutil --ignore-keyring --test-key "$cert" 2>&1 | grep -q 'already enrolled'; then
    rm -f "$marker"
    echo "the key is enrolled"
    exit 0
fi
first=$(efibootmgr 2>/dev/null | sed -n 's/^BootOrder: *\([0-9A-Fa-f]\{{4\}}\).*/\1/p')
if ! efibootmgr -v 2>/dev/null | grep -i "^Boot$first" | tr 'A-Z' 'a-z' | grep -qF '{loader}'; then
    rm -f "$marker"
    echo "the new system's boot entry is not first; not queuing the key again"
    exit 0
fi
if [ -n "$(mokutil --list-new 2>/dev/null)" ]; then
    echo "the key is queued already"
    exit 0
fi
tries=$(cat "$marker" 2>/dev/null || echo 0)
case "$tries" in ''|*[!0-9]*) tries=0 ;; esac
if [ "$tries" -ge {REQUEUE_LIMIT} ]; then
    rm -f "$marker"
    echo "queued {REQUEUE_LIMIT} times; giving up"
    exit 0
fi
printf '%s\n%s\n' '{pw}' '{pw}' | mokutil --ignore-keyring --import "$cert" || exit 1
mokutil --timeout -1 || true
echo $((tries + 1)) >"$marker"
echo "queued the key again (try $((tries + 1)) of {REQUEUE_LIMIT})"
"#
    )
}

/// The unit that runs [`requeue_script`].
pub fn requeue_unit() -> String {
    format!(
        "[Unit]\n\
         Description=Queue the new system's Secure Boot key again after a missed enrollment\n\
         ConditionPathExists={REQUEUE_MARKER}\n\
         ConditionFirmware=uefi\n\
         \n\
         [Service]\n\
         Type=oneshot\n\
         ExecStart=/usr/bin/bash {STATE_DIR}/requeue.sh\n\
         \n\
         [Install]\n\
         WantedBy=multi-user.target\n"
    )
}

/// Arm the re-queue: keep the key under /var, write the script, and enable
/// the unit in the running system's /etc. `etc` is `/etc` except in tests.
pub fn arm_requeue(layout: &ShimLayout, cert: &Path, state_dir: &Path, etc: &Path) -> Result<()> {
    std::fs::create_dir_all(state_dir)
        .with_context(|| format!("creating {}", state_dir.display()))?;
    std::fs::copy(cert, state_dir.join(layout.cert))
        .with_context(|| format!("keeping a copy of {}", cert.display()))?;
    std::fs::write(state_dir.join("requeue.sh"), requeue_script(layout))
        .context("writing the MOK re-queue script")?;
    let units = etc.join("systemd/system");
    let wants = units.join("multi-user.target.wants");
    std::fs::create_dir_all(&wants).with_context(|| format!("creating {}", wants.display()))?;
    std::fs::write(units.join(REQUEUE_UNIT), requeue_unit())
        .context("writing the MOK re-queue unit")?;
    let link = wants.join(REQUEUE_UNIT);
    let _ = std::fs::remove_file(&link);
    std::os::unix::fs::symlink(format!("../{REQUEUE_UNIT}"), &link)
        .context("enabling the MOK re-queue unit")?;
    // Written last: the unit does nothing without it.
    std::fs::write(state_dir.join("requeue"), "0\n").context("writing the MOK re-queue marker")?;
    Ok(())
}

/// Stop re-queuing: `rollback` means the user chose the old system.
pub fn disarm_requeue() {
    let _ = std::fs::remove_file(REQUEUE_MARKER);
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

    /// The guide names every screen and the password, and says what happens
    /// when the screen is missed.
    #[test]
    fn the_guide_walks_every_screen() {
        let guide = mok_guide(DAKOTA);
        for needle in [
            "Perform MOK management",
            "Enroll MOK",
            "Continue",
            "Enroll the key(s)?",
            "Password:",
            "dakota",
            "Reboot",
            "EFI/dakota/dakota-secure-boot.der",
            "up to 3 times",
            "Verification failed: (0x1A) Security Violation",
        ] {
            assert!(guide.contains(needle), "{needle} missing:\n{guide}");
        }
        // Every drawn screen line fits an 80-column terminal.
        assert!(guide.lines().all(|l| l.chars().count() <= 80), "{guide}");
    }

    #[test]
    fn the_requeue_script_checks_before_it_queues() {
        let script = requeue_script(DAKOTA);
        let at = |needle: &str| script.find(needle).unwrap_or_else(|| panic!("{needle}"));
        assert!(at("--test-key") < at("--import"));
        assert!(at("BootOrder") < at("--import"));
        assert!(at("--list-new") < at("--import"));
        assert!(script.contains("\\efi\\dakota\\shimx64.efi"), "{script}");
        assert!(script.contains("/var/lib/bootc-migrate/secure-boot/dakota-secure-boot.der"));
        assert!(script.contains("-ge 3"));
    }

    #[test]
    fn arming_writes_the_key_script_unit_and_marker() {
        let tmp = tempfile::tempdir().unwrap();
        let cert = tmp.path().join("k.der");
        std::fs::write(&cert, b"DER").unwrap();
        let state = tmp.path().join("state");
        let etc = tmp.path().join("etc");
        arm_requeue(DAKOTA, &cert, &state, &etc).unwrap();
        assert_eq!(
            std::fs::read(state.join("dakota-secure-boot.der")).unwrap(),
            b"DER"
        );
        assert!(state.join("requeue.sh").is_file());
        assert_eq!(
            std::fs::read_to_string(state.join("requeue")).unwrap(),
            "0\n"
        );
        let unit = etc.join("systemd/system/bootc-migrate-mok-requeue.service");
        assert!(
            std::fs::read_to_string(unit)
                .unwrap()
                .contains("ConditionPathExists=")
        );
        let link =
            etc.join("systemd/system/multi-user.target.wants/bootc-migrate-mok-requeue.service");
        assert_eq!(
            std::fs::read_link(link).unwrap(),
            Path::new("../bootc-migrate-mok-requeue.service")
        );
    }

    #[test]
    fn test_key_output_is_matched_by_message() {
        assert!(test_key_says_enrolled("/tmp/k.der is already enrolled\n"));
        assert!(!test_key_says_enrolled("/tmp/k.der is not enrolled\n"));
        assert!(!test_key_says_enrolled(""));
    }
}
