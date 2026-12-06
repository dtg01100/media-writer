# Installing with Bootsahi — a walkthrough

This is what the installer looks like, screen by screen. CI makes every image
on this page from the real SwiftUI views with `ScreenshotCaptureTests` (see
`.github/workflows/macos-bootsahi-app-build.yml`). Each run uploads the new images as
the `gui-screenshots` artifact. CI does not change this page. A maintainer
copies the images into `docs/screenshots/` by hand, so an image here can be
older than the app. When an image and the text do not agree, the text is
correct.

**What these images are and are not.** They are captured from the real SwiftUI
views hosted in an offscreen `NSWindow`, so the controls you see — buttons,
fields, lists, sliders — are the genuine AppKit controls the app uses. What is
absent is window chrome: no title bar, and no vibrancy behind the bottom bar,
because the capture covers the window's content view rather than the window.

Two further caveats, both honest limits rather than bugs. The images are 1x
(860x640) — the capture follows the CI runner's backing scale, which is not
Retina. And controls may render in their *inactive* appearance, so an enabled
primary button can look paler here than on your Mac.

## Before you start

- An Apple Silicon Mac (M1 or M2). M3 and later are not supported by Asahi yet.
- macOS 13 or later, and an administrator account.
- Free space to give Linux. The installer will show you the split.
- A backup. This repartitions the disk your Mac is running from. It is
  designed not to touch macOS, and you should still have a backup.

---

## 1. What you are about to do

![Welcome screen](screenshots/01-welcome.png)

The first screen tells you what Bluefin Media Writer can do. It can install
TunaOS beside macOS on this Mac, or write a USB installer for another computer.
**Continue** leads to the choice between the two.

Choose **Install TunaOS on this Mac**. macOS stays installed. The desktop you
choose downloads on first start-up, not now. The final step happens in
Apple's recovery environment after a shutdown.

Below that choice the app shows the name of your Mac model and a caution for
that model. Read the caution, then turn on **I have read this and want to
continue**. **Continue** stays disabled until you turn it on. If your Mac is
not on the list of supported models, the app shows the reason, and the install
choice stays disabled. **Write a USB installer** stays available. The list
is `macos-app/Bootsahi/Sources/Bootsahi/Resources/supported-models.json`.

## 2. Choose what to install

![Choosing an image](screenshots/02-choose-image.png)

Each entry is a desktop that passed our tests on Apple Silicon Macs. The
`stable` badge means that we tested the combination. `testing` gets new
versions sooner and changes faster. Select an entry, then open **Details** to
see the image name. The app installs this image. Copy it into a bug report.

You can switch to a different image later. You do not have to install again.

## 3. Set up your account

![Settings](screenshots/03-settings.png)

The computer name becomes the hostname. The account you create here is an
administrator on the new system.

Two things on this screen are deliberately limited, and both are security
decisions rather than missing work:

- **Disk encryption is disabled.** The install path in use does not apply LUKS,
  so offering the toggle would produce a system that reported itself encrypted
  and was not. See [issue #20](https://github.com/tuna-os/bootc-installer-asahi/issues/20).
- **Wi-Fi asks for the network name only.** The password is requested on the
  Mac itself at first start-up in Linux, and is never written to disk by the
  installer. The config file lives on the EFI system partition, which is
  unencrypted and world-readable, so a password stored there would be readable
  by anyone with the machine. See
  [issue #21](https://github.com/tuna-os/bootc-installer-asahi/issues/21).

## 4. Decide the split

![Disk space](screenshots/04-disk-space.png)

This is the only irreversible-feeling step, and the numbers are real byte
counts reported by the installer backend — both sides of the split are shown so
you can see what macOS keeps.

Linux needs roughly 45 GB at minimum for a desktop image with room to update.
The macOS side needs headroom too; leaving it under about 30 GB free will make
macOS unhappy in ways unrelated to this installer.

## 5. Installation

![Installing](screenshots/05-installing.png)

The screen shows the current step in plain words. In one step, the app
installs m1n1 and U-Boot, so that the Mac can start a system other than macOS.

**Show Details** shows the full backend log. Each line has a symbol as well
as a colour, so you can tell warnings from errors without colour. If you are
filing a bug, this pane is selectable and copyable.

Leave the Mac plugged in and awake.

## 6. Finish in recoveryOS

![recoveryOS walkthrough](screenshots/06-recoveryos.png)

This is the step no installer can do for you, and the one where first-time
Asahi users most often get stuck.

After the Mac shuts down, **press and hold** the power button. A short press
starts macOS again. Hold the button until "Loading startup options…" appears.
Then choose Bluefin from the list of start-up disks and follow the instructions.

Select **Continue** on this screen to go to the last screen. The app does not
shut down the Mac. The last screen tells you to shut it down from the Apple
menu, and repeats the press-and-hold step, because there is no way back to
this screen from there.

The QR code on this screen points at the online version of these instructions.
Scan it before you shut down: the Mac's screen is about to go dark, and the
instructions you need are the ones you can still read.

## 7. First start-up in Linux

The first boot does the rest by itself: it downloads the desktop image you
chose, verifies its signature, deploys it, and creates your account.

You will be asked, on the machine, for:

- the **Wi-Fi password**, if you gave a network name;
- nothing else — there is no other secret the installer defers.

Both prompts come from `systemd-ask-password` before the login screen appears.

---

## If something goes wrong

The installer is built to fail before it destroys anything rather than after.
If it stops with an error:

1. Open **Details** on the final screen and copy the failure reason.
2. `install-config.json` is deliberately **kept** on the EFI system partition
   after a failure so the run can be retried and diagnosed. It contains no
   passwords, by design.
3. Open an issue with the reason string and, if you have it, the log from the
   **Show Details** pane.
