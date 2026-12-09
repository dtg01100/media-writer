package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

// "Replace Windows", stage 1 of tuna-os/media-writer#35 (keep, then reclaim).
//
// When the person chooses to replace Windows, the install shrinks C: while
// Windows runs and leaves two EMPTY, UNFORMATTED partitions after it, on the
// Windows disk, for the later move off root.disk (stage 3) to copy into:
//
//   - a /boot partition of exactly linuxRoomBootBytes (2 GiB), and
//   - a root partition of exactly InstallConfig.DiskSizeGB GiB, the size of
//     root.disk, so stage 3 can copy root.disk's root block for block.
//
// Both carry the GPT type "Linux filesystem" (linuxRoomPartitionType) and no
// drive letter. root.disk still goes on the storage drive as before (stage 2
// does not change), Windows stays, and nothing is deleted.
//
// Where the partitions are recorded (stage 3 reads this):
//
//   - The authority is the LinuxRoomReceipt in the protected ProgramData
//     receipt directory (partitionReceiptDirectory, file linuxRoomReceiptName),
//     beside the data-partition receipt. Only this file authorizes removal.
//   - A copy of the same JSON goes to <storage>\wootc\install\linux-room.json
//     (linuxRoomHandoffName). Phase 2 Linux mounts the storage volume, so
//     stage 3 reads bootPartitionGuid and rootPartitionGuid from there. These
//     are GPT unique partition GUIDs, the Linux PARTUUIDs
//     (/dev/disk/by-partuuid/<guid>).
//
// The way back is uninstall with "give the space back to Windows": it deletes
// the two partitions (each bound to its receipt GUID, GPT type and size) and
// extends C: again (removeLinuxRoomAndExtendC). Once stage 3 has moved Linux
// into the partitions (linux_graduation.go), uninstall refuses that removal
// unless the person also chooses to remove Linux.
const (
	linuxRoomReceiptName = "linux-room.json"
	linuxRoomHandoffName = "linux-room.json"
	// linuxRoomPartitionType is the GPT "Linux filesystem data" type GUID.
	linuxRoomPartitionType = "0fc63daf-8483-4772-8e79-3d69d8477de4"
	// linuxRoomBootBytes is 2 GiB because stage 3 copies the /boot of
	// root.disk block for block, and the pinned fisherman submodule creates a
	// 2 GiB /boot for LayoutGRUB2 (fisherman/fisherman/internal/disk/layout.go,
	// RoleBoot): a 1 GiB room refused with "the source does not fit" (E2E run
	// 47524509890, yellowfin). The room is made before root.disk exists, so
	// the size cannot be measured here; stage 3 still refuses a /boot that
	// does not fit before it writes anything.
	linuxRoomBootBytes = uint64(2) << 30
	// linuxRoomSlackBytes is shrunk from C: beyond the two partitions so their
	// 1 MiB alignment always fits after the new end of C:.
	linuxRoomSlackBytes = uint64(16) << 20
	// linuxRoomWindowsHeadroomGiB stays free on C: after the shrink, so
	// Windows keeps working (the shell's WindowsHeadroomGb).
	linuxRoomWindowsHeadroomGiB = 15
)

// LinuxRoomReceipt is the ownership record of the two partitions that
// "Replace Windows" creates. It is immutable once written: removal progress is
// recorded in separate marker files that must carry the identical receipt.
type LinuxRoomReceipt struct {
	SchemaVersion          int    `json:"schemaVersion"`
	DiskGUID               string `json:"diskGuid"`
	SourceCPartitionGUID   string `json:"sourceCPartitionGuid"`
	SourceCSizeBeforeBytes uint64 `json:"sourceCSizeBeforeBytes"`
	BootPartitionGUID      string `json:"bootPartitionGuid"`
	BootSizeBytes          uint64 `json:"bootSizeBytes"`
	RootPartitionGUID      string `json:"rootPartitionGuid"`
	RootSizeBytes          uint64 `json:"rootSizeBytes"`
	PartitionType          string `json:"partitionType"`
	CreatedAt              string `json:"createdAt"`
}

