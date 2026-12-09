param(
    [string]$HelperPath = (Join-Path $PSScriptRoot 'partition-policy.ps1'),
    [string]$RoomPath = (Join-Path $PSScriptRoot 'partition-policy-linux-room.ps1')
)
# Mocked storage controls for "Replace Windows" (media-writer#35, stage 1).
# Every storage cmdlet below is a mock; no disk, partition or file changes.
$ErrorActionPreference='Stop'
. $HelperPath
. $RoomPath

$script:LinuxType='{0fc63daf-8483-4772-8e79-3d69d8477de4}'
function Reset-Fixture {
    $script:source=[pscustomobject]@{Guid='{33333333-3333-3333-3333-333333333333}';DiskNumber=0;PartitionNumber=3;DriveLetter='C';IsBoot=$true;IsSystem=$false;Offset=[uint64]16MB;Size=[uint64]200GB;GptType='{ebd0a0a2-b9e5-4433-87c0-68b6b72699c7}'}
    $script:disk=[pscustomobject]@{Guid='{22222222-2222-2222-2222-222222222222}';Number=0;PartitionStyle='GPT'}
    $script:extra=@()
    $script:sizeMin=[uint64]60GB
    $script:sizeMax=$null
    $script:newCalls=0; $script:resizeCalls=0; $script:removeCalls=0; $script:suspendCalls=0
    $script:failNewAt=0; $script:failResize=$false; $script:lieResize=$false; $script:lieRemove=$false; $script:failRemove=$false
    $script:bitLocker=$false; $script:nextGuid=4; $script:driveLetterOnNew=''; $script:wrongTypeOnNew=$false
    $script:receipt=$null
}
function Get-Partition { param($DriveLetter,$DiskNumber,$ErrorAction)
    if ($DriveLetter -eq 'C') { $script:source; return }
    if ($null -ne $DriveLetter) { throw 'Unexpected drive letter query' }
    $script:source
    foreach ($partition in @($script:extra)) { $partition }
}
function Get-Disk { param($Number,$ErrorAction) $script:disk }
function Get-PartitionSupportedSize { param($InputObject,$DriveLetter,$ErrorAction)
    if ($InputObject.Guid -ne $script:source.Guid) { throw 'Supported size asked for another partition' }
    $max = $script:sizeMax
    if ($null -eq $max) { $max = [uint64]$script:source.Size }
    [pscustomobject]@{SizeMin=$script:sizeMin;SizeMax=$max}
}
function Resize-Partition { param($InputObject,$Size,$ErrorAction)
    $script:resizeCalls++
    if ($InputObject.Guid -ne $script:source.Guid) { throw 'Resize bound another partition' }
    if ($script:failResize) { throw 'Mock resize failure' }
    if (-not $script:lieResize) { $script:source.Size=[uint64]$Size }
}
function New-Partition { param($DiskNumber,$Offset,$Size,$GptType,$ErrorAction)
    $script:newCalls++
    if ($script:failNewAt -eq $script:newCalls) { throw 'Mock creation failure' }
    if ($GptType -ne $script:LinuxType) { throw 'Created partition must carry the Linux filesystem type' }
    $type = $GptType
    if ($script:wrongTypeOnNew) { $type='{ebd0a0a2-b9e5-4433-87c0-68b6b72699c7}' }
    $guid = '{{{0}{0}{0}{0}{0}{0}{0}{0}-{0}{0}{0}{0}-{0}{0}{0}{0}-{0}{0}{0}{0}-{0}{0}{0}{0}{0}{0}{0}{0}{0}{0}{0}{0}}}' -f $script:nextGuid
    $script:nextGuid++
    $partition=[pscustomobject]@{Guid=$guid;DiskNumber=$DiskNumber;PartitionNumber=3+$script:newCalls;DriveLetter=$script:driveLetterOnNew;IsBoot=$false;IsSystem=$false;Offset=[uint64]$Offset;Size=[uint64]$Size;GptType=$type}
    $script:extra += $partition
    $partition
}
function Remove-Partition { param($InputObject,[switch]$Confirm,$ErrorAction)
    $script:removeCalls++
    if ($script:failRemove) { throw 'Mock removal failure' }
    if ($InputObject.GptType -ne $script:LinuxType -and -not $script:wrongTypeOnNew) { throw 'Removal bound a partition that is not Linux room' }
    if (-not $script:lieRemove) { $script:extra=@($script:extra | Where-Object { $_.Guid -ne $InputObject.Guid }) }
}
function Get-BitLockerVolume { param($MountPoint,$ErrorAction) if ($script:bitLocker) { [pscustomobject]@{ProtectionStatus='On'} } }
function Suspend-BitLocker { param($MountPoint,$RebootCount) if ($RebootCount -ne 1) { throw 'Suspension must last one restart' }; $script:suspendCalls++ }

