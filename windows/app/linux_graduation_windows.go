//go:build windows

package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// readLinuxGraduationRecord reads linux-graduation.json from the first of the
// given storage drives that has one. Linux writes it, so it is read as data:
// a bounded regular file, never a link.
func readLinuxGraduationRecord(drives []string) ([]byte, error) {
	var firstErr error
	for _, d := range drives {
		data, err := readBoundedRecord(filepath.Join(storageWootcDir(d), "install", linuxGraduationRecordName), 4096)
		if err == nil {
			return data, nil
		}
		if !os.IsNotExist(err) && firstErr == nil {
			firstErr = err
		}
	}
	if firstErr != nil {
		return nil, firstErr
	}
	return nil, os.ErrNotExist
}

// linuxGraduationArmed reports whether this PC ever armed the move. The
// marker carries the room receipt, so a marker of another room is an error.
func linuxGraduationArmed(room LinuxRoomReceipt) (bool, error) {
	path, err := linuxRoomReceiptPath(false)
	if err != nil {
		return false, err
	}
	if _, err := os.Lstat(path + linuxGraduationArmedMark); os.IsNotExist(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return true, verifyLinuxRoomMarker(room, linuxGraduationArmedMark)
}

// checkLinuxRoomGiveBack runs before uninstall records the choice to give the
// room back. A removal that was already recorded passed this check then.
func checkLinuxRoomGiveBack(room LinuxRoomReceipt, drives []string, removeLinux bool) error {
	path, err := linuxRoomReceiptPath(false)
	if err != nil {
		return err
	}
	for _, suffix := range []string{".removal", ".deleted", ".complete"} {
		if _, err := os.Lstat(path + suffix); err == nil {
			return nil
		}
	}
	armed, err := linuxGraduationArmed(room)
	if err != nil {
		return fmt.Errorf("the record of the move of Linux is unsafe, so the space was not given back: %w", err)
	}
	record, readErr := readLinuxGraduationRecord(drives)
	// Uninstall deletes the record with \wootc\install before it removes the
	// room, so keep the fact that Linux ran from it first: the native root
	// may have grown, and the removal must accept that.
	if readErr == nil && recordShowsGraduated(room, record) {
		if err := noteLinuxRoomGraduated(room); err != nil {
			return fmt.Errorf("could not record that Linux runs from the space, so the space was not given back: %w", err)
		}
	}
	return linuxRoomGiveBackCheck(room, record, readErr, armed, removeLinux)
}

// noteLinuxRoomGraduated writes the ".graduated" marker once.
func noteLinuxRoomGraduated(room LinuxRoomReceipt) error {
	path, err := linuxRoomReceiptPath(false)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(path + linuxGraduatedMark); err == nil {
		return verifyLinuxRoomMarker(room, linuxGraduatedMark)
	} else if !os.IsNotExist(err) {
		return err
	}
	return persistNewLinuxRoomReceipt(path+linuxGraduatedMark, room)
}

// linuxRoomGrowthAllowed: only a room recorded as graduated may have a
// root larger than its receipt. Any doubt keeps the exact check.
func linuxRoomGrowthAllowed(room LinuxRoomReceipt) bool {
	path, err := linuxRoomReceiptPath(false)
	if err != nil {
		return false
	}
	return verifyLinuxRoomMarker(room, linuxGraduatedMark) == nil && path != ""
}

// linuxRunsFromRoom is for the uninstall facts shown to the person.
func linuxRunsFromRoom(room LinuxRoomReceipt) bool {
	record, err := readLinuxGraduationRecord([]string{"", "C"})
	if err != nil || !recordShowsGraduated(room, record) {
		return false
	}
	_ = noteLinuxRoomGraduated(room) // best effort; uninstall writes it too
	return true
}

// armLinuxGraduation is `wootc.exe graduate`: it arms the one-time move of
// Linux from root.disk into the room (media-writer#35, stage 3). It changes
// no partition: Linux makes the copy on the next boot, and refuses there too
// if anything does not match.
func armLinuxGraduation() error {
	release, err := acquireNativeInstallLease(wootcDir())
	if err != nil {
		return err
	}
	defer release()
	path, err := linuxRoomReceiptPath(false)
	if err != nil {
		return fmt.Errorf("no space is set aside for Linux on this PC: %w", err)
	}
	for _, suffix := range []string{".pending", ".removal", ".deleted", ".complete"} {
		if _, err := os.Lstat(path + suffix); err == nil {
			return fmt.Errorf("the space set aside for Linux is being created or given back; Linux cannot move into it now")
		}
	}
	room, err := readLinuxRoomReceiptFile(path)
	if err != nil {
		return fmt.Errorf("the record of the space set aside for Linux cannot be used: %w", err)
	}
	boot, root, err := assessLinuxRoom(room)
	if err != nil {
		return err
	}
	if !boot || !root {
		return fmt.Errorf("the space set aside for Linux is not complete on this PC")
	}
	if record, err := readLinuxGraduationRecord([]string{""}); err == nil {
		if r, err := decodeLinuxGraduationRecord(record); err == nil && r.State == "graduated" {
			return fmt.Errorf("Linux already runs from the space set aside for it")
		}
	}
	arg, err := linuxGraduationArgument(room)
	if err != nil {
		return err
	}
	env, err := grubEnvBlock([][2]string{{"wootc_graduate", arg}})
	if err != nil {
		return err
	}
	esp, err := findESP()
	if err != nil {
		return err
	}
	defer releaseESPLetter()
	if err := espMenuCanGraduate(esp); err != nil {
		return err
	}
	if armed, err := linuxGraduationArmed(room); err != nil {
		return err
	} else if !armed {
		if err := persistNewLinuxRoomReceipt(path+linuxGraduationArmedMark, room); err != nil {
			return fmt.Errorf("could not record the move of Linux before arming it: %w", err)
		}
	}
	if err := writeESPFileAtomic(filepath.Join(esp, "EFI", "wootc", "grubenv"), env); err != nil {
		return fmt.Errorf("could not arm the move of Linux: %w", err)
	}
	return armOneShotFromPersistedGUID()
}

// espMenuCanGraduate checks every wootc menu on the ESP: an older menu
// without the hook would boot Phase 2 without the move, and the arming would
// look done. Phase 2 rewrites the menu on its next boot (wootc-esp-sync).
func espMenuCanGraduate(esp string) error {
	cfgs, _ := filepath.Glob(filepath.Join(esp, "EFI", "*", "grub.cfg"))
	ours := 0
	for _, cfg := range cfgs {
		data, err := readBoundedFile(cfg, 256*1024)
		if err != nil || data == nil {
			continue
		}
		if !strings.Contains(string(data), wootcGrubOwnership) {
			continue
		}
		ours++
		if !grubConfigCanGraduate(string(data)) {
			return fmt.Errorf("the boot menu at %s cannot move Linux yet. Start Linux once, then try again", cfg)
		}
	}
	if ours == 0 {
		return fmt.Errorf("no %s boot menu was found on the EFI system partition", productName())
	}
	return nil
}

// writeESPFileAtomic writes beside the target and renames over it, so GRUB
// never reads a half-written environment block.
func writeESPFileAtomic(path string, data []byte) error {
	if st, err := os.Lstat(path); err == nil && !st.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	tmp := path + ".new"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	written, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(written, data) {
		return fmt.Errorf("%s does not hold what was written", path)
	}
	return nil
}