func (r LinuxRoomReceipt) validate() error {
	if r.SchemaVersion != 1 {
		return fmt.Errorf("invalid Linux room receipt schema")
	}
	for _, guid := range []string{r.DiskGUID, r.SourceCPartitionGUID, r.BootPartitionGUID, r.RootPartitionGUID} {
		if !partitionReceiptGUID.MatchString(guid) || guid == "00000000-0000-0000-0000-000000000000" {
			return fmt.Errorf("invalid stable GPT identity in Linux room receipt")
		}
	}
	if r.BootPartitionGUID == r.RootPartitionGUID || r.BootPartitionGUID == r.SourceCPartitionGUID || r.RootPartitionGUID == r.SourceCPartitionGUID {
		return fmt.Errorf("Linux room receipt does not name two dedicated partitions beside Windows")
	}
	if r.PartitionType != linuxRoomPartitionType {
		return fmt.Errorf("Linux room receipt does not name the Linux filesystem partition type")
	}
	if r.BootSizeBytes != linuxRoomBootBytes || r.RootSizeBytes < 20*(uint64(1)<<30) || r.RootSizeBytes%(uint64(1)<<30) != 0 {
		return fmt.Errorf("Linux room receipt has invalid partition sizes")
	}
	if r.SourceCSizeBeforeBytes <= r.BootSizeBytes+r.RootSizeBytes {
		return fmt.Errorf("Linux room receipt has an invalid Windows size")
	}
	if _, err := time.Parse(time.RFC3339Nano, r.CreatedAt); err != nil {
		return fmt.Errorf("invalid Linux room creation timestamp")
	}
	return nil
}

// roomGiB is the space the room took from Windows, in GiB, for display.
func (r LinuxRoomReceipt) roomGiB() float64 {
	return float64(r.BootSizeBytes+r.RootSizeBytes) / float64(uint64(1)<<30)
}

func decodeLinuxRoomReceipt(data []byte) (LinuxRoomReceipt, error) {
	var receipt LinuxRoomReceipt
	if len(data) > 4096 {
		return receipt, fmt.Errorf("Linux room receipt too large")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&receipt); err != nil {
		return receipt, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return receipt, fmt.Errorf("Linux room receipt has trailing JSON")
	}
	return receipt, receipt.validate()
}