function New-Room { New-WootcLinuxRoom -BootBytes 2GB -RootBytes 40GB -SlackBytes 16MB | ConvertFrom-Json }

# 1. Creation: shrink, two Linux partitions directly after C:, and a receipt
#    of the observed identities.
Reset-Fixture
$script:bitLocker=$true
$result = New-Room
if ($result.rolledBack -or $null -eq $result.receipt) { throw "Valid creation did not return a receipt: $($result.error)" }
$r = $result.receipt
if ($script:newCalls -ne 2 -or $script:resizeCalls -ne 1 -or $script:suspendCalls -ne 1) { throw 'Creation did not shrink once and create two partitions' }
if ($r.bootSizeBytes -ne 2GB -or $r.rootSizeBytes -ne 40GB -or $r.sourceCSizeBeforeBytes -ne 200GB) { throw 'Receipt sizes are not the observed sizes' }
if ($r.partitionType -ne '0fc63daf-8483-4772-8e79-3d69d8477de4' -or $r.sourceCPartitionGuid -ne '33333333-3333-3333-3333-333333333333' -or $r.diskGuid -ne '22222222-2222-2222-2222-222222222222') { throw 'Receipt identities are wrong' }
if ($r.bootPartitionGuid -eq $r.rootPartitionGuid -or $r.bootPartitionGuid -notmatch '^[0-9a-f-]{36}$') { throw 'Receipt does not name two partitions in lowercase GUID form' }
$boot = @($script:extra)[0]; $root = @($script:extra)[1]
if ($boot.Offset -ne ($script:source.Offset + $script:source.Size) -or $root.Offset -ne ($boot.Offset + 2GB)) { throw 'Linux room is not directly after C:' }
if (($boot.Offset % 1MB) -ne 0 -or ($script:source.Size % 1MB) -ne 0) { throw 'Linux room is not 1 MiB aligned' }
if ([uint64]$script:source.Size -gt (200GB - 42GB)) { throw 'C: was not shrunk by the room' }
Write-Output 'PASS creation shrinks C: once and leaves two aligned Linux partitions after it'
$script:receipt = $r

