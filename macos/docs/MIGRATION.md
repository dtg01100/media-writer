# Move this Mac to Linux: design

Status: **draft for review, 2026-12-09.** Phase 1 code has landed in
part. On the app side, the Mac profile, the generation class, the planner's
dry run and the shrink with its disk-image rehearsal
(`macos/scripts/mac-move-rehearsal.sh`) are in
[`macos-app/MacMove`](../macos-app/MacMove).
On the agent side, the Intel post-restart installer and the Startup Disk
step have landed. The rest of this document is not built. No run on a real Mac proves any claim about
hardware yet, and that includes the Intel code. The
section [Phases](#phases) holds the plan for the work.

## The promise

Bluefin Media Writer moves a Mac to Linux for a person who is not technical. The
person keeps their files and their settings. The person does not:

- change firmware settings, or open a terminal;
- use a USB stick;
- know what a partition or an operating system is.

Apple forces some steps that no app can do. We keep each of these steps, but
only as a guided walkthrough with pictures. This document names each such
step, tells why it cannot go away, and keeps the number small.

## Summary for each Mac generation

| Generation | Feasible | Steps that Apple forces | Main blockers |
|---|---|---|---|
| Intel, no T2 (2012 to 2017) | **Partly** | One restart with the Option key to make Linux the default, unless the `bless` spike works (see "The default OS on Intel") | Broadcom Wi-Fi on many models needs the closed `wl` driver. No Intel install engine exists. Fusion Drive Macs are out of scope. This is the one path that a VM E2E can test (dockur/macos). |
| Intel with T2 (2018 to 2020) | **Partly** | 1. macOS Recovery, Startup Security Utility, "No Security". 2. The same Option-key restart as above. | The kernel needs the out-of-tree `t2bce` driver for the keyboard and trackpad. Wi-Fi firmware must come from macOS. No Intel install engine exists. |
| Apple silicon M1, M2 | **Yes, with the Asahi flow** | 1. recoveryOS (1TR): approve Permissive Security with the owner password. | No run on real hardware yet (tuna-os/bootsahi#160). The data export does not exist. |
| Apple silicon M3 | **Not yet** | Same as M1 and M2 | The Asahi installer supports M3 only as initial work, and the GPU is not done. The app refuses M3 today. |
| Apple silicon M4 and later | **No** | Not applicable | The Asahi installer does not support M4 ([M4 support page](https://asahilinux.org/docs/platform/feature-support/m4/)). |

One fact shapes this whole design. **Linux cannot read the macOS data volume
on most Macs.** Thus all export work happens in macOS, before the first
restart. The Windows flow reads Windows from Linux later. The Mac flow cannot.

## What we reuse

### From the Apple silicon flow in this tree

- The asahi-installer backend with the `--json` machine mode. It does the live
  APFS shrink, the stub container, the ESP and the firmware copy.
- The bootstrap payload and `bootsahi-agent`. The agent reads
  `install-config.json` from the ESP. It finds each partition by role and
  PARTUUID, and then runs fisherman (`bootc install to-filesystem`).
- `HardwareGate` and `supported-models.json`. These already read
  `hw.optional.arm64` and `hw.model`.
- The recoveryOS walkthrough screens and the Drive-mode E2E seam.

### From the Windows flow (wootc)

E2E runs prove the Windows flow (see [`windows/docs/status.md`](../../windows/docs/status.md)).
Its Linux-side importers live in [`windows/payload/migration`](../../windows/payload/migration).
We reuse them for the Mac without change wherever we can:

| Windows part | What it does | Use on a Mac |
|---|---|---|
| `wootc-mount-user-dirs` | Bind-mounts the Windows user folders into the Linux home | Reuse. It bind-mounts the folders of the moving box (see below). |
| `wootc-convert-dir` | Copies one bridged folder into Linux and drops the bind mount | Reuse without change |
| `wootc-import-browser` | Firefox profile, Chrome and Edge bookmarks and history | Reuse. The box holds the Mac profiles at the paths that the script expects. |
| `wootc-wifi-bridge` | Reads `netsh` WLAN profile XML, writes NetworkManager files, shreds the export | Reuse. The Mac exporter writes the same XML shape. |
| `wootc-apply-look` and `slurp` | Wallpaper, dark mode and accent colour | Reuse. The Mac exporter writes the `slurp` look bundle. |
| `wootc-selection` and `migration-selection.json` | The consent record for each category | Reuse without change |
| `wootc-identity` | Name, locale and avatar, never the password | Reuse. Add a macOS collector. |
| `app-flatpaks.json` and `bootc-migrate/catalog/apps.json` | App name to Flatpak map | Add macOS bundle IDs as a new kind of match |
| `payload/graduate` (Replace Windows, stage 3) | Moves Linux from `root.disk` to real partitions | Not needed. On a Mac, Linux starts on real partitions. |
| `wootc-graduate remove-windows` (stage 4) | Deletes Windows, puts a `/var` partition in the free space | Reuse the pattern for "Replace macOS" on Intel |

The Windows flow puts `root.disk` on NTFS and loop-boots it. The Mac flow
cannot do that. The next sections tell why.

## Mac generations

### Detection from the app

The app reads these values before it shows any choice. All of them work
without root and without a change to the system.

| Value | Source | Use |
|---|---|---|
| CPU family | `sysctl hw.optional.arm64` (already in `HardwareGate`). Under Rosetta, `sysctl.proc_translated` is 1. | Apple silicon or Intel |
| Model | `sysctl hw.model`, for example `MacBookPro16,1` | Allowlist match, as `supported-models.json` does now |
| T2 chip | `system_profiler SPiBridgeDataType -json`. A T2 Mac reports "Apple T2 Security Chip". Cross-check with Apple's [list of T2 models](https://support.apple.com/en-us/103265). | T2 or not. Note that iMac19,1 and iMac19,2 are not T2 Macs ([t2linux Wi-Fi guide](https://wiki.t2linux.org/guides/wifi-bluetooth/)). |
| macOS version | `sw_vers -productVersion` | Asahi needs 13.5 or later |
| Boot disk format | `diskutil info -plist /` and `diskutil apfs list -plist` | Refuse HFS+ and Fusion Drive |
| FileVault | `fdesetup status` | Warnings, and the box privacy decision |
| SIP | `csrutil status` (read only) | The `bless` plan on Intel |
| Free space and resize limits | `diskutil apfs resizeContainer <disk> limits -plist` | The space plan |
| Snapshots | `diskutil apfs listSnapshots`, `tmutil listlocalsnapshots /` | Snapshots block a shrink |
| Wi-Fi chip | `system_profiler SPAirPortDataType -json` | Driver warnings on Intel |

The app writes these values to one JSON record, the **Mac profile**. The
planner and the UI read only that record. Thus tests can feed the planner a
profile for each generation.

### Intel Macs without T2 (2012 to 2017)

- **Secure Boot.** These Macs have no Secure Boot. The firmware loads
  `boot.efi` with no check
  ([Apple: boot process](https://support.apple.com/guide/security/boot-process-sec5d0fab7c6/web)).
  Thus a Linux loader starts with no security change.
- **The default OS.** See "The default OS on Intel" below.
- **Drivers.** Most parts work with the mainline kernel. Two parts often do
  not:
  - Wi-Fi: many models have a Broadcom BCM43xx chip. Some of these chips need
    the closed `wl` driver (`broadcom-sta`). Reports of BCM4360 problems exist
    ([Launchpad #1467312](https://bugs.launchpad.net/ubuntu/+source/bcmwl/+bug/1467312)).
  - Camera: the FaceTime HD camera needs the out-of-tree `facetimehd` driver
    and firmware ([patjak/facetimehd](https://github.com/patjak/facetimehd)).
- **macOS version.** The newest of these Macs stop at macOS 13 or earlier
  ([Sonoma models](https://support.apple.com/en-us/105113)). This limits which
  Apple APIs the app can use on them.

### Intel Macs with T2 (2018 to 2020)

- **Secure Boot.** The Startup Security Utility of a T2 Mac has three levels.
  Medium Security accepts an OS that Apple signed (macOS) or that Microsoft
  signed (Windows) ([Apple 102522](https://support.apple.com/en-us/102522)).
  The t2linux guide says that Secure Boot blocks all other systems, "not even
  shim-signed GRUB" ([t2linux pre-install](https://wiki.t2linux.org/guides/preinstall/)).
  Apple's pages do not say that Medium trusts the third-party UEFI CA of
  Microsoft, which signs shim. Thus **No Security is required** for Linux today.
- **Why this step stays.** The utility runs only in macOS Recovery, and it
  asks for an administrator password
  ([Apple 102522](https://support.apple.com/en-us/102522)). No app in macOS
  can change it. This is by design.
- **External boot.** t2linux also tells users to allow boot from external
  media. Our flow never boots from external media, so we skip that setting.
- **Drivers.** The image needs these parts
  ([t2linux state](https://wiki.t2linux.org/state/),
  [kernel guide](https://wiki.t2linux.org/guides/kernel/)):

| Part | Driver | Upstream? |
|---|---|---|
| Keyboard, trackpad, audio, camera, suspend | `t2bce` | No. Out of tree. |
| Touch Bar | `apple-ib-drv`, user space `tiny-dfr` | Driver upstream since 6.15 |
| Wi-Fi | `brcmfmac` | Yes. With wpa_supplicant 2.11 it needs `iwd` or `brcmfmac.feature_disable=0x82000`. |
| Bluetooth | `hci_bcm4377` | Yes |
| Wi-Fi and Bluetooth firmware | Copied from macOS by `firmware.sh` | Firmware cannot be redistributed |

The firmware must come from the macOS of the same Mac. The export step copies
it while macOS runs, as the Asahi flow does with `vendorfw`. t2linux can also
get it from an Apple recovery image if macOS is gone
([Wi-Fi guide](https://wiki.t2linux.org/guides/wifi-bluetooth/)).

### The default OS on Intel

On a PC, an installer writes a UEFI `BootOrder` entry. A Mac uses its own
startup disk value, and SIP guards it.

- rEFInd says that `bless --setBoot` on a non-Apple loader can fail when SIP
  is on
  ([rEFInd install](https://www.rodsbooks.com/refind/installing.html),
  [rEFInd SIP](https://www.rodsbooks.com/refind/sip.html)).
- `systemsetup -setstartupdisk` takes only a disk from
  `-liststartupdisks` ([ss64](https://ss64.com/mac/systemsetup.html)). No
  source confirms that it lists a Linux ESP.
- The Startup Disk pane does not reliably show a Linux ESP. t2linux uses the
  boot picker instead: hold Option at start, then hold Control and click the
  Linux disk. That makes it the default
  ([t2linux startup manager](https://wiki.t2linux.org/guides/startup-manager/)).
- A macOS upgrade sets the default back to macOS (same source).
- To turn off SIP needs Recovery and a terminal. We never ask for that.

**Decide (D5): how Linux becomes the default on Intel.** Recommendation:
the app first tries `bless --setBoot` and `systemsetup -setstartupdisk`, and
checks the result with `bless --getBoot`. If both fail, the app shows the
Option and Control walkthrough with pictures. The Intel VM E2E shows if macOS
accepts the `bless` call with SIP on. A run on one T2 Mac and one older Mac
shows if the firmware of a real Mac obeys it. A second spike checks if
Linux can set the Mac startup value through `efivars`. If it can, the Linux
side can heal the default after a macOS upgrade.

### Apple silicon (M1, M2, and M3 later)

- **Support.** "All M1 and M2 series ... devices are supported. Initial
  support is also available for M3"
  ([Fedora Asahi Remix](https://asahilinux.org/fedora/)). The M3 GPU is "WIP"
  ([M3 page](https://asahilinux.org/docs/platform/feature-support/m3/)). The
  installer does not support M4
  ([M4 page](https://asahilinux.org/docs/platform/feature-support/m4/)).
- **Boot policy.** Each OS has its own LocalPolicy. The Secure Enclave signs
  it ([Apple: boot modes](https://support.apple.com/guide/security/boot-modes-of-a-mac-with-apple-silicon-secac71d5623/web)).
  For Permissive Security, the Mac must start in 1TR for that OS. The owner
  must give their password
  ([Asahi introduction](https://asahilinux.org/docs/platform/introduction/)).
  Apple says that only "a human with physical access" can start this, so that
  malware cannot
  ([Apple: startup disk security](https://support.apple.com/guide/security/startup-disk-security-policy-control-sec7d92dc49f/web)).
  **No app can remove this step.** Our walkthrough already shows it.
- **The default OS.** The user sets it in System Settings, or holds Option in
  the startup options ([Asahi partition cheatsheet](https://asahilinux.org/docs/sw/partitioning-cheatsheet/)).
  From Linux, `asahi-bless --set-boot` changes the default, and `--next`
  sets it for one start only
  ([asahi-bless man page](https://dyn.manpages.debian.org/trixie/asahi-bless/asahi-bless.1.en.html),
  [Fedora package](https://packages.fedoraproject.org/pkgs/rust-asahi-bless/asahi-bless)).
  Thus a "Restart into macOS" button in Linux needs no key press.
- **Drivers.** The Asahi kernel and firmware flow cover this. The firmware
  goes to `<ESP>/vendorfw` from the macOS of the same Mac. This tree already
  does it.

## Disk

### Make room: shrink the APFS container while macOS runs

`diskutil apfs resizeContainer` is "live, non-destructive, and does not mount
or unmount any APFS Volumes" ([ss64 diskutil](https://ss64.com/mac/diskutil.html)).
It can also make new partitions in the freed space in the same call, with
format, name and size triplets (same source). The asahi-installer uses this
same command (`src/diskutil.py`, `resizeContainer`).

The limits:

- A shrink cannot go below the data of all volumes, with snapshots and
  reserves. The `limits` form prints the valid range and does nothing.
- Local snapshots of Time Machine hold space. Apple keeps hourly snapshots for
  24 hours. It keeps the snapshot of the last backup until the disk needs the
  space ([Apple 102154](https://support.apple.com/en-us/102154)).
  `tmutil thinlocalsnapshots / <bytes> 4` and `tmutil deletelocalsnapshots`
  release them ([ss64 tmutil](https://ss64.com/mac/tmutil.html)). The
  asahi-installer sends users to the same cleanup.
- macOS needs free space after the shrink to install updates. The
  asahi-installer keeps 38 GB free (`MIN_FREE_OS`). We use the same value.
- macOS must unlock all volumes in the container. On a FileVault Mac, macOS
  unlocks them when the user signs in.

The app shows none of these words. It shows one slider: "Space for Linux".
It thins snapshots only after the user agrees, with a plain reason.

### Why the Windows loop file does not work on a Mac

On Windows, Linux lives in the file `root.disk` on NTFS. Linux reads NTFS,
so it can loop-boot that file. On a Mac, Linux must then read and write APFS
at each start. That fails on each generation:

- On T2 and Apple silicon, each internal APFS volume has a key. The Secure
  Enclave guards it, also with FileVault off
  ([Apple: FileVault](https://support.apple.com/guide/security/volume-encryption-with-filevault-sec4c6dc1b6e/web)).
  "Linux cannot read the internal SSD's macOS APFS partition's Data and System
  volume" ([t2linux state](https://wiki.t2linux.org/state/)).
- `linux-apfs-rw` has no encryption support, "even in read-only mode". Its
  write support is experimental and "may corrupt your container"
  ([linux-apfs-rw](https://github.com/linux-apfs/linux-apfs-rw)).
- `apfs-fuse` can read software FileVault, but not the hardware-encrypted
  volumes of T2 Macs, and it cannot write
  ([apfs-fuse](https://github.com/sgan81/apfs-fuse)).
- An old Mac with no T2 and no FileVault is the only case where Linux could
  read APFS. Experimental writes to the only copy of the user's data are not
  acceptable.

What follows from this:

1. **Linux gets real partitions from the first day.** The shrink happens in
   macOS, before the restart. Thus the Mac flow skips the Windows loop phase
   and its stage 3 move.
2. **All export happens in macOS.** After the restart, Linux cannot reach the
   macOS files. A second trip is possible: the person starts macOS again,
   and the app exports more. That stays true until "Replace macOS".
3. **The export needs a place that both systems can read.** That is the
   moving box.

### The moving box

The moving box is one exFAT partition in the freed space. macOS writes exFAT
with its own driver, and the Linux kernel reads it with its own driver. The
box is the Mac version of the Windows host volume: the Linux importers read
from it.

**Decide (D1): where to put the export.** The options:

| Option | Good | Bad |
|---|---|---|
| A. exFAT partition (the moving box) | Works on each macOS version. Both systems have native drivers. Can be tested on hosted runners with a disk image. | No Unix permissions or symbolic links. Case-insensitive names. Not encrypted. |
| B. A new APFS volume, read by `linux-apfs-rw` | No new file system | On T2 and Apple silicon the volume is hardware-encrypted, so Linux cannot read it. Rejected. |
| C. A Linux VM in macOS writes into the Linux root | One copy, a native Linux file system, LUKS possible | Needs macOS raw block device access for VMs (`VZDiskBlockDeviceStorageDeviceAttachment`; the minimum macOS version is not confirmed). Hosted runners cannot run it: GitHub says nested virtualization is not supported on arm64 macOS runners. Unproven. |

Recommendation: **A as the base for all Macs.** Keep C as a spike on real
hardware for macOS 14 and later. If it works, it removes the box on newer
Macs.

**Decide (D2): copy in at once, or bridge first.** The planner chooses with
the free space:

- Is there space for the export and for a copy in Linux? Then the first Linux
  start copies everything into the home folder. Then Linux deletes the box and
  takes its space.
- If not, the first Linux start bind-mounts the box folders into the home
  folder, as the Windows bridge does. `wootc-convert-dir` copies each folder
  later, when space comes free (after "Replace macOS", or after the person
  frees space).

Recommendation: let the planner choose, and show the person only the result
("Your files are ready in Linux").

**Decide (D3): the layout of the box.** Recommendation: a layout in the
shape of a Windows volume, with a manifest that says `"source": "macos"`.
Then the Windows importers work with no change:

```text
TUNABOX/
  tunaos-move.json                      manifest: version, source, user map, sizes, hashes
  Users/<name>/Documents ... Desktop    the user folders
  Users/<name>/AppData/Roaming/Mozilla/Firefox/Profiles/...   Firefox profile
  Users/<name>/AppData/Local/Google/Chrome/User Data/Default/Bookmarks
  wootc/install/wifi/*.xml              WLAN profile XML (cleartext key, shredded after import)
  wootc/install/look/...                slurp look bundle
  wootc/install/firmware/...            T2 Wi-Fi and Bluetooth firmware (Intel T2 only)
  macos/safari/Bookmarks.html           Safari bookmarks (needs Full Disk Access)
  macos/apps.json                       installed app bundle IDs
```

The `Users/<name>/AppData` names look odd on a Mac. They keep the importers
the same. The `source` key in the manifest tells the truth.

**Decide (D10): the box on a FileVault Mac.** The box has no encryption. A
person with FileVault expects encryption. Recommendation: say so in plain
words before the export, and offer LUKS for the Linux root. After the import,
Linux deletes the box and discards its blocks (`blkdiscard`). Option C would
remove this gap.

### Disk layout

Intel (one call of `resizeContainer` with triplets):

```text
[EFI (Apple)] [macOS APFS container, shrunk] [TUNAESP FAT32 600 MB] [TUNABOX exFAT] [TUNAROOT FAT32, the Linux root]
```

- **Decide (D6): a separate ESP for Linux on Intel.** Recommendation: yes.
  macOS updates write to the Apple ESP. With a separate ESP, the undo deletes
  only our own partitions. diskutil marks a FAT32 partition as basic data.
  Thus the Intel bootstrap sets the ESP type GUID of TUNAESP from Linux.
- The same call makes TUNAROOT, a FAT32 placeholder for the Linux root. The
  app writes the PARTUUID of each partition to `stub_info.json` on TUNAESP.
  The bootstrap installs the OS into TUNAROOT with the same role-to-PARTUUID
  rules that `bootsahi-agent` uses.

Apple silicon (the asahi-installer makes the stub, the ESP and the Linux
partitions):

```text
[iBoot] [macOS APFS] [stub APFS ~2.5 GB] [ESP ~500 MB] [bootstrap] [Linux root] [TUNABOX exFAT] [RecoveryOS]
```

- Asahi says that other installers must change only the free space that the
  Asahi Installer leaves. They must not change any other part of the disk
  ([Asahi distro policy](https://asahilinux.org/docs/alt/policy/)).
- **Decide (D17): the box on Apple silicon.** Recommendation: put the box in
  our `installer_data.json` payload as one more partition. The
  backend makes all partitions after one shrink. Then the app formats the
  box as exFAT. We do not shrink APFS ourselves on Apple silicon.

## User data

### What to bring, and how

The person sees a list of categories with sizes, as on Windows. Each item has
a plain result: "moves", "moves, sign in again", or "stays on the Mac".

| Category | Mac source | Export | Linux import | Notes |
|---|---|---|---|---|
| Your files | Documents, Desktop, Downloads, Pictures, Music, Movies | Copy to `Users/<name>/...` | `wootc-mount-user-dirs`, then `wootc-convert-dir` | macOS asks once per folder (privacy prompt). Movies maps to Videos. |
| iCloud Drive files | Files that are only in iCloud | Skip by default | Not applicable | See D15 |
| Photos | `Photos Library.photoslibrary/originals` | Copy originals that are on the Mac | Into Pictures | Edits and albums stay in the library format |
| Wallpaper, dark mode, accent | `NSWorkspace.desktopImageURL`, `AppleInterfaceStyle`, `AppleAccentColor` | slurp look bundle | `wootc-apply-look` | See D14 for Apple wallpapers |
| Fonts | `~/Library/Fonts` | Copy | To `~/.local/share/fonts` (office plugin path) | Only fonts that the person added. Never `/System/Library/Fonts`. |
| Firefox | `~/Library/Application Support/Firefox/Profiles` | Copy the profile | `wootc-import-browser` | Passwords move too. Firefox keeps its own key in the profile. |
| Chrome, Edge, Brave | `~/Library/Application Support/Google/Chrome/...` | Copy Bookmarks and History | `wootc-import-browser` | Passwords do not move. The key is in the macOS keychain. "Sign in and sync." |
| Safari | `~/Library/Safari/Bookmarks.plist` | Convert to bookmarks HTML | Firefox import | Needs Full Disk Access (D9). Passwords: the Passwords app can export a CSV, as an optional guided step. |
| Wi-Fi | The current network | WLAN profile XML | `wootc-wifi-bridge` | See D8 |
| Account | Full name, account name, picture, language, time zone, keyboard | `wootc-identity` shape | Pre-fills the Linux account | Never the password. A new map from macOS input sources to XKB is needed. |
| Apps | `/Applications/*.app` bundle IDs | `macos/apps.json` | App map, Flatpak install | See D13 |
| Mail | Apple Mail accounts | List only | A note per account | Mail data stays. Most accounts are on a server. |
| Games | Steam for macOS | List only | Not applicable | macOS game files do not run on Linux. Steam downloads them again. |

### Size and time

- The planner adds three sizes: the export, the Linux root, and the 38 GB
  that macOS keeps free. Is the free space too small? Then the
  app shows the largest categories. It asks the person to leave some out. It
  never starts a shrink that cannot finish.
- A copy on the same internal SSD is fast. 100 GB at 250 MB/s takes about
  seven minutes. Many small files take longer. No test proves this figure yet.
  Phase 1 measures it on a hosted runner and in the VM. Phase 2 measures it on
  a real Mac.
- The app keeps the Mac awake with a power assertion, and asks a laptop user
  to connect power.
- Each file goes into the manifest with its size and hash. The Linux import
  checks the hashes. Thus the import stops with an error on a bad copy.

### Decide items for user data

- **D8: Wi-Fi password.** macOS keeps Wi-Fi passwords in the System keychain.
  To read one needs an administrator prompt for each network. Recommendation:
  export only the current network, after one keychain prompt. If the person
  says no, ask them to type the password. Do not export other networks. On
  macOS 14 and later, the network name needs Location Services permission.
- **D9: Full Disk Access.** Safari and Mail data need Full Disk Access. The
  person must turn it on in System Settings. Recommendation: ask only if the
  person selects Safari. Show a picture walkthrough. If the person skips it,
  skip Safari and say so.
- **D13: the app map.** Recommendation: add a `macosBundleId` match to the
  shared `bootc-migrate/catalog/apps.json`. `wootc-detect-apps` then reads the
  same source on both platforms.
- **D14: Apple wallpapers.** Apple's wallpapers are under Apple's licence.
  Recommendation: copy only pictures that the person added. For an Apple
  wallpaper, choose the TunaOS wallpaper that is closest in colour.
- **D15: iCloud files that are not on the Mac.** With "Optimize Mac Storage",
  many files are only in iCloud. A copy would download them, which can be
  large and slow. Recommendation: skip them by default and show their total
  size. Offer a download with a clear size, as the Windows OneDrive rule
  does ([ADR 0003](../../windows/docs/adr/0003-onedrive-files-on-demand-migration.md)).

### How Linux imports the box

1. The install agent puts the wootc migration helpers into
   `/var/usrlocal/bin` of the new system, as the Windows deployer does. On
   Apple silicon the agent is `bootsahi-agent`. On Intel it is in the bootstrap.
2. A unit mounts the box at `/run/wootc/host`, read-only for the bridge. Then
   `WOOTC_HOST` points at it.
3. The first session runs the same plugins as on Windows: files, browsers,
   look, Wi-Fi, identity, office. Each plugin writes its `status.json`.
4. Each selected category reports success, and the hashes match. Then Linux
   offers to take the space of the box. The box is not next to the root
   partition. Thus Linux uses the `/var` partition method of the Windows
   stage 4 code (`varmove.go`).

**Decide (D16): where the shared importers live.** They are under
`windows/payload/migration` today. Recommendation: build the Mac payload from
that directory for now. Move the shared part to a neutral directory in a later,
separate PR.

## The install engine

### Apple silicon

No change in the engine. The app adds the export step before the backend
runs, and adds the box partition to the payload (D17).

### Intel

**Decide (D4): the Intel install engine.** The options:

| Option | Good | Bad |
|---|---|---|
| An x86_64 build of the bootstrap with `bootsahi-agent` | Same contract as Apple silicon: `install-config.json` on the ESP, roles and PARTUUIDs, fisherman | Needs an x86_64 bootstrap image and a GRUB on TUNAESP |
| The wootc deployer initramfs | Proven on x86_64, with fisherman | Built for `root.disk` on NTFS. It needs a partition mode. |
| A Linux VM in macOS runs `bootc install` (option C above) | No first-boot install, data and OS in one step | Unproven. Needs raw disk access from a VM. |

Recommendation: **the x86_64 bootstrap with `bootsahi-agent`.** It is built
for "the disk is already split, the config is on the ESP". The T2 bootstrap
kernel needs `t2bce`, or the keyboard does not work in a fallback screen.

**Decide (D7): which Intel generation first.** Recommendation: Macs without
T2 first. They need no security change. Apple no longer updates many of them,
so their owners have the strongest reason to move. T2 second, when an image
with `t2bce` exists.

**Decide (D12): the closed Broadcom driver.** Images are built in other
repositories. Recommendation: the app reads the Wi-Fi chip, and the catalog
marks which images carry `wl`. The app warns before the install if Wi-Fi will
not work, and suggests a USB network adapter as the last resort.

## The flow, screen by screen

1. Welcome. The app reads the Mac profile and says what it can do on this
   Mac, in one sentence.
2. Choose what to bring (the category list, with sizes).
3. Space. One slider, with a plain result ("macOS keeps 120 GB").
4. Account. Name and password for Linux, pre-filled from macOS.
5. Prepare. The app thins snapshots, shrinks, makes the box, exports and
   writes the install config. A progress bar shows each part.
6. Apple's steps, with pictures, only when needed:
   - Apple silicon: the recoveryOS approval.
   - Intel T2: Recovery, then Startup Security Utility, then "No Security".
   - Intel: the Option and Control restart, if `bless` failed.
7. The bootstrap installs the OS. The person sees a TunaOS screen, not a
   console.
8. First Linux start: the files are in place, and the welcome app says what
   moved and what did not.

All Apple steps come in one place, in one walkthrough. The QR code on the
recovery screen opens the same pictures on a phone, because the Mac screen
changes during the restart.

## The way back, and "Replace macOS"

### The way back (all generations)

macOS stays whole until "Replace macOS". Thus the way back is safe:

1. In Linux, the person clicks "Restart into macOS". On Apple silicon this
   runs `asahi-bless --next`. On Intel it needs the `efivars` spike (D5).
   Without that, the person holds Option at start.
2. In macOS, the app offers "Remove Linux and give the space back". It
   deletes only partitions that its receipt names, with the GPT type that the
   receipt records:
   - Intel: TUNAESP, TUNABOX and the Linux root.
   - Apple silicon: the stub container, the ESP, the bootstrap, the Linux root
     and TUNABOX, as the Asahi cheatsheet lists.
   - Then `diskutil apfs resizeContainer <macOS container> 0` grows macOS back.
   - Never the last `Apple_APFS_Recovery` partition: without it, "macOS
     upgrades will cease to work"
     ([Asahi cheatsheet](https://asahilinux.org/docs/sw/partitioning-cheatsheet/)).
3. T2: the app shows how to set Full Security again. This is optional.

Files that the person made in Linux are on a Linux file system, which macOS
cannot read. Before the way back, the Linux app offers to copy them into the
box. This is a later phase.

### "Replace macOS"

| Generation | Viable? | Why |
|---|---|---|
| Intel, no T2 | Yes | macOS is one APFS container. Linux deletes it and puts a `/var` partition in its place, as Windows stage 4 does. Internet Recovery can install macOS again. Firmware updates come with macOS updates, so they stop. |
| Intel with T2 | Yes | Same as above. The T2 (bridgeOS) firmware also comes with macOS updates, so it stops too. The Wi-Fi firmware must already be in Linux. |
| Apple silicon | **No** | Asahi: "It is necessary to keep an internal macOS installation to install Asahi Linux, update/repair m1n1" ([FAQ](https://asahilinux.org/docs/project/faq/)). To erase macOS is "not recommended" (same source). To alter the APFS containers can force a DFU restore ([policy](https://asahilinux.org/docs/alt/policy/)). |

The rules from Windows stage 4 apply:

- The offer comes only after three Linux starts and 24 hours.
- Each step writes a record.
- Until the commit point, macOS still works after each step.

On Intel, "Replace macOS" adds one rule that Windows does not need. Linux
cannot read macOS. Thus the app must be sure that the person has all that
they need. Before the commit point, Linux asks: "Do you want more from the Mac?" If
yes, it restarts into macOS for a second export.

**Decide (D11): "Replace macOS" on Apple silicon.** Recommendation: do not
offer it. Offer "Give Linux the free space from macOS" instead. In macOS,
the app shrinks the macOS container to its lowest limit, and Linux adds
the space as a new partition. The app never deletes files in macOS on its own.

## Tests without a real Mac

Three kinds of test cover the flow before a real Mac does:

1. Unit and image tests on hosted macOS runners.
2. A full E2E of the Intel flow in an Intel macOS VM. The Windows E2E does
   the same with a Windows VM.
3. Real hardware, only for the parts that a VM cannot show.

### Hosted macOS runners

GitHub has these macOS runners
([GitHub-hosted runners](https://docs.github.com/en/actions/reference/runners/github-hosted-runners)):

- arm64: `macos-15`, `macos-26`, `macos-latest`.
- Intel: `macos-15-intel`. GitHub says it "will be the last available x86_64
  image", available "until August 2027"
  ([runner-images#13046](https://github.com/actions/runner-images/issues/13046)).
  The docs table also lists `macos-26-intel`. Check that label when you
  write the job.
- The runners are VMs with passwordless `sudo`. Nested virtualization is not
  supported on arm64 macOS runners.

These parts run there, with no risk to a real disk:

| Part | How |
|---|---|
| Detection | Run the Mac profile collector on both runner types. Feed fixture profiles of each generation to the planner. |
| Space plan | `resizeContainer limits -plist` on the runner boot disk (read only), and the planner on fixtures |
| Shrink and box | Make an APFS disk image with `hdiutil`, attach it, fill it, then run the real `resizeContainer` with triplets on that image |
| Export | Fill a test home folder with fixtures (Firefox profile, Chrome bookmarks, fonts, a wallpaper), export into the box on the image |
| Linux import | Upload the box image. An `ubuntu-24.04` job mounts the exFAT partition and runs the wootc importers against it, with `WOOTC_DRYRUN` where a desktop is needed. |
| UI | Drive mode and the screenshot job, for each generation profile |

### The Intel VM E2E

The owner decided to use [dockur/macos](https://github.com/dockur/macos) for
Intel tests. It runs Intel macOS in QEMU with KVM, in a container. It is the
same family as the `dockur/windows` container that the Windows E2E uses. Thus
the Intel flow gets one real E2E from start to end:

1. Boot a prepared macOS VM from a cached base image.
2. Run the real app in Drive mode. It shrinks the booted APFS container,
   makes TUNAESP, TUNABOX and the root space, and exports a fixture home
   folder.
3. The app makes Linux the default from macOS (D5) and restarts.
4. The bootstrap installs the OS into the root partition.
5. Linux starts. The harness compares these items with the fixture: the
   files, the look, the Wi-Fi connection file and the account.
6. The way back. The harness clicks "Restart into macOS", then "Remove Linux
   and give the space back". Then it checks the size of the container.

#### What dockur/macos gives

These facts come from the dockur/macos source at release v3.12:

| Item | Value |
|---|---|
| macOS versions (`VERSION`) | `15` (default), `14`, `13`, `12`, `11`. `26` works, but the README says it is very slow. |
| Model (`MODEL`) | `iMacPro1,1` by default. `macserial` makes a serial number and board serial for that model. Other models can be set. |
| Firmware and boot | OVMF, then OpenCore. OpenCore has `SecureBootModel` `Disabled`, `ScanPolicy` 0, `ShowPicker` false, `Timeout` 2, `RequestBootVarRouting` true and `AllowSetDefault` true. |
| SIP | `csr-active-config` is 0, so SIP is on. That is the same as on a user's Mac. |
| Disk | `DISK_SIZE` (64 GB by default) in `/storage` |
| Install | `MANUAL=N` gives an unattended install from Apple's recovery image. A first-boot LaunchDaemon (`com.dockur.macos.firstboot`) makes an `admin` account with automatic login. |
| Host needs | Linux with KVM and an AVX2 CPU. The hosted `ubuntu` runners that the Windows E2E uses have KVM. |

The VM is a Mac with no T2 chip, but its model name is that of a T2 Mac (the
iMac Pro). Thus the detector must use `SPiBridgeDataType` and
`kern.hv_vmm_present`, never `hw.model` alone. The E2E checks that the detector
gives the class "Intel, no T2, virtual". The app refuses a virtual Mac outside
Drive mode.

#### What the VM shows, and what it does not

| Claim | VM proof? |
|---|---|
| The app shrinks the booted APFS container while macOS runs | **Yes.** It is the real `diskutil` on the real boot container. |
| Snapshots block the shrink, and the thin step clears them | Yes |
| The export, the box, and the import in Linux | Yes |
| macOS lets the app set a non-Apple loader as default with SIP on | **Yes for macOS.** SIP is on, and `bless` runs the real macOS code. |
| The Mac firmware follows that default | **No.** OpenCore reads the startup value, not Apple firmware. A real Mac must show this (Phase 2). |
| The bootstrap and the installed OS start | Yes, on QEMU hardware |
| Drivers for a real Mac (Broadcom Wi-Fi, camera) | No |
| T2 security, T2 drivers | No. The VM has no T2. |
| Apple silicon | No. dockur/macos runs only Intel macOS. |

One trap: the VM disk has no hardware encryption and no FileVault. A Linux
APFS driver could read it. Thus a green import could come from APFS, not from
the box. The harness must prove the source. It checks that no `apfs` module
loaded. It also puts one marker only in the box, and a different marker only
in macOS.

#### Reuse of the Windows E2E harness

| Windows piece | Mac use |
|---|---|
| Hosted `ubuntu` runner with `/dev/kvm` (`windows-e2e-hosted.yml`) | Same runner and the same KVM setup steps |
| `dockur/windows` container and `compose.yml` | `dockur/macos` container with the same compose shape. A virtio-serial port and a host-forward port go in through `ARGUMENTS`. |
| Base image cache: prime once, push to GHCR with ORAS, pull on a hit (`windows-e2e-snapshot.yml`) | Same. The key is a hash of the dockur image digest, `VERSION`, `MODEL` and the priming script. An unattended install from Apple's recovery image is slow, so the cache matters more here. |
| Snapshot of the disk before the destructive step | Same: copy the disk before the first restart into Linux, and restore it for a retry |
| Serial capture to a file in `/storage` | Same for the bootstrap and Linux. For macOS, set the `serial=3` boot argument through OpenCore NVRAM, so the kernel log goes to the serial file. |
| QGA control plane (`qga.py`, `qga-transport.sh`) | macOS has no QGA. Use SSH for macOS (see D18). Linux keeps QGA as on Windows. |
| Identity probes (`qga_windows_probe`, `qga_linux_probe`) | A Darwin probe (`uname -s` is `Darwin` and `sw_vers` answers) and the Linux probe. Liveness alone is never enough. |
| Drive-mode directives and receipts (`gui-drive-*.py`) | The app already has `TUNADIVE_E2E_DRIVE`. The harness writes the directive file over SSH. |
| Migration checks (`migration-check.py`) | Reuse with a Mac fixture manifest |

**Decide (D18): the macOS control plane.** The options:

- SSH. When the harness makes the base image, a LaunchDaemon turns on
  Remote Login. The harness also adds its key. It is simple, and many tools know it.
  It needs a network path from the runner to the VM: a host forward on
  user-mode networking.
- Our own LaunchDaemon agent on a virtio-serial port, a QGA clone. It needs no
  network, as QGA does. But no source shows that Intel macOS has a driver for
  a virtio console. It would be new code to keep.

Recommendation: **SSH**. A LaunchDaemon starts it. The step that makes the
base image adds that LaunchDaemon next to `com.dockur.macos.firstboot`. Add a small LaunchDaemon that writes
state markers to the serial log as a second, read-only channel, as the
deployer does with `kmsg`.

**Decide (D19): VM cells.** Recommendation: `VERSION=15` with the default
model as the first cell. Add `VERSION=13`, because the newest Macs with no T2
stop at macOS 13. Add other cells only when a bug needs them.

### What needs a real Mac

- The firmware: the T2 security levels, the Apple boot picker, and the
  default that macOS sets. Does the firmware of a real Mac obey it? On Apple
  silicon: 1TR.
- FileVault unlock rules and privacy prompts (TCC). Runner images and the VM
  base image change these settings, so they are not a fair test.
- Drivers: `t2bce`, Broadcom Wi-Fi, the camera, the Touch Bar.
- All of the T2 path and all of the Apple silicon path. No VM can show them.
- The VM option C. A hosted runner cannot run a VM in a VM.

## All Decide items

| ID | Question | Recommendation |
|---|---|---|
| D1 | Where to put the export | exFAT moving box for all Macs. VM direct write as a spike. |
| D2 | Copy in or bridge first | The planner chooses with free space |
| D3 | Box layout | Windows-shaped layout with a `source: macos` manifest |
| D4 | Intel install engine | x86_64 bootstrap with `bootsahi-agent` |
| D5 | Intel default OS | Try `bless` and `systemsetup`, check, else the Option and Control walkthrough. Spike `efivars` from Linux. |
| D6 | Separate ESP on Intel | Yes, TUNAESP |
| D7 | Intel order | Macs without T2 first, then T2 |
| D8 | Wi-Fi password | Current network only, one keychain prompt, else the person types it |
| D9 | Full Disk Access | Ask only for Safari, with pictures |
| D10 | Box on a FileVault Mac | Tell the person, offer LUKS, discard the box after import |
| D11 | Replace macOS on Apple silicon | Do not offer. Offer "give Linux the free space". |
| D12 | Closed Broadcom driver | Detect the chip, mark images, warn before install |
| D13 | App map | Add `macosBundleId` to `bootc-migrate/catalog/apps.json` |
| D14 | Apple wallpapers | Copy only wallpapers that the person added |
| D15 | iCloud-only files | Skip by default, offer a download with its size |
| D16 | Home of shared importers | Build from `windows/payload/migration` now, move later |
| D17 | Box on Apple silicon | A payload partition, made by the asahi backend |
| D18 | macOS control plane in the VM E2E | SSH, started by a LaunchDaemon, plus serial markers |
| D19 | VM cells | macOS 15 first, then macOS 13 |

## Phases

The work comes in four phases:

1. **Phase 1, hosted runners now:**
   - the Mac profile collector and the planner with a dry run;
   - the disk-image rehearsal of shrink and box;
   - the exporter for the first categories, and the Linux import job on the
     box image;
   - the app map for macOS, and the UI for each generation in Drive mode;
   - the x86_64 bootstrap with TUNAESP and GRUB;
   - **the Intel VM E2E** (dockur/macos, no T2): shrink, default boot from
     macOS, export, restart into Linux, check the imported files, and the way
     back.
2. **Phase 2, real hardware:** one Mac for each generation.
   - Intel: the firmware check of the default boot, the `efivars` spike,
     drivers, and the VM spike (option C).
   - T2: the walkthrough.
   - Apple silicon: the first real run of the Asahi flow with the export.
3. **Phase 3, the T2 path:** an image with `t2bce` and the firmware import,
   then a T2 run on hardware.
4. **Phase 4, reclaim:** "Replace macOS" on Intel, also in the VM E2E. On
   Apple silicon, "Give Linux the free space".

## Sources

| Group | Pages |
|---|---|
| Asahi | [feature support](https://asahilinux.org/docs/platform/feature-support/overview/), [M3](https://asahilinux.org/docs/platform/feature-support/m3/), [M4](https://asahilinux.org/docs/platform/feature-support/m4/), [introduction](https://asahilinux.org/docs/platform/introduction/), [open OS interop](https://asahilinux.org/docs/platform/open-os-interop/), [partition cheatsheet](https://asahilinux.org/docs/sw/partitioning-cheatsheet/), [distro policy](https://asahilinux.org/docs/alt/policy/), [FAQ](https://asahilinux.org/docs/project/faq/), [Fedora Asahi Remix](https://asahilinux.org/fedora/), [asahi-installer](https://github.com/AsahiLinux/asahi-installer), [asahi-nvram and asahi-bless](https://github.com/AsahiLinux/asahi-nvram) |
| t2linux | [home](https://wiki.t2linux.org/), [pre-install](https://wiki.t2linux.org/guides/preinstall/), [state](https://wiki.t2linux.org/state/), [kernel](https://wiki.t2linux.org/guides/kernel/), [Wi-Fi and Bluetooth](https://wiki.t2linux.org/guides/wifi-bluetooth/), [startup manager](https://wiki.t2linux.org/guides/startup-manager/) |
| rEFInd | [installing](https://www.rodsbooks.com/refind/installing.html), [SIP](https://www.rodsbooks.com/refind/sip.html), [Secure Boot](https://www.rodsbooks.com/refind/secureboot.html) |
| Apple | [boot process](https://support.apple.com/guide/security/boot-process-sec5d0fab7c6/web), [startup disk security](https://support.apple.com/guide/security/startup-disk-security-policy-control-sec7d92dc49f/web), [Startup Security Utility](https://support.apple.com/en-us/102522), [FileVault](https://support.apple.com/guide/security/volume-encryption-with-filevault-sec4c6dc1b6e/web), [T2 models](https://support.apple.com/en-us/103265), [Time Machine snapshots](https://support.apple.com/en-us/102154), [Sonoma models](https://support.apple.com/en-us/105113), [Sequoia models](https://support.apple.com/en-us/120282), [macOS Tahoe SLA](https://www.apple.com/legal/sla/docs/macOSTahoe.pdf) |
| Tools | [diskutil](https://ss64.com/mac/diskutil.html), [tmutil](https://ss64.com/mac/tmutil.html), [bless](https://ss64.com/mac/bless.html), [systemsetup](https://ss64.com/mac/systemsetup.html), [linux-apfs-rw](https://github.com/linux-apfs/linux-apfs-rw), [apfs-fuse](https://github.com/sgan81/apfs-fuse) |
| GitHub | [hosted runners](https://docs.github.com/en/actions/reference/runners/github-hosted-runners), [runner-images#13046](https://github.com/actions/runner-images/issues/13046) |
