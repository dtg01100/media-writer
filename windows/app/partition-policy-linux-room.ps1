# Embedded policy for "Replace Windows" (media-writer#35, stage 1). It needs the
# helpers of partition-policy.ps1 (Convert-WootcPartitionGuid) loaded first.
# The room is two EMPTY, UNFORMATTED partitions of GPT type "Linux filesystem"
# after C: on the Windows disk: /boot (2 GiB) and root (the root.disk size).
# Every observation is read-only until an explicit creation or removal.

function Get-WootcLinuxPartitionType { '0fc63daf-8483-4772-8e79-3d69d8477de4' }

# -AllowGrowth is for a room that Linux runs from (stage 3, recorded as
# graduated). The native system may grow its root partition into the free
# space after it (bootc-generic-growpart). Then the root may be LARGER than
# the receipt; every other identity check stays: GUID, type, disk, place after
# C:, no drive letter, not a system or boot partition. /boot never grows, and
# neither partition may shrink. Without the switch the sizes must be exact.
function Get-WootcLinuxRoomLocation {
    param($Receipt, [switch]$AllowGrowth)
    $ErrorActionPreference = 'Stop'
    if ($null -eq $Receipt -or $Receipt.schemaVersion -ne 1) { throw 'A valid Linux room receipt is required' }
    $linuxType = Get-WootcLinuxPartitionType
    if ((Convert-WootcPartitionGuid $Receipt.partitionType) -ne $linuxType) { throw 'Linux room receipt names another partition type' }
    $diskGuid = Convert-WootcPartitionGuid $Receipt.diskGuid
    $sourceGuid = Convert-WootcPartitionGuid $Receipt.sourceCPartitionGuid
    $bootGuid = Convert-WootcPartitionGuid $Receipt.bootPartitionGuid
    $rootGuid = Convert-WootcPartitionGuid $Receipt.rootPartitionGuid
    if ($bootGuid -eq $rootGuid -or $bootGuid -eq $sourceGuid -or $rootGuid -eq $sourceGuid) { throw 'Linux room receipt does not name two dedicated partitions' }
    $sources = @(Get-Partition -DriveLetter C -ErrorAction Stop)
    if ($sources.Count -ne 1 -or $sources[0].IsBoot -ne $true -or (Convert-WootcPartitionGuid $sources[0].Guid) -ne $sourceGuid) { throw 'Original Windows source partition is missing or changed' }
    $source = $sources[0]
    $disks = @(Get-Disk -Number $source.DiskNumber -ErrorAction Stop)
    if ($disks.Count -ne 1 -or $disks[0].PartitionStyle -ne 'GPT' -or $disks[0].Number -ne $source.DiskNumber -or (Convert-WootcPartitionGuid $disks[0].Guid) -ne $diskGuid) { throw 'Original Windows disk identity changed' }
    $partitions = @(Get-Partition -DiskNumber $source.DiskNumber -ErrorAction Stop)
    $observedSources = @($partitions | Where-Object { (Convert-WootcPartitionGuid $_.Guid) -eq $sourceGuid })
    if ($observedSources.Count -ne 1) { throw 'Full disk enumeration did not positively observe the original Windows partition' }
    $found = @{}
    foreach ($entry in @(@('boot', $bootGuid, $Receipt.bootSizeBytes), @('root', $rootGuid, $Receipt.rootSizeBytes))) {
        $name = $entry[0]; $guid = $entry[1]; $size = $entry[2]
        if ($null -eq $size -or [uint64]$size -eq 0) { throw "Linux room $name size is unknown" }
        $hits = @($partitions | Where-Object { (Convert-WootcPartitionGuid $_.Guid) -eq $guid })
        if ($hits.Count -gt 1) { throw "Linux room $name identity is ambiguous" }
        $found[$name] = $null
        if ($hits.Count -eq 1) {
            $partition = $hits[0]
            if ((Convert-WootcPartitionGuid $partition.GptType) -ne $linuxType) { throw "Linux room $name partition type changed" }
            if ($AllowGrowth -and $name -eq 'root') {
                if ([uint64]$partition.Size -lt [uint64]$size) { throw "Linux room $name shrank" }
            } elseif ([uint64]$partition.Size -ne [uint64]$size) { throw "Linux room $name size changed" }
            if ($partition.DiskNumber -ne $source.DiskNumber) { throw "Linux room $name is not on the Windows disk" }
            if ($partition.IsBoot -eq $true -or $partition.IsSystem -eq $true) { throw "Refusing a system or boot partition as Linux room $name" }
            if ([string]$partition.DriveLetter -match '^[A-Za-z]$') { throw "Linux room $name has a drive letter, so Windows may use it" }
            if ([uint64]$partition.Offset -le [uint64]$source.Offset) { throw "Linux room $name is not after the Windows partition" }
            $found[$name] = $partition
        }
    }
    [pscustomobject]@{Boot=$found['boot']; Root=$found['root']; Source=$source; Disk=$disks[0]}
}

