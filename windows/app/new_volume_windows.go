//go:build windows

package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// makeNewLinuxVolume makes the new, unencrypted volume of a plan bound to a
// new-volume offer (native_storage_offer.go) and returns its drive letter.
// It is the order setup-wootc.ps1 proves on the BitLocker E2E cell:
//
//  1. C: is fully encrypted, and nothing is installed on it yet.
//  2. The recovery key of C: is read and stored before any change. Without
//     it nothing changes.
//  3. C: shrinks and a new NTFS volume is formatted from the freed space
//     (createDataPartition: a pending marker first, then a receipt, so
//     "give the space back" can remove it later). C: stays encrypted.
//  4. Device Encryption also encrypts new volumes: it is turned off on the
//     new volume only, until two readings in a row say it is clear.
//  5. The install state moves to the new volume, with the files staged on
//     C:\wootc\install that the install reads from the drive of Linux.
func makeNewLinuxVolume(ctx context.Context, cfg InstallConfig, emit func(ProgressEvent)) (string, error) {
	emit(ProgressEvent{Step: StepInstallerCheckingYourPC, PhaseID: observedStepID(StepInstallerCheckingYourPC),
		Message: "Making a new drive for Linux from free space on drive C:…", Percent: 1})
	const cRoot = `C:\wootc`
	if state := cDriveBitLockerState(); state != "on" {
		return "", fmt.Errorf("a new drive for Linux is made only from a drive C: that BitLocker has finished encrypting; nothing was changed")
	}
	if hasInstallAttempt(cRoot) {
		return "", fmt.Errorf("an earlier installation is still on drive C:. Remove it first; nothing was changed")
	}
	space := installSpaceAt(ctx, cRoot, cfg.ImageRef)
	sizeGiB := newVolumeSizeGiB(cfg.DiskSizeGB, space.ReserveGiB)
	free, ok := storageFreeBytesFn("C")
	if err := newVolumeRoomRefusal(sizeGiB, free, ok); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	// The key first. Linux needs it to reach the files on C:, and it is the
	// way back into Windows if the firmware asks for it.
	key := captureBitLockerRecoveryKey("C:")
	if key == "" {
		return "", fmt.Errorf("the BitLocker recovery key of drive C: could not be read. Make sure drive C: has a recovery key, then try again; nothing was changed")
	}
	if err := prepareInstallState("C"); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Join(wootcDir(), "install"), 0o755); err != nil {
		return "", err
	}
	if err := writeBitLockerKey(key); err != nil {
		return "", fmt.Errorf("the BitLocker recovery key of drive C: could not be saved, so nothing was changed: %w", err)
	}

	emit(ProgressEvent{Step: StepInstallerCheckingYourPC, PhaseID: observedStepID(StepInstallerCheckingYourPC),
		Message: fmt.Sprintf("Making a new drive of %d GB for Linux from free space on drive C:…", sizeGiB), Percent: 1})
	part, err := createDataPartition(sizeGiB)
	if err != nil {
		return "", err
	}
	letter := strings.ToUpper(part.Letter)
	if len(letter) != 1 || letter[0] < 'A' || letter[0] > 'Z' || letter == "C" {
		return "", fmt.Errorf("the new drive for Linux has no valid drive letter")
	}
	if err := keepVolumeUnencrypted(letter); err != nil {
		return "", err
	}

	if err := prepareInstallState(letter); err != nil {
		return "", err
	}
	// An install attempt on the new volume makes it the one installation
	// root, before its configuration copy could make two roots ambiguous.
	writeState(StateStaged, StepInstallerCheckingYourPC, "")
	if err := copyStagedInstallFiles(cRoot, wootcDir(), hasInstallAttempt(wootcDir())); err != nil {
		return "", err
	}
	if err := writeBitLockerKey(key); err != nil {
		return "", fmt.Errorf("the BitLocker recovery key of drive C: could not be saved on the new drive: %w", err)
	}
	moved := cfg
	moved.StorageDrive, moved.newVolume = letter, false
	if err := checkInstallSpace(ctx, moved); err != nil {
		return "", err
	}
	return letter, nil
}

// keepVolumeUnencrypted turns Device Encryption off on the new volume and
// waits until two readings in a row say it is clear (setup-wootc.ps1, #34).
// It never touches C:.
func keepVolumeUnencrypted(letter string) error {
	if len(letter) != 1 || letter[0] < 'A' || letter[0] > 'Z' || letter == "C" {
		return fmt.Errorf("invalid drive for Linux")
	}
	out, err := runPowerShellOutput(strings.ReplaceAll(`$ErrorActionPreference = 'Stop'
$root = '@@:'
$deadline = (Get-Date).AddMinutes(30)
$clean = 0
while ((Get-Date) -lt $deadline) {
    $v = Get-BitLockerVolume -MountPoint $root -ErrorAction SilentlyContinue
    if ((-not $v) -or ([string]$v.ProtectionStatus -eq 'Off' -and [string]$v.VolumeStatus -eq 'FullyDecrypted')) {
        $clean++
        if ($clean -ge 2) { 'volume=clear'; exit 0 }
    } else {
        $clean = 0
        try { Disable-BitLocker -MountPoint $root -ErrorAction SilentlyContinue | Out-Null } catch {}
    }
    Start-Sleep -Seconds 10
}
throw 'still encrypted'`, "@@", letter))
	if err != nil || lastNonEmptyLine(out) != "volume=clear" {
		return fmt.Errorf("the new drive %s: for Linux did not stay unencrypted, so Linux was not installed on it. Give the space back from the Manage screen, then try again", letter)
	}
	return nil
}

// copyStagedInstallFiles copies the regular files of C:\wootc\install to the
// new volume: the boot files are checked against their signed manifest
// before use, as on C:. The configuration files follow only when the new
// volume already holds an install attempt (configured).
func copyStagedInstallFiles(from, to string, configured bool) error {
	entries, err := os.ReadDir(filepath.Join(from, "install"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(filepath.Join(to, "install"), 0o755); err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || entry.Name() == "bitlocker-key.txt" {
			continue
		}
		if err := copyStagedFile(filepath.Join(from, "install", entry.Name()), filepath.Join(to, "install", entry.Name())); err != nil {
			return err
		}
	}
	if !configured {
		return nil
	}
	for _, name := range newVolumeConfigurationFiles {
		source := filepath.Join(from, name)
		if st, err := os.Lstat(source); err != nil || !st.Mode().IsRegular() {
			continue
		}
		if err := copyStagedFile(source, filepath.Join(to, name)); err != nil {
			return err
		}
	}
	return nil
}

func copyStagedFile(from, to string) error {
	if err := inspectStateObject(from, false); err != nil {
		return fmt.Errorf("unsafe staged file %s: %w", from, err)
	}
	source, err := os.Open(from)
	if err != nil {
		return err
	}
	defer source.Close()
	target, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(target, source); err != nil {
		_ = target.Close()
		return err
	}
	return target.Close()
}