# 2. Location binds GUID, type, size, position and drive letter.
$location = Get-WootcLinuxRoomLocation -Receipt $script:receipt
if ($null -eq $location.Boot -or $null -eq $location.Root) { throw 'Created room not located' }
Write-Output 'PASS location finds both partitions by receipt'
function Assert-LocationRefusal { param([scriptblock]$Change,[string]$Name)
    $saved = @($script:extra | ForEach-Object { $_.PSObject.Copy() }); $savedSource=$script:source.PSObject.Copy(); $savedDisk=$script:disk.PSObject.Copy()
    & $Change
    $failed=$false
    try { Get-WootcLinuxRoomLocation -Receipt $script:receipt | Out-Null } catch { $failed=$true }
    $script:extra=$saved; $script:source=$savedSource; $script:disk=$savedDisk
    if (-not $failed) { throw "Unsafe Linux room accepted: $Name" }
    Write-Output "PASS refusal: $Name"
}
Assert-LocationRefusal { @($script:extra)[0].GptType='{ebd0a0a2-b9e5-4433-87c0-68b6b72699c7}' } 'boot type changed to basic data'
Assert-LocationRefusal { @($script:extra)[1].Size=[uint64]39GB } 'root size changed'
Assert-LocationRefusal { @($script:extra)[1].DriveLetter='E' } 'root has a drive letter'
Assert-LocationRefusal { @($script:extra)[0].IsSystem=$true } 'boot is a system partition'
Assert-LocationRefusal { @($script:extra)[0].Offset=[uint64]1MB } 'boot is before Windows'
Assert-LocationRefusal { $script:extra += @($script:extra)[1].PSObject.Copy() } 'ambiguous root identity'
Assert-LocationRefusal { $script:source.Guid='{aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa}' } 'Windows partition changed'
Assert-LocationRefusal { $script:disk.Guid='{aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa}' } 'Windows disk changed'
Assert-LocationRefusal { $script:disk.PartitionStyle='MBR' } 'Windows disk is not GPT'
# A graduated room (stage 3): the native root may have grown into the free
# space after it (run 47532598187). Only -AllowGrowth accepts that, and only
# for root, and never a shrink.
function Assert-Growth { param([scriptblock]$Change,[string]$Name,[bool]$Accepted)
    $saved = @($script:extra | ForEach-Object { $_.PSObject.Copy() })
    & $Change
    $failed=$false
    try { $grown = Get-WootcLinuxRoomLocation -Receipt $script:receipt -AllowGrowth; if ($null -eq $grown.Root -or $null -eq $grown.Boot) { $failed=$true } } catch { $failed=$true }
    $strict=$false
    try { Get-WootcLinuxRoomLocation -Receipt $script:receipt | Out-Null } catch { $strict=$true }
    $script:extra=$saved
    if ($Accepted -and $failed) { throw "Grown Linux room refused: $Name" }
    if (-not $Accepted -and -not $failed) { throw "Unsafe grown Linux room accepted: $Name" }
    if (-not $strict) { throw "A changed size passed without -AllowGrowth: $Name" }
    Write-Output "PASS growth: $Name"
}
Assert-Growth { @($script:extra)[1].Size=[uint64]40GB + 15MB } 'root grew into the slack' $true
Assert-Growth { @($script:extra)[1].Size=[uint64]39GB } 'root shrank' $false
Assert-Growth { @($script:extra)[0].Size=[uint64]2GB + 1MB } 'boot grew' $false
Assert-Growth { @($script:extra)[1].Size=[uint64]40GB + 15MB; @($script:extra)[1].DriveLetter='E' } 'grown root with a drive letter' $false
Assert-Growth { @($script:extra)[1].Size=[uint64]40GB + 15MB; @($script:extra)[1].GptType='{ebd0a0a2-b9e5-4433-87c0-68b6b72699c7}' } 'grown root of another type' $false
$bad = $script:receipt.PSObject.Copy(); $bad.rootPartitionGuid = $bad.bootPartitionGuid
$failed=$false; try { Get-WootcLinuxRoomLocation -Receipt $bad | Out-Null } catch { $failed=$true }
if (-not $failed) { throw 'Receipt naming one partition twice accepted' }
$bad = $script:receipt.PSObject.Copy(); $bad.partitionType = 'ebd0a0a2-b9e5-4433-87c0-68b6b72699c7'
$failed=$false; try { Get-WootcLinuxRoomLocation -Receipt $bad | Out-Null } catch { $failed=$true }
if (-not $failed) { throw 'Receipt naming the basic data type accepted' }
Write-Output 'PASS refusal: malformed receipts'

# 3. Removal needs the explicit choice, deletes only the bound partitions,
#    and gives C: back exactly its size from before.
$removeBefore = $script:removeCalls
$failed=$false; try { Remove-WootcLinuxRoom -Receipt $script:receipt | Out-Null } catch { $failed=$true }
if (-not $failed -or $script:removeCalls -ne $removeBefore) { throw 'Removal without the explicit choice mutated storage' }
Write-Output 'PASS explicit choice required'
$script:sizeMax = [uint64]300GB
$out = Remove-WootcLinuxRoom -Receipt $script:receipt -ExplicitRemoval -DeferExtension
if ($out -ne 'linux-room-removal-observed' -or @($script:extra).Count -ne 0 -or $script:resizeCalls -ne 1) { throw 'Observed deletion did not precede extension' }
$failed=$false; try { Remove-WootcLinuxRoom -Receipt $script:receipt -ExplicitRemoval | Out-Null } catch { $failed=$true }
if (-not $failed -or $script:resizeCalls -ne 1) { throw 'Absent room accepted without a recorded removal' }
$out = Remove-WootcLinuxRoom -Receipt $script:receipt -ExplicitRemoval -AllowAbsent
if ($out -ne 'linux-room-removal-and-extension-verified' -or $script:source.Size -ne 200GB -or $script:resizeCalls -ne 2) { throw 'C: was not given back exactly its earlier size' }
$out = Remove-WootcLinuxRoom -Receipt $script:receipt -ExplicitRemoval -AllowAbsent
if ($out -ne 'linux-room-removal-and-extension-verified' -or $script:resizeCalls -ne 2) { throw 'Retry after a finished extension resized again' }
Write-Output 'PASS removal deletes, then extends C: to its earlier size, and a retry is safe'
Reset-Fixture
$script:receipt = (New-Room).receipt
Remove-WootcLinuxRoom -Receipt $script:receipt -ExplicitRemoval -DeferExtension | Out-Null
$resizes = $script:resizeCalls
$failed=$false; try { Remove-WootcLinuxRoom -Receipt $script:receipt -ExplicitRemoval -AllowAbsent | Out-Null } catch { $failed=$true }
if (-not $failed -or $script:resizeCalls -ne $resizes) { throw 'A C: that cannot reach its earlier size was reported as extended' }
Write-Output 'PASS refusal: Windows cannot take back its full size'
Reset-Fixture
$script:receipt = (New-Room).receipt
@($script:extra)[1].Size = [uint64]40GB + 15MB
$script:sizeMax = [uint64]300GB
$failed=$false; try { Remove-WootcLinuxRoom -Receipt $script:receipt -ExplicitRemoval | Out-Null } catch { $failed=$true }
if (-not $failed -or @($script:extra).Count -ne 2) { throw 'A grown room was removed without -AllowGrowth' }
$out = Remove-WootcLinuxRoom -Receipt $script:receipt -ExplicitRemoval -AllowGrowth
if ($out -ne 'linux-room-removal-and-extension-verified' -or @($script:extra).Count -ne 0 -or $script:source.Size -ne 200GB) { throw 'A graduated room with a grown root was not given back' }
Write-Output 'PASS removal of a graduated room whose root grew'

