# Bluefin Media Writer — Linux

GTK4 + libadwaita app (Python 3 + PyGObject), shipped as a Flatpak bundle
`Bluefin-Media-Writer-Linux-<arch>.flatpak` with app id `io.projectbluefin.MediaWriter`.
Its start page offers two modes:

- **Write a USB Installer**: a front end for `tunaos-media-helper`
  ([`../helper/PROTOCOL.md`](../helper/PROTOCOL.md)), which the Flatpak bundles
  together with its sibling engine `tunaos-media-engine`.
- **Move This Computer to Bluefin**: re-bases a running bootc system onto a
  Bluefin image with `bootc-rebase` from
  [`../bootc-migrate/`](../bootc-migrate/), run on the host.

## Screenshots

<img src="https://raw.githubusercontent.com/projectbluefin/media-writer/refs/heads/screenshots/linux/7-start.png" width="320" alt="The start page"> <img src="https://raw.githubusercontent.com/projectbluefin/media-writer/refs/heads/screenshots/linux/1-choose.png" width="320" alt="Choose your desktop">

The UI smoke test takes a screenshot of every step of both modes. The
[screenshots branch](https://github.com/projectbluefin/media-writer/tree/screenshots#linux-app-gtk)
has the newest set from `main`.

## Layout

| Path | What |
|---|---|
| `tunaos_media_writer/protocol.py` | JSONL event parser (protocol v1) |
| `tunaos_media_writer/catalog.py` | `catalog` event model, host-arch standard/generic defaults |
| `tunaos_media_writer/flow.py` | the four-step write flow as a pure state machine |
| `tunaos_media_writer/launch.py` | `--target ID` / `bluefin-media-writer://build?target=ID` parsing |
| `tunaos_media_writer/helper.py` | `Gio.Subprocess` line reader; `HelperProcess`: events from stdout, stderr kept for "Show Details" |
| `tunaos_media_writer/udisks.py` | udisks2 over GDBus: hotplug, unmount/lock, `Block.OpenDevice` |
| `tunaos_media_writer/controller.py` | runs helper subcommands and udisks2 calls, feeds the flow |
| `tunaos_media_writer/modes.py` | the start page's choice: write or migrate |
| `tunaos_media_writer/migrate.py` | the migrate flow as a pure state machine, catalog offers, `bootc status`/`scan`/`--plan` parsers |
| `tunaos_media_writer/host.py` | host command lines: `flatpak-spawn --host`, `pkexec`, the bundled `bootc-rebase` path |
| `tunaos_media_writer/migrate_controller.py` | runs `bootc status`, `bootc-rebase` and `systemctl reboot` on the host, feeds the migrate flow |
| `tunaos_media_writer/window.py` | `AdwApplicationWindow`: start page, then one `AdwNavigationView` per mode, one page per step |
| `tunaos_media_writer/strings.py` | every user-visible string (gettext-ready) |
| `tunaos_media_writer/data/catalog.json` | copy of the repository's [`catalog/catalog.json`](../catalog/catalog.json) (the Migrate offers) |
| `io.projectbluefin.MediaWriter.yml` | Flatpak manifest (GNOME 51 runtime, Go SDK extension for the helper, static `bootc-rebase`) |
| `data/` | desktop file (also the `x-scheme-handler/bluefin-media-writer` handler), AppStream metainfo, icon |
| `tests/` | pytest suite, `fake_helper.py`, `fake_host.py`, UI smoke, loop-device write test |

## How writing works (no `/dev` access in the sandbox)

1. The ISO is built first (`helper build … --out ~/.var/app/io.projectbluefin.MediaWriter/cache/bluefin-media-writer/<name>.iso`); no prompt.
2. Only then, for the write step: every mounted filesystem on the chosen disk
   (and unlocked LUKS cleartext devices) is unmounted through udisks2
   (`Filesystem.Unmount`, `Encrypted.Lock`).
3. `Block.OpenDevice("rw", {flags: O_EXCL})` — this is the polkit prompt
   (`org.freedesktop.udisks2.open-device`). `"rw"`, not `"w"`, because the
   helper reads back through the same fd for its verify phase; `O_EXCL` fails
   if anything still holds the disk.
4. The fd is handed to the helper with `Gio.SubprocessLauncher.take_fd` as
   fd 3: `tunaos-media-helper write --iso … --device <id> --fd 3`.

Drives come from the helper's `drives` (the safety filter), cross-checked
with udisks2: a drive is offered only if udisks2 knows its block device and
does not flag it `HintSystem`. The list refreshes on udisks2 hotplug signals
and every 2 s while the destination page is open. Inside the sandbox `lsblk`
sees `/sys` but not `/run/udev`, so model/serial can be empty there; the name
then comes from udisks2 (`Drive.Vendor`/`Model`).

Each drive row and the "Erase?" prompt say what is on the stick. Thus the
user can see the difference between two sticks: "KINGSTON — contains Photos
2019 and 1 other item". The labels are `Block.IdLabel` of the disk's volumes
(partitions and unlocked LUKS devices). The items are the top-level names of
their mounted filesystems (`Filesystem.MountPoints`), folders first. The app
lists names only and never opens a file. It skips hidden names and system
folders (`lost+found`, `System Volume Information`, `$RECYCLE.BIN`).

The Flatpak reads `/run/media` and `/media` read-only for this.

## Progress and errors

The progress page lists the stages Download, Build, Write and Check, and
marks the current one. Saving a file has no Write or Check. A prepared
installer image (a cell) has no Build. The helper's `progress.phase` picks
the stage: `download` is Download; `unpack`, `overlay`, `erofs`, `esp` and
`iso` are Build; `write` is Write; `verify` is Check.

- Download shows the percentage, the bytes and, after a few seconds, the
  time left.
- Build shows the number and the name of the phase (`strings.BUILD_PHASES`)
  and no percentage.
- The bar pulses when `total` is 0, and when a phase is at 100 % but the next
  event has not come. So the page never stays at "99 %" or "100 %" while
  the helper still works.

A `storage` error with `requiredBytes` and `availableBytes` gives the two
amounts in GB. An `image-mismatch` error shows the helper's sentence and
"Try again later, or choose a different system". Then "Choose a Different
System" is the main button.

A built ISO is kept for the session so "Try Again" after a failed write does
not rebuild; it is deleted on quit or when a different system is built.

## How moving this computer works

Everything runs on the host: inside the Flatpak (`/.flatpak-info` exists)
through `flatpak-spawn --host` (finish-arg `--talk-name=org.freedesktop.Flatpak`),
directly otherwise. Privileged commands are prefixed with `pkexec`, so the
host's polkit agent asks for the administrator password.

1. **Probe**: `bootc status --json`. bootc needs root on a booted bootc
   system, so a failure is retried as `pkexec bootc status --json`; a host
   without bootc fails both without a prompt, and a package host whose bootc
   answers unprivileged with no `status.booted` gets no prompt either.
   Without a booted deployment, the app asks the engine about the host:
   `bootc-rebase rebase --target-image IMAGE --plan-json`, unprivileged and
   offline. `"from": "package"` marks a package host (Fedora, Ubuntu,
   Arch). It switches directly and keeps its old system as "Previous
   system" ([`docs/migrators.md`](../docs/migrators.md), "Switch now,
   keep"). Any other host shows "This computer runs a system that cannot
   switch to Bluefin directly. Make a USB installer instead." with a button
   to the write mode. A dismissed password prompt shows "Try Again"
   instead.
2. **Choose**: every entry of `tunaos_media_writer/data/catalog.json` with a
   `linux` platform block, minus the one whose `imageRef` is the booted image.
   The best-proven entries come first: green on Windows, then verified on
   macOS, then the rest. The rest are in a separate "Experimental" group at
   the end, and each one has an "Experimental" tag. A package host sees the
   entries with `"backend": "ostree"` only: the engine has no direct route
   from a package host to composefs.
3. **Check**, unprivileged and side by side: `bootc-rebase scan IMAGE` and
   `bootc-rebase rebase --target-image IMAGE --plan`. The page shows the
   verdict as a plain sentence. When the move can go ahead, a "What Will
   Happen" list follows. It tells the user that files, settings and Flathub
   apps stay. It also tells that a restart finishes the move, and that the
   current system stays in the boot menu.
   The scan reasons and the plan text are under "Technical Details". The
   verdict is read from the scan's table: `scan --json` (bootc-migrate
   9803b28) does not carry it. Continue is disabled unless the verdict is
   YES and the plan's `Route:` is implemented. On a package host, the dry
   run `rebase --target-image IMAGE --dry-run --accept-cross-base` takes
   the place of the scan. Its `Package host decision:` line gives the
   verdict, and its REFUSED or WARNING lines give the reasons. The "What
   Will Happen" list then adds that programs from the package manager do
   not move over.
