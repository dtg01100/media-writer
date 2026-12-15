#Requires -Version 7.2
# Installs a package from build-msi.ps1 silently, checks what it installed,
# removes it again and checks what removal left. Run it as an administrator
# on a disposable host. msiexec writes verbose logs to LogDirectory.
param(
    [Parameter(Mandatory=$true)][ValidateSet('wootc','tunaos','aurora','bazzite','bluefin')][string]$BrandId,
    [Parameter(Mandatory=$true)][string]$Msi,
    [Parameter(Mandatory=$true)][ValidatePattern('^\d+\.\d+\.\d+$')][string]$Version,
    [Parameter(Mandatory=$true)][string]$LogDirectory
)
$ErrorActionPreference='Stop'
$msiPath=[IO.Path]::GetFullPath($Msi)
$logs=[IO.Path]::GetFullPath($LogDirectory)
[IO.Directory]::CreateDirectory($logs) | Out-Null
$windows=[IO.Path]::GetFullPath((Join-Path $PSScriptRoot '../../..'))
$brand=Get-Content -LiteralPath (Join-Path $windows "app/branding/$BrandId/brand.json") -Raw | ConvertFrom-Json
$identityJson=& python (Join-Path $windows 'packaging/brand.py') identity --brand $BrandId
if ($LASTEXITCODE -ne 0) { throw 'Brand publisher policy refused this package' }
$identity=$identityJson | ConvertFrom-Json

$programFiles=if ($env:ProgramW6432) { $env:ProgramW6432 } else { $env:ProgramFiles }
$installRoot=Join-Path $programFiles "wootc Native\$BrandId"
$bundle=Join-Path $installRoot 'bundle'
$shell=Join-Path $bundle 'Wootc.Shell.exe'
$shortcut=Join-Path $env:ProgramData "Microsoft\Windows\Start Menu\Programs\$($brand.productName)\$($brand.productName).lnk"
$urlKey='HKLM:\SOFTWARE\Classes\bluefin-media-writer'
$uninstallRoot='HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall'
if (Test-Path -LiteralPath $bundle) { throw "$bundle exists before the MSI test; remove it first" }
if (Test-Path -LiteralPath $urlKey) { throw "$urlKey exists before the MSI test; remove it first" }