# 4. False success and failures never pass.
foreach ($case in @('lieRemove','failRemove','lieResize','failResize')) {
    Reset-Fixture
    $script:receipt = (New-Room).receipt
    $script:sizeMax = [uint64]300GB
    $resizes = $script:resizeCalls
    Set-Variable -Name $case -Scope Script -Value $true
    $failed=$false
    try { Remove-WootcLinuxRoom -Receipt $script:receipt -ExplicitRemoval -AllowAbsent | Out-Null } catch { $failed=$true }
    if (-not $failed) { throw "Unobserved removal result passed: $case" }
    if ($case -in @('lieRemove','failRemove') -and $script:resizeCalls -ne $resizes) { throw 'C: grew without an observed deletion' }
    Write-Output "PASS refusal: $case"
}

# 5. A failed creation undoes only its own changes and reports it; a refusal
#    before the shrink changes nothing.
Reset-Fixture
$script:sizeMin = [uint64]190GB
$result = New-Room
if (-not $result.rolledBack -or $script:resizeCalls -ne 0 -or $script:newCalls -ne 0) { throw 'Shrink beyond the Windows minimum was attempted' }
Write-Output 'PASS refusal: C: cannot give the room, nothing changed'
Reset-Fixture
$script:failNewAt = 2
$result = New-Room
if (-not $result.rolledBack -or @($script:extra).Count -ne 0 -or $script:source.Size -ne 200GB -or $script:removeCalls -ne 1) { throw 'Failed creation was not undone exactly' }
Write-Output 'PASS failed second partition: first removed and C: restored'
Reset-Fixture
$script:lieResize = $true
$result = New-Room
if (-not $result.rolledBack -or $script:newCalls -ne 0 -or $script:source.Size -ne 200GB) { throw 'Unobserved shrink was trusted' }
Write-Output 'PASS unobserved shrink creates nothing'
Reset-Fixture
$script:wrongTypeOnNew = $true
$result = New-Room
if (-not $result.rolledBack -or @($script:extra).Count -ne 0 -or $script:source.Size -ne 200GB) { throw 'Partition with the wrong type was kept' }
Write-Output 'PASS created partition with the wrong type is undone'
Reset-Fixture
$script:failNewAt = 2
$script:failRemove = $true
$failed=$false
try { New-Room | Out-Null } catch { $failed=$true }
if (-not $failed) { throw 'A failed undo was reported as undone' }
Write-Output 'PASS failed undo throws, so the pending record stays'
foreach ($sizes in @(@(512MB, 40GB, 16MB), @(1GB, 40GB, 16MB), @(2GB, 19GB, 16MB), @(2GB, 40GB, 0))) {
    Reset-Fixture
    $failed=$false
    try { New-WootcLinuxRoom -BootBytes $sizes[0] -RootBytes $sizes[1] -SlackBytes $sizes[2] | Out-Null } catch { $failed=$true }
    if (-not $failed -or $script:resizeCalls -ne 0) { throw 'Invalid room sizes accepted' }
}
Write-Output 'PASS refusal: invalid room sizes'
