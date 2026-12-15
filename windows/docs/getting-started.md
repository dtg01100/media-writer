# Getting started: downloading and opening Bluefin Media Writer

This page takes you from the download to the first screen of the app. It
shows each Windows warning that you can see on the way, and what to click.

The Windows files have no publisher signature yet. Because of this, Windows
shows more warnings than for a signed app. The warnings are normal for this
download. Before you click through them, make sure that you got the file
from the
[release page](https://github.com/projectbluefin/media-writer/releases/latest).

## 1. Download

**[Download Bluefin-Media-Writer-Windows-x64.msi](https://github.com/projectbluefin/media-writer/releases/latest/download/Bluefin-Media-Writer-Windows-x64.msi)**
from the latest release. This one file is enough: the app gets the other
files that it needs during the move. Older releases use other file names.
See the [native shell status](winui-shell.md) and [verification matrix](status.md)
before you test a preview or source build.

Edge can say that the file "isn't commonly downloaded" and keep it back.
To keep the file:

1. Click **...** next to the file in the download list.
2. Click **Keep**.
3. Click **Show more**, then click **Keep anyway**.

To check the file (you can skip this step): the release page gives a
SHA-256 checksum for each file. In PowerShell, run this command, then
compare the result with the line for the `.msi` file in `SHA256SUMS`:

```powershell
Get-FileHash .\Bluefin-Media-Writer-Windows-x64.msi -Algorithm SHA256
```

A correct checksum shows that the file is complete. It does not identify
the publisher.

## 2. The blue "Windows protected your PC" screen

Open your Downloads folder, then double-click the `.msi` file.

Windows SmartScreen can show a blue screen: **Windows protected your PC**.
It shows because the file has no signature and few people have it yet.
[Microsoft describes the checks for file and publisher reputation](https://learn.microsoft.com/en-us/windows/apps/package-and-deploy/smartscreen-reputation).

1. Click **More info**.
2. Click **Run anyway**.

If you see no **Run anyway** button, a setting or a policy on this PC
stops the file. On a work PC, ask your IT department.

If Windows says that **Smart App Control** blocked the file, stop. Smart
App Control is on some new Windows 11 PCs. It stops all files that have no
signature, and it gives no **Run anyway** button. Do not turn off Smart App
Control: you cannot turn it on again without a new install of Windows. Ask
for help in the [issues](https://github.com/projectbluefin/media-writer/issues).

## 3. The installer and the administrator prompt

The installer shows a welcome screen. Click **Next**, then click
**Install**. Older releases show no welcome screen: they go to the next
step.

Next, Windows shows the administrator prompt. It asks if the app can make
changes to your device. The publisher line says **Unknown**, because the
file has no signature. Click **Yes** to install the app.

The app shows this prompt again when you start a move. The move needs
administrator rights to make the Linux disk file and to change the start
settings of the computer. Click **Yes** only when you want to start that
change.

## 4. Open the app

At the end, the installer shows the **Launch** check box for Bluefin Media Writer, ticked.
Keep it ticked and click **Finish**. The app opens.

Older releases close at the end and do not open the app. If no app opens,
do these steps:

1. Open the **Start** menu.
2. Type `Bluefin Media Writer`.
3. Press **Enter**.

From here, the app takes over. Current source uses the tagline:

> Bring Windows to Linux — keep everything.

This is a product goal, not a guarantee of qualification for every app, login
or recovery path. Older published builds and branded packages can show different
screens. See the [user guide](user-guide.md) for behavior in current source
and its evidence boundaries.

The **Install** button starts changes before you restart.
The app creates the Linux disk file, copies boot files to the EFI system partition, and changes Windows startup settings.
The installer describes each step as it happens.

To uninstall, find the matching product under **Settings → Apps**. The older
generic build registers **TunaOS (wootc)**; native setup uses its brand/package
identity, so the entry can differ. Cleanup can fail and leave files or boot
state behind. Linux data removal is a separate choice in Manage.
See the [user guide](user-guide.md#9-uninstall--put-everything-back) for the
cleanup actions and data choices.

## Coming from WSL?

Read the [WSL migration guide](wsl-migration.md) before you change your setup.
Keep a separate export/backup of each WSL distribution and verify any manual
file transfer on Linux. wootc does not automatically import a WSL distribution,
accounts, passwords or active services. It does not promise protection against
all data loss.

For a work PC, read the [IT-admin quick start](it-admin-quick-start.md).
It describes the single-machine evaluation boundary, not fleet rollout.
