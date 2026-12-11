//! rpm-ostree changes made on this machine on top of the booted image.
//!
//! `rpm-ostree install`, `override remove` and `override replace` make a
//! client-side commit over the image. The migration deploys the target
//! image's `/usr` and nothing from that commit, so each of these changes is
//! lost. The readiness report names them before the user starts
//! (tuna-os/media-writer#167 D4).
//!
//! Parsing is kept apart from the `rpm-ostree status` call so that the
//! status JSON shapes are table-tested without a live system.

use serde::{Deserialize, Serialize};
use std::process::Command;

/// The local rpm-ostree changes of the booted deployment.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize)]
pub struct LocalPackageChanges {
    /// Packages layered from a repository (`rpm-ostree install NAME`).
    pub layered_packages: Vec<String>,
    /// Packages layered from a local RPM file (`rpm-ostree install ./x.rpm`).
    pub local_packages: Vec<String>,
    /// Base packages removed (`rpm-ostree override remove NAME`).
    pub removed_base_packages: Vec<String>,
    /// Base packages replaced (`rpm-ostree override replace`).
    pub replaced_base_packages: Vec<String>,
}

impl LocalPackageChanges {
    /// No local change: the booted deployment is the image as published.
    pub fn is_empty(&self) -> bool {
        self.layered_packages.is_empty()
            && self.local_packages.is_empty()
            && self.removed_base_packages.is_empty()
            && self.replaced_base_packages.is_empty()
    }

    /// One line per kind of change, for the readiness report and the TUI.
    pub fn summary_lines(&self) -> Vec<String> {
        [
            ("layered packages", &self.layered_packages),
            ("layered local RPMs", &self.local_packages),
            ("removed base packages", &self.removed_base_packages),
            ("replaced base packages", &self.replaced_base_packages),
        ]
        .into_iter()
        .filter(|(_, names)| !names.is_empty())
        .map(|(kind, names)| format!("{kind}: {}", names.join(", ")))
        .collect()
    }

    /// Read the booted deployment's changes. A host without rpm-ostree, or a
    /// status that does not parse, has no changes that this can name.
    pub fn gather() -> Self {
        let Ok(output) = Command::new("rpm-ostree")
            .args(["status", "--json", "--booted"])
            .output()
        else {
            return Self::default();
        };
        if !output.status.success() {
            return Self::default();
        }
        parse_rpm_ostree_status(&output.stdout).unwrap_or_default()
    }
}

#[derive(Debug, Deserialize)]
struct RpmOstreeStatus {
    #[serde(default)]
    deployments: Vec<Deployment>,
}

#[derive(Debug, Deserialize)]
struct Deployment {
    #[serde(default)]
    booted: bool,
    #[serde(default, rename = "requested-packages")]
    requested_packages: Vec<String>,
    #[serde(default, rename = "requested-local-packages")]
    requested_local_packages: Vec<String>,
    #[serde(default, rename = "requested-local-fileoverride-packages")]
    requested_local_fileoverride_packages: Vec<String>,
    #[serde(default, rename = "requested-base-removals")]
    requested_base_removals: Vec<String>,
    #[serde(default, rename = "requested-base-local-replacements")]
    requested_base_local_replacements: Vec<String>,
    /// `[[from, [pkg, ...]], ...]` from `override replace --from repo=...`.
    #[serde(default, rename = "requested-base-remote-replacements")]
    requested_base_remote_replacements: Vec<(String, Vec<String>)>,
}

