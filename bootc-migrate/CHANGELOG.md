# Changelog

All notable changes to `bootc-migrate` are documented here.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).
The binary embeds the git SHA at build time (`bootc-migrate --version`).

> **Release history correction (#171).** Sections below did *not* all
> correspond to GitHub Releases. Only `v0.1.1`, `v0.1.2` and `v0.2.0` were
> ever tagged; the `v0.1.0`, `v0.3.0` and `v0.4.0` sections describe work that
> landed on `main` but was never released, and their links pointed at tags
> that return 404. They are kept as the record of what changed and marked
> accordingly.
>
> `v0.5.0` was the next number chosen, above both the highest tag (`v0.2.0`)
> and the highest documented section (`v0.4.0`) — but it was never cut either,
> which is the bug #240 reported: documented, `curl`-able in the README, and
> 404 in practice. Rather than leave a fifth phantom heading, its content is
> folded into `v0.6.0` below, which is the release that actually ships it. One
> section, one tag, and from now on the tag is created by the release run
> itself so the two cannot drift again (see RELEASING.md).

---

## [Unreleased]

### Fixed (rollback TPM slot, #513)
- Rollback removes the temporary TPM2 unlock slot only after the boot order
  change succeeds, so a failed `efibootmgr` step no longer drops it early.

### Changed (Secure Boot key screen, #167 C2)
- With Secure Boot on, the end of the migration and the TUI's last screen
  draw each MokManager screen the user sees on the next start, with what to
  choose and the password.
- A missed MokManager screen no longer depends on the user knowing mokutil.
  The old system starts, and a unit in it queues the key again, so the
  screen comes back on the next restart, up to 3 times. It stops when the
  key is enrolled or when the new system's entry is no longer first. The
  key is also on the ESP for MokManager's "Enroll key from disk".
  `rollback` stops it.

### Fixed (free-space check with `--skip-import`)
- The free-space check counts the source repo only when Phase 1 imports it.
  With `--skip-import` it counts the target image alone, so a disk that
  holds the target no longer fails the check.

### Fixed (composefs store on btrfs, #483, tuna-os/media-writer#167)
- On btrfs without LUKS the kernel also reported fs-verity failures
  ("FILE CORRUPTED") while the migration built and read the composefs store,
  in every E2E run that reached Phase 3. The read-back check passed anyway,
  because a retried read hid each failure and pages cached from the writes
  were never read from the disk. Every btrfs root now gets the ext4 loopback
  store, as XFS and btrfs on LUKS already did. The free-space check no
  longer counts on reflinks into that store.
- The Phase 3 check now drops each object's cached pages before it reads
  the object, and it fails when the kernel logged any fs-verity failure
  since the migration started. Both happen before the boot path changes.

### Fixed (Secure Boot, #167 C2)
- With Secure Boot on, a migration to Dakota left a system that the firmware
  could not start through the new boot entry: the migration installed the
  unsigned systemd-boot, and Dakota signs its signed copy and its kernel with
  its own key, which the firmware does not trust. The migration now takes the
  signed systemd-boot when the image ships one, as `bootctl install` does.
  With Secure Boot on and a target that ships its own shim (Dakota), it puts
  that chain on the ESP as `dakota-secure-boot enroll` does (shim, MokManager,
  systemd-boot as `grubx64.efi`, in `\EFI\dakota` and `\EFI\BOOT`), makes it
  the first boot entry, and queues the target's key with mokutil. The first
  start shows MokManager once to confirm the key. The readiness report and
  the migration's "[secure-boot]" message, printed before it completes, say
  what to choose and the password.
- The Secure Boot preflight checks the target's shim against the firmware
  `db` when the migration starts through it, and refuses before any change
  when mokutil is missing.
- `rollback` no longer takes the target's own shim entry for the way back
  to the OSTree system.
- `rollback` tells the user when the target's signing key is still in the
  MOK list, which keeps shim trusting software signed with it, and gives the
  `mokutil --delete` command that removes it at the next start. It does not
  remove the key itself.
- The Secure Boot preflight now reads the firmware `db`. It looked for it
  under the global variable GUID, where firmware never puts it, so it
  reported "UEFI db unreadable" and checked no loader's signer.

### Fixed (containers after the migration, #167 D6)
- On a target with SELinux disabled, such as Dakota, the first-boot repair
  clears the SELinux labels that podman containers kept from an SELinux
  source such as Bluefin. Before, every carried container and distrobox
  failed to start ("failed to mount shm tmpfs: invalid argument"). The new
  repair class is `container-labels`. It changes podman's `db.sql`, and
  containers/storage's `containers.json` and `layers.json`, for the system
  storage and each user's storage. A BoltDB podman database is reported, not changed.
  The repair refuses symbolic links at every level of a storage path, so a
  user cannot make root change a file outside their own storage.

### Security (container-label repair, GHSA-mc24-57rv-x778)
- The `container-labels` repair of a user's podman storage now runs with the
  file access of the user who owns that storage, also when the repair runs
  as root. The kernel refuses a write that the user may not do, and a new
  file belongs to that user. Before, root wrote the file and then changed
  its owner, and a user could race that with a symbolic link to a file of
  their choice. A caller that is not root and does not own the storage now
  gets an error, and the storage is not changed.

### Security (signature check of the target image, #399)
- Before a route stages a Project Bluefin target image, the tool resolves
  the tag to the platform manifest digest and checks the keyless cosign
  signature on that digest. It uses the per-image signer policy of the USB
  installer (#377). The route then confirms that the image it pulled or
  staged has that digest. An image with no valid signature, or one that
  changed after the check, stops the migration. Images without a signer
  policy get a warning and keep the old behaviour.
- The check covers the first installed image only. Later `bootc upgrade`
  runs on the migrated system are not checked by this tool.

### Fixed (legacy BIOS, tuna-os/media-writer#167 C3)
- The OSTree to composefs migration refuses a computer that starts with
  legacy BIOS, before it changes anything. Before, it added a composefs
  entry to the source's GRUB, which a composefs target such as Dakota never
  updates, because it ships no GRUB. `--force` keeps the old behaviour. The
  OSTree re-base (`bootc-rebase`) is not affected.

### Fixed (OpenSSL on Fedora 45, #413)
- The binaries link OpenSSL statically on every target. The GNU build
  linked the build host's `libssl.so.3`, and it did not start on Fedora 45,
  which has only OpenSSL 4 (`libssl.so.4`). Current Bluefin is Fedora 45.

### Fixed (rpm-ostree changes, tuna-os/media-writer#167 D4)
- The readiness report names each rpm-ostree change on the booted
  deployment: layered packages, layered local RPMs, and removed or replaced
  base packages. The target image does not have them, and the migration did
  not tell the user that they will not carry over. The TUI preflight screen
  shows them too, and the preflight snapshot JSON records them under
  `local_package_changes`.

### Fixed (a second run, #423)
- On a system that already runs the target image, the image swap says that
  there is nothing to do and how to get a newer build (`bootc upgrade`),
  and exits with success. Before, a second run after the migration ended
  with "no staged deployment found after bootc switch". Port of
  tuna-os/media-writer#176.

### Fixed (/boot remount on Fedora 45 Bluefin, #426)
- The migration remounts `/sysroot` and `/boot` with `remount,bind,rw` when
  a plain `remount,rw` fails. On Fedora 45 Bluefin the plain remount of
  `/boot` failed now and then ("btrfs: Unknown parameter 'fd'"), and the
  migration stopped before it changed anything. Port of
  tuna-os/media-writer#179.

### Fixed (btrfs on LUKS, #431)
- On btrfs on dm-crypt (LUKS), the composefs store lives in an ext4
  loopback image, as it does on XFS. A store written on btrfs on LUKS failed
  fs-verity ("FILE CORRUPTED") on kernels 7.2.5 to 7.3.8, and the integrity
  check refused the migration, so a Bluefin installed with "encrypt my data"
  could not move to Dakota. The image file is created without
  copy-on-write. Port of tuna-os/media-writer#185.

### Fixed (retry after an interrupted migration)
- The free-space check counts target data left by an interrupted run. A retry
  can reuse the target image and native ComposeFS store; on XFS it also counts
  allocated space in the saved store image, which is reclaimed before the next
  pull. A power cut no longer makes the next run fail just because the earlier
  run left target data behind.

### Fixed (TPM2 unlock, #167 B4)
- A LUKS root that unlocks with the TPM keeps unlocking with it after the
  switch to systemd-boot, with no passphrase prompt. Shim measures itself
  into PCR 7 and systemd-boot does not. So the migration adds a temporary
  TPM2 key slot bound to no PCRs, and a one-shot unit on the new system
  enrolls a slot bound to PCR 7 as systemd-boot measures it and then removes
  the temporary slot. When a step fails, the unit keeps the temporary slot
  and tries again on the next boot. The source's slot stays for a boot back.
  The readiness report and the TUI say that the disk stays encrypted and
  keeps its TPM unlock. The preflight snapshot records the devices under
  `tpm2_unlocked_luks`. When a rollback happens before the new system's
  first boot, so the cleanup unit never ran, `bootc-migrate rollback`
  removes any temporary TPM slot still on disk: it reads the LUKS metadata
  and wipes only a slot that a `systemd-tpm2` token still names with an
  empty PCR list and no signed-policy or pcrlock binding (#514). A slot it
  cannot verify, or cannot wipe, stays and the warning names it with the
  exact `systemd-cryptenroll --wipe-slot` command.

### Fixed (himachal, Utah to Ohio, 2026-12-04)
- The first-boot repair checks the identity manifest on up to 8 threads
  (`BOOTC_MIGRATE_REPAIR_JOBS`). It shows its progress on the boot splash
  and on the console. When a reboot stops it, it starts again on the next
  boot, at most 3 times. Before, the login screen waited for about 50 s with
  no message, and the reboot that followed dropped the repair. When the
  repair ends without a failure, it removes the identity manifest (1.2 GB on
  himachal).
- Boot diagnostics come from the new `--debug-boot` flag (or
  `BOOTC_MIGRATE_DEBUG_BOOT=1`), not from the `CI` variable. A run with
  `CI=true` on a laptop got no boot splash and no PID 1 messages in the
  journal. The E2E harness uses the flag.
- The new boot entry keeps `quiet`, `rhgb` and `splash`, and gets `splash`
  when the source asked for a splash and the target ships Plymouth.
- Phase 4 puts a copy of the running binary in
  `/var/lib/bootc-migrate/bin/` of the new system. `rollback` on the migrated
  system now works from the path that the docs give.
- The hardware check does not judge drivers that are built into the host
  kernel, and it reads the target's `modules.builtin.modinfo`. Before, it
  reported PCIe ports, the ACPI embedded controller, `alarmtimer` and
  `kgdboc` as missing.
- The missing-microcode warning names the target image as the cause.
- `status` before the reboot names the staged migration. It read only the
  live `/var`, and Phase 4 writes the report into the copied `/var`.
- Phase 5 shows dracut's `cat: …/intel-ucode-with-caveats: Is a directory`
  as an explained note.
- The README tells you not to start a binary in `/var/tmp` with
  `systemd-run` (SELinux `user_tmp_t`).
- The Phase 1 completeness check compares the composefs store with the
  distinct contents that it imported, not with the number of OSTree file
  objects. OSTree objects that differ only in owner, mode or xattrs share one
  composefs object. Utah testing warned "93362 objects but 94008 were
  expected" (TunaOS Media Writer run 47450783625), and no object was missing.

### Added
- Phase 4 copies `/var` with a pool of up to 4 worker threads. To change
  the number, set `BOOTC_MIGRATE_COPY_JOBS` to a value from 1 to 16. The
  same pass records the `/var/home` identity manifest, so Phase 4 reads
  the tree one time only. The copy prints an estimate first and then a
  `[phase4] N files, X GB, M identity records` line every 5 seconds.
- The composefs → OSTree boot cutover is now a durable, observe-before-trust
  transaction (#387). It atomically journals each phase and the ESP snapshot
  hashes, restores and verifies the composefs boot path immediately after
  bootc's destructive ESP update, keeps that rollback entry first in
  `BootOrder`, and arms the new target for one boot with `BootNext`. A restart
  classifies observed ESP/NVRAM state as complete, resumable, failed,
  needs-repair or in-progress; resumable transactions arm safely and damaged
  transactions restore the verified fallback. `commit --apply` promotes the
  target in `BootOrder` only after an OSTree boot has been observed. Two
  non-gating fault-injection cells cover interruption after the ESP wipe and
  immediately before arming.
- The package → OSTree route journals its cutover in the same transaction
  file. The journal records the `/boot` snapshot hashes and each step of the
  "Previous system" rollback staging (#462). A run that stops after the
  deployment is prepared resumes that staging from the journal. A run that
  stops earlier refuses until `--force` starts over.
- `bootc-rebase scan` host overview on a package-managed source (#371,
  completes the #370 acceptance criteria started by #384): distribution and
  package-manager family, installed package count, root/`/home`/`/boot`/`/var`
  filesystem layout with LUKS/LVM, boot mode, Secure Boot, and SELinux — what
  the `package → ostree` migration will see, independent of the target image
  `scan` also probes. `--json` nests it under `host`.
- Releases include a static `aarch64-unknown-linux-musl` archive so
  `bootc-rebase` runs directly on postmarketOS-family ARM64 hosts (#461).
- The TUI catalog lists Utah as "Utah (pre-alpha)" with
  `ghcr.io/projectbluefin/utah:testing`. The picker offers it on a
  composefs host, where its routes have E2E coverage, and as the first
  choice on a Utah host that boots OSTree: the conversion keeps the same
  image and only changes the backend (`bootc-migrate --target-image
  ghcr.io/projectbluefin/utah:testing`). A new non-gating cell,
  `utah -> utah (ostree -> composefs, btrfs on LUKS)`, covers that route.
  Its first local run stopped at the integrity check: Utah's kernel 7.2.15
  reports intact fs-verity blocks on btrfs as corrupt, so the README warns
  against converting a btrfs Utah host for now.

- E2E harness: `FILESYSTEM=btrfs+crypt` installs the source on an ESP, an
  ext4 `/boot` and btrfs inside a passphrase-unlocked LUKS2 root, the
  layout fisherman gives a desktop install.

- Reversible migration support for postmarketOS-family ARM64 laptops (#461):
  - Detect apk-managed package hosts via `/lib/apk/db/installed`.
  - Accept LUKS roots in preflight when `/boot` is on an unencrypted partition or ESP, and derive `rd.luks.name` / `root=` from the live device-mapper identity, `/etc/crypttab`, or `pmos_root_uuid=`, binding the UUID and mapper name to the volume that actually backs `/`. A LUKS root with no derivable `root=` is refused before any change.
  - Implement full-ESP snapshot and restore for layouts where `/boot` is the ESP, preserving foreign vendor boot files (`vmlinuz`, `initramfs`, `*.dtb`, `dtbs/`, `loader/`).
  - Provide a bind plan that mounts `/boot` at `/boot/efi` under the physical root for package-host alongside installs.
  - Parse and preserve `devicetree` BLS lines and arm64 kernel arguments (`arm64.*`, `clk_ignore_unused`, `pd_ignore_unused`), and refuse when a devicetree host targets a kernel that ships no DTB — or none for the host's own board.
  - Extend hardware inventory to inspect the `platform` bus and match `/proc/device-tree/compatible` against the target kernel's DTB names, read from the layer listing instead of extracting every blob. Collect `aa64` and `ia32` EFI payloads too, so the Secure Boot preflight inspects something on arm64.
  - Support `Previous system` rollback staging and `bootc-rebase undo`: the rollback state is mirrored into the new stateroot's `/var` so `undo` still finds it after the reboot, the pre-install `BootOrder` is captured and restored, and a failure to stage it is reported instead of leaving a migration that only looks reversible.
- Secure Boot / UEFI CA preflight (#386): the preflight checks the target
  `systemd-boot` and bootupd shim payloads. It compares their Authenticode
  issuers with the firmware's `db` CA generations. It refuses known mismatches
  before migration changes the ESP or boot order.

- Package-based base-image E2E coverage (#380): `package-install` boots
  checksum-pinned Fedora Cloud, Fedora Workstation, and Ubuntu Cloud disks
  through cloud-init, creates package/home/desktop fixtures, runs the package
  → OSTree migration, and verifies the target plus the `Previous system`
  round-trip. The new matrix cells are exploratory until the package route is
  complete and its first Fedora Cloud run is green.
- Cross-family `/etc` policy now covers `OstreeDeploy` and `ImageSwap`
  (#258, #259). It runs after native finalization, keeps target defaults,
  remaps identities, preserves sidecars, and schedules first-boot repairs.
  A non-gating `OstreeDeploy` E2E cell covers it.

- ComposeFS migrations now run a post-seal integrity pass. The native
  composefs-rs backend runs `fsck` on the store. Both backends read and verify
  every object. The check reports fs-verity storage failures before reboot,
  not later as EIO.
- OSTree imports now use object IDs from the store's SHA-512 fs-verity digest.
  They enable fs-verity before they pull the target image. The imported
  objects then match the integrity check.

- A versioned application replacement catalog shared with wootc maps Windows
  display names and rpm, deb, and pacman package names to Flatpak IDs and
  portability guidance. The typed core reader validates and bundles the table
  for the package-host software report, while the catalog workflow publishes
  `apps.json` beside the image feed (#388).

- TUI route selection on composefs hosts (#312). On an ostree host the
  wizard flow is unchanged (the conversion route); on a composefs host the
  wizard scans the selected target in the background and offers a backend
  choice only when the target is dual-capable (composefs-enabled, ostree-based
  and shipping bootupd). Single-option targets show a fixed line naming the
  one route.
- The OstreeInstall route runs through `bootc-rebase` discovered beside
  this binary or on `PATH`, and surfaces the source-build hint when missing.
- The Utah testing image is offered on composefs hosts with an honest
  maturity note ("pre-alpha; E2E status unknown", docs/support-matrix.md).
- After a successful dry-run, the TUI can open a live review in the same
  session. The live run must match the command of the preview. The wizard
  clears the old confirmation, `--force` and `--skip-preflight`, and does the
  readiness checks again. You must type `CONFIRM` again. Unknown and package
  sources stay preview-only.
- Standalone `migrate-bootloader` now stages a systemd-boot kernel/BLS
  generation as a one-boot `BootNext` trial while preserving GRUB, with
  guarded `--promote` and `--undo` actions and a `kernel-install` ESP resync
  hook. Both `bootc-migrate` and `bootc-rebase` route through the same live
  controller, and the QEMU E2E matrix covers the OVMF trial, resync,
  promotion, and undo path (#382).
- `bootc-rebase commit` removes the composefs state that a composefs → ostree
  re-base keeps as rollback (#315). Without `--apply` it is a dry run that
  checks the booted deployment, the ESP snapshot, the firmware entry and the
  old `/var` against the live `/var`, and lists every path with its size.
  With `--apply` it promotes the observed-good target entry in UEFI
  `BootOrder`, copies the install report and ESP snapshot into the live
  `/var`, then deletes the old `/var`, composefs store and composefs
  deployments. The OSTree repo, `/boot` and ESP stay.
- Cross-family E2E base-pair matrix (#261). Three more non-gating cells
  exercise `E2E_CROSS_FAMILY=1` beyond Bluefin → openSUSE Tumbleweed:
  Bluefin → Debian, Ubuntu and Arch Linux. The test harness adapts
  base-image setup (SSH units, multi-distro root home locations, and
  family-specific `/etc` configuration sidecars).
- Package-host `/etc` migration policy (#375). The policy uses rpm, dpkg or
  pacman checks. It identifies vendor defaults, user edits and unpackaged
  files without a factory image. The policy carries user and machine state.
  It keeps target conflicts as `.rebase-new` files. It merges identity
  databases with target records first, then adds human accounts and resolves
  numeric collisions. It rewrites `fstab` for the bootc `/var/home` layout.
  The `PackageInstall` engine in #373 will call this code.
- Package host readiness report (#372): `bootc-rebase --dry-run` on a
  package-managed system checks boot mode, root filesystem, LUKS and LVM,
  the btrfs subvolume layout, `/boot` and `/home`, free space against the
  target image's size, running package managers and SELinux. It prints a
  reason for each refusal, then the hardware report.
- Package-host rollback artifacts (#374): the core library snapshots the
  source kernel, initramfs and command line, stages a stable `Previous system`
  BLS or GRUB entry, and provides `bootc-rebase undo` without removing the new
  bootc deployment.
- Package-host software report (#377): `bootc-rebase scan` and package-host
  `--dry-run` compare rpm, dpkg or pacman package databases with target image.
  They classify packages absent from image. They suggest Flatpak, Homebrew,
  toolbox/distrobox or derived-image replacements. The report also records
  third-party repositories, enabled services absent from image, and DKMS/akmods
  packages. Non-dry commands write the report to JSON and Markdown files under
  `/var/lib/bootc-rebase`.
- `bootc-rebase` detects a package-managed source (rpm, dpkg or pacman
  database, no ostree or composefs state) as `Backend::Package` and executes
  the `package -> ostree` route through `PackageInstall`. The shared
  `OstreeInstall` engine binds the live `/` at `/target` with `rslave`
  propagation, carries the old root's mount kernel arguments, snapshots its
  kernel, initramfs, BLS and GRUB files before alongside mode empties `/boot`,
  and records a package-install report for the rollback stage (#373).
  `--target-backend` defaults to `auto`: composefs from a bootc deployment
  and ostree from a package host (#371, part of #370).
- The TUI now shows a read-only preview for package-managed hosts.
  It limits the target picker to OSTree images and runs the readiness and hardware reports.
  Live `PackageInstall` waits for #373. Guidance, evidence rows, and the roadmap entry define the #381 boundary.
- Hardware and firmware check before every migration, on every route of
  `bootc-rebase` and in `bootc-migrate`, and in `bootc-rebase scan`. It
  compares today's devices and out-of-tree drivers (NVIDIA, VirtualBox, ZFS) with
  the target image's kernel, firmware, and CPU microcode.
  The check refuses a storage, display, network, wireless, or USB controller when
  it would lose a driver or firmware. Use `--accept-hardware-gaps` to allow that loss.
  A display controller only gets a warning when the target kernel has a firmware
  framebuffer driver (`simpledrm`, `efifb`). The registry scan
  collects the target data in its single pass over the layers. Within a run,
  the tool caches the scan, so it no longer downloads the image once for each
  check.

- tunaOS desktop-migration E2E cells: a ring of four OSTree re-bases
  between the Albacore GNOME, Niri, COSMIC and XFCE tags, each with
  `--de-migrate`. Every desktop is stashed, restored and required to start
  its own display manager once. The harness now seeds, stashes and
  restores a config of any source desktop (`E2E_DE_FROM`), not only GNOME.
- E2E checks that a migrated system works, not only that its data survived.
  After every reboot into a migrated system, `tests/e2e-health.sh` requires
  a completed boot, no unexpected failed units, a working system bus and
  logind, the expected display manager, every account the target declares,
  and correct SELinux labels. The composefs migration mode now fails when a
  file that the target image ships in `/etc` is missing afterwards. The
  GNOME → KDE cell also runs the desktop restore on the booted target and
  asserts that the stashed config comes back.
- Dakota → Utah E2E coverage for the composefs `ImageSwap` route. A new
  harness mode (`E2E_MODE=image-swap`, `just e2e-image-swap`) installs the
  base composefs-native, runs `bootc-rebase --target-backend composefs`
  to Utah (Bluefin on Fedora Hummingbird, `ghcr.io/projectbluefin/utah:testing`),
  reboots, and asserts that Utah boots with `/etc`, `/var` and `/var/home`
  carried over and that the Dakota deployment stays as rollback. The cell
  is non-gating while Utah is pre-alpha.
- Cross-family migration on the composefs route (#256). `bootc-migrate`
  and `bootc-rebase`'s `CoreMigration`/`ImageSwap` routes now read the
  target's `os-release` and package manager and refuse a target whose
  `ID`/`ID_LIKE` share nothing with the host's and whose package manager
  differs (Fedora → openSUSE). Two images with the same package manager
  are one family whatever their `ID_LIKE` says (Bluefin LTS is `centos`);
  a pair with no evidence either way (Dakota ships no package manager)
  warns and keeps the standard merge. `--accept-cross-base` (new
  on `bootc-migrate` and in the TUI's options) proceeds with a
  cross-family `/etc` policy in Phase 4: the target's defaults win,
  source-vendor-only files are dropped, machine state and user-added paths
  are carried, identity databases merge target-first with the source's
  accounts appended, `/var` ownership is renumbered to the target's ids,
  displaced edits are kept as `.rebase-old` sidecars, and a first-boot
  unit relabels for SELinux (or defers the `/var` remap) when needed. A
  JSON report is written beside the deployment. Non-gating E2E cell:
  bluefin → `ghcr.io/bootcrew/opensuse-bootc`.

- composefs → ostree route (#260): `bootc-rebase --target-backend ostree`
  on a composefs host now runs the target image's own `bootc install
  to-existing-root` in a privileged container against the physical root,
  snapshots the composefs ESP artifacts before bootc empties the ESP and
  restores them beside the new shim/GRUB, 3-way merges `/etc` (cross-family
  policy included), copies `/var` into the new stateroot, and puts the
  GRUB firmware entry first with "Linux Boot Manager" kept as rollback.
  The target must ship bootupd, which bootc's ostree backend uses to
  install its bootloader; the route's preflight refuses a target without
  it (Dakota ships none) and `bootc-rebase scan` reports it. Exploratory;
  one non-gating E2E cell.

### Changed

- Development moved into the `tuna-os/media-writer` monorepo
  (`bootc-migrate/`). Releases are tagged `bootc-migrate-v<version>` there and
  are never marked latest; asset names and the
  `ghcr.io/tuna-os/bootc-migrate` image are unchanged. The image catalog feed
  moved to
  `https://raw.githubusercontent.com/tuna-os/media-writer/bootc-migrate-catalog-feed/images.json`;
  older binaries keep the frozen `tuna-os/bootc-migrate` feed, then their
  cached and packaged copies.
- `mergetc` grew a merge policy (identity-DB precedence and per-path
  states); the default behaviour is unchanged.
- `bootc-rebase`'s routing table marks every backend pair implemented;
  `--plan` for composefs → ostree prints `OstreeInstall`.

### Fixed

- A package-managed host whose SELinux policy is older than the target's, or
  from another family, now migrates (#25). Step 7 ran the target's
  `setfiles`, which checked every context against the host kernel's policy:
  Fedora 44 Cloud (policy 43.3) to Bonito (44.12) and Fedora to EL10 both
  stopped there with "invalid context". `setfiles` now checks against the
  target's binary policy (`-c`). A file whose type the host kernel cannot
  store keeps its label, and the first-boot unit relabels `/etc` and `/var`
  under the target's policy. Proven on KVM: Fedora 44 Cloud to
  `bonito:gnome`, enforcing, no AVC denials on first boot.
  Three related changes ship with it. A package host's live `/home` is now
  relabelled too (it becomes `/var/home` without a copy, so it stayed
  `default_t` and rootless podman could not write there). `/boot` is relabelled
  on a host that never ran SELinux even when it is a separate partition
  (Ubuntu's has no labels and bootupd was denied `bootupd-state.json`). The
  `/sysroot/home` bind in the deployed fstab gains `rw`, since ostree mounts
  `/sysroot` read-only and a bind keeps that flag. A `setfiles` failure is a
  refused context only when its output says so; any other failure stops the
  migration.
- `--dry-run` no longer installs systemd-boot. Phase 5 stopped a dry run
  only when the ESP already had a `loader/entries` directory, and a first
  migration has none. The dry run then replaced `EFI/BOOT/BOOTX64.EFI` with
  systemd-boot, copied a kernel and a rebuilt initrd to the ESP, wrote a
  BLS entry for a placeholder digest, registered "Linux Boot Manager" and
  put it first in `BootOrder`. Seen on a real Utah laptop.

- The E2E checks after an OSTree → composefs migration look for the staged
  deployment in `/sysroot/state` first again. A lookup added for
  `OstreeInstall` put `/sysroot/ostree` first. That is the source system in
  these modes, so the TUI cell looked for the staged repair tool in the
  old deployment and failed.

- The E2E cells that migrate OSTree to composefs on a 40G disk use 60G.
  Since #440 the free-space check counts the target image, and Bluefin →
  Dakota needs about 33 GB free where a 40G disk has 32.7 GB. The
  migration refused before it changed anything, so `main` went red.

- A cross-family re-base keeps the flatpak apps the old OS preinstalled.
  `flatpak preinstall` records each app it installs in the `xa.preinstalled`
  key of `/var/lib/flatpak/repo/config`. On a later run it uninstalls every
  recorded app that the OS's `preinstall.d` no longer lists. The record came
  across with `/var`, so Utah's first-boot `flatpak-preinstall.service`
  removed Firefox and Extension Manager from a migrated tunaOS Marlin host.
  The re-base now removes the key from the carried `/var`, and the
  cross-family report lists the apps it kept.

- The `OstreeInstall` SELinux step also labels the physical root's `/boot`
  with the target's policy when `/boot` is on the root filesystem.
  `bootc install` writes GRUB and `bootupd-state.json` there. A host that
  ran without SELinux (tunaOS Marlin) left them unlabeled, and Utah denied
  `systemd-logind` access to `/boot/efi`. A failure on `/boot` is a
  warning, not an error.

- `bootc-rebase commit` no longer refuses when only flatpak metadata
  caches are missing from the live `/var`: `lib/flatpak/appstream` and
  ostree's scratch directory `lib/flatpak/repo/tmp`. A metadata refresh on
  either system replaces the appstream checkout, so the check refused every
  Marlin → Utah commit. Installed apps and runtimes stay checked.

- `OstreeInstall` no longer tries the host's `efibootmgr` when the host has
  none. It goes straight to the target image's `efibootmgr`, without the
  "failed to invoke efibootmgr" warning.

- A cross-family `OstreeInstall` writes its cross-family report to the new
  stateroot's `/var/lib/bootc-rebase`. It used to write the report to the
  OSTree deployment root. That directory is immutable after `bootc install`,
  so the route failed with `Operation not permitted` at the end, after all
  the work was done.

- The composefs → OSTree route (`OstreeInstall`) no longer needs
  `efibootmgr` on the host. When the host has none, it runs the target
  image's `efibootmgr` through podman. TunaOS Marlin ships no `efibootmgr`,
  so the route used to refuse there before it changed anything.

- `bootc-rebase scan` and the other registry readers decode zstd layers
  themselves. They used to pass them to `tar -a`, which needs an external
  `zstd` program. On a host without one, every zstd layer read as empty, and
  `scan` reported bootc images such as Marlin and Utah as "not an
  ostree/bootc image".

- Every check for a composefs boot accepts both forms of the kernel
  argument: `composefs=<hex>` and `composefs.digest=v1-sha512-12:<hex>`,
  which newer bootc writes. Current Dakota images boot with the new form.
  Before, preflight found no backend on such a host. The composefs → OSTree
  and image-swap routes, `commit`, `rollback` and `status` refused it or saw
  an OSTree boot. The OSTree fallback entries could also keep the argument.

- Phase 0 now includes two expanded copies of the target image and 5 GiB of
  initrd-rebuild headroom in its free-space estimate. XFS migrations that use
  both the ext4 ComposeFS loopback and podman fallback storage now stop before
  image pulls instead of filling the root during Phase 5 (#390).

- The E2E SSH service now waits for all Fedora host-key generators before it
  starts `sshd -i`. The socket stays available while the system creates host
  keys. This avoids the earlier host-key race (#383).

- Cross-base OstreeDeploy now remaps ownership in the stateroot's physical,
  shared `/var` instead of looking for a nonexistent `var` inside the staged
  deployment. The gating Bluefin → Dakota E2E cell seeds a divergent
  UID/GID-owned file and a three-way `/etc` conflict, then requires the
  remapped owner, target default and `.rebase-old` sidecar before and after
  reboot (#187).

- The `migrate-bootloader` resync hook and `--undo` find the ESP again
  when the recorded mount is gone. When the image does not mount its ESP,
  staging mounts it privately under `/run`, and that mount does not survive
  the trial reboot. After the reboot, a kernel update wrote the new kernel
  into an empty tmpfs directory instead of the ESP, and `--undo` deleted
  nothing from the ESP.

- `migrate-bootloader` and the bootloader setup step pick the kernel
  directory under `usr/lib/modules` that has a `vmlinuz`. They used to take
  the first directory that `read_dir` returned. `bluefin:lts` keeps the
  module directory of an older kernel next to the kernel that boots, so the
  trial could stop with `No bootable deployments found`, and the OSTree
  fallback entry could have no kernel.

- The `migrate-bootloader` resync hook now runs its own copy of the binary,
  stored under `/var/lib/bootc-migrate/bin`, by absolute path. It used to run
  `bootc-migrate` from `PATH`. On Bluefin LTS, `/usr/local` is part of the
  read-only `/usr`, so no writable directory on `PATH` survives a reboot, and
  a kernel update after the trial found no binary. `--undo` removes the copy
  with the hook.

- `Strategy::OstreeInstall` holds `/sysroot` writable from the first write
  under it to the end of the run. It created the stateroot `/var` before its
  own `remount,rw`. That only worked while the preflight probe left
  `/sysroot` writable by mistake, which #419 fixed, so both OstreeInstall E2E
  cells failed with `Read-only file system`.

- `bootc-rebase commit` no longer tells a /boot-on-LUKS host to remove the
  boot entry it boots from. Since #328 such a host boots its OSTree
  deployment through systemd-boot ("Linux Boot Manager") and an
  ESP-resident entry. The commit step still checked for a shim/GRUB firmware
  entry. It said that the systemd-boot and loader entries no longer booted
  anything. It suggested `boot-entries --apply` to delete "Linux Boot
  Manager". That action would leave the host unbootable.
  When the install report names an ESP-resident entry, the commit step now
  checks for the systemd-boot entry. It says to keep both.

- The preflight reflink check no longer risks making the running system
  read-only. To probe reflink support it remounts `/sysroot` read-write and
  then read-only again. The plain `remount,ro` changed the filesystem, not
  only the `/sysroot` mount, so on a quiet system `/`, `/etc` and `/var`
  could become read-only too. Both remounts now use `remount,bind`, which
  changes only the flag of the `/sysroot` mount, as ostree does. The
  OstreeDeploy and ImageSwap routes write into the staged deployment under
  `/sysroot`. They had relied on that failed remount to leave `/sysroot`
  writable. They now make it writable themselves and set the flag back when
  they finish.

- `Strategy::OstreeInstall` (composefs → ostree) now holds the same run lock
  as the forward migration (#303). Before, its check for an existing
  deployment had no lock, so two runs started together both passed it and
  then used the same ESP snapshot, install and `/var` copy at the same
  time. A second run now stops before it changes anything and names the
  holder (pid and start time). The lock is an
  `flock`, so a crashed or killed run does not block the next one. A
  refused run also no longer truncates the holder's pid out of the lock file.

- The migration stops when it cannot rebuild the composefs initrd for an XFS
  root. The stock target initrd has no xfs driver, so the old warning let the
  migration make an entry the default that then failed `sysroot.mount` and
  dropped to the emergency shell. dracut ran out of space under `/var/tmp`
  in the LUKS E2E cell after `dakota:stable` grew. The error now stops Phase
  5 before it writes the boot entry or `loader.conf`, so the system still
  boots its current deployment. A rebuild that only adds LVM/DM/crypt is
  still a warning, because the stock initrd assembles those roots.

- `bootc-rebase`'s cross-base gate now says when it has checked a pair and
  found one OS lineage. Before, that pass printed nothing, so it looked
  the same as a gate that had stopped gating. The #80 missing-accounts
  note now also reads `/usr/lib/passwd` and `/usr/lib/group`. EL10 bootc
  images keep their system accounts there, and the note used to list
  every one of them as missing on an AlmaLinux host.
- `bootc-rebase`'s composefs → OSTree (`OstreeInstall`) route now supplements
  the merged `/etc/passwd` and `/etc/group` with the target image's vendor
  accounts from `/usr/lib/`. Target images with `nss-altfiles` or vendor-split
  databases (Fedora bootc, CentOS, AlmaLinux) keep system accounts (`chrony`,
  `rpc`, `rpcuser`, `sssd`, `mail`) in `/usr/lib/` instead of `/usr/etc/`;
  without them in `/etc/passwd` and `/etc/group`, early-boot
  `systemd-tmpfiles-setup.service` failed to resolve them before
  `systemd-userdbd` started, causing `chronyd` and `gssproxy` to fail (#276).
- `bootc-rebase`'s composefs → OSTree route now fills the new stateroot's
  `/var` with the target image's own `/var` skeleton after it copies the
  live `/var`, without overwriting anything it carried. The stateroot of
  an alongside install starts empty, so fedora-bootc booted without
  `/var/lib/chrony`, and chronyd failed. The new post-reboot health check
  found this.
- `bootc-rebase`'s composefs image swap now prepares the new deployment's
  first boot when the target is another distribution (#267, #275). On composefs,
  `bootc switch` merges the running `/etc` into the staged deployment at
  shutdown. From
  Dakota to Utah, this merge has two results:
  - Dakota creates its accounts at runtime, so its `/etc/passwd` replaces
    Utah's, and Utah's `dbus` user is missing.
  - Dakota has no SELinux policy, so the merged files have no labels, and
    Utah boots enforcing.
  In both cases D-Bus does not start and the boot never completes. The
  route now installs a first-boot unit that runs the target's
  `systemd-sysusers` and `ldconfig` before `sysinit.target`. When the
  target enforces a policy that the host did not label for, the route
  does that merge before it returns (it stops `bootc-finalize-staged.service`,
  which runs the merge), then labels the merged `/etc` with `setfiles` from
  the target image (#275). Before, PID 1 and journald could not use the
  unlabelled `/etc/machine-id`, so the boot failed before the first-boot unit
  ran. The first-boot unit still runs the target's `restorecon` over `/var`
  and `/etc`.
- `bootc-rebase` finalizes the deployment `bootc switch` staged before it
  returns, instead of leaving it to shutdown (#262). On a `bootc install
  to-disk` layout with no separate /boot partition, libostree's shutdown-time
  finalization fails to remount /boot (ostreedev/ostree#3365). The next boot
  then lands in the previous deployment, and the console does not say why.
  The bootloader entries are now written at once, and a failure is an error
  the user sees.

- Phase 4's dangling-symlink prune resolved a relative target such as
  `/etc/os-release -> ../usr/lib/os-release` against the staged
  deployment directory, which holds `etc` alone, and removed the link.
  It now resolves the path the link names on the booted system against
  the target image. openSUSE lost `os-release`, `localtime` and `termcap`
  that way.

### Security

- The lockfile moves `cap-primitives` to 4.0.3 (RUSTSEC-2026-0482),
  `libz-sys` to 1.1.33 (RUSTSEC-2026-0418), `zstd` 0.13 to 0.13.5
  (RUSTSEC-2026-0391) and `zstd-safe` 7 to 7.4.1 (RUSTSEC-2026-0395,
  RUSTSEC-2026-0396).

---

## [v0.6.0] — 2026-09-04

First release since the repository was renamed from `bootc-migrate-composefs`,
and the first whose E2E matrix runs on every push (seven cells, hosted
runners). Carries everything that was documented under the never-released
`v0.5.0` heading, plus the boot-entry fixes that landed after it. Ships the
`bootc-migrate` binary only; `bootc-rebase` remains **experimental and
unreleased** — see "Scope" below.

### Scope

- **Released:** `bootc-migrate` — the OSTree → ComposeFS migrator. Covered by
  the full E2E matrix including rollback and commit.
- **Not released:** `bootc-rebase`. Its capabilities are implemented but
  several are unvalidated on real hardware; `ROADMAP.md`'s "Unvalidated paths"
  table enumerates them. `release.yml` packages only `bootc-migrate`, so this
  is the existing behaviour, now stated rather than implied.

### Added
- `bootc-rebase de-migrate stash|restore` — move a user's desktop-environment
  config into/out of a stash directory around a cross-DE re-base, plus a
  best-effort portable-preference extractor and a `pre-switch.d`/
  `post-switch.d` hook contract (#68).
- Desktop-environment detection (`de_detect`): identifies GNOME, KDE, COSMIC,
  niri, or XFCE in a target image by streaming its session files, session
  binaries, and display-manager default session out of the registry (no
  `podman pull`), and the same decision function classifies the running host.
  An image shipping several desktops is reported as ambiguous rather than
  guessed at (#68).
- `bootc-rebase rebase --de-migrate` — wires that detection into the live
  re-base: when the target ships a different desktop than this host, every
  human account's outgoing DE config is stashed before staging and any stash
  from a previous re-base in the other direction is re-exposed afterwards,
  with the `pre-switch.d`/`post-switch.d` hooks run around each. **Off by
  default**; `--dry-run` previews the whole step (#68).
- `bootc-rebase boot-entries` — read-only UEFI boot-entry audit: classifies
  entries as dead, generic-label, duplicate, or firmware-managed (#31).
- `bootc-rebase boot-entries --interactive|--rename-branding|--apply|--undo`
  — the destructive half of that audit: a ratatui checklist (same
  keybindings as the `/etc` drift review) for choosing entries to remove,
  a branding rename of the booted entry to `PRETTY_NAME`, and an `--undo`
  that restores from the NVRAM snapshot taken before any change. **Dry-run
  by default**: without `--apply` nothing is written, and `--apply` asks
  for a typed confirmation. Firmware-managed entries, the entry the system
  booted from, and the rollback path are unselectable; a plan that would
  delete the last resolvable loader, or that is built on an audit where
  *every* entry looks dead (evidence of a mis-resolved ESP), is refused.
  The `efibootmgr` mutation path itself has no automated coverage — it
  needs real-hardware/VM UEFI validation (#31).
- `bootc-migrate etc-drift` — computes the factory-vs-live `/etc`
  diff (Added/Modified/Removed/TypeChanged) as a table or JSON, ahead of a
  migration (#15).
- `bootc-migrate etc-drift --interactive` and `--review-drift` (Phase 0.5) —
  an interactive ratatui checklist over the `/etc` config drift; unchecked
  entries take the target's new default instead of the live version. The
  resulting decisions manifest wires into Phase 4's 3-way `/etc` merge via
  `merge_etc_files_with_overrides`, preserving any overridden user content
  as a `.rebase-old` sidecar (#15).
- `bootc-rebase scan` capability probe extended with transient-root/etc,
  fs-verity-required, initramfs composefs-module presence, filesystem
  expectation, and a `Compatible: YES/NO` verdict with reasons (#24).
- Cross-base UID/GID remap (`bootc-rebase --accept-cross-base`) now applies
  to the staged `OstreeDeploy` deployment, not just the report (#67 part 1).
- Cross-base `/etc` conflict policy (#67 part 2): on an `--accept-cross-base`
  `OstreeDeploy` re-base, any `/etc` path where the target image ships a
  different default *and* this host had modified the source's now takes the
  target's default, with the displaced value preserved as a `.rebase-old`
  sidecar and a summary printed. Applied as a reconciliation pass over the
  deployment `bootc switch` already staged — its native merge keeps the local
  value for every such path, which is correct within one base lineage and
  wrong across two. Machine-describing paths (`fstab`, `crypttab`,
  `mdadm.conf`, `lvm/`, `multipath/`, ssh host keys, `hostname`) and the
  identity databases are reported but never replaced. Same-base re-bases are
  unaffected; no CI cell is cross-base, so this path is unit-tested only.
- E2E: dbus/logind health assertions after the `ostree-rebase` cell, guarding
  against identity-DB regressions in `bootc switch`'s native `/etc` merge.
- `bootc-rebase migrate-bootloader` subcommand shape and its pure BLS-entry/
  kernel-arg/entry-token core (#65) — the subcommand always refuses; see
  ROADMAP.md for what's deliberately not implemented yet.

### Fixed
- **UEFI boot-entry audit no longer offers to delete the firmware's own
  setup and shell entries** (#31). EDK2/OVMF labels these "UiApp" and
  "EFI Internal Shell" and gives both a `File(...)` device path into the
  firmware volume. That path never resolves on the ESP, and the
  firmware-label marker list only matched the narrower string `"efi shell"`
  — so both were classified as merely dead, which made them
  `safe_to_preselect()` and therefore candidates for `boot-entries --apply`.
  The markers now cover `"shell"` and `"uiapp"`. Found by the new live NVRAM
  round-trip coverage in the e2e suite.
- **The boot-entry audit now parses loader paths on every `efibootmgr`**
  (#31). The device-path parser only understood the classic
  `HD(...)/File(\EFI\fedora\shimx64.efi)` rendering. Newer `efibootmgr`
  prints the path as a bare trailing component —
  `HD(...)/\EFI\fedora\shimx64.efi` — with no `File()` wrapper. On such a
  host *every* entry parsed with no loader path, so nothing could ever be
  flagged dead and `boot-entries` had nothing to propose: the cleanup this
  issue exists for was silently inert. Both renderings are now handled. Every
  unit fixture used the classic form, which is why only live e2e coverage
  caught it.
- **`boot-entries --json` stdout is machine-readable again** (#31/#189).
  `find_esp_or_mount` printed "Found ESP already mounted at ..." to stdout,
  which lands ahead of the JSON document and breaks every consumer that pipes
  it. Two sibling call sites in the same function were moved to stderr
  earlier; this third one was missed.
- **`FvFile(...)` is no longer read as a loader path** (#31). The same parser
  looked for `File(` anywhere in the node list, which also matches the tail of
  a firmware volume's `FvFile(`. A firmware entry's volume GUID was therefore
  treated as an ESP-relative loader path, never resolved, and the entry was
  reported dead. The match must now start a node.
- Remove debug kernel arguments (`systemd.log_level=debug`,
  `systemd.log_target=console`, `systemd.journald.forward_to_console=1`) that
  were accidentally left in production `kernel_options.rs`. These caused every
  migrated system to boot with verbose journal output on the console.

### Changed
- Transferred repository to `tuna-os/bootc-migrate`.
- Expanded `CONTRIBUTING.md` with full E2E environment setup, debugging
  guide, scenario table, and dependency update policy.
- Updated `AGENTS.md` CI matrix to reflect the actual four E2E scenarios
  (was missing the LVM-on-LUKS + dedicated `/var` scenario).
- `README.md`: added `undo` subcommand to the troubleshooting table, added
  `/var` independence warning to the `commit` step, fixed E2E scenario count.

---

## [v0.4.0] — never released; 2026-06

### Added
- **LVM-on-LUKS E2E scenario** — full coverage for Bluefin LTS systems with a
  dedicated `/var` logical volume (xfs+lvm+crypt, 40 GB disk). The kernel
  cmdline builder now discovers and emits `rd.lvm.lv=<vg>/<lv>` for every
  mounted LV, ensuring the composefs target image activates non-root LVs
  during initrd. Validated end-to-end on every CI push.
- `just e2e-lvm` recipe and matching CI matrix entry.
- `watcher.sh` — log-tail script for monitoring long-running E2E tests; exits
  on error patterns or idle timeout. Available as `just watch`.

### Fixed
- XFS systems without native fs-verity now correctly create an ext4 loopback
  device at `/sysroot/composefs-loopback.ext4` for verity support.
- Bootc version compatibility: `composefs.rs` falls back to `podman run
  --privileged` with the target image's own bootc when the host bootc is ≤1.13
  (missing `oci-manifest-*` stream support).
- Free-space heuristic for XFS/loopback paths raised to 1.5× (was 1.1× like
  btrfs, which was too tight).

---

## [v0.3.0] — never released; 2026-05

### Added
- **LUKS + XFS E2E scenario** (xfs+crypt, 40 GB disk with swtpm TPM2
  emulation). LUKS `rd.luks.name` / `rd.luks.uuid` / `rd.luks.options` args
  are now carried through from the source cmdline to the composefs BLS entry.
- `undo` and `undo --full` subcommands for post-migration cleanup without
  committing.
- `--bootloader grub2` flag: stay on GRUB2 instead of installing systemd-boot
  (for BIOS or firmware-quirky systems).
- `--force` flag: proceed past non-fatal preflight warnings.
- `SPECIFICATION.md` — detailed on-disk layout reference (OSTree + ComposeFS
  backends, migration plan, test rig design).
- `docs/filesystem-support.md` — btrfs vs XFS divergence documented with
  summary table.
- `docs/architecture.md` — architecture decisions and lessons learned.
- `docs/luks-testing.md` — LUKS E2E design notes.

### Changed
- Phase 5 bootloader extraction switched from EROFS bare mount (which
  zero-fills file content past ~4 KB) to **registry streaming** — downloads
  OCI layers iteratively (fetch → extract needed files → delete blob → repeat),
  bounding peak disk usage to ~200 MB per layer.
- `commit` subcommand reclaims ~14 GiB by removing the OSTree object store.

---

## [v0.2.0] — 2026-07-04

_(Section previously dated 2026-04; the tag was created 2026-07-04. #171.)_

### Added
- **XFS + ext4 loopback E2E scenario** (Bluefin LTS path).
- `--skip-import` flag: skip Phase 1 OSTree reflink import (faster for mostly
  new content).
- `--dry-run` flag: print every planned action without touching disk.
- `--skip-preflight` flag: bypass preflight checks.
- `commit` subcommand: one-way finalization that removes the OSTree fallback
  and reclaims disk.
- Phase 4: identity-DB line-union for `/etc/passwd`, `/etc/shadow`,
  `/etc/group`, `/etc/gshadow`, `/etc/subuid`, `/etc/subgid`.
- Phase 4: dangling `/usr/*` symlink pruning.
- `mergetc.rs` — 3-way `/etc` merge including file→symlink type-change
  handling across image lineages.
- `xattr.rs` — file copy with SELinux, capabilities, and `user.*` xattr
  preservation.
- Release workflow: x86_64 + aarch64 prebuilt binaries, SHA-256 checksums.

### Fixed
- `bootc status` now correctly reports `composefs` backend after migration
  (`manifest_digest` written in `.origin` via tini).
- SSH key permissions preserved during `/var` copy.

---

## [v0.1.0] — never released; 2026-03

### Added
- Initial implementation of the OSTree → ComposeFS in-place migration for
  Bluefin stable → Dakota (btrfs, x86_64).
- Six-phase architecture: Preflight → OSTree import → OCI pull → EROFS seal →
  Stage deploy → Bootloader.
- QEMU-based E2E harness (`tests/run-e2e.sh`).
- Default CI: clippy + rustfmt + unit tests + shellcheck (`just check`).
- E2E CI: btrfs scenario on every push to `main`.
- `justfile` with build, test, E2E, lint, and cleanup recipes.

[Unreleased]: https://github.com/tuna-os/bootc-migrate/compare/v0.6.0...main
[v0.6.0]: https://github.com/tuna-os/bootc-migrate/releases/tag/v0.6.0
[v0.2.0]: https://github.com/tuna-os/bootc-migrate/releases/tag/v0.2.0
<!-- v0.1.0, v0.3.0 and v0.4.0 were never tagged; linking them to
     releases/tag/... returned 404. Left unlinked deliberately (#171). -->
