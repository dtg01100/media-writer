//! LUKS root volumes that unlock with a TPM2 key slot (#167 B4).
//!
//! `ujust setup-luks-tpm-unlock` binds a TPM2 key slot to PCR 7. Shim
//! measures its own state (SbatLevel, MokList) into PCR 7; systemd-boot does
//! not. After the migration to systemd-boot, PCR 7 is different, the TPM
//! will not release the key, and the first boot asks for the passphrase
//! ("TPM policy does not match current system state", E2E run 48680119372).
//! The readiness report names each such disk, and the migration hands its
//! unlock over to the new boot chain (see `crate::tpm_bridge`).
//!
//! Parsing is kept apart from the `lsblk` and `cryptsetup` calls.

use std::process::Command;

/// The LUKS devices in `lsblk -l -n -s -p -o NAME,TYPE <source>` output.
/// With `-s` the list is the source device and then each device below it,
/// so the line after a `crypt` line is that mapping's LUKS device.
pub fn luks_devices_below(lsblk_list: &str) -> Vec<String> {
    let rows: Vec<(&str, &str)> = lsblk_list
        .lines()
        .filter_map(|l| {
            let mut it = l.split_whitespace();
            Some((it.next()?, it.next()?))
        })
        .collect();
    rows.windows(2)
        .filter(|w| w[0].1 == "crypt")
        .map(|w| w[1].0.to_string())
        .collect()
}

/// Whether `cryptsetup luksDump --dump-json-metadata` output has a
/// `systemd-tpm2` token.
pub fn has_tpm2_token(luks_json: &str) -> bool {
    let Ok(value) = serde_json::from_str::<serde_json::Value>(luks_json) else {
        return false;
    };
    value
        .get("tokens")
        .and_then(|t| t.as_object())
        .is_some_and(|tokens| {
            tokens
                .values()
                .any(|t| t.get("type").and_then(|v| v.as_str()) == Some("systemd-tpm2"))
        })
}

/// The LUKS devices below /sysroot that have a TPM2 key slot.
pub fn gather() -> Vec<String> {
    let Some(source) = Command::new("findmnt")
        .args(["-n", "-o", "SOURCE", "/sysroot"])
        .output()
        .ok()
        .map(|o| String::from_utf8_lossy(&o.stdout).trim().to_string())
    else {
        return Vec::new();
    };
    let device = source.split_once('[').map_or(source.as_str(), |(d, _)| d);
    let Ok(out) = Command::new("lsblk")
        .args(["-l", "-n", "-s", "-p", "-o", "NAME,TYPE", device])
        .output()
    else {
        return Vec::new();
    };
    luks_devices_below(&String::from_utf8_lossy(&out.stdout))
        .into_iter()
        .filter(|dev| {
            Command::new("cryptsetup")
                .args(["luksDump", "--dump-json-metadata", dev])
                .output()
                .ok()
                .is_some_and(|o| has_tpm2_token(&String::from_utf8_lossy(&o.stdout)))
        })
        .collect()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn finds_the_luks_device_below_each_crypt_mapping() {
        let cases: [(&str, &[&str]); 4] = [
            (
                "/dev/mapper/luks-1 crypt\n/dev/vda3 part\n/dev/vda disk\n",
                &["/dev/vda3"],
            ),
            (
                "/dev/mapper/vg-root lvm\n/dev/mapper/luks-1 crypt\n/dev/nvme0n1p3 part\n/dev/nvme0n1 disk\n",
                &["/dev/nvme0n1p3"],
            ),
            ("/dev/vda3 part\n/dev/vda disk\n", &[]),
            ("", &[]),
        ];
        for (input, want) in cases {
            assert_eq!(luks_devices_below(input), want, "{input}");
        }
    }

    #[test]
    fn tpm2_token_is_recognised() {
        assert!(has_tpm2_token(
            r#"{"keyslots":{"0":{},"1":{}},"tokens":{"0":{"type":"systemd-tpm2","keyslots":["1"]}}}"#
        ));
        assert!(!has_tpm2_token(
            r#"{"tokens":{"0":{"type":"systemd-fido2"}}}"#
        ));
        assert!(!has_tpm2_token(r#"{"tokens":{}}"#));
        assert!(!has_tpm2_token("not json"));
    }
}
