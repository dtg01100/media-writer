# Bluefin Media Writer

One repository for every way onto Bluefin: an app per operating system, the
browser ISO builder, and the migration engine.

The apps have two modes:

- **Move this computer to Bluefin** — migrate this machine to a Bluefin bootc
  image.
- **Write a USB installer** — fetch the installer image that CI qualified
  (tunaOS ADR 0018). Then write it to a USB stick and read it back.

| Directory | What | License |
|---|---|---|
| [`windows/`](windows/) | wootc: WinUI app and Go engine; migrates into `root.disk` beside Windows | GPL-2.0 + MIT |
| [`macos/`](macos/) | Bootsahi: SwiftUI app and Asahi bootstrap; installs beside macOS | GPL-3.0 |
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

| Linux | macOS |
|---|---|
| <img src="https://raw.githubusercontent.com/projectbluefin/media-writer/refs/heads/screenshots/linux/7-start.png" width="380" alt="Linux app: the start page"> | <img src="https://raw.githubusercontent.com/projectbluefin/media-writer/refs/heads/screenshots/macos/01-welcome.png" width="380" alt="macOS app: the welcome page"> |
| **Windows** | **Website** |
| <img src="https://raw.githubusercontent.com/projectbluefin/media-writer/refs/heads/screenshots/windows/startup.png" width="380" alt="Windows app: the start page"> | <img src="https://raw.githubusercontent.com/projectbluefin/media-writer/refs/heads/screenshots/website/01-home.png" width="380" alt="projectbluefin.io: the download page"> |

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

- All three apps have both modes. CI builds and tests the macOS app, the
  Windows setups and the Windows MSI on their own runners.
- `release.yml` ships the macOS app from `macos/` and the Windows MSI from
  `windows/`.
- "Move this computer" from Windows and macOS still installs with
  `bootc install`. A change to the installer image as the payload must wait
  until tunaOS publishes one (`windows/docs/status.md`, `macos/ROADMAP.md`).

See the [strategic dashboard](docs/strategy.md) for project goals, open work,
and links to test results.

History: `windows/` is tuna-os/wootc, `macos/` is tuna-os/bootsahi,
`iso-builder/` is tuna-os/iso-builder and `bootc-migrate/` is
tuna-os/bootc-migrate. Each came in with `git subtree`, so `git log` of each
import's second parent shows the original commits. See
[`LICENSE.md`](LICENSE.md) before moving code between directories.
