# Installs a package from build-msi.ps1 through its screens, as a person
# does: Next, Install, then Finish with "Launch <product>" left ticked. It
# checks that the app opens from the finish page and not before, then
# closes the app and removes the package silently. test-msi.ps1 checks the
# silent install, which must start nothing.
#
# It drives the dialogs with plain Win32 messages (BM_CLICK, BM_GETCHECK),
# not UI Automation: a hosted runner shows the dialogs, but UI Automation
# does not see them there. Run it as an administrator on a disposable host
# with no UAC prompt (a hosted runner): a UAC prompt on the secure desktop
# stops it until the timeout.
param(
    [Parameter(Mandatory=$true)][ValidateSet('wootc','tunaos','aurora','bazzite','bluefin')][string]$BrandId,
    [Parameter(Mandatory=$true)][string]$Msi,
    [Parameter(Mandatory=$true)][string]$LogDirectory,
    [int]$StaySeconds=5
)
$ErrorActionPreference='Stop'
Set-StrictMode -Version 3
Add-Type -TypeDefinition @'
using System;
using System.Collections.Generic;
using System.Runtime.InteropServices;
using System.Text;
namespace MsiFinishTest {
    public class Control {
        public IntPtr Handle; public string Class; public string Text; public bool Visible; public bool Enabled;
        public override string ToString() { return string.Format("{0} '{1}' visible={2} enabled={3}", Class, Text, Visible, Enabled); }
    }
    public static class Win {
        delegate bool EnumProc(IntPtr hwnd, IntPtr lparam);
        [DllImport("user32.dll")] static extern bool EnumWindows(EnumProc f, IntPtr l);
        [DllImport("user32.dll")] static extern bool EnumChildWindows(IntPtr parent, EnumProc f, IntPtr l);
        [DllImport("user32.dll")] static extern uint GetWindowThreadProcessId(IntPtr h, out uint pid);
        [DllImport("user32.dll", CharSet = CharSet.Unicode)] static extern int GetWindowText(IntPtr h, StringBuilder s, int n);
        [DllImport("user32.dll", CharSet = CharSet.Unicode)] static extern int GetClassName(IntPtr h, StringBuilder s, int n);
        [DllImport("user32.dll")] static extern bool IsWindowVisible(IntPtr h);
        [DllImport("user32.dll")] static extern bool IsWindowEnabled(IntPtr h);
        [DllImport("user32.dll")] public static extern IntPtr SendMessage(IntPtr h, uint m, IntPtr w, IntPtr l);
        [DllImport("user32.dll")] public static extern bool PostMessage(IntPtr h, uint m, IntPtr w, IntPtr l);
        [DllImport("user32.dll")] public static extern IntPtr GetParent(IntPtr h);
        [DllImport("user32.dll")] public static extern int GetDlgCtrlID(IntPtr h);
        [DllImport("user32.dll")] public static extern bool IsWindow(IntPtr h);
        public static bool StillOffered(IntPtr h) { return IsWindow(h) && IsWindowVisible(h) && IsWindowEnabled(h); }
        static Control Describe(IntPtr h) {
            var text = new StringBuilder(512); GetWindowText(h, text, text.Capacity);
            var cls = new StringBuilder(256); GetClassName(h, cls, cls.Capacity);
            return new Control { Handle = h, Class = cls.ToString(), Text = text.ToString(), Visible = IsWindowVisible(h), Enabled = IsWindowEnabled(h) };
        }
        // Every top-level window of the process, then every child of each.
        public static List<Control> Controls(uint processId) {
            var result = new List<Control>();
            var tops = new List<IntPtr>();
            EnumWindows((h, l) => { uint pid; GetWindowThreadProcessId(h, out pid); if (pid == processId) tops.Add(h); return true; }, IntPtr.Zero);
            foreach (var top in tops) {
                result.Add(Describe(top));
                EnumChildWindows(top, (h, l) => { result.Add(Describe(h)); return true; }, IntPtr.Zero);
            }
            return result;
        }
    }
}
'@
$msiPath=[IO.Path]::GetFullPath($Msi)
$logs=[IO.Path]::GetFullPath($LogDirectory)
[IO.Directory]::CreateDirectory($logs) | Out-Null
$windows=[IO.Path]::GetFullPath((Join-Path $PSScriptRoot '../../..'))
$brand=Get-Content -LiteralPath (Join-Path $windows "app/branding/$BrandId/brand.json") -Raw | ConvertFrom-Json
$launchText="Launch $($brand.productName)"
$programFiles=if ($env:ProgramW6432) { $env:ProgramW6432 } else { $env:ProgramFiles }
$installRoot=Join-Path $programFiles "wootc Native\$BrandId"
if (Test-Path -LiteralPath (Join-Path $installRoot 'bundle')) { throw "$installRoot\bundle exists before the test; remove it first" }