function New-WootcLinuxRoom {
    param([uint64]$BootBytes, [uint64]$RootBytes, [uint64]$SlackBytes)
    $ErrorActionPreference = 'Stop'
    if ($BootBytes -ne 2GB -or $RootBytes -lt 20GB -or ($RootBytes % 1GB) -ne 0 -or $SlackBytes -lt 2MB -or $SlackBytes -gt 64MB) { throw 'Linux room sizes are invalid' }
    $created = @()
    $resized = $false
    $sizeBefore = [uint64]0
    $sourceGuid = ''
    try {
        $sources = @(Get-Partition -DriveLetter C -ErrorAction Stop)
        if ($sources.Count -ne 1 -or $sources[0].IsBoot -ne $true) { throw 'Windows source partition is missing or ambiguous' }
        $c = $sources[0]
        $sourceGuid = Convert-WootcPartitionGuid $c.Guid
        $disks = @(Get-Disk -Number $c.DiskNumber -ErrorAction Stop)
        if ($disks.Count -ne 1 -or $disks[0].PartitionStyle -ne 'GPT') { throw 'Windows source GPT disk is missing or ambiguous' }
        $diskGuid = Convert-WootcPartitionGuid $disks[0].Guid
        $sizeBefore = [uint64]$c.Size
        $room = $BootBytes + $RootBytes + $SlackBytes
        $supported = Get-PartitionSupportedSize -InputObject $c -ErrorAction Stop
        if ($sizeBefore -le $room -or ($sizeBefore - $room) -lt [uint64]$supported.SizeMin) { throw 'Windows cannot give enough space on drive C: for Linux. Free up space on drive C:, or choose a smaller Linux disk.' }
        # The new end of C: is on a 1 MiB boundary, so both new partitions start
        # aligned directly after it.
        $target = [uint64]([math]::Floor(($sizeBefore - $room) / 1MB)) * 1MB
        $bootOffset = [uint64]$c.Offset + $target
        $rootOffset = $bootOffset + $BootBytes
        # Partition table edits on a BitLocker-protected C: need the TPM seal
        # relaxed for one restart only; C: stays encrypted (SPEC 3.5).
        $bl = Get-BitLockerVolume -MountPoint 'C:' -ErrorAction SilentlyContinue
        if ($bl -and $bl.ProtectionStatus -eq 'On') { Suspend-BitLocker -MountPoint 'C:' -RebootCount 1 | Out-Null }
        Resize-Partition -InputObject $c -Size $target -ErrorAction Stop
        $resized = $true
        $shrunk = @(Get-Partition -DriveLetter C -ErrorAction Stop)
        if ($shrunk.Count -ne 1 -or (Convert-WootcPartitionGuid $shrunk[0].Guid) -ne $sourceGuid -or [uint64]$shrunk[0].Size -ne $target) { throw 'Windows shrink was not observed' }
        $type = '{' + (Get-WootcLinuxPartitionType) + '}'
        $boot = New-Partition -DiskNumber $c.DiskNumber -Offset $bootOffset -Size $BootBytes -GptType $type -ErrorAction Stop
        $created += $boot
        $root = New-Partition -DiskNumber $c.DiskNumber -Offset $rootOffset -Size $RootBytes -GptType $type -ErrorAction Stop
        $created += $root
        $receipt = [pscustomobject]@{
            schemaVersion=1
            diskGuid=$diskGuid
            sourceCPartitionGuid=$sourceGuid
            sourceCSizeBeforeBytes=$sizeBefore
            bootPartitionGuid=(Convert-WootcPartitionGuid $boot.Guid)
            bootSizeBytes=[uint64]$boot.Size
            rootPartitionGuid=(Convert-WootcPartitionGuid $root.Guid)
            rootSizeBytes=[uint64]$root.Size
            partitionType=(Get-WootcLinuxPartitionType)
            createdAt=(Get-Date).ToUniversalTime().ToString('o')
        }
        $location = Get-WootcLinuxRoomLocation -Receipt $receipt
        if ($null -eq $location.Boot -or $null -eq $location.Root) { throw 'Created Linux room was not observed' }
        if ([uint64]$location.Boot.Offset -ne $bootOffset -or [uint64]$location.Root.Offset -ne $rootOffset) { throw 'Created Linux room is not directly after the Windows partition' }
        [pscustomobject]@{rolledBack=$false; error=''; receipt=$receipt} | ConvertTo-Json -Compress
    } catch {
        $failure = [string]$_
        # Undo only what this call created, bound to the objects it holds, and
        # give C: back exactly its size from before. A failed undo throws, so
        # the caller keeps the pending marker for inspection.
        foreach ($partition in @($created)) { Remove-Partition -InputObject $partition -Confirm:$false -ErrorAction Stop }
        if ($resized) {
            $restore = @(Get-Partition -DriveLetter C -ErrorAction Stop)
            if ($restore.Count -ne 1 -or (Convert-WootcPartitionGuid $restore[0].Guid) -ne $sourceGuid) { throw "Windows partition changed during undo after: $failure" }
            Resize-Partition -InputObject $restore[0] -Size $sizeBefore -ErrorAction Stop
            $after = @(Get-Partition -DriveLetter C -ErrorAction Stop)
            if ($after.Count -ne 1 -or [uint64]$after[0].Size -ne $sizeBefore) { throw "Windows size was not restored after: $failure" }
        } elseif ($sizeBefore -gt 0) {
            # The shrink was not confirmed: prove that C: still has its size.
            $unchanged = @(Get-Partition -DriveLetter C -ErrorAction Stop)
            if ($unchanged.Count -ne 1 -or [uint64]$unchanged[0].Size -ne $sizeBefore) { throw "Windows size changed without a confirmed shrink after: $failure" }
        }
        [pscustomobject]@{rolledBack=$true; error=$failure; receipt=$null} | ConvertTo-Json -Compress
    }
}

