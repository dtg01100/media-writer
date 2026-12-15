# Bluefin Media Writer

This fork installs **Bluefin Dakota** (`ghcr.io/projectbluefin/dakota*`) on
Windows and Linux only, through the media writer, migration engine, and
browser ISO builder. It does **not** install `ghcr.io/ublue-os/*` or other
images, does **not** support Macs or macOS, and does **not** use Anaconda. It
can migrate existing `ghcr.io/ublue-os/bluefin*` systems to Bluefin Dakota.

The apps have two modes:

- **Move this computer to Bluefin** — migrate this machine to a bootc image
  of Bluefin Dakota.
- **Write a USB installer** — fetch the installer image that CI qualified
  (tunaOS ADR 0018). Then write it to a USB stick and read it back.

## Download

Get the newest release for Windows. The links below always point to the
newest release.

| System | Download |
|---|---|
| Windows (setup) | [bluefin.exe](https://github.com/projectbluefin/media-writer/releases/latest/download/bluefin.exe) |
| Windows (MSI) | [Bluefin-Media-Writer-Windows-x64.msi](https://github.com/projectbluefin/media-writer/releases/latest/download/Bluefin-Media-Writer-Windows-x64.msi) |

All releases are on the
[releases page](https://github.com/projectbluefin/media-writer/releases).
The releases have the checksums (`SHA256SUMS`) and the status of signatures
(`signing.json`). The releases do not include a Linux app file. Use the
browser builder at [projectbluefin.io](https://projectbluefin.io) to make
install media without an installed app.

| Directory | What | License |
|---|---|---|
| [`windows/`](windows/) | wootc: WinUI app and Go engine; migrates into `root.disk` beside Windows | GPL-2.0 + MIT |
| [`macos/`](macos/) | Unsupported in this fork (upstream residue from `tuna-os/media-writer`; this fork does not support Macs) | GPL-3.0 |
| [`linux/`](linux/) | GTK4/libadwaita app (Flatpak); migrates with `bootc-rebase` | Apache-2.0 |
| [`bootc-migrate/`](bootc-migrate/) | `bootc-migrate` and `bootc-rebase`: in-place migration of bootc and package-based Linux hosts (Rust) | MIT OR Apache-2.0 |
| [`iso-builder/`](iso-builder/) | projectbluefin.io, the browser ISO builder; the Fyne multi-boot writer (`native/`); the drive filters (`safedrives/`) | Apache-2.0 |
| [`helper/`](helper/) | `tunaos-media-helper`: catalog, drives, `medium`, `write` (JSON Lines, [`PROTOCOL.md`](helper/PROTOCOL.md)) | Apache-2.0 |
| [`catalog/`](catalog/) | Shared Migrate catalog and its offer gate | Apache-2.0 |
| [`brand/`](brand/) | Product name, app ID, link scheme, icons and links in one file, and the script that applies them | Apache-2.0 |
| [`scripts/`](scripts/) | Repository tools; `pr-metrics.mjs` reports the pull-request acceptance rate and median time to merge | Apache-2.0 |

Two engines stay in their own repositories, pinned by version:
[tacklebox](https://github.com/tuna-os/tacklebox) (`write-medium` and the ISO
engine) and [fisherman](https://github.com/tuna-os/fisherman)
(`windows/fisherman`, a submodule). Other projects, for example the CI of
tunaOS, import them by module path.

## Screenshots

CI takes these on `main`. The [`Screenshots`](.github/workflows/screenshots.yml)
workflow copies the newest ones to the
[`screenshots` branch](https://github.com/projectbluefin/media-writer/tree/screenshots#readme),
which shows every screen of every app.

| Linux | Windows | Website |
|---|---|---|
| <img src="https://raw.githubusercontent.com/projectbluefin/media-writer/refs/heads/screenshots/linux/7-start.png" width="380" alt="Linux app: the start page"> | <img src="https://raw.githubusercontent.com/projectbluefin/media-writer/refs/heads/screenshots/windows/startup.png" width="380" alt="Windows app: the start page"> | <img src="https://raw.githubusercontent.com/projectbluefin/media-writer/refs/heads/screenshots/website/01-home.png" width="380" alt="projectbluefin.io: the download page"> |

## Quality dashboard

See the [quality dashboard](docs/quality.md) for test results and CI alerts.

## One process on every platform

[`docs/migrators.md`](docs/migrators.md) sets the steps, the three switch
modes and the status of each app.

Every PR review follows the checklist in
[`docs/review-rubric.md`](docs/review-rubric.md).

[`SECURITY-AI.md`](SECURITY-AI.md) summarizes the safeguards for AI tools and
the private channel for AI security reports.

## Make your own

Fork this repository, edit `brand/brand.json`, and run
`python3 brand/apply.py`. Then read [`brand/README.md`](brand/README.md). It
lists the parts to replace by hand: the icons, the image catalog and the
secrets that sign the apps.

## Status

- This fork supports Windows and Linux only for Bluefin Dakota
  (`ghcr.io/projectbluefin/dakota*`). Macs (`macos/`), `ublue-os/*` install
  targets, and Anaconda are not supported. The apps can migrate existing
  `ghcr.io/ublue-os/bluefin*` systems to Bluefin Dakota.
- CI builds and tests the Linux Flatpak, the Windows setups, and the Windows MSI
  on their own runners.
- `release.yml` ships the Windows setup (`bluefin.exe`), the Windows MSI
  (`Bluefin-Media-Writer-Windows-x64.msi`), and the Windows boot files from
  `windows/`.
- "Move this computer" from Windows still installs with `bootc install`. A
  change to the installer image as the payload must wait until CI publishes a
  qualified installer image (`windows/docs/status.md`).

See the [strategic dashboard](docs/strategy.md) for project goals, open work,
and links to test results.

History: `windows/` is tuna-os/wootc, `macos/` is tuna-os/bootsahi,
`iso-builder/` is tuna-os/iso-builder and `bootc-migrate/` is
tuna-os/bootc-migrate. Each came in with `git subtree`, so `git log` of each
import's second parent shows the original commits. See
[`LICENSE.md`](LICENSE.md) before moving code between directories.