function Get-ShellProcesses {
    @(Get-Process -Name 'Wootc.Shell' -ErrorAction SilentlyContinue | Where-Object {
        try { $_.Path -and $_.Path.StartsWith($installRoot,[StringComparison]::OrdinalIgnoreCase) } catch { $false }
    })
}
$BM_GETCHECK=0x00F0
$BM_CLICK=0x00F5
$WM_COMMAND=0x0111
# The visible, enabled control of the setup process whose text (without
# its & key) is $Text.
function Find-Control {
    param([int]$ProcessId,[string]$Text)
    foreach ($c in [MsiFinishTest.Win]::Controls([uint32]$ProcessId)) {
        if ($c.Visible -and $c.Enabled -and ($c.Text -replace '&','').Trim() -ceq $Text) { return $c }
    }
    $null
}
function Wait-Control {
    param([int]$ProcessId,[string]$Text,[int]$Seconds)
    $deadline=(Get-Date).AddSeconds($Seconds)
    while ((Get-Date) -lt $deadline) {
        $control=Find-Control $ProcessId $Text
        if ($control) { return $control }
        if ($null -eq (Get-Process -Id $ProcessId -ErrorAction SilentlyContinue)) { throw "the setup exited before it showed '$Text'" }
        Start-Sleep -Milliseconds 500
    }
    Write-Host "Windows of the setup process $ProcessId when the wait ended:"
    foreach ($c in [MsiFinishTest.Win]::Controls([uint32]$ProcessId)) { Write-Host "  $c" }
    throw "the setup showed no enabled '$Text' in $Seconds seconds"
}
function Invoke-Button {
    param([int]$ProcessId,[string]$Text,[int]$Seconds)
    $button=Wait-Control $ProcessId $Text $Seconds
    [MsiFinishTest.Win]::PostMessage($button.Handle,$BM_CLICK,[IntPtr]::Zero,[IntPtr]::Zero) | Out-Null
    Write-Host "Clicked '$Text' (BM_CLICK)"
    # BM_CLICK can fail on a dialog that is not the active window. Then the
    # button stays: send the dialog the BN_CLICKED notification instead.
    $deadline=(Get-Date).AddSeconds(5)
    while ([MsiFinishTest.Win]::StillOffered($button.Handle) -and (Get-Date) -lt $deadline) { Start-Sleep -Milliseconds 250 }
    if ([MsiFinishTest.Win]::StillOffered($button.Handle)) {
        $id=[MsiFinishTest.Win]::GetDlgCtrlID($button.Handle)
        [MsiFinishTest.Win]::PostMessage([MsiFinishTest.Win]::GetParent($button.Handle),$WM_COMMAND,[IntPtr]$id,$button.Handle) | Out-Null
        Write-Host "Clicked '$Text' (WM_COMMAND BN_CLICKED to the dialog, control id $id)"
    }
}

