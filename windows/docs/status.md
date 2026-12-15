# Verification status — what is proven, on what evidence

This page carries the detailed red/green state that used to live in the
README: what has been proven end-to-end, on which rigs, with which caveats.
The [ROADMAP](../ROADMAP.md) says where the project is going; this page says
what the evidence supports today. The verification ladder itself is defined
in [milestones.md](milestones.md).

## Current release and acceptance boundary — 2026-11-02, release updated 2026-11-22

Update, 2026-12-04: the current release is
[Bluefin Media Writer 26.12.0](https://github.com/projectbluefin/media-writer/releases/tag/media-writer-v26.12.0),
published from this repository. Its Windows download is
`Bluefin-Media-Writer-Windows-x64.msi`. The boundary below records the last
wootc-repository release; it does not by itself prove the MSI.

The latest full release in the wootc repository is
[`v0.1.0-alpha.2`](https://github.com/tuna-os/wootc/releases/tag/v0.1.0-alpha.2),
published on 2026-11-21. Its primary downloads are the native
`*-Installer-Setup.exe` setups and `native-SHA256SUMS`. `wootc-legacy.exe`, the
Wails build, is in this release only. Its gate run
([44935879205](https://github.com/tuna-os/wootc/actions/runs/44935879205))
installed the build from its GUI in a Windows 11 VM. The VM then booted Linux
from `root.disk` and then the graduated native disk. The earlier
`v0.1.0-alpha.1` (2026-08-22) has only the Wails executables.

The native package cutover (#345) merged and closed on 2026-10-31. The
`v0.1.0-alpha.2` gate does not prove the accessibility, hardware, offline,
soak and full-cycle gates. Issue #688 tracks the post-cutover
defects in authority and publisher policy.

The maintainer reaffirmed VM-first as an RC requirement on 2026-10-30 in
[#596](https://github.com/tuna-os/wootc/issues/596#issuecomment-6514382140).
Closure of #178 does not establish complete acceptance here.
That still needs a desktop on Windows, persistent work, and native promotion of the same system.
The soak has no recorded start; earlier native/Wails passes cannot count.

The following dated records remain historical evidence. References below to
#209 or #399 as open describe their old run context; both issues are now
closed. Neither closure upgrades an old matrix row to a candidate pass.

The native-cycle matrix below records Windows seed → deploy → native Linux boot
→ seeded file readable from Linux. It does not prove Phase 1 inside Windows.
[ADR 0004](adr/0004-restore-vm-first-product.md) needs a usable Linux VM,
with persistent user work, before native promotion. That gate remains open.

## Development-worktree checks — 2026-11-02

These checks exercise the current source work. They are not a released artifact,
hosted matrix acceptance, or permission to open a support-policy gate.

| Check | Observed result and boundary |
|---|---|
| Full fast tier | Passed Bats, Python and Go modules, including catalog synchronization, recovery, import and session controls. |
| PowerShell | Repository syntax lint, the new native observer parser, and all 136 PowerShell unit checks passed on Linux; not Windows mutation proof. |
| Native shell components | All 195 portable shell tests passed. Native/UI test projects cross-built; actual WinUI execution/setup remains unproven. |
| Legacy frontend | All 65 mock-backed GUI cases passed. Browser interaction also exercised editable secondary profiles, duplicate refusal and corrected input contrast; not native Windows proof. |
| Mounted migration scripts | Isolated Corral Ubuntu VM running privileged Fedora containers: main suite 90/90, auxiliary folder/profile suites 6/6, 6/6 and 12/12. Actual ordinary-user Documents editing/reopen, preserved Windows originals, collisions and refusal paths were exercised on seeded files, not real BitLocker. |
| Linux credential backend | Actual isolated Secret Service creation/reopen and locked, missing-keyring and unavailable-service states exercised. This does not prove a real authenticated browser/application session. |

The fixture for nested Windows reached a Windows lock screen, but lacked a
usable control channel for QGA. This record claims no pass for a native Windows full-cycle,
real BitLocker/TPM, signed setup, firmware mutation or VM promotion of the same system.

## Phase 1: Linux inside Windows

| Gate | Status | Evidence as of 2026-09-26 |
|---|:--:|---|
| Windows-hosted VM readiness | 🟡 | Experimental helper preflight passed under nested WHPX: both disks, DHCP, scratch mounts, and matching serial/IPC marker; full target desktop unproven |
| Persistent target preparation and first desktop | ⚪ | No complete Windows-hosted target desktop proof yet |
| Guest work survives VM restart and native promotion | ⚪ | Same-disk lifecycle and migration acceptance remain open |

The [Windows preflight evidence](experiments/vm-first-2026-09-26.md#experiment-3-windows-hypervisor-prerequisites)
used a disposable target and scratch disk. It did not install a distro.
The 2 GiB helper reached its readiness marker in 396 seconds and powered off.
These nested-server timings do not measure performance on older PCs.
A helper result does not prove Phase 1.

## Installer-medium payload spike — blocked, 2026-11-28

The plan is to write the CI-qualified installer medium (tunaOS ADR 0018) into
`root.disk` with `tunaos-media-helper medium`, instead of the deployer's
`bootc install`. The spike has no code yet, because it has no input:

- tunaOS publishes no installer OCI image yet. `image-installer.yml` keeps the
  publish step off until the owner confirms the media types.
- The pass check is a `run-e2e.sh` run on the KVM rig. That run must boot the
  live session of the medium from `root.disk` under Secure Boot.

Start the spike when one installer image for `bonito:gnome` is on ghcr.io.
Until then, the deployer and fisherman stay the only payload.

## "Replace Windows", stage 1 — unproven, 2026-12-04

The plan in media-writer#35 is "keep, then reclaim". Stage 1 is in the source.
The app shows a new choice on the account page. When the person selects it,
the install shrinks C: and makes two empty partitions for Linux after C:. The
partitions are a 2 GiB `/boot` and a root of the same size as `root.disk`.
Windows stays, and `root.disk` stays on its drive.

- The receipt is `linux-room.json` in the protected receipt folder of
  ProgramData. A copy for Linux is at `<storage>\wootc\install\linux-room.json`. Stage 3
  reads the two partition GUIDs from this copy.
- Uninstall with "give the space back" deletes the two partitions and extends
  C: to its earlier size.
- Status: unproven. Only the tests ran, and they replace the storage commands
  with mocks. No `windows-e2e` cell has measured C: before and after on a real
  Windows VM.
- The proof cell is the `replace_windows` input of `windows-e2e-nightly.yml`,
  with `gui_install`. The cell does a full Windows install on a 160G disk. It
  checks C: and the two partitions after the install. Then it runs the
  uninstaller with `-remove-partition` and checks that C: has its earlier size.
  In this cell, the failed checks of the migration suite are warnings. A fresh
  install signs in to Windows as "Docker", but the account for Linux is
  "wootc". The GUI nightly on main checks the migration.

## "Replace Windows", stage 3 — unproven, 2026-12-05

Stage 3 moves Linux from `root.disk` into the two partitions of stage 1. The
decision is in media-writer#35: copy the current system, block for block. The
first supported system is ostree with an xfs root. Its `/boot` is xfs or ext4.
A composefs system has its own section below.

- `wootc.exe graduate` arms the move. It checks the room, writes
  `wootc_graduate=<boot>,<root>` into `EFI\wootc\grubenv` and arms the one-time
  boot of the wootc entry. No screen offers it. `replaceWindowsOffered` stays
  false on every channel.
- GRUB clears the variable before the kernel starts, so the move runs once.
- In the Phase 2 initramfs, `wootc-graduate.service` runs after the attach of
  `root.disk` and before `sysroot.mount`. The static binary is
  `payload/graduate`. Before it writes, each partition must match the kernel
  command line and `linux-room.json`. It checks the GPT type, the size, the
  place after C: and the disk GUID. The partition must have no signature, or
  only its own recorded partial copy. Then it copies `/boot` and root. It
  reads both back and compares them. It updates the fstab and the boot
  entries of the copy. Then it gives each copy a new UUID. The record is
  `\wootc\install\linux-graduation.json`, with the state `copying`,
  "failed", "graduated" or `refused`. The log is `linux-graduation.log`.
- Each copy keeps the filesystem of its source. Yellowfin has an ext4 `/boot`
  and an xfs root. For ext4, the Phase 2 overlay brings the e2fsprogs of the
  image. A missing UUID tool stops the move before it writes.
- Each file of the move in `\wootc\install` gets the security descriptor of
  `state.json`, which Windows made. Without it, Windows refuses the whole
  folder (run 47502546559).
- A refusal also goes into the record, with the state `refused` and the reason.
- After a power loss, the record stays at `copying`. The next Phase 2
  boot clears the partial copy before it mounts root.
- `wootc-esp-sync` adds a native entry (`EFI/wootc/native-*`, root on the
  partition, no `loop=`) and makes it the default of the wootc menu. The Phase
  2 entry and Windows stay on the menu. Windows Boot Manager stays the firmware
  default.
- A native boot mounts the Windows volume only, for the User Data Bridge.
- Every uninstall refuses with exit code 3 while the record says
  "graduated", also one without `-remove-partition`. A plain uninstall would
  delete the boot entry and `EFI\wootc`, so Linux would no longer start.
  `-remove-partition -remove-linux` is the explicit choice to delete Linux with
  the space. The give-back then accepts a root that grew after graduation. Run
  47532598187 did not record the program that made the growth. The evidence
  supports `bootc-generic-growpart` as the most likely cause, but does not
  prove it. This applies only to a room recorded as graduated; `/boot` keeps
  its exact size.
- Status: unproven. The Go tests run the copy and every refusal on files. The
  bats and Python tests run the boot and menu parts. No
  `windows-e2e` cell has run it.
- The proof cell is the same `replace_windows` input of
  `windows-e2e-nightly.yml`. After the first Phase 2 boot it arms the move
  and checks the record. It returns to Windows and boots the native entry.
  It checks that root is the partition with no `loop=`. Then it checks that uninstall
  refuses both with and without `-remove-partition`, and that the partitions and boot files stay. The last uninstall uses
  `-remove-partition -remove-linux`.

## "Replace Windows", stage 4 (Remove Windows): engine and E2E stage, unproven, 2026-12-10

Stage 4 deletes Windows and gives its space to Linux. The decisions are in
#35 (comments 7443807905 and 7443812991). The engine is
`wootc-graduate remove-windows`. The Linux app dialog (#376) starts it. The
`remove_windows` input of `windows-e2e-nightly.yml` tests it. No E2E run has
passed it in this repository yet (not run).

- The app offers it after 3 native boots and 24 hours. In E2E drive mode,
  there is no wait. `wootc-remove-windows.service` counts the boots. The deployer
  enables it, so that the boots count before the offer. Until the person
  confirms, it only counts the boot. It also writes the status to
  `/run/wootc-remove-windows-status.json`, which every user can read. The
  Linux app reads that file, because the desktop user cannot read the GPT.
- The person gets a notification when the offer is available. At each login,
  `wootc-remove-windows-notice` reads `/run/wootc-remove-windows-status.json`
  and shows one notification to an administrator. A click opens the dialog.
  After two "Not now" answers, or after the removal starts, it shows no more
  notifications. The E2E cell checks that the notice is due before the removal
  and stops after it. A unit test checks the notice logic without a desktop.
- The app offers it only on a disk with one Windows. That disk has one data
  partition of the Windows type, one MSR at most and one WinRE at most. On a
  disk with more, the app shows why. A PC with a D: data partition does not
  get stage 4. A PC with a second recovery partition does not get it either.
- After the confirmation, it copies each bridged folder into Linux. When an
  app keeps a folder open, it stops with a message that names the app. The
  next run continues. It turns
  off the bridge, drops `wootc.host_uuid=` from the native entry, and puts the
  Linux firmware entry first. Then the computer restarts.
- On a boot without Windows, it deletes C: and the MSR in one GPT write. This
  is the commit point. It identifies each partition by the room receipt and
  by its GPT type. It refuses a partition that is in use.
- A new partition in the space of C: becomes `/var`. The next boot copies
  `/var` in the initramfs (`wootc-varmove.service`), compares the copy and
  adds it to the fstab. The next try clears a copy that stopped and copies again. When
  `/var` does not move after 4 tries, the removal stops with the reason and
  does not restart again. Linux then keeps `/var` on the root partition.
- Then it deletes WinRE, and root grows into its space. It deletes only the
  WinRE partitions that it recorded at the confirmation. It refuses when they
  changed, or when it cannot check that they are not in use. Last, it removes the
  Windows Boot Manager entry, `EFI/Microsoft` and the Phase 2 files.
- Each step writes its stage to `/var/lib/wootc/remove-windows.json` on the
  Linux root. Until the commit point, Windows still starts after a refusal.

### A composefs system: Bluefin Dakota (#232)

The code for `ghcr.io/projectbluefin/dakota:stable` is in place. No E2E run
has carried it through yet. Thus only E2E drive mode allows it, and the app
refuses it for real users. The design is in
[#232](https://github.com/tuna-os/escape-hatch/issues/232#issuecomment-7722788563).

- Dakota has no `/boot` filesystem. `root.disk` holds an ESP and one ext4
  root. The boot entries and the kernels of bootc are in the `/boot` folder of
  root. Thus stage 3 copies only root, when the command line has
  `composefs.digest=` (or `composefs=`). The 2 GiB `/boot` partition stays
  empty. The record has an empty `/boot` pair.
- The block copy keeps the composefs objects and their fs-verity data. Thus
  `composefs.digest=` does not change. The fix-ups edit the entries in
  `/boot/loader/entries` of the copy and the fstab of each deployment
  (`state/deploy/*/etc/fstab`).
- `wootc-cfs-boot sync` writes the menu. After the move it adds one native
  entry for each bootc entry, and the first one is the default. A native entry
  boots the deployer kernel with `phase2-overlay.cpio`, as Phase 2 does,
  because the Fedora shim trusts only that kernel. The Phase 2 entries stay as
  the way back. Each boot renders the entries of the system that it started.
  Thus a `bootc upgrade` on the native system gets to the menu.
- Stage 4 moves the stateroot `/var` (`state/os/default/var`). bootc does not
  mount a `/var` from fstab. Thus `wootc-cfs-var.service` in the overlay
  mounts the `/var` partition on the stateroot folder before
  `bootc-root-setup.service`. If this mount fails, the boot stops.
- The E2E cell records `bootc status` and `bootc upgrade` on the native boot
  (`linux-native-bootc.txt`). This record is not a gate.
- Not done: the native system keeps the deployer kernel. A kernel update of
  the image does not get to the native boot. Phase 2 has the same limit.

## A new volume for Linux on a BitLocker C: (unproven, 2026-12-15)

Some PCs have only one drive, and BitLocker encrypts the whole drive C:.
Linux cannot start from a file inside that encrypted drive. The native
installer now offers a new, unencrypted volume for Linux when all these
conditions are true:

- BitLocker has fully encrypted C: (100 percent), and its protection is on
  or off.
- No other unencrypted volume can hold Linux.
- The active policy allows the offer. Only E2E drive mode sets it until an
  E2E run proves the case.

The offer uses the drive letter C: because C: gives the space. Linux is
never stored on C:. At install time the engine:

- reads the recovery key of C: and stores it before any change. Without the
  key, nothing changes;
- keeps 20 GB free on C: for Windows, and refuses before any change when
  C: has less room;
- shrinks C: and formats a new NTFS volume, `wootc-data`, from the free
  space. C: stays encrypted. A receipt records the volume, so "give the
  space back" can remove it later;
- turns Device Encryption off on the new volume only. It continues after
  two readings in a row show that the volume is clear;
- moves the install state to the new volume and runs the install there.

Status: unproven. This change comes from tuna-os/escape-hatch#242. The cell
is the nightly with `bitlocker=on` and `gui_install`.

## Historical native-cycle evidence (KVM E2E rig: Windows 11 + TPM 2.0 + Secure Boot)

These runs armed native installation from Windows. Earlier reports called that
step “Phase 1”; they did not run the installed Linux desktop inside Windows.

- ✅ **Arm (rung 1):** the real `wootc.exe` arms a virgin Windows VM over QGA —
  root disk, signed chain, one-shot BCD, `state.json = armed` (24/24).
- ✅ **Deploy:** the Secure Boot chain launches the deployer and fisherman lays
  down a full bootc image into `root.disk` — every post-deploy check passes
  (dracut hook, services, loop-root BLS args, ESP kernel-sync, `host-esp.conf`).
- ✅ **Native Phase-2 boot (rung 2):** the signed Windows BCD → shim → GRUB
  chain boots the installed Bluefin system from the NTFS-hosted `root.disk`.
  The initramfs mounts NTFS with the kernel driver, attaches the raw disk with
  `losetup`, resolves the root UUID, runs OSTree prepare-root, switches to the
  real deployment, reaches the graphical system, and exposes Linux QGA.
- ✅ **Graduate to native disk (Phase 3 / rung 3):** the VM boots Phase 2,
  independently verifies a blank `/dev/sdb`, runs the native `bootc install`,
  reboots into the graduated system, and confirms the file seeded in Windows
  survived onto the native disk — Windows and `root.disk` untouched (29/29).
- ✅ **GUI-driven native cycle:** native install → native Linux boot →
  graduation, armed by the **real `wootc.exe` GUI** (drive mode),
  green end-to-end on `bluefin:lts`. The timelapse on the
  [walkthrough page](https://tuna-os.github.io/wootc/e2e/latest/) is that run.
- ✅ **E2E-gated releases:** `v0.1.0-alpha.1` was published only after a fresh
  full GUI-driven run passed on the exact tagged commit; nightly green runs cut
  automatic pre-releases from the SHA they proved.

Native shell controls have UI Automation and xUnit tests. Migration bridges and the planner have
unit coverage. These component checks do not prove the VM desktop or that user
work survives a change from VM to native boot.

The GUI follow-up [run 36255744397](https://github.com/tuna-os/wootc/actions/runs/36255744397)
proved the expired-password repair, an interactive Windows session, and GUI launch.
It then timed out on the management screen without an Install click.
The app classified staged payload files as a previous installation. [Issue #399](https://github.com/tuna-os/wootc/issues/399)
remains open; this run did not reach the deployer or Linux.

The later [GUI run 36265248670](https://github.com/tuna-os/wootc/actions/runs/36265248670)
passed on `7e13b976651893e3079959c76e8314a83652a39e` (2026-09-26).
It restored Windows 11 with BitLocker off and repaired password expiry in the fixture.
It observed an interactive session and clicked Install through the real Wails GUI.
The deployer completed, then installed Bluefin `lts` booted.
The run graduated Linux to a blank disk that the harness had verified.
The graduated system booted from a non-loop root and retained this run's file from Windows Documents.

The failure ledger was empty and the publish job uploaded the timelapse.
The retained [provenance and pass marker](experiments/evidence/2026-09-26-gui-native-cycle/provenance.json)
bind that evidence to its source and artifact.
This was a branch dispatch; #399 requires three passes on the main schedule.
It ended in graduated Linux, so it does not prove a Windows return after graduation.

It does not prove the Windows-hosted VM journey, a GUI editor save, the new installed-boot record, or the WinUI shell.
Later candidates still need their own gates.

The full-install native follow-up [run 36290894695](https://github.com/tuna-os/wootc/actions/runs/36290894695)
passed on `b90e46b` (2026-09-27, #423). The firstboot service in Linux
succeeded and wrote `healthy`. After Windows returned,
`wootc.exe status` also reported `healthy`.
This was the scripted native cycle with BitLocker off. It does not resolve
the GUI failure in #399. An edit of Documents with BitLocker and Phase 1
inside Windows still need evidence.

## Native Windows preview components, 2026-09-27

[Run 36328543336](https://github.com/tuna-os/wootc/actions/runs/36328543336) passed all nine native jobs on head `7aee354`.
The tested merge and build identity was `68e6f452`.
It observed RPC at startup after peer authentication.
It did not create an installer root. ACLs stayed the same. It refused malformed records.

Each package passed the startup check for its brand.
These are component checks with the same elevated user.
Interactive UAC, original-user collection, the minimum OS, and the full native journey remain open.
[The source record](experiments/evidence/2026-09-27-native-serving-readiness/hosted-7a/provenance.json) retains the exact source, jobs, and artifact hashes.
This September component run used Wails as the default. The later native cutover is described above; #343 and #344 still require their own acceptance evidence.

## Build/test matrix

Red/green status per combination, from the KVM E2E rig (laptop runners) and
the hosted-runner matrix (`.github/workflows/windows-e2e-matrix.yml`). Legend:
✅ proven green · 🟡 in progress / partially proven · 🔴 known-red (tracked
issue) · ⚪ not yet run.

**Last full matrix sweep: 2026-07-25 — 12 of 22 cases green**, with targeted
re-runs since (dates on the affected rows).

> ⚠️ **The ✅s below predating 2026-07-27 are currently UNVERIFIED** (per-row
> exceptions are called out — e.g. the `dakota` composefs cell was re-proven on
> the failure-ledger harness on 2026-08-02). Until commit
> `3d7f9e2`, `fail()` only printed — a failed check that did not itself
> abort could not stop the run reaching "ALL TESTS PASSED". A real BitLocker run
> was recorded PASS with `[FAIL] User data NOT visible in Phase 2 $HOME` in its
> own log, which is the North Star assertion itself. The harness now records
> every failure to a ledger and gates the banner on it, so this class of false
> green cannot recur — but the counts above were produced by the old harness and
> are being re-run. Treat them as claims awaiting evidence, not as status.

> ℹ️ **Resolved (2026-07-27):** the hosted-runner TPM blocker
> ([#59](https://github.com/tuna-os/wootc/issues/59)) was ours, not GitHub's —
> our sshd wrapper took PID 1 from `tini`, so `swtpm`'s `-d` daemonization never
> wrote its pid file and dockur silently disabled TPM. Fixed in `4a087eb`;
> GitHub-hosted runners are back in scope.

**Historical native-cycle matrix** (Windows 11 Pro, Secure Boot + TPM 2.0):

| Image family | Backend / rootfs | Native arm | Deploy | Phase-2 boot | Phase-3 graduate | GUI-driven native cycle |
|---|---|:--:|:--:|:--:|:--:|:--:|
| `bluefin:lts` | ostree · ext4-sealed | ✅ | ✅ | ✅ | ✅ (29/29) | ✅ |
| `yellowfin:gnome` (EL10) | ostree · ext4-sealed | ✅ | ✅ | ✅ | ✅ | ⚪ |
| `yellowfin:kde` / `:xfce` (EL10) | ostree · ext4-sealed | ✅ | ✅ | ✅ | ⚪ | ⚪ |
| `bonito:gnome` / `:kde` / `:niri` (Fedora) | ostree · **xfs** (unsealed) | ✅ | ✅ | ✅ | ⚪ | ⚪ |
| `dakota` | composefs-native | ✅ | ✅ | 🔴 [#209](https://github.com/tuna-os/wootc/issues/209) | ⚪ | ⚪ |
| `marlin` (Arch) / `flounder` (Debian) | ostree · xfs (unsealed) | ✅ | 🔴 | ⚪ | ⚪ | ⚪ |
| `bazzite:stable` (Bazzite-branded GUI) | ostree · GRUB2, Universal Blue MOK | ✅ | ✅ | ✅ | ⚪ | ✅ ([38792319332](https://github.com/tuna-os/wootc/actions/runs/38792319332), 2026-10-15) |
| `bazzite-deck:stable` (Bazzite-branded GUI) | ostree · GRUB2, Universal Blue MOK | ⚪ | ⚪ | ⚪ | ⚪ | ✅ ([38844455285](https://github.com/tuna-os/wootc/actions/runs/38844455285), 2026-10-16) |
| `bazzite-nvidia-open:stable` (generic catalog) | ostree · GRUB2, Universal Blue MOK | ⚪ | ⚪ | ⚪ | ⚪ | ⚪ (not run) |
| `bazzite-nvidia:stable` (generic catalog) | ostree · GRUB2, Universal Blue MOK | ⚪ | ⚪ | ⚪ | ⚪ | ⚪ (not run) |
| `aurora:stable` (Aurora-branded GUI) | ostree · GRUB2 | ✅ | ✅ | ✅ | ⚪ | 🟡 generic exe only ([32613697020](https://github.com/tuna-os/wootc/actions/runs/32613697020), 2026-08-23) |
| `bluefin:stable` (Bluefin-branded GUI) | ostree · GRUB2 | ✅ | ✅ | ✅ | ⚪ | 🟡 generic exe only ([32604804979](https://github.com/tuna-os/wootc/actions/runs/32604804979), 2026-08-22) |

`bluefin:stable` and `aurora:stable` now queue the MOK enrollment of the Universal Blue key too (`mokEnroll` in `app/data/images.json`).
Their kernel is Fedora-signed, but both ship akmods modules signed by `/etc/pki/akmods/certs/akmods-ublue.der`.
In hosted run [39886118219](https://github.com/tuna-os/wootc/actions/runs/39886118219) (`bluefin:stable`, Secure Boot on), the deployer skipped the enrollment, and the kernel refused `v4l2loopback`, so Phase-2 `systemd-modules-load.service` failed.
The green cells above predate that change; no run with the enrollment has been made for either image yet.
`dakota` ships no akmods cert, and this change does not touch it.

`bazzite:stable` has a green GUI run on 2026-10-15, [38792319332](https://github.com/tuna-os/wootc/actions/runs/38792319332).
It ran on `b102db9`, the head of PR #609, which also contains the launch fix of PR #516.
The harness built the Bazzite-branded installer, and the GUI clicked Install.

The deployer queued the MOK enrollment, and the harness drove MokManager.
After the enrollment, Phase 2 started with the Bazzite kernel under Secure Boot.
Linux read the Documents file from this run, and then Windows started again.
Phase 3 was off, and the image download on Windows (`WOOTC_PRELOAD=0`) was off.

The earlier green run was [32679831098](https://github.com/tuna-os/wootc/actions/runs/32679831098) on `4fd4bc8` (2026-08-24).
On 2026-10-15, [38803985996](https://github.com/tuna-os/wootc/actions/runs/38803985996) also passed with the branded deployer menus of PR #610.
`bazzite-deck:stable` has a green GUI run on 2026-10-16, [38844455285](https://github.com/tuna-os/wootc/actions/runs/38844455285), on `139c29a`, the head of PR #633.
The GUI install, the deploy, MokManager under Secure Boot and Phase 2 passed.
Linux read the Documents file from this run, and then Windows started again and `wootc.exe status` said healthy.

On 2026-10-16, [38832644743](https://github.com/tuna-os/wootc/actions/runs/38832644743) ran on `main` with the scratch sizing of PR #629 (`97552e0`).
The GUI install and the deploy passed. MokManager enrolled the key, and Phase 2 started under Secure Boot.
Then Windows started again, and `wootc.exe status` said healthy.
That run was inconclusive because the Phase-2 guest agent never answered, so the harness could not read the Documents file in Linux.

The deployer had also warned that `qemu-ga` was absent after the ntfs-3g injection.
That warning was a probe defect: the image ships `/usr/bin/qemu-ga`, and the `bazzite:stable` run that passed logged the same warning.
[#633](https://github.com/tuna-os/wootc/pull/633) fixes the probe. Its run above has the guest agent and the user-data check.
Before that, [38804321935](https://github.com/tuna-os/wootc/actions/runs/38804321935) (2026-10-15) stopped when the deployer ran out of space.
The [test record for the Bazzite brand](branded-walkthroughs.md#bazzite-brand-test-record) has each check.

The Aurora and Bluefin current runs installed their image through the GUI.
Phase 2 started, and then Windows started again. Phase 3 was off.
Both runs used the generic `wootc.exe`. The hosted job did not build the brand installer for each image before 2026-08-24.
Thus they prove the image, not the Aurora or Bluefin installer.

[#226](https://github.com/tuna-os/wootc/issues/226) needs a green GUI run of each `branded-*` cell in `tests/e2e/matrix.tsv`.
None of the three cells has that run yet.

`dakota` (composefs-native) went green on the failure-ledger harness —
composefs full chain, run `30710282014` (2026-08-02);
[#28](https://github.com/tuna-os/wootc/issues/28) is closed. Its Phase-2
**first boot after a clean GUI deploy** currently hangs CPU-bound
([#209](https://github.com/tuna-os/wootc/issues/209), 2026-08-22) — being
root-caused for v0.2.0-alpha. `marlin`/`flounder` fail in
`bootc install` with *"bootupd is required for ostree-based installs"*: they are
ostree images that ship no `bootupd`.

On 2026-11-20 `dakota` went back to `experimental` in the catalog (now the `windows-x86_64` block in `../catalog/catalog.json`).
The `dakota:stable` re-run 44702635033 deployed and booted Phase 2.
Then user data, the first-boot record and the return to Windows all failed ([#752](https://github.com/tuna-os/wootc/issues/752)).
It returns to green when a run passes.

**Axes** (against the EL10 / `bluefin:lts` baseline):

| Axis | Status | Notes |
|---|:--:|---|
| Windows 11 Pro | ✅ | primary proven path |
| Windows 11 Home / Enterprise / LTSC | ✅ | all three green on EL10 |
| Windows 10 Pro | ✅ | green in 37 min via the restored Windows base image |
| Windows 10 Home / Enterprise / LTSC | 🔴 | Setup stops on its edition picker — the answer file's product key matches no image in the ISO for those editions — [#58](https://github.com/tuna-os/wootc/issues/58) |
| Root filesystem: `xfs` (unsealed) | ✅ | mounted with explicit `-t` (a typeless mount tried ext4 on xfs) |
| Root filesystem: `ext4` (sealed, fs-verity) | ✅ | proven sealed default |
| Root filesystem: `btrfs` (sealed) | ✅ | green cell on bonito via `wootc.filesystem=btrfs` (2026-08-22); blocked on EL10 kernels whose out-of-tree btrfs kmod is rejected under Secure Boot |
| Encryption: none | ✅ | |
| Encryption: `tpm2-luks` | 🟡 | [#33](https://github.com/tuna-os/wootc/issues/33) fixed (`bffd284`, 2026-08-10) — Phase-2 dracut regen works; green cell re-verification pending under the failure-ledger harness |
| BitLocker FDE (unencrypted-volume path) | ✅ | refusal path green 2026-08-22; full install path is the v0.3.0-beta gate — [#34](https://github.com/tuna-os/wootc/issues/34). Setup carves unencrypted volume E: for `root.disk` while C: stays encrypted |
| Secure Boot `db`: 2011 / 2023 / both / none | ⚪ | harness cells landed for [#322](https://github.com/tuna-os/wootc/issues/322) (`firmware_db=` in `tests/e2e/matrix.tsv`). The VM firmware gets each `db`, and Windows reads it back before the run. 2011, 2023 and both must boot the dual-signed shim. The none cell has no third-party CA, so the app must refuse with nothing written. No hosted run yet |
| Offline (`-nic none`, pre-downloaded image) | ⚪ | code path shipped (branded builds / `WOOTC_PRELOAD=1`); matrix axis tracked as [#217](https://github.com/tuna-os/wootc/issues/217) |

The historical native chain passed on `bluefin:lts` through the script path
(29/29) and the real GUI. It checked the seeded file after native deployment,
Phase-2 boot, and Phase-3 graduation. Upstream discontinued `bluefin:lts`, so the
release gate now exercises that native chain on `bluefin:stable`. It does not
establish the Windows-hosted Phase-1 journey.

## Running the E2E yourself

The E2E harness drives a Windows 11 VM (via
[dockur/windows](https://github.com/dockur/windows)) over the QEMU Guest
Agent — no guest networking required. It needs a host with KVM, UEFI Secure
Boot, and TPM 2.0.

```bash
just remote-sync               # push + reset a runner to origin/main
just remote-e2e                # fresh install + deploy (~30 min)
just remote-e2e-quick          # reuse the installed disk (~5 min)

just remote-logs               # tail the run
just remote-serial             # watch the deployer serial console
just remote-status             # grep PASS/FAIL markers
```

Every E2E run records a sped-up timelapse to
`tests/e2e/storage/artifacts/<run>/video/`. To refresh the
[walkthrough](https://tuna-os.github.io/wootc/e2e/latest/) on the README,
publish a passing run's clip:

```bash
tests/e2e/publish-visual.sh --from-host <host>   # or a local artifact dir
git add pages && git commit -m 'docs: refresh E2E walkthrough' && git push origin main
```

A GitHub-hosted workflow (`.github/workflows/windows-pages.yml`) then deploys it to
Pages — no self-hosted runner required. The README hero is a committed
relative path, so it renders inline on GitHub even before Pages redeploys.
