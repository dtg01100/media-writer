package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

// nativeStorageRow is one fixed NTFS volume as native_storage_query.ps1
// reports it.
type nativeStorageRow struct {
	DriveLetter          string `json:"driveLetter"`
	DiskGUID             string `json:"diskGuid"`
	PartitionGUID        string `json:"partitionGuid"`
	VolumeStatus         string `json:"volumeStatus"`
	ProtectionStatus     string `json:"protectionStatus"`
	EncryptionPercentage int    `json:"encryptionPercentage"`
}

// A new volume for Linux on a PC whose only drive is a BitLocker C:.
//
// Linux cannot start from a file inside the encrypted C:, so root.disk needs
// an unencrypted volume (SPEC §3.5). setup-wootc.ps1 proves the way on the
// BitLocker E2E cell (el10-gnome-win11pro-bitlocker): shrink C:, format a new
// NTFS volume from the freed space, keep Device Encryption off that volume,
// and store root.disk there while C: stays encrypted. The native install does
// the same (makeNewLinuxVolume) when the person chooses this offer.
const (
	// newVolumeKeepForWindowsGiB stays free on C: after the new volume is
	// made, so Windows keeps room for updates and the person's files.
	newVolumeKeepForWindowsGiB = 20
	// newVolumeHeadroomGiB is added to the Linux disk and the deployer's
	// working space, like the headroom of setup-wootc.ps1.
	newVolumeHeadroomGiB = 4
	// newVolumeMaximumGiB bounds the offered Linux disk, as for a volume.
	newVolumeMaximumGiB = 2048
)

// newVolumeSizeGiB is the size of the new volume for a Linux disk of
// diskSizeGB and the image's working space (InstallSpace.ReserveGiB).
func newVolumeSizeGiB(diskSizeGB, reserveGiB int) int {
	if reserveGiB < minimumInstallReserveGiB {
		reserveGiB = minimumInstallReserveGiB
	}
	return diskSizeGB + reserveGiB + newVolumeHeadroomGiB
}

// bitLockerFullyEncrypted is a C: that BitLocker has finished encrypting. A
// conversion in progress, paused or in reverse gets no offer: shrinking a
// volume while Windows converts it is not something any E2E run has done.
func bitLockerFullyEncrypted(row nativeStorageRow) bool {
	return row.VolumeStatus == "FullyEncrypted" && row.EncryptionPercentage == 100 &&
		(row.ProtectionStatus == "On" || row.ProtectionStatus == "Off")
}

// newVolumeOffer offers a new, unencrypted volume made from free space on a
// fully encrypted C:. The caller makes the offer only when no observed volume
// can already hold Linux. The offer binds to the identity of C:, the volume
// that gives the space; its own identity exists only after the install made it.
func newVolumeOffer(row nativeStorageRow, serial string, available uint64) (NativeConfigurationStorage, bool) {
	if row.DriveLetter != "C" || !bitLockerFullyEncrypted(row) || serial == "" {
		return NativeConfigurationStorage{}, false
	}
	free := int64(available / (1 << 30))
	size := free - newVolumeKeepForWindowsGiB - minimumInstallReserveGiB - newVolumeHeadroomGiB
	if size < 20 {
		return NativeConfigurationStorage{}, false
	}
	if size > newVolumeMaximumGiB {
		size = newVolumeMaximumGiB
	}
	binding := sha256.Sum256([]byte("new-volume\n" + row.DiskGUID + "\n" + row.PartitionGUID + "\n" + serial))
	return NativeConfigurationStorage{ID: hex.EncodeToString(binding[:]), DriveLetter: "C", DiskGUID: row.DiskGUID,
		PartitionGUID: row.PartitionGUID, NtfsSerial: serial, FreeBytes: int64(available),
		MaximumRootDiskSizeGB: int(size), NewVolume: true}, true
}

// offerNewVolume reports whether the observation should include the offer:
// no observed volume can hold Linux.
func offerNewVolume(eligible []NativeConfigurationStorage) bool {
	return len(eligible) == 0
}

// filterNewVolumeOffers leaves the offer out unless the policy allows it.
func filterNewVolumeOffers(storage []NativeConfigurationStorage, policy SupportPolicy) []NativeConfigurationStorage {
	allowed := policy.BitLockerSupported && policy.bitLockerNewVolume
	kept := make([]NativeConfigurationStorage, 0, len(storage))
	for _, volume := range storage {
		if volume.NewVolume && !allowed {
			continue
		}
		kept = append(kept, volume)
	}
	return kept
}

// newVolumeConfigurationFiles are the configuration files of the installer
// root that the new volume gets, so the installation keeps the channel,
// brand and catalogue it was planned with.
var newVolumeConfigurationFiles = []string{"channel.txt", "brand.json", "images.json"}

// newVolumeRoomRefusal refuses, before any change, a new volume that would
// leave drive C: less than newVolumeKeepForWindowsGiB free.
func newVolumeRoomRefusal(sizeGiB int, freeBytes uint64, known bool) error {
	if !known {
		return fmt.Errorf("the free space on drive C: could not be read; nothing was changed")
	}
	freeGiB := freeBytes / (1 << 30)
	if sizeGiB <= 0 || freeGiB < uint64(sizeGiB)+newVolumeKeepForWindowsGiB {
		return fmt.Errorf("drive C: has %d GB free. A new drive of %d GB for Linux needs %d GB free, so Windows keeps %d GB. Choose a smaller Linux disk or free up space on drive C:, then try again",
			freeGiB, sizeGiB, sizeGiB+newVolumeKeepForWindowsGiB, newVolumeKeepForWindowsGiB)
	}
	return nil
}
