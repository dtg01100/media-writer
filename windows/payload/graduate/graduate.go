package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Stage 3 of "Replace Windows" (media-writer#35): move the Phase 2 system
// out of root.disk into the two partitions that the Windows app set aside
// (stage 1, linux-room.json).
//
// This runs in the Phase 2 initramfs, after wootc-attach.service attached
// root.disk and before sysroot.mount. Nothing has mounted the filesystems of
// root.disk yet, so a block copy of them is consistent. The steps:
//
//  1. Refuse before any write unless each target partition is proven: its
//     PARTUUID is the one on the kernel command line AND in linux-room.json,
//     its GPT entry has the Linux type, the recorded size and a place after
//     C: on the disk the receipt names, the source fits, and it holds no
//     signature (or only our own earlier, recorded, partial copy).
//  2. Record "copying", then copy /boot and root block for block and compare
//     every byte read back from the partitions.
//  3. Point the copied fstab and boot entries at the new UUIDs.
//  4. Give each copy its own filesystem UUID. The root UUID is the last
//     change: until then no copy can be taken for the native root.
//  5. Record "graduated". wootc-esp-sync then writes the native boot entry.
//
// root.disk, Windows and the Phase 2 boot entry do not change, so the way
// back stays. A failure after step 2 began makes the partitions
// unrecognisable again and records "failed". A power loss leaves "copying";
// the next Phase 2 boot runs this program again, which makes the partial
// copy unrecognisable before sysroot.mount can see a second root with the
// same UUID.

type tools interface {
	// CanSetUUID says before any write whether SetUUID has its tool.
	CanSetUUID(fsType string) error
	SetUUID(fsType, dev, uuid string) error
	Mount(dev, fsType, dir string) error
	Unmount(dir string) error
	Settle()
	Retrigger(dev string)
	// SignatureType is the low-level blkid probe, "" when none or no blkid.
	SignatureType(dev string) string
}

type env struct {
	Cmdline    string
	HostDir    string // the Windows volume, mounted by wootc-attach-loop.sh
	LoopDevice string // the root.disk loop device, e.g. /dev/loop0
	SysBlock   string // /sys/class/block
	DevDir     string // /dev
	ByPartUUID string // /dev/disk/by-partuuid
	ByUUID     string // /dev/disk/by-uuid
	WorkDir    string // mount points for the fix-ups
	Tools      tools
	Log        func(string)
	// Write writes a file under \wootc\install atomically, with a Windows
	// security descriptor the Windows app trusts (ntfs_write.go).
	Write func(path string, data []byte) error
}

type device struct {
	Name     string
	Path     string
	PartUUID string
	Sig      fsSignature
	Size     uint64
}

// refusal is a reason not to write anything. It is logged and nothing else
// changes.
type refusal struct{ msg string }

func (r refusal) Error() string { return r.msg }

func refuse(format string, a ...any) error { return refusal{fmt.Sprintf(format, a...)} }

func (e *env) logf(format string, a ...any) { e.Log(fmt.Sprintf(format, a...)) }

func cmdlineArgs(cmdline string) map[string]string {
	args := map[string]string{}
	for _, tok := range strings.Fields(cmdline) {
		k, v, _ := strings.Cut(tok, "=")
		if _, seen := args[k]; !seen {
			args[k] = v
		}
	}
	return args
}

// installDir is <host>/wootc/install, derived from loop=/wootc/disks/root.disk.
func (e *env) installDir() (string, error) {
	loop := cmdlineArgs(e.Cmdline)["loop"]
	base, _, ok := strings.Cut(loop, "/disks/")
	if !ok || !strings.HasPrefix(base, "/") || strings.Contains(base, "..") {
		return "", fmt.Errorf("loop=%q does not name a root.disk under a disks folder", loop)
	}
	return filepath.Join(e.HostDir, base, "install"), nil
}

func parseGraduateArg(v string) (boot, root string, err error) {
	boot, root, ok := strings.Cut(strings.ToLower(v), ",")
	if !ok || !validGUID(boot) || !validGUID(root) || boot == root {
		return "", "", refuse("wootc.graduate=%q does not name two partition GUIDs", v)
	}
	return boot, root, nil
}

func rootUUIDFromCmdline(cmdline string) string {
	spec := strings.ToLower(cmdlineArgs(cmdline)["root"])
	if !strings.HasPrefix(spec, "uuid=") {
		return ""
	}
	return strings.TrimPrefix(spec, "uuid=")
}

// run is the service entry point. With wootc.graduate= it graduates; without
// it, it only finishes an interrupted earlier run.
func (e *env) run() error {
	dir, err := e.installDir()
	if err != nil {
		return err
	}
	arg, armed := cmdlineArgs(e.Cmdline)["wootc.graduate"]
	if !armed {
		return e.recoverInterrupted(dir)
	}
	err = e.graduate(dir, arg)
	var r refusal
	if errors.As(err, &r) {
		e.recordRefusal(dir, r)
	}
	return err
}

// recordRefusal leaves the reason in the record, so Windows and the person
// can read why nothing happened. It never replaces a record of a copy: an
// interrupted copy is cleared first (it may carry the UUID of the Phase 2
// root), and a graduated or unreadable record stays as it is.
func (e *env) recordRefusal(dir string, r refusal) {
	recordPath := filepath.Join(dir, graduationRecordName)
	rec, err := readRecord(recordPath)
	if err != nil {
		return
	}
	if rec != nil && rec.State == stateCopying {
		if err := e.recoverInterrupted(dir); err != nil {
			e.logf("could not clear the interrupted copy: %v", err)
		}
		return
	}
	if rec != nil && rec.State == stateGraduated {
		return
	}
	receipt, err := readRoomReceipt(filepath.Join(dir, roomReceiptName))
	if err != nil {
		return
	}
	out := graduationRecord{State: stateRefused, BootPartitionGUID: receipt.BootPartitionGUID,
		RootPartitionGUID: receipt.RootPartitionGUID, Reason: r.msg}
	if rec != nil && rec.State == stateFailed {
		// Keep the failed state and planned UUIDs of an earlier copy, so ours()
		// still recognises any leftover signature on a later retry.
		out = *rec
		out.Reason = r.msg
	}
	if err := writeRecord(e.Write, recordPath, out); err != nil {
		e.logf("could not record the refusal: %v", err)
	}
}

func (e *env) readSysfs(name, file string) (string, error) {
	b, err := os.ReadFile(filepath.Join(e.SysBlock, name, file))
	return strings.TrimSpace(string(b)), err
}

func (e *env) sysfsUint(name, file string) (uint64, error) {
	s, err := e.readSysfs(name, file)
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(s, 10, 64)
}

func (e *env) parentOf(name string) (string, error) {
	real, err := filepath.EvalSymlinks(filepath.Join(e.SysBlock, name))
	if err != nil {
		return "", err
	}
	return filepath.Base(filepath.Dir(real)), nil
}

func (e *env) sectorSize(disk string) uint64 {
	if v, err := e.sysfsUint(disk, "queue/logical_block_size"); err == nil && v != 0 {
		return v
	}
	return 512
}

func (e *env) readTable(disk string) (gptTable, error) {
	f, err := os.Open(filepath.Join(e.DevDir, disk))
	if err != nil {
		return gptTable{}, err
	}
	defer f.Close()
	return readGPT(f, e.sectorSize(disk))
}

func (e *env) openProbe(path string) (fsSignature, uint64, error) {
	f, err := os.Open(path)
	if err != nil {
		return fsSignature{}, 0, err
	}
	defer f.Close()
	size, err := deviceSize(f)
	return probeFS(f), size, err
}

// sources finds /boot and root inside root.disk: root by the root=UUID= of
// the command line, /boot as the one other Linux filesystem. Every loop
// partition is returned too, so the fix-ups can drop references to the
// ones that stay in root.disk (the ESP of root.disk).
func (e *env) sources(rootUUID string) (boot, root device, all []device, err error) {
	if rootUUID == "" {
		return boot, root, nil, refuse("the command line has no root=UUID=")
	}
	loop := filepath.Base(e.LoopDevice)
	dir, err := filepath.EvalSymlinks(filepath.Join(e.SysBlock, loop))
	if err != nil {
		return boot, root, nil, refuse("root.disk loop device %s is not in sysfs: %v", e.LoopDevice, err)
	}
	names, _ := os.ReadDir(dir)
	table, _ := e.readTable(loop) // PARTUUIDs only; a loop without a GPT has none
	for _, n := range names {
		if !strings.HasPrefix(n.Name(), loop+"p") {
			continue
		}
		num, err := e.sysfsUint(n.Name(), "partition")
		if err != nil {
			continue
		}
		d := device{Name: n.Name(), Path: filepath.Join(e.DevDir, n.Name())}
		if d.Sig, d.Size, err = e.openProbe(d.Path); err != nil {
			return boot, root, nil, refuse("cannot read %s: %v", d.Path, err)
		}
		for _, entry := range table.Entries {
			if uint64(entry.Number) == num {
				d.PartUUID = entry.Unique
			}
		}
		all = append(all, d)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Name < all[j].Name })
	var boots []device
	found := false
	for _, d := range all {
		switch {
		case d.Sig.UUID == rootUUID && copyable(d.Sig.Type):
			root, found = d, true
		case copyable(d.Sig.Type):
			boots = append(boots, d)
		}
	}
	if !found {
		return boot, root, nil, refuse("no partition of root.disk carries the root filesystem %s", rootUUID)
	}
	// A bootc composefs system keeps its boot entries and kernels in the
	// /boot folder of root (wootc-cfs-boot adopt): there is no /boot
	// filesystem to move, only root. The command line says which kind of
	// system this is; the number of filesystems alone does not.
	if len(boots) == 0 && composefsCmdline(e.Cmdline) {
		return device{}, root, all, nil
	}
	if len(boots) != 1 {
		return boot, root, nil, refuse("root.disk has %d /boot candidates beside root, not exactly one", len(boots))
	}
	return boots[0], root, all, nil
}