// persistNewLinuxRoomReceipt writes a receipt or marker once. An existing
// file is never replaced, and a symbolic link is never followed.
func persistNewLinuxRoomReceipt(path string, receipt LinuxRoomReceipt) error {
	if err := receipt.validate(); err != nil {
		return err
	}
	data, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("retain Linux room receipt without replacing prior ownership: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func linuxRoomReceiptPowerShell(receipt LinuxRoomReceipt) (string, error) {
	if err := receipt.validate(); err != nil {
		return "", err
	}
	data, err := json.Marshal(receipt)
	if err != nil {
		return "", err
	}
	encoded := base64.StdEncoding.EncodeToString(data)
	return "$receipt = [Text.Encoding]::UTF8.GetString([Convert]::FromBase64String('" + encoded + "')) | ConvertFrom-Json\n", nil
}

// finalizeLinuxRoomRemoval records completion and then clears the receipt and
// its markers. Completion stays the last file removed, so an interrupted
// cleanup can be retried without a second deletion.
func finalizeLinuxRoomRemoval(path string, receipt LinuxRoomReceipt, read func(string) (LinuxRoomReceipt, error), remove func(string) error) error {
	complete, err := read(path + ".complete")
	if err != nil {
		if !os.IsNotExist(err) {
			return err
		}
		deleted, err := read(path + ".deleted")
		if err != nil {
			return err
		}
		if deleted != receipt {
			return fmt.Errorf("Linux room deletion receipt does not match completed identity")
		}
		if err := persistNewLinuxRoomReceipt(path+".complete", receipt); err != nil {
			return err
		}
	} else if complete != receipt {
		return fmt.Errorf("Linux room completion receipt does not match creation identity")
	}
	for _, suffix := range []string{".removal", ".deleted", ".pending", linuxGraduationArmedMark, linuxGraduatedMark, ""} {
		if err := remove(path + suffix); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return remove(path + ".complete")
}

// linuxRoomBytes is what "Replace Windows" takes from C:.
func linuxRoomBytes(diskSizeGB int) uint64 {
	return linuxRoomBootBytes + uint64(diskSizeGB)*(uint64(1)<<30) + linuxRoomSlackBytes
}

// checkLinuxRoomWith is the pure space decision for "Replace Windows". freeC
// is the free space on C: now; alsoOnC is what the same install also puts on
// C: (root.disk and the install's working space when C: is the storage
// drive, otherwise 0). The message is for a person, so it names no
// partitions.
func checkLinuxRoomWith(diskSizeGB int, freeC, alsoOnC uint64) error {
	const gib = uint64(1) << 30
	if diskSizeGB < 20 {
		return fmt.Errorf("choose a Linux disk of at least 20 GB")
	}
	room := linuxRoomBytes(diskSizeGB)
	headroom := uint64(linuxRoomWindowsHeadroomGiB) * gib
	if freeC >= room+alsoOnC+headroom {
		return nil
	}
	roomGB := int((room + gib - 1) / gib)
	message := fmt.Sprintf("Drive C: does not have enough free space to replace Windows later. "+
		"The app must set aside %d GB on drive C: for Linux", roomGB)
	if alsoOnC > 0 {
		message += fmt.Sprintf(", and the Linux disk and its working space need %d GB more on drive C:", int((alsoOnC+gib-1)/gib))
	}
	message += fmt.Sprintf(". Windows also keeps %d GB free. Drive C: has %d GB free. "+
		"Choose a smaller Linux disk or free up space on drive C:, then try again.", linuxRoomWindowsHeadroomGiB, int(freeC/gib))
	return fmt.Errorf("%s", message)
}

// linuxRoomAlreadySetAside is the refusal when an earlier install left a
// receipt or an unfinished attempt. Uninstall gives the space back.
func linuxRoomAlreadySetAside() error {
	return fmt.Errorf("an earlier install already set aside space for Linux on this PC. " +
		"To start again, uninstall first and choose to give the space back to Windows")
}

// linuxRoomRecordedFn reports any existing Linux room record; tests swap it.
var linuxRoomRecordedFn = linuxRoomRecorded

// checkLinuxRoom is the engine's "Replace Windows" gate, run with the other
// install checks before anything is written. It refuses a second room while
// an earlier one is recorded, and a room that drive C: cannot hold beside
// what the same install also puts on C:. Where free space cannot be read (the
// dev build) it checks only the record; the creation step still refuses a
// shrink that Windows cannot make.
func checkLinuxRoom(ctx context.Context, cfg InstallConfig) error {
	recorded, err := linuxRoomRecordedFn()
	if err != nil {
		return fmt.Errorf("the record of space set aside for Linux could not be read: %w", err)
	}
	if recorded {
		return linuxRoomAlreadySetAside()
	}
	free, ok := storageFreeBytesFn("C")
	if !ok {
		return nil
	}
	const gib = uint64(1) << 30
	var alsoOnC uint64
	drive := strings.ToUpper(strings.TrimSuffix(strings.TrimSpace(cfg.StorageDrive), ":"))
	if drive == "" || drive == "C" {
		space := installSpaceAt(ctx, storageWootcDir("C"), cfg.ImageRef)
		alsoOnC = uint64(cfg.DiskSizeGB)*gib + uint64(space.ReserveGiB)*gib
	}
	return checkLinuxRoomWith(cfg.DiskSizeGB, free, alsoOnC)
}