/// Parse `rpm-ostree status --json`. The booted deployment counts; with
/// `--booted` it is the only one.
pub fn parse_rpm_ostree_status(json: &[u8]) -> Option<LocalPackageChanges> {
    let status: RpmOstreeStatus = serde_json::from_slice(json).ok()?;
    let booted = status.deployments.into_iter().find(|d| d.booted)?;
    let sorted = |mut v: Vec<String>| {
        v.sort();
        v.dedup();
        v
    };
    let mut local = booted.requested_local_packages;
    local.extend(booted.requested_local_fileoverride_packages);
    let mut replaced = booted.requested_base_local_replacements;
    replaced.extend(
        booted
            .requested_base_remote_replacements
            .into_iter()
            .flat_map(|(_, pkgs)| pkgs),
    );
    Some(LocalPackageChanges {
        layered_packages: sorted(booted.requested_packages),
        local_packages: sorted(local),
        removed_base_packages: sorted(booted.requested_base_removals),
        replaced_base_packages: sorted(replaced),
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parses_each_kind_of_change_from_the_booted_deployment() {
        struct Case {
            name: &'static str,
            json: &'static str,
            want: Option<LocalPackageChanges>,
        }
        let cases = [
            Case {
                name: "unchanged image",
                json: r#"{"deployments":[{"booted":true,"requested-packages":[]}]}"#,
                want: Some(LocalPackageChanges::default()),
            },
            Case {
                name: "layered, removed and replaced, sorted",
                json: r#"{"deployments":[
                    {"booted":false,"requested-packages":["other"]},
                    {"booted":true,
                     "requested-packages":["sl","htop"],
                     "requested-local-packages":["e2e-local-1.0-1.noarch"],
                     "requested-base-removals":["firefox"],
                     "requested-base-local-replacements":["podman-5.6.0-1.fc45.x86_64"]}]}"#,
                want: Some(LocalPackageChanges {
                    layered_packages: vec!["htop".into(), "sl".into()],
                    local_packages: vec!["e2e-local-1.0-1.noarch".into()],
                    removed_base_packages: vec!["firefox".into()],
                    replaced_base_packages: vec!["podman-5.6.0-1.fc45.x86_64".into()],
                }),
            },
            Case {
                name: "remote base replacement only",
                json: r#"{"deployments":[
                    {"booted":true,
                     "requested-base-remote-replacements":[["repo=updates",["mesa-dri-drivers"]]]}]}"#,
                want: Some(LocalPackageChanges {
                    replaced_base_packages: vec!["mesa-dri-drivers".into()],
                    ..Default::default()
                }),
            },
            Case {
                name: "remote base replacements and local fileoverride packages merged and deduped",
                json: r#"{"deployments":[
                    {"booted":true,
                     "requested-local-packages":["z-local-1.0-1.noarch"],
                     "requested-local-fileoverride-packages":["a-override-1.0-1.noarch"],
                     "requested-base-local-replacements":["podman-5.6.0-1.fc45.x86_64"],
                     "requested-base-remote-replacements":[
                         ["repo=updates",["mesa-dri-drivers"]],
                         ["repo=testing",["kernel","mesa-dri-drivers"]]
                     ]}]}"#,
                want: Some(LocalPackageChanges {
                    layered_packages: vec![],
                    local_packages: vec![
                        "a-override-1.0-1.noarch".into(),
                        "z-local-1.0-1.noarch".into(),
                    ],
                    removed_base_packages: vec![],
                    replaced_base_packages: vec![
                        "kernel".into(),
                        "mesa-dri-drivers".into(),
                        "podman-5.6.0-1.fc45.x86_64".into(),
                    ],
                }),
            },
            Case {
                name: "fields that an older rpm-ostree leaves out",
                json: r#"{"deployments":[{"booted":true}]}"#,
                want: Some(LocalPackageChanges::default()),
            },
            Case {
                name: "no booted deployment",
                json: r#"{"deployments":[{"booted":false,"requested-packages":["sl"]}]}"#,
                want: None,
            },
            Case {
                name: "not JSON",
                json: "error: unknown option",
                want: None,
            },
        ];
        for case in cases {
            assert_eq!(
                parse_rpm_ostree_status(case.json.as_bytes()),
                case.want,
                "{}",
                case.name
            );
        }
    }

    #[test]
    fn summary_names_every_change_and_skips_empty_kinds() {
        let changes = LocalPackageChanges {
            layered_packages: vec!["htop".into(), "sl".into()],
            removed_base_packages: vec!["firefox".into()],
            ..Default::default()
        };
        let lines = changes.summary_lines();
        assert_eq!(lines.len(), 2, "{lines:?}");
        assert!(lines[0].contains("htop") && lines[0].contains("sl"));
        assert!(lines[1].contains("firefox"));
        assert!(LocalPackageChanges::default().summary_lines().is_empty());
        assert!(LocalPackageChanges::default().is_empty());
        assert!(!changes.is_empty());
    }
}