// composefsCmdline reports whether the command line boots a bootc composefs
// deployment (composefs= or, from bootc 1.10, composefs.digest=).
func composefsCmdline(cmdline string) bool {
	args := cmdlineArgs(cmdline)
	_, a := args["composefs"]
	_, b := args["composefs.digest"]
	return a || b
}

// targets proves the two partitions from linux-room.json before any write.
func (e *env) targets(r roomReceipt) (boot, root device, err error) {
	var disk string
	var table gptTable
	var c gptEntry
	prove := func(guid string, want uint64) (device, error) {
		var d device
		link := filepath.Join(e.ByPartUUID, guid)
		real, err := filepath.EvalSymlinks(link)
		if err != nil {
			return d, refuse("partition %s is not present (%v)", guid, err)
		}
		d.Name, d.Path, d.PartUUID = filepath.Base(real), real, guid
		num, err := e.sysfsUint(d.Name, "partition")
		if err != nil {
			return d, refuse("%s is not a partition", d.Path)
		}
		start, err := e.sysfsUint(d.Name, "start")
		if err != nil {
			return d, refuse("%s has no start sector in sysfs", d.Path)
		}
		parent, err := e.parentOf(d.Name)
		if err != nil {
			return d, refuse("%s has no parent disk: %v", d.Path, err)
		}
		if disk == "" {
			disk = parent
			if table, err = e.readTable(disk); err != nil {
				return d, refuse("the GPT of %s cannot be read: %v", disk, err)
			}
			if table.DiskGUID != r.DiskGUID {
				return d, refuse("disk %s has GPT GUID %s, linux-room.json names %s", disk, table.DiskGUID, r.DiskGUID)
			}
			var ok bool
			if c, ok = table.find(r.SourceCPartitionGUID); !ok {
				return d, refuse("the Windows partition %s from linux-room.json is not on %s", r.SourceCPartitionGUID, disk)
			}
		} else if parent != disk {
			return d, refuse("the two partitions are on different disks (%s, %s)", disk, parent)
		}
		entry, ok := table.find(guid)
		if !ok {
			return d, refuse("the GPT of %s has no entry %s", disk, guid)
		}
		ss := table.SectorSize
		switch {
		case entry.Type != linuxPartitionType:
			return d, refuse("partition %s has type %s, not Linux filesystem", guid, entry.Type)
		case uint64(entry.Number) != num || entry.FirstLBA*ss/512 != start:
			return d, refuse("the kernel's %s is not GPT entry %s", d.Path, guid)
		case entry.bytes(ss) != want:
			return d, refuse("partition %s has %d bytes, linux-room.json records %d", guid, entry.bytes(ss), want)
		case entry.FirstLBA <= c.LastLBA:
			return d, refuse("partition %s does not lie after the Windows partition", guid)
		}
		if d.Sig, d.Size, err = e.openProbe(d.Path); err != nil {
			return d, refuse("cannot read %s: %v", d.Path, err)
		}
		if d.Size != want {
			return d, refuse("%s has %d bytes, linux-room.json records %d", d.Path, d.Size, want)
		}
		return d, nil
	}
	if boot, err = prove(r.BootPartitionGUID, r.BootSizeBytes); err != nil {
		return
	}
	root, err = prove(r.RootPartitionGUID, r.RootSizeBytes)
	return
}