4. **Confirm**: the user types the system's name or `migrate`.
5. **Migrate**: `pkexec bootc-rebase rebase --target-image IMAGE`, stdin
   `/dev/null`. A package host adds `--accept-cross-base`. No package moves
   over on that route, so Ubuntu to Fedora loses nothing more. A progress
   bar shows four stages (check, download, install, boot menu), which the
   app reads from the tool's output markers (`Pulling`, `[phaseN]`,
   `[deploy]`, `Bootloader:`, and `=== Step N/8` on a package host). stdout and stderr
   stream into a log under "Show Details". Exit 0 offers "Restart Now" and
   "Restart Later" (`systemctl reboot` on the host, unprivileged through
   logind). The page also says that the current system stays in the boot
   menu as the previous entry. Any other exit shows a plain reason and the
   next step. The app knows these reasons: no space ("Free up space and try
   again"), network, and a dismissed password prompt. "Try Again" checks
   the same system again. The last stderr line is under "Technical
   Details". When the user quits during the move, the app asks first.
6. **Go back**: after a package host switched, the app on the new system
   offers the old system again. The probe runs `bootc-rebase status`,
   unprivileged, on a booted bootc system. A `Rollback entry:` line means
   that a "Previous system" entry exists, and `Migrated from:` gives its
   name. The choose page then shows "Go Back to NAME" above the offers.
   The user confirms in a dialog, and the app runs `pkexec bootc-rebase
   undo --reboot`. That command makes "Previous system" the default boot
   entry and puts back the old firmware boot order. Then it restarts the
   computer. The files in `/home` stay, because both systems use the same
   `/home`. If the command fails, a message tells the user to pick "Previous
   system" in the boot menu.
   Under it, "Remove NAME" deletes the old system permanently. After a
   confirmation dialog, the app runs `pkexec bootc-rebase commit --apply
   --yes`. That command deletes the old system's own folders and its
   "Previous system" boot entry. It keeps `/home` and every folder that the
   new system still uses. Then the two rows go away.

`bootc-rebase` is bundled as `/app/libexec/bootc-rebase` and run as
`<app-path>/libexec/bootc-rebase`, `app-path` being the `[Instance]` key of
`/.flatpak-info` (the host path of `/app`). Outside the Flatpak it is
`$TUNAOS_BOOTC_REBASE`, else `bootc-rebase` on `$PATH`. A user (`--user`)
installation keeps that binary in the user's home, writable by the user,
and `pkexec` runs it as root; a system installation keeps it root-owned.

The `data/catalog.json` copy must equal `../catalog/catalog.json` byte for
byte (`tests/test_migrate.py` fails otherwise; `cp ../catalog/catalog.json
tunaos_media_writer/data/catalog.json` after a catalog change). The Flatpak
installs `../catalog/catalog.json` itself.

## Run from source

```bash
cd linux
python3 -m tunaos_media_writer --fake-helper tests/fake_helper.py   # fake helper, no udisks2
TUNAOS_MEDIA_HELPER=/path/to/tunaos-media-helper python3 -m tunaos_media_writer
TUNAOS_BOOTC_REBASE=/path/to/bootc-rebase python3 -m tunaos_media_writer   # migrate with that binary
```

Needs GTK ≥ 4.10 and libadwaita ≥ 1.5 (Ubuntu 24.04 works; the Flatpak ships
GNOME 51). `--fake-helper PATH` runs that executable instead of the helper
and skips udisks2; the fake helper's "drives" are image files under
`$FAKE_HELPER_DIR`. The migrate mode has no fake switch in the app: the tests
put `tests/fake_host.py` first on `PATH` as `flatpak-spawn`, `pkexec`,
`bootc` and `systemctl`, and as `bootc-rebase` under a fake `app-path`.

## Links from projectbluefin.io

`bluefin-media-writer://build?target=ID` (the desktop file registers the
scheme; `Exec=bluefin-media-writer %u`) and `--target ID` open the app on that
catalog target and wait on the USB-stick step; see
[`../helper/PROTOCOL.md`](../helper/PROTOCOL.md#opening-the-app-on-a-target). The app is a
unique `GApplication` with `HANDLES_COMMAND_LINE`, so a link opened while it
runs is forwarded to the running window and the second process exits.

```bash
python3 -m tunaos_media_writer --fake-helper tests/fake_helper.py --target yellowfin:kde:linux/amd64
python3 -m tunaos_media_writer 'bluefin-media-writer://build?target=yellowfin%3Agnome%3Alinux%2Famd64'  # to the running one
```

## Tests

```bash
cd linux
python3 -m pytest                      # protocol, catalog, flow, controller (fake helper), migrate (fake host), real GLib loop
xvfb-run -a dbus-run-session -- python3 tests/ui_smoke.py --out /tmp/shots   # walks all steps of both modes, PNG per step
sudo python3 tests/loop_e2e.py         # udisks2 loop device: unmount → OpenDevice → write --fd → verify
```

`loop_e2e.py` never touches a real disk: it creates a file-backed loop
device, mounts a FAT filesystem on it, and runs the controller's write step.
With `TUNAOS_MEDIA_HELPER` set it uses the real helper, which must be built
with `-tags testdevices` (it then accepts the loop device through
`TUNAOS_MEDIA_HELPER_TEST_DEVICES`; release builds ignore that variable).

## Build the Flatpak

```bash
flatpak-builder --user --install-deps-from=flathub --force-clean \
  --repo=repo build linux/io.projectbluefin.MediaWriter.yml
flatpak build-bundle --runtime-repo=https://dl.flathub.org/repo/flathub.flatpakrepo \
  repo Bluefin-Media-Writer-Linux-x86_64.flatpak io.projectbluefin.MediaWriter
```

The helper module downloads Go modules, so it builds with `--share=network`
(fine for our own bundle; Flathub would need vendored sources).

The `bootc-rebase` module builds [`../bootc-migrate/`](../bootc-migrate/)
from this repository (a `dir` source). Thus each bundle carries the
`bootc-rebase` of its own commit, and no pin needs an update.
The binary runs on the host, not on the GNOME runtime. It is a fully static
musl binary with vendored OpenSSL. The module pins Rust 1.100.1 (`rustc`,
`cargo`, `rust-std` for the GNU and musl targets) and musl 1.2.6 by URL and
sha256. The build fails if the result has a dynamic loader.
Crates download with `--share=network`.

CI: [`.github/workflows/linux.yml`](../.github/workflows/linux.yml)
(also triggered by `catalog/**` for the embedded copy check, by
`bootc-migrate/**` for `bootc-rebase`, and by `iso-builder/safedrives/**` for the helper)
builds x86_64 and aarch64 bundles in `ghcr.io/flathub-infra/flatpak-github-actions:gnome-51`,
then installs each bundle on a clean runner and runs, inside the sandbox, the
helper (`version`, `drives`, `catalog`), the pytest suite against the
installed code, and the UI smoke (screenshots uploaded as
`media-writer-linux-screenshots-<arch>`). The release workflow does not call
it, so no release includes the Linux bundle.

## Signing

The bundle is unsigned. CI uploads each bundle as a workflow artifact
(`Bluefin-Media-Writer-Linux-<arch>.flatpak`), not as a release asset, and no
release `SHA256SUMS` lists it. The job summary of each build shows the
bundle's sha256.

## Not covered automatically

- The polkit prompt itself (CI and the loop test run with root authority).
- Writing a physical USB stick.
- A real `bootc-rebase rebase` (run it only on a disposable bootc VM) and the
  host's polkit prompt for it; the tests run the real command lines against
  `tests/fake_host.py`.