function Remove-WootcLinuxRoom {
    param($Receipt, [switch]$ExplicitRemoval, [switch]$AllowAbsent, [switch]$DeferExtension, [switch]$AllowGrowth)
    $ErrorActionPreference = 'Stop'
    if (-not $ExplicitRemoval) { throw 'Giving the Linux room back requires the explicit choice' }
    $location = Get-WootcLinuxRoomLocation -Receipt $Receipt -AllowGrowth:$AllowGrowth
    if (($null -eq $location.Boot -or $null -eq $location.Root) -and -not $AllowAbsent) { throw 'Linux room is absent without a recorded removal' }
    # Each destructive call consumes the object that the fresh, full
    # enumeration above bound to the receipt GUID, type and size.
    foreach ($partition in @($location.Boot, $location.Root)) {
        if ($null -ne $partition) { Remove-Partition -InputObject $partition -Confirm:$false -ErrorAction Stop }
    }
    $remaining = Get-WootcLinuxRoomLocation -Receipt $Receipt -AllowGrowth:$AllowGrowth
    if ($null -ne $remaining.Boot -or $null -ne $remaining.Root) { throw 'Linux room removal was not observed' }
    if ($DeferExtension) { Write-Output 'linux-room-removal-observed'; return }
    # Give C: back exactly its size from before the room was made. A C: that
    # is already at least that size needs no change.
    $target = [uint64]$Receipt.sourceCSizeBeforeBytes
    if ([uint64]$remaining.Source.Size -lt $target) {
        $supported = Get-PartitionSupportedSize -InputObject $remaining.Source -ErrorAction Stop
        if ($null -eq $supported.SizeMax -or [uint64]$supported.SizeMax -lt $target) { throw 'Windows cannot take back its full earlier size' }
        Resize-Partition -InputObject $remaining.Source -Size $target -ErrorAction Stop
    }
    $observed = Get-WootcLinuxRoomLocation -Receipt $Receipt -AllowGrowth:$AllowGrowth
    if ($null -ne $observed.Boot -or $null -ne $observed.Root -or [uint64]$observed.Source.Size -lt $target) { throw 'Windows extension was not observed' }
    Write-Output 'linux-room-removal-and-extension-verified'
}