// ours reports whether a target's content may be overwritten: no signature,
// or a signature that an earlier recorded run of this program left there.
func (e *env) ours(t device, rec *graduationRecord, recordedFS string, allowed ...string) error {
	// Only a record of a copy that started proves earlier bytes are ours.
	wrote := rec != nil && (rec.State == stateCopying || rec.State == stateFailed)
	if t.Sig.Type == "" {
		// A record does not make any blkid signature ours: probeFS does not
		// know types such as LVM2_member or BitLocker, so only the recorded
		// filesystem of this program's own earlier copy (e.g. a btrfs mirror
		// superblock neutralise left behind) is tolerated.
		if other := e.Tools.SignatureType(t.Path); other != "" && (!wrote || other != recordedFS) {
			return refuse("%s is not empty: it holds a %s signature", t.Path, other)
		}
		return nil
	}
	if wrote {
		for _, u := range allowed {
			if u != "" && t.Sig.UUID == u {
				return nil
			}
		}
	}
	return refuse("%s is not empty: it holds %s %s", t.Path, t.Sig.Type, t.Sig.UUID)
}

func (e *env) graduate(dir, arg string) error {
	bootGUID, rootGUID, err := parseGraduateArg(arg)
	if err != nil {
		return err
	}
	e.logf("graduation to partitions %s (/boot) and %s (root) requested", bootGUID, rootGUID)
	receipt, err := readRoomReceipt(filepath.Join(dir, roomReceiptName))
	if err != nil {
		return refuse("linux-room.json: %v", err)
	}
	if receipt.BootPartitionGUID != bootGUID || receipt.RootPartitionGUID != rootGUID {
		return refuse("wootc.graduate= names other partitions than linux-room.json")
	}
	recordPath := filepath.Join(dir, graduationRecordName)
	rec, err := readRecord(recordPath)
	if err != nil {
		return refuse("%v", err)
	}
	if rec != nil && (rec.BootPartitionGUID != bootGUID || rec.RootPartitionGUID != rootGUID) {
		return refuse("%s records other partitions", graduationRecordName)
	}
	if rec != nil && rec.State == stateGraduated {
		e.logf("already graduated; nothing to do")
		return nil
	}
	srcBoot, srcRoot, loopParts, err := e.sources(rootUUIDFromCmdline(e.Cmdline))
	if err != nil {
		return err
	}
	// rootOnly: a composefs system (see sources). The /boot partition of
	// the room stays empty; it is still proven, and nothing writes to it.
	rootOnly := srcBoot.Path == ""
	if rootOnly {
		e.logf("composefs system: root only; the boot entries are in the /boot folder of root, and the /boot partition stays empty")
	}
	// Each copy keeps the filesystem type of its source (yellowfin: ext4
	// /boot, xfs root). Its UUID tool must be there before any write.
	for _, fsType := range []string{srcBoot.Sig.Type, srcRoot.Sig.Type} {
		if fsType == "" && rootOnly {
			continue
		}
		if err := e.Tools.CanSetUUID(fsType); err != nil {
			return refuse("cannot give a %s copy a new UUID in this initramfs: %v", fsType, err)
		}
	}
	tBoot, tRoot, err := e.targets(receipt)
	if err != nil {
		return err
	}
	if srcBoot.Size > tBoot.Size || srcRoot.Size > tRoot.Size {
		return refuse("the source does not fit: /boot %d > %d or root %d > %d bytes", srcBoot.Size, tBoot.Size, srcRoot.Size, tRoot.Size)
	}
	plan := graduationRecord{
		State: stateCopying, BootPartitionGUID: bootGUID, RootPartitionGUID: rootGUID,
		Filesystem: srcRoot.Sig.Type, BootFilesystem: srcBoot.Sig.Type, SourceBootUUID: srcBoot.Sig.UUID, SourceRootUUID: srcRoot.Sig.UUID,
	}
	if rec != nil && rec.SourceBootUUID == plan.SourceBootUUID && rec.SourceRootUUID == plan.SourceRootUUID {
		plan.NativeBootUUID, plan.NativeRootUUID = rec.NativeBootUUID, rec.NativeRootUUID
	}
	var prevBoot, prevRoot, prevBootFS, prevRootFS string
	if rec != nil {
		prevBoot, prevRoot = rec.NativeBootUUID, rec.NativeRootUUID
		prevBootFS, prevRootFS = rec.BootFilesystem, rec.Filesystem
		if prevBootFS == "" && !rootOnly {
			prevBootFS = rec.Filesystem
		}
	}
	if err := e.ours(tBoot, rec, prevBootFS, srcBoot.Sig.UUID, prevBoot); err != nil {
		return err
	}
	if err := e.ours(tRoot, rec, prevRootFS, srcRoot.Sig.UUID, prevRoot); err != nil {
		return err
	}
	uuids := []*string{&plan.NativeBootUUID, &plan.NativeRootUUID}
	if rootOnly {
		plan.NativeBootUUID, uuids = "", uuids[1:]
	}
	for _, u := range uuids {
		if *u == "" {
			if *u, err = newUUID(); err != nil {
				return refuse("cannot make a UUID: %v", err)
			}
		}
	}
	// From here on, bytes change on the partitions.
	if err := writeRecord(e.Write, recordPath, plan); err != nil {
		return refuse("cannot record the start of the copy: %v", err)
	}
	written := []device{tBoot, tRoot}
	copies := [][2]device{{srcBoot, tBoot}, {srcRoot, tRoot}}
	if rootOnly {
		written, copies = written[1:], copies[1:]
	}
	fail := func(cause error) error {
		e.logf("FAILED: %v; making the copied partitions unrecognisable again", cause)
		for _, t := range written {
			if err := neutralise(t.Path); err != nil {
				e.logf("could not clear %s: %v", t.Path, err)
			}
		}
		plan.State, plan.Reason = stateFailed, cause.Error()
		if err := writeRecord(e.Write, recordPath, plan); err != nil {
			e.logf("could not record the failure: %v", err)
		}
		e.Tools.Settle()
		return cause
	}
	for _, pair := range copies {
		e.logf("copying %s (%d bytes) to %s", pair[0].Path, pair[0].Size, pair[1].Path)
		if err := copyVerify(pair[0].Path, pair[1].Path, pair[0].Size, e.Log); err != nil {
			return fail(err)
		}
		e.logf("copy of %s verified byte for byte", pair[0].Path)
	}
	if err := e.fixups(plan, srcBoot, srcRoot, tBoot, tRoot, loopParts); err != nil {
		return fail(err)
	}
	type uuidStep struct {
		t      device
		fsType string
		uuid   string
	}
	steps := []uuidStep{{tBoot, plan.BootFilesystem, plan.NativeBootUUID}, {tRoot, plan.Filesystem, plan.NativeRootUUID}}
	if rootOnly {
		steps = steps[1:]
	}
	for _, step := range steps {
		if err := e.Tools.SetUUID(step.fsType, step.t.Path, step.uuid); err != nil {
			return fail(fmt.Errorf("set the UUID of %s: %w", step.t.Path, err))
		}
		if sig, _, err := e.openProbe(step.t.Path); err != nil || sig.UUID != step.uuid {
			return fail(fmt.Errorf("%s does not show its new UUID %s after the change", step.t.Path, step.uuid))
		}
	}
	plan.State, plan.Reason = stateGraduated, ""
	if err := writeRecord(e.Write, recordPath, plan); err != nil {
		return fail(fmt.Errorf("record the graduation: %w", err))
	}
	if rootOnly {
		e.logf("GRADUATED: root %s now holds this system; root.disk is unchanged", plan.NativeRootUUID)
	} else {
		e.logf("GRADUATED: /boot %s and root %s now hold this system; root.disk is unchanged", plan.NativeBootUUID, plan.NativeRootUUID)
	}
	e.confirmPhase2Root(srcRoot)
	return nil
}

