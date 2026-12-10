package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// "Replace Windows", stage 3 of tuna-os/media-writer#35: Linux moves out of
// root.disk into the two partitions of stage 1 (linux_room.go).
//
// The move itself runs in the Phase 2 initramfs (payload/graduate). The
// Windows side only:
//
//   - arms it: `wootc.exe graduate` writes wootc_graduate=<boot>,<root> into
//     the GRUB environment block EFI\wootc\grubenv and arms the usual one-time
//     boot of the wootc entry. GRUB clears the variable before the kernel
//     starts, so the move is attempted once per arming;
//   - guards the way back: once the record says "graduated", uninstall does
//     not delete the partitions, because they now hold the person's Linux,
//     unless the person also chooses to remove Linux.
//
// The record is written by Linux beside the copy of the room receipt:
// <storage>\wootc\install\linux-graduation.json (payload/graduate/record.go
// owns the fields). Arming also leaves a ".graduation" marker beside the
// ProgramData room receipt, so a missing record after an arming refuses
// instead of passing as "never moved".
const (
	linuxGraduationRecordName = "linux-graduation.json"
	linuxGraduationLogName    = "linux-graduation.log"
	linuxGraduationArmedMark  = ".graduation"
	// linuxGraduatedMark beside the ProgramData room receipt records that
	// Windows saw the room hold a graduated system. From then on the native
	// root may have grown (bootc-generic-growpart, run 47532598187), so the
	// room checks accept a larger root (Get-WootcLinuxRoomLocation
	// -AllowGrowth). Windows writes it before uninstall deletes the record.
	linuxGraduatedMark = ".graduated"
	// grubGraduationHook is in every wootc grub.cfg that can run the move
	// (payload/migration/wootc-esp-sync, payload/deployer/deploy.sh).
	grubGraduationHook = "load_env -f /EFI/wootc/grubenv wootc_graduate"
	grubEnvSize        = 1024
)

// LinuxGraduationRecord mirrors payload/graduate graduationRecord.
type LinuxGraduationRecord struct {
	SchemaVersion     int    `json:"schemaVersion"`
	State             string `json:"state"`
	BootPartitionGUID string `json:"bootPartitionGuid"`
	RootPartitionGUID string `json:"rootPartitionGuid"`
	Filesystem        string `json:"filesystem"`
	BootFilesystem    string `json:"bootFilesystem,omitempty"`
	SourceBootUUID    string `json:"sourceBootUuid"`
	SourceRootUUID    string `json:"sourceRootUuid"`
	NativeBootUUID    string `json:"nativeBootUuid"`
	NativeRootUUID    string `json:"nativeRootUuid"`
	Reason            string `json:"reason,omitempty"`
}

func decodeLinuxGraduationRecord(data []byte) (LinuxGraduationRecord, error) {
	var r LinuxGraduationRecord
	if len(data) > 4096 {
		return r, fmt.Errorf("the record of the move to the Linux partitions is too large")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return r, err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return r, fmt.Errorf("the record of the move to the Linux partitions has trailing data")
	}
	if r.SchemaVersion != 1 || !partitionReceiptGUID.MatchString(r.BootPartitionGUID) || !partitionReceiptGUID.MatchString(r.RootPartitionGUID) {
		return r, fmt.Errorf("the record of the move to the Linux partitions has an invalid identity")
	}
	switch r.State {
	case "copying", "failed", "graduated", "refused":
	default:
		return r, fmt.Errorf("the record of the move to the Linux partitions has an unknown state")
	}
	return r, nil
}

// ErrLinuxInRoom marks the refusal when the partitions hold the person's
// Linux; `wootc.exe uninstall` exits with exitLinuxInRoom for it.
var ErrLinuxInRoom = errors.New("Linux now runs from the space set aside for it, so nothing was removed: " +
	"uninstalling would stop Linux from starting. To delete Linux and give the space back to drive C:, choose to remove Linux as well")

const exitLinuxInRoom = 3

func errLinuxInRoom() error { return ErrLinuxInRoom }

// linuxRoomGiveBackCheck decides whether uninstall may delete the partitions
// of the room. record/readErr are the read of linux-graduation.json; armed
// tells whether this PC ever armed the move. removeLinux is the person's
// explicit choice to delete Linux with the space.
func linuxRoomGiveBackCheck(room LinuxRoomReceipt, record []byte, readErr error, armed, removeLinux bool) error {
	if removeLinux {
		return nil
	}
	if readErr != nil {
		if os.IsNotExist(readErr) && !armed {
			return nil
		}
		if os.IsNotExist(readErr) {
			return fmt.Errorf("the move of Linux to the space set aside for it was started, but its result cannot be found. " +
				"The space was not given back. To delete Linux and give the space back to drive C:, choose to remove Linux as well")
		}
		return fmt.Errorf("the record of the move of Linux could not be read, so the space was not given back: %w", readErr)
	}
	r, err := decodeLinuxGraduationRecord(record)
	if err != nil {
		return fmt.Errorf("the record of the move of Linux is not valid, so the space was not given back: %w", err)
	}
	if r.BootPartitionGUID != room.BootPartitionGUID || r.RootPartitionGUID != room.RootPartitionGUID {
		return fmt.Errorf("the record of the move of Linux names other partitions, so the space was not given back")
	}
	if r.State == "graduated" {
		return errLinuxInRoom()
	}
	return nil // "copying", "failed" or "refused": the partitions hold no usable system
}