function Invoke-Msiexec {
    param([string]$Action,[string]$Log)
    $arguments=@($Action,"`"$msiPath`"",'/qn','/norestart','/l*v',"`"$(Join-Path $logs $Log)`"")
    $process=Start-Process -FilePath 'msiexec.exe' -ArgumentList $arguments -Wait -PassThru
    if ($process.ExitCode -ne 0) { throw "msiexec $Action exited with $($process.ExitCode); read $Log" }
}
function Get-ArpEntries {
    @(Get-ChildItem -LiteralPath $uninstallRoot | Get-ItemProperty -ErrorAction SilentlyContinue |
        Where-Object { $_.WindowsInstaller -eq 1 -and $_.DisplayName -ceq $brand.productName })
}

# The installer tables: the finish page offers "Launch <product>", ticked
# by default, and only its Finish button can start the shell. The execute
# sequence, the only part that a silent install runs, has no launch.
$installer=New-Object -ComObject WindowsInstaller.Installer
$database=$installer.GetType().InvokeMember('OpenDatabase','InvokeMethod',$null,$installer,@($msiPath,0))
function Get-MsiRows {
    param([string]$Query,[int]$Columns)
    $view=$database.GetType().InvokeMember('OpenView','InvokeMethod',$null,$database,@($Query))
    $view.GetType().InvokeMember('Execute','InvokeMethod',$null,$view,$null) | Out-Null
    $rows=@()
    while ($true) {
        $record=$view.GetType().InvokeMember('Fetch','InvokeMethod',$null,$view,$null)
        if ($null -eq $record) { break }
        $rows+=,@(foreach ($i in 1..$Columns) { $record.GetType().InvokeMember('StringData','GetProperty',$null,$record,[object[]]@([int]$i)) })
    }
    $view.GetType().InvokeMember('Close','InvokeMethod',$null,$view,$null) | Out-Null
    ,$rows
}
function Get-MsiProperty {
    param([string]$Name)
    $rows=Get-MsiRows "SELECT ``Value`` FROM ``Property`` WHERE ``Property``='$Name'" 1
    if ($rows.Count -ne 1) { return $null }
    $rows[0][0]
}
$launchText="Launch $($brand.productName)"
if ((Get-MsiProperty 'WIXUI_EXITDIALOGOPTIONALCHECKBOXTEXT') -cne $launchText) { throw "The finish page check box does not say '$launchText'" }
if ((Get-MsiProperty 'WIXUI_EXITDIALOGOPTIONALCHECKBOX') -cne '1') { throw 'The finish page check box is not ticked by default' }
if ((Get-MsiProperty 'WixShellExecTarget') -cne '[BundleFolder]Wootc.Shell.exe') { throw 'The finish page launches something other than the bundle shell' }
$box=Get-MsiRows "SELECT ``Type``,``Property`` FROM ``Control`` WHERE ``Dialog_``='ExitDialog' AND ``Control``='OptionalCheckBox'" 2
if ($box.Count -ne 1 -or $box[0][0] -cne 'CheckBox' -or $box[0][1] -cne 'WIXUI_EXITDIALOGOPTIONALCHECKBOX') { throw 'The finish page has no launch check box' }
$finish=Get-MsiRows "SELECT ``Event``,``Argument``,``Ordering`` FROM ``ControlEvent`` WHERE ``Dialog_``='ExitDialog' AND ``Control_``='Finish'" 3
$launch=@($finish | Where-Object { $_[0] -ceq 'DoAction' -and $_[1] -ceq 'LaunchApplication' })
$end=@($finish | Where-Object { $_[0] -ceq 'EndDialog' })
if ($launch.Count -ne 1 -or $end.Count -ne 1) { throw 'The Finish button does not run LaunchApplication and then close' }
if ([int]$launch[0][2] -ge [int]$end[0][2]) { throw 'The Finish button closes the setup before it launches the app' }
$action=Get-MsiRows "SELECT ``Target`` FROM ``CustomAction`` WHERE ``Action``='LaunchApplication'" 1
if ($action.Count -ne 1 -or $action[0][0] -cne 'WixShellExec') { throw 'LaunchApplication is not the WixShellExec action' }
if ((Get-MsiRows "SELECT ``Action`` FROM ``InstallUISequence`` WHERE ``Action``='ExitDialog'" 1).Count -ne 1) { throw 'The setup shows no finish page' }
if ((Get-MsiRows "SELECT ``Action`` FROM ``InstallExecuteSequence`` WHERE ``Action``='LaunchApplication'" 1).Count -ne 0) { throw 'A silent install can run LaunchApplication' }
[Runtime.InteropServices.Marshal]::ReleaseComObject($database) | Out-Null
$database=$null
[GC]::Collect(); [GC]::WaitForPendingFinalizers()

# Removal must keep Linux state: a file in C:\wootc stands in for it.
$state=Join-Path $env:SystemDrive 'wootc'
$stateCreated=-not (Test-Path -LiteralPath $state)
[IO.Directory]::CreateDirectory($state) | Out-Null
$sentinel=Join-Path $state "msi-test-$([guid]::NewGuid().ToString('N')).txt"
[IO.File]::WriteAllText($sentinel,'Linux state stand-in')
try {
    Invoke-Msiexec -Action '/i' -Log 'msi-install.log'
    foreach ($file in @('bundle\Wootc.Shell.exe','bundle\wootc-engine.exe','bundle\native-package.json','bundle\tunaos-media-helper.exe','bundle\tunaos-media-engine.exe')) {
        if (-not (Test-Path -LiteralPath (Join-Path $installRoot $file) -PathType Leaf)) { throw "The MSI did not install $file" }
    }
    if (@(Get-ChildItem -LiteralPath (Join-Path $installRoot 'PolicyDefinitions') -Filter '*.admx' -File).Count -ne 1) { throw 'The MSI did not install one ADMX file' }
    if (@(Get-ChildItem -LiteralPath (Join-Path $installRoot 'PolicyDefinitions\en-US') -Filter '*.adml' -File).Count -ne 1) { throw 'The MSI did not install one en-US ADML file' }
    # A silent install shows no finish page: no shell or engine may run
    # from it. The wait gives a late launch the time to show.
    Start-Sleep -Seconds 5
    $running=@(Get-Process -ErrorAction SilentlyContinue | Where-Object { $_.Path -and $_.Path.StartsWith($installRoot,[StringComparison]::OrdinalIgnoreCase) })
    if ($running.Count -ne 0) { throw "The MSI started $($running[0].Path)" }
    if (-not (Test-Path -LiteralPath $shortcut -PathType Leaf)) { throw "The MSI created no Start menu shortcut at $shortcut" }
    $target=(New-Object -ComObject WScript.Shell).CreateShortcut($shortcut).TargetPath
    if ($target -ne $shell) { throw "The Start menu shortcut opens $target, not $shell" }
    # bluefin-media-writer:// links open this package's shell with the link as its argument.
    $command=(Get-ItemProperty -LiteralPath "$urlKey\shell\open\command").'(default)'
    $expectedCommand='"' + $shell + '" "%1"'
    if ($command -cne $expectedCommand) { throw "The MSI registered the link command '$command', not '$expectedCommand'" }
    if ($null -eq (Get-ItemProperty -LiteralPath $urlKey).'URL Protocol') { throw 'The MSI registered no URL Protocol value' }
    $arp=Get-ArpEntries
    if ($arp.Count -ne 1) { throw "Expected one Apps entry named '$($brand.productName)', found $($arp.Count)" }
    if ($arp[0].Publisher -cne $identity.publisher) { throw "The Apps entry names publisher '$($arp[0].Publisher)', not '$($identity.publisher)'" }
    if ($arp[0].DisplayVersion -cne $Version) { throw "The Apps entry names version '$($arp[0].DisplayVersion)', not '$Version'" }
    $productCode=$arp[0].PSChildName

    Invoke-Msiexec -Action '/x' -Log 'msi-uninstall.log'
    if (Test-Path -LiteralPath $bundle) { throw 'Removal left the bundle behind' }
    if (Test-Path -LiteralPath (Join-Path $installRoot 'PolicyDefinitions')) { throw 'Removal left the Group Policy templates behind' }
    if (Test-Path -LiteralPath $shortcut) { throw 'Removal left the Start menu shortcut behind' }
    if (Test-Path -LiteralPath $urlKey) { throw "Removal left $urlKey behind" }
    if (Test-Path -LiteralPath (Join-Path $uninstallRoot $productCode)) { throw 'Removal left the Apps entry behind' }
    if (-not (Test-Path -LiteralPath $sentinel -PathType Leaf)) { throw "Removal deleted Linux state in $state" }
    [ordered]@{brand=$BrandId;version=$Version;productCode=$productCode;publisher=$identity.publisher;linkCommand=$command;msiSha256=(Get-FileHash -LiteralPath $msiPath).Hash.ToLowerInvariant()} |
        ConvertTo-Json | Set-Content -LiteralPath (Join-Path $logs 'msi-observations.json') -Encoding utf8
} finally {
    if (Test-Path -LiteralPath $sentinel) { Remove-Item -LiteralPath $sentinel -Force }
    if ($stateCreated -and [IO.Directory]::Exists($state) -and @(Get-ChildItem -LiteralPath $state -Force).Count -eq 0) { [IO.Directory]::Delete($state) }
}
Write-Output "PASS $BrandId MSI finish page offers '$launchText' (ticked); silent install launched nothing; link scheme, Apps entry and removal; Linux state kept"