// confirmPhase2Root makes sure the root UUID of this Phase 2 boot names the
// loop partition again, now that the copy carries its own UUID.
func (e *env) confirmPhase2Root(src device) {
	e.Tools.Settle()
	link := filepath.Join(e.ByUUID, src.Sig.UUID)
	if real, err := filepath.EvalSymlinks(link); err == nil && real == src.Path {
		return
	}
	e.Tools.Retrigger(src.Path)
	e.Tools.Settle()
	real, err := filepath.EvalSymlinks(link)
	if err != nil || real != src.Path {
		e.logf("WARNING: %s resolves to %q, not %s", link, real, src.Path)
	}
}

// recoverInterrupted runs on every Phase 2 boot without wootc.graduate=. A
// record still in "copying" means power was lost during a copy: the partial
// copy may carry the UUID of the Phase 2 root, so it is made unrecognisable
// before sysroot.mount runs. The partitions are proven first, exactly as
// before a copy.
func (e *env) recoverInterrupted(dir string) error {
	recordPath := filepath.Join(dir, graduationRecordName)
	rec, err := readRecord(recordPath)
	if err != nil || rec == nil || rec.State != stateCopying {
		return err
	}
	e.logf("an earlier graduation was interrupted; clearing the partial copy")
	receipt, err := readRoomReceipt(filepath.Join(dir, roomReceiptName))
	if err != nil {
		return refuse("linux-room.json: %v", err)
	}
	if receipt.BootPartitionGUID != rec.BootPartitionGUID || receipt.RootPartitionGUID != rec.RootPartitionGUID {
		return refuse("%s records other partitions than linux-room.json", graduationRecordName)
	}
	tBoot, tRoot, err := e.targets(receipt)
	if err != nil {
		return err
	}
	bootFS := rec.BootFilesystem
	if bootFS == "" {
		bootFS = rec.Filesystem
	}
	if err := e.ours(tBoot, rec, bootFS, rec.SourceBootUUID, rec.NativeBootUUID); err != nil {
		return err
	}
	if err := e.ours(tRoot, rec, rec.Filesystem, rec.SourceRootUUID, rec.NativeRootUUID); err != nil {
		return err
	}
	for _, t := range []device{tBoot, tRoot} {
		if err := neutralise(t.Path); err != nil {
			return fmt.Errorf("clear %s: %w", t.Path, err)
		}
	}
	rec.State, rec.Reason = stateFailed, "interrupted; the partial copy was cleared"
	if err := writeRecord(e.Write, recordPath, *rec); err != nil {
		return err
	}
	e.Tools.Settle()
	e.logf("partial copy cleared; Phase 2 boots from root.disk")
	return nil
}