// linuxGraduationArgument is the value of wootc.graduate= for a room.
func linuxGraduationArgument(room LinuxRoomReceipt) (string, error) {
	if err := room.validate(); err != nil {
		return "", err
	}
	return room.BootPartitionGUID + "," + room.RootPartitionGUID, nil
}

// grubEnvBlock is a GRUB environment block (grub-editenv format): a fixed
// header, name=value lines, padded with '#' to exactly 1024 bytes. GRUB's
// save_env rewrites the file in place, so its size must never change.
func grubEnvBlock(vars [][2]string) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString("# GRUB Environment Block\n")
	for _, kv := range vars {
		if kv[0] == "" || strings.ContainsAny(kv[0], "=\n\\") || strings.ContainsAny(kv[1], "\n\\") {
			return nil, fmt.Errorf("invalid GRUB environment entry %q", kv[0])
		}
		b.WriteString(kv[0] + "=" + kv[1] + "\n")
	}
	if b.Len() > grubEnvSize {
		return nil, fmt.Errorf("GRUB environment block overflows")
	}
	b.Write(bytes.Repeat([]byte("#"), grubEnvSize-b.Len()))
	return b.Bytes(), nil
}

// grubConfigCanGraduate reports whether a wootc grub.cfg carries the hook
// that turns the armed variable into wootc.graduate=.
func grubConfigCanGraduate(cfg string) bool {
	return strings.Contains(cfg, wootcGrubOwnership) && strings.Contains(cfg, grubGraduationHook) &&
		strings.Contains(cfg, "${wootc_graduate_args}")
}

// guardLinuxInRoom runs before any uninstall changes anything. Once Linux
// runs from the room, a plain uninstall is a trap as well as the give-back:
// it removes the boot entry and EFI\wootc, which start that Linux, and it
// leaves the partitions full. Deleting that Linux only happens when giving
// the space back (-remove-partition with -remove-linux), so every other
// uninstall refuses (ErrLinuxInRoom, exit 3) while Linux runs from the
// room. readRoom reads the ProgramData room receipt; check is
// checkLinuxRoomGiveBack for it.
func guardLinuxInRoom(readRoom func() (LinuxRoomReceipt, error), check func(LinuxRoomReceipt) error, opts UninstallOptions) error {
	if opts.RemovePartition && opts.RemoveLinux {
		return nil
	}
	room, err := readRoom()
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("the record of the space set aside for Linux is unsafe, so nothing was removed: %w", err)
	}
	return check(room)
}

// recordShowsGraduated reports whether linux-graduation.json says the room's
// own partitions hold a graduated system.
func recordShowsGraduated(room LinuxRoomReceipt, record []byte) bool {
	r, err := decodeLinuxGraduationRecord(record)
	return err == nil && r.State == "graduated" &&
		r.BootPartitionGUID == room.BootPartitionGUID && r.RootPartitionGUID == room.RootPartitionGUID
}

// linuxRoomLocationCall and linuxRoomRemovalCall are the PowerShell calls of
// the room checks. The size may grow only for a graduated room.
func linuxRoomLocationCall(allowGrowth bool) string {
	call := "$location = Get-WootcLinuxRoomLocation -Receipt $receipt"
	if allowGrowth {
		call += " -AllowGrowth"
	}
	return call
}

func linuxRoomRemovalCall(deferExtension, allowGrowth bool) string {
	call := "Remove-WootcLinuxRoom -Receipt $receipt -ExplicitRemoval -AllowAbsent"
	if deferExtension {
		call += " -DeferExtension"
	}
	if allowGrowth {
		call += " -AllowGrowth"
	}
	return call
}

// espMenuCanGraduate checks the wootc menus on the ESP: an older menu
// without the hook would boot Phase 2 without the move, and the arming would
// look done. Phase 2 rewrites the menu on its next boot (wootc-esp-sync).
//
// Only the menus wootc claims in its ownership manifest decide. The installer
// also leaves its deployer menu in EFI\redhat, which the deployer neither
// claims nor rewrites on a classic install (it writes EFI\{<vendor>,fedora,
// wootc}); no boot reads it, and it refused every graduation (E2E
// 48453878595). Every menu GRUB can boot from is claimed, the vendor's own
// included. With no claimed menu (an install older than the manifest), every
// wootc menu decides, as before.
func espMenuCanGraduate(esp string) error {
	owned, err := readESPOwnership(esp)
	if err != nil {
		return fmt.Errorf("could not read the ESP ownership manifest: %w", err)
	}
	cfgs, _ := filepath.Glob(filepath.Join(esp, "EFI", "*", "grub.cfg"))
	type menu struct {
		path, data string
		claimed    bool
	}
	var menus []menu
	anyClaimed := false
	for _, cfg := range cfgs {
		data, err := readBoundedFile(cfg, 256*1024)
		if err != nil || data == nil || !strings.Contains(string(data), wootcGrubOwnership) {
			continue
		}
		rel, err := filepath.Rel(esp, cfg)
		if err != nil {
			continue
		}
		m := menu{path: cfg, data: string(data), claimed: owned[normalizeESPPath(rel)]}
		anyClaimed = anyClaimed || m.claimed
		menus = append(menus, m)
	}
	if len(menus) == 0 {
		return fmt.Errorf("no %s boot menu was found on the EFI system partition", productName())
	}
	for _, m := range menus {
		if anyClaimed && !m.claimed {
			continue
		}
		if !grubConfigCanGraduate(m.data) {
			return fmt.Errorf("the boot menu at %s cannot move Linux yet. Start Linux once, then try again", m.path)
		}
	}
	return nil
}