$enginesBefore=@(Get-Process -Name 'wootc-engine' -ErrorAction SilentlyContinue | ForEach-Object { $_.Id })
if ($enginesBefore.Count -ne 0) { Write-Host "RECORD: $($enginesBefore.Count) engine process(es) ran before the test" }
$log=Join-Path $logs 'msi-finish-launch.log'
$setup=Start-Process -FilePath 'msiexec.exe' -ArgumentList @('/i',"`"$msiPath`"",'/norestart','/l*v',"`"$log`"") -PassThru
$launched=$null
try {
    Invoke-Button $setup.Id 'Next' 120
    Invoke-Button $setup.Id 'Install' 60
    $box=Wait-Control $setup.Id $launchText 900
    $state=[MsiFinishTest.Win]::SendMessage($box.Handle,$BM_GETCHECK,[IntPtr]::Zero,[IntPtr]::Zero).ToInt32()
    if ($state -ne 1) { throw "the finish page shows '$launchText', but its check state is $state, not ticked (1)" }
    Write-Host "The finish page shows '$launchText', ticked"
    $early=@(Get-ShellProcesses)
    if ($early.Count -ne 0) { throw "the app runs before Finish: process $($early[0].Id)" }
    Invoke-Button $setup.Id 'Finish' 30

    $deadline=(Get-Date).AddSeconds(60)
    while (-not $launched -and (Get-Date) -lt $deadline) {
        $launched=Get-ShellProcesses | Select-Object -First 1
        if (-not $launched) { Start-Sleep -Milliseconds 500 }
    }
    if (-not $launched) { throw 'the app did not start in 60 seconds after Finish' }
    $deadline=(Get-Date).AddSeconds(60)
    while ($launched.MainWindowHandle -eq [IntPtr]::Zero -and (Get-Date) -lt $deadline) {
        if ($launched.HasExited) { throw "the app exited with code $($launched.ExitCode) before it opened a window" }
        Start-Sleep -Milliseconds 500
        $launched.Refresh()
    }
    if ($launched.MainWindowHandle -eq [IntPtr]::Zero) { throw 'the app opened no window in 60 seconds' }
    Start-Sleep -Seconds $StaySeconds
    if ($launched.HasExited) { throw "the app exited with code $($launched.ExitCode) within $StaySeconds seconds" }
    # The launch target is the shell (test-msi.ps1 reads WixShellExecTarget).
    # An engine that the shell starts later is the shell's business: record it.
    foreach ($e in @(Get-Process -Name 'wootc-engine' -ErrorAction SilentlyContinue | Where-Object { $enginesBefore -notcontains $_.Id })) {
        $path=try { $e.Path } catch { 'unknown path' }
        Write-Host "RECORD: engine process $($e.Id) started after Finish: $path"
    }
    if (-not $setup.WaitForExit(60000)) { throw 'the setup did not close after Finish' }
    if ($setup.ExitCode -ne 0) { throw "the setup exited with $($setup.ExitCode); read $log" }
    Write-Host "The app started from the finish page: process $($launched.Id), $($launched.Path), window open, up after $StaySeconds seconds"
} finally {
    foreach ($p in (Get-ShellProcesses)) { Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue }
    if (-not $setup.HasExited) { Stop-Process -Id $setup.Id -Force -ErrorAction SilentlyContinue }
    Start-Sleep -Seconds 2
    $remove=Start-Process -FilePath 'msiexec.exe' -ArgumentList @('/x',"`"$msiPath`"",'/qn','/norestart','/l*v',"`"$(Join-Path $logs 'msi-finish-launch-uninstall.log')`"") -Wait -PassThru
    Write-Host "Silent removal exited with $($remove.ExitCode)"
}
if ($remove.ExitCode -ne 0) { throw "msiexec /x exited with $($remove.ExitCode)" }
Write-Output "PASS $BrandId MSI finish page: '$launchText' ticked by default, and Finish opened the app"