const copyChunk = 4 << 20

// beforeVerify lets a test change the copy between the write and the
// read-back, to prove the comparison is real.
var beforeVerify = func(string) {}

// copyVerify copies n bytes from src to dst, flushes dst to the device, drops
// both from the page cache and then compares what the devices return.
func copyVerify(src, dst string, n uint64, log func(string)) error {
	in, err := openExclusive(src, os.O_RDONLY)
	if err != nil {
		return fmt.Errorf("open %s exclusively (is it mounted?): %w", src, err)
	}
	defer in.Close()
	out, err := openExclusive(dst, os.O_RDWR)
	if err != nil {
		return fmt.Errorf("open %s exclusively (is it mounted?): %w", dst, err)
	}
	defer out.Close()
	buf := make([]byte, copyChunk)
	next := uint64(10)
	for off := uint64(0); off < n; {
		k := min(uint64(len(buf)), n-off)
		if _, err := in.ReadAt(buf[:k], int64(off)); err != nil {
			return fmt.Errorf("read %s at %d: %w", src, off, err)
		}
		if _, err := out.WriteAt(buf[:k], int64(off)); err != nil {
			return fmt.Errorf("write %s at %d: %w", dst, off, err)
		}
		off += k
		if pct := off * 100 / n; pct >= next {
			log(fmt.Sprintf("copied %d%% of %s", pct, src))
			next = pct/10*10 + 10
		}
	}
	if err := out.Sync(); err != nil {
		return fmt.Errorf("flush %s: %w", dst, err)
	}
	flushBuffers(out)
	flushBuffers(in)
	beforeVerify(dst)
	other := make([]byte, copyChunk)
	for off := uint64(0); off < n; {
		k := min(uint64(len(buf)), n-off)
		if _, err := in.ReadAt(buf[:k], int64(off)); err != nil {
			return fmt.Errorf("re-read %s at %d: %w", src, off, err)
		}
		if _, err := out.ReadAt(other[:k], int64(off)); err != nil && !errors.Is(err, io.EOF) {
			return fmt.Errorf("read back %s at %d: %w", dst, off, err)
		}
		if !bytes.Equal(buf[:k], other[:k]) {
			return fmt.Errorf("the copy on %s differs from %s at byte %d", dst, src, off)
		}
		off += k
	}
	return nil
}

// neutralise zeroes the first MiB, where every probed signature lives, so
// neither the kernel nor udev can take the partition for a filesystem.
func neutralise(path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.WriteAt(make([]byte, 1<<20), 0); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	flushBuffers(f)
	return nil
}
