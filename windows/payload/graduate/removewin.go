package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Stage 4 of "Replace Windows" (media-writer#35): remove Windows and give its
// space to Linux. Decisions: #35 comments 7443807905 (design) and 7443812991.
//
// It runs in the native system (after stage 3), as root, from the Linux app
// after one confirmation, and from wootc-remove-windows.service on the boots
// in between. The steps, each recorded in /var/lib/wootc/remove-windows.json
// on the Linux root before the next one starts:
//
//	confirmed        the person confirmed; copies of the room receipt and the
//	                 graduation record are kept on the Linux root
//	converted        every bridged Windows folder is copied into Linux
//	detach-armed     the bridge is off, the native entry has no
//	                 wootc.host_uuid=, the Linux entry is first in BootOrder
//	                 (restart)
//	detached         this boot started without Windows
//	windows-deleted  COMMIT POINT: C: and the MSR are deleted in one GPT write
//	var-armed        a /var partition fills the freed space; the next boot
//	                 copies /var into it in the initramfs (restart)
//	var-moved        /var is the new partition
//	root-grown       WinRE is deleted and root grows into its space
//	done             the Windows boot entry, EFI/Microsoft and the Phase 2
//	                 files are gone
//
// Until windows-deleted, every step leaves Windows working and refuses with
// a reason. Partitions are identified positively: C: by the GUID of the room
// receipt and the Windows basic-data type, the MSR and WinRE by their GPT
// types, all on the disk that holds the Linux root. A partition of any other
// type is never touched.

const (
	rwStateFile   = "/var/lib/wootc/remove-windows.json"
	rwBootsFile   = "/var/lib/wootc/native-boots.json"
	rwRecordCopy  = "/var/lib/wootc/linux-graduation.json"
	rwRoomCopy    = "/var/lib/wootc/linux-room.json"
	rwHostInstall = "/run/initramfs/wootc-host/wootc/install"
	// rwStatusFile is the status for the Linux app, which runs as the
	// desktop user and cannot read the GPT or the state file. Every user can
	// read it; it holds no secret.
	rwStatusFile = "/run/wootc-remove-windows-status.json"

	typeBasicData = "ebd0a0a2-b9e5-4433-87c0-68b6b72699c7"
	typeMSR       = "e3c9e316-0b5c-4db8-817d-f92df00215ae"
	typeWinRE     = "de94bba4-06d1-4d40-a16a-bfd50179d6ac"
	typeESP       = "c12a7328-f81f-11d2-ba4b-00a0c93ec93b"

	rwBootsNeeded = 3
	// rwVarRetriesMax limits how often a /var move that did not happen is
	// armed again (each try is a restart).
	rwVarRetriesMax = 3
	rwWaitNeeded    = 24 * time.Hour

	exitRebootRequired = 10
)

var rwStages = []string{"confirmed", "converted", "detach-armed", "detached", "windows-deleted",
	"var-armed", "var-moved", "root-grown", "done"}

func stageIndex(s string) int {
	for i, v := range rwStages {
		if v == s {
			return i
		}
	}
	return -1
}

type rwPart struct {
	Number   int    `json:"number"`
	Unique   string `json:"unique"`
	Type     string `json:"type"`
	FirstLBA uint64 `json:"firstLba"`
	LastLBA  uint64 `json:"lastLba"`
}

type rwState struct {
	SchemaVersion int              `json:"schemaVersion"`
	Stage         string           `json:"stage"`
	ConfirmedAt   string           `json:"confirmedAt"`
	Room          roomReceipt      `json:"room"`
	Record        graduationRecord `json:"record"`
	Disk          string           `json:"disk"`
	Windows       []rwPart         `json:"windows,omitempty"`
	// WinRE is the recovery set the person confirmed. growRoot deletes
	// exactly this set, never one that appeared later.
	WinRE       []rwPart `json:"winre,omitempty"`
	VarPartUUID string   `json:"varPartUuid,omitempty"`
	VarFSUUID   string   `json:"varFsUuid,omitempty"`
	VarFS       string   `json:"varFs,omitempty"`
	// VarRetries counts how often verifyVar armed the /var move again.
	VarRetries int `json:"varRetries,omitempty"`
	// VarRetryBoot is the boot that last counted a try: a run that is
	// started again in the same boot does not use up a try.
	VarRetryBoot string `json:"varRetryBoot,omitempty"`
	// VarMoveError is why the last /var copy in the initramfs did not
	// happen (varmove.go), for the refusal after the last try.
	VarMoveError string   `json:"varMoveError,omitempty"`
	Converted    []string `json:"converted,omitempty"`
	Reason       string   `json:"reason,omitempty"`
}

type nativeBoot struct {
	BootID string `json:"bootId"`
	At     string `json:"at"`
}

// rwSystem runs the system tools. Tests replace it.
type rwSystem interface {
	Run(name string, args ...string) (string, error)
}

type removeWindows struct {
	Root  string // "" on a real system; a fixture tree in tests
	Sys   rwSystem
	Now   func() time.Time
	Out   io.Writer
	Drive bool // E2E drive mode: no wait for 3 boots and 24 hours
}

func (r *removeWindows) p(path string) string { return filepath.Join(r.Root, path) }

func (r *removeWindows) say(format string, a ...any) {
	fmt.Fprintf(r.Out, "wootc-remove-windows: "+format+"\n", a...)
}

// ── mounts ──────────────────────────────────────────────────────────────

type mountEntry struct {
	MajMin, Point, FSType, Source string
}

func (r *removeWindows) mounts() ([]mountEntry, error) {
	f, err := os.Open(r.p("/proc/self/mountinfo"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []mountEntry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		pre, post, ok := strings.Cut(sc.Text(), " - ")
		f1, f2 := strings.Fields(pre), strings.Fields(post)
		if !ok || len(f1) < 5 || len(f2) < 2 {
			continue
		}
		out = append(out, mountEntry{MajMin: f1[2], Point: unescapeMount(f1[4]), FSType: f2[0], Source: f2[1]})
	}
	return out, sc.Err()
}

func unescapeMount(s string) string {
	return strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(s)
}

func findMount(ms []mountEntry, point string) (mountEntry, bool) {
	for i := len(ms) - 1; i >= 0; i-- {
		if ms[i].Point == point {
			return ms[i], true
		}
	}
	return mountEntry{}, false
}

// ── the Linux root and its disk ─────────────────────────────────────────

type rootInfo struct {
	Dev, Name, Disk string
	Number          int
	Table           gptTable
	PartUUID        string
}

func (r *removeWindows) root(ms []mountEntry) (rootInfo, error) {
	var ri rootInfo
	m, ok := findMount(ms, "/sysroot")
	if !ok {
		if m, ok = findMount(ms, "/"); !ok {
			return ri, errors.New("the root mount is not in mountinfo")
		}
	}
	if !strings.HasPrefix(m.Source, "/dev/") || strings.HasPrefix(m.Source, "/dev/loop") || strings.HasPrefix(m.Source, "/dev/mapper/") {
		return ri, fmt.Errorf("the root is %s, not a partition of a disk", m.Source)
	}
	ri.Dev, ri.Name = m.Source, filepath.Base(m.Source)
	sys := r.p("/sys/class/block")
	e := &env{SysBlock: sys, DevDir: r.p("/dev")}
	num, err := e.sysfsUint(ri.Name, "partition")
	if err != nil {
		return ri, fmt.Errorf("%s is not a partition", ri.Dev)
	}
	ri.Number = int(num)
	if ri.Disk, err = e.parentOf(ri.Name); err != nil {
		return ri, err
	}
	if ri.Table, err = e.readTable(ri.Disk); err != nil {
		return ri, fmt.Errorf("the GPT of %s: %w", ri.Disk, err)
	}
	for _, en := range ri.Table.Entries {
		if en.Number == ri.Number {
			ri.PartUUID = en.Unique
		}
	}
	return ri, nil
}

// ── records ─────────────────────────────────────────────────────────────

func (r *removeWindows) loadState() (*rwState, error) {
	data, err := os.ReadFile(r.p(rwStateFile))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var s rwState
	if err := json.Unmarshal(data, &s); err != nil || s.SchemaVersion != 1 || stageIndex(s.Stage) < 0 {
		return nil, fmt.Errorf("%s is not a valid state record", rwStateFile)
	}
	return &s, nil
}

func (r *removeWindows) saveState(s *rwState) error {
	s.SchemaVersion = 1
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(r.p(rwStateFile)), 0o700); err != nil {
		return err
	}
	return plainWrite(r.p(rwStateFile), data)
}

// graduation finds the record and the room receipt: the copies on the Linux
// root first (Windows may be gone), then the Windows volume.
func (r *removeWindows) graduation() (*graduationRecord, roomReceipt, error) {
	var room roomReceipt
	recPath, roomPath := r.p(rwRecordCopy), r.p(rwRoomCopy)
	if _, err := os.Stat(recPath); err != nil {
		recPath = r.p(filepath.Join(rwHostInstall, graduationRecordName))
		roomPath = r.p(filepath.Join(rwHostInstall, roomReceiptName))
	}
	rec, err := readRecord(recPath)
	if err != nil || rec == nil {
		if err == nil {
			err = errors.New("no graduation record: Linux has not moved to its own partitions")
		}
		return nil, room, err
	}
	room, err = readRoomReceipt(roomPath)
	return rec, room, err
}

func (r *removeWindows) boots() []nativeBoot {
	var b []nativeBoot
	if data, err := os.ReadFile(r.p(rwBootsFile)); err == nil {
		_ = json.Unmarshal(data, &b)
	}
	return b
}

func (r *removeWindows) cmdline() map[string]string {
	data, _ := os.ReadFile(r.p("/proc/cmdline"))
	return cmdlineArgs(string(data))
}

// ── offer ───────────────────────────────────────────────────────────────

// rwStatus is what `remove-windows status --json` prints for the Linux app.
type rwStatus struct {
	Offered     bool     `json:"offered"`
	Stage       string   `json:"stage"`
	Reasons     []string `json:"reasons"`
	NativeBoots int      `json:"nativeBoots"`
	Bridged     []string `json:"bridged"`
	Windows     []rwPart `json:"windows"`
	WinRE       []rwPart `json:"winre"`
	// Reason is why a started removal stopped (the last refusal or error).
	Reason string `json:"reason,omitempty"`
	// OfferAt is when the offer starts when the one-day wait is the only
	// reason left. The status file is written at boot, so without it the
	// app would wait for the next boot. run --confirm checks again as root.
	OfferAt string `json:"offerAt,omitempty"`
}

// windowsParts identifies, on the root's disk, the partitions stage 4 may
// delete: C: (the room receipt's GUID, basic-data type), the MSR and WinRE
// (their types). It fails when C: is not positively there.
func windowsParts(t gptTable, room roomReceipt, root rootInfo) (win []rwPart, winre []rwPart, err error) {
	if t.DiskGUID != room.DiskGUID {
		return nil, nil, fmt.Errorf("the Linux root is on disk %s, not on the Windows disk %s of the room", t.DiskGUID, room.DiskGUID)
	}
	if _, ok := t.find(room.BootPartitionGUID); !ok || root.PartUUID != room.RootPartitionGUID {
		return nil, nil, errors.New("the running root is not the root partition of the room")
	}
	// Only a disk with one Windows: on a disk with a second Windows (or a
	// data partition of the Windows type), the MSR and WinRE found by type
	// could belong to it, and the dialog does not list partitions.
	var nData, nMSR, nWinRE int
	for _, e := range t.Entries {
		switch e.Type {
		case typeBasicData:
			nData++
		case typeMSR:
			nMSR++
		case typeWinRE:
			nWinRE++
		}
	}
	if nData > 1 || nMSR > 1 || nWinRE > 1 {
		return nil, nil, fmt.Errorf("the disk has %d Windows data, %d MSR and %d WinRE partitions; Windows can be removed only from a disk with one Windows and no other Windows data partition", nData, nMSR, nWinRE)
	}
	foundC := false
	for _, e := range t.Entries {
		p := rwPart{Number: e.Number, Unique: e.Unique, Type: e.Type, FirstLBA: e.FirstLBA, LastLBA: e.LastLBA}
		switch {
		case e.Unique == room.SourceCPartitionGUID:
			if e.Type != typeBasicData {
				return nil, nil, fmt.Errorf("the Windows partition %s has type %s, not Windows basic data", e.Unique, e.Type)
			}
			foundC = true
			win = append(win, p)
		case e.Type == typeMSR:
			win = append(win, p)
		case e.Type == typeWinRE:
			winre = append(winre, p)
		}
	}
	if !foundC {
		return nil, nil, fmt.Errorf("the Windows partition %s is not on the disk", room.SourceCPartitionGUID)
	}
	return win, winre, nil
}

var userFolders = []string{"Documents", "Pictures", "Downloads", "Music", "Videos", "Desktop"}

// hostDevices are the major:minor numbers of the Windows volumes this boot
// mounted (the host NTFS and an unlocked BitLocker C:).
func hostDevices(ms []mountEntry) map[string]bool {
	devs := map[string]bool{}
	for _, point := range []string{"/run/initramfs/wootc-host", "/run/wootc/bitlk-tmp"} {
		if m, ok := findMount(ms, point); ok {
			devs[m.MajMin] = true
		}
	}
	return devs
}

// bridged lists the mounts outside /run that come from a Windows volume.
func bridged(ms []mountEntry) []string {
	devs := hostDevices(ms)
	var out []string
	for _, m := range ms {
		if devs[m.MajMin] && !strings.HasPrefix(m.Point, "/run/") {
			out = append(out, m.Point)
		}
	}
	sort.Strings(out)
	return out
}

func (r *removeWindows) status() (rwStatus, error) {
	st := rwStatus{Reasons: []string{}, Bridged: []string{}}
	s, err := r.loadState()
	if err != nil {
		return st, err
	}
	if s != nil {
		st.Stage, st.Reason = s.Stage, s.Reason
	}
	ms, err := r.mounts()
	if err != nil {
		return st, err
	}
	st.Bridged = append(st.Bridged, bridged(ms)...)
	st.NativeBoots = len(r.boots())
	st.Reasons = r.offerReasons(s, ms, &st)
	st.Offered = len(st.Reasons) == 0 && s == nil
	return st, nil
}

func (r *removeWindows) offerReasons(s *rwState, ms []mountEntry, st *rwStatus) []string {
	reasons := []string{}
	if s != nil {
		return reasons // already started; `run --resume` continues it
	}
	if _, loop := r.cmdline()["loop"]; loop {
		reasons = append(reasons, "Linux still starts from the Windows drive (root.disk)")
	}
	rec, room, err := r.graduation()
	if err != nil {
		return append(reasons, "Linux has not moved to its own partitions: "+err.Error())
	}
	if rec.State != stateGraduated {
		return append(reasons, "the move of Linux to its own partitions did not finish")
	}
	ri, err := r.root(ms)
	if err != nil {
		return append(reasons, err.Error())
	}
	win, winre, err := windowsParts(ri.Table, room, ri)
	if err != nil {
		return append(reasons, err.Error())
	}
	st.Windows, st.WinRE = win, winre
	boots := r.boots()
	if !r.Drive {
		if len(boots) < rwBootsNeeded {
			reasons = append(reasons, fmt.Sprintf("Linux has started from its own partitions %d of %d times", len(boots), rwBootsNeeded))
		} else if first, err := time.Parse(time.RFC3339, boots[0].At); err != nil || r.Now().Sub(first) < rwWaitNeeded {
			reasons = append(reasons, "Linux has run from its own partitions for less than one day")
			if err == nil && len(reasons) == 1 {
				st.OfferAt = first.Add(rwWaitNeeded).UTC().Format(time.RFC3339)
			}
		}
	}
	return reasons
}

// publishStatus writes what `status --json` says to rwStatusFile, for the
// Linux app. wootc-remove-windows.service writes it on every boot, and each
// run writes it when it ends: the status changes only then.
func (r *removeWindows) publishStatus() error {
	st, err := r.status()
	if err != nil {
		return err
	}
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	path := r.p(rwStatusFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	// Readable before it takes the name, so that the app never finds it
	// unreadable.
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// bootStep is `remove-windows boot`, run by wootc-remove-windows.service on
// every boot of the installed system. It counts a native boot toward the
// offer and reports whether a confirmed removal waits to continue. Without
// the state file (nobody confirmed) it does nothing else: the unit is enabled
// at deploy time so that the boots count before the offer, and it changes no
// disk until the person confirms.
func (r *removeWindows) bootStep() (resume bool) {
	if err := r.noteBoot(); err != nil {
		fmt.Fprintln(os.Stderr, "remove-windows: note boot:", err)
	}
	s, err := r.loadState()
	return err == nil && s != nil
}

func (r *removeWindows) bootID() string {
	id, _ := os.ReadFile(r.p("/proc/sys/kernel/random/boot_id"))
	return strings.TrimSpace(string(id))
}

// noteBoot records a healthy native boot (wootc-remove-windows.service runs
// at multi-user.target). Boots from root.disk do not count.
func (r *removeWindows) noteBoot() error {
	if _, loop := r.cmdline()["loop"]; loop {
		return nil
	}
	rec, room, err := r.graduation()
	if err != nil || rec.State != stateGraduated {
		return nil
	}
	ms, err := r.mounts()
	if err != nil {
		return err
	}
	ri, err := r.root(ms)
	if err != nil || ri.PartUUID != room.RootPartitionGUID {
		return nil
	}
	bootID := r.bootID()
	boots := r.boots()
	for _, b := range boots {
		if b.BootID == bootID {
			return nil
		}
	}
	boots = append(boots, nativeBoot{BootID: bootID, At: r.Now().UTC().Format(time.RFC3339)})
	data, _ := json.Marshal(boots)
	if err := os.MkdirAll(filepath.Dir(r.p(rwBootsFile)), 0o700); err != nil {
		return err
	}
	return plainWrite(r.p(rwBootsFile), data)
}

// ── run ─────────────────────────────────────────────────────────────────

var errRebootRequired = errors.New("restart required to continue")

// run starts (confirm) or continues (resume) the removal. It returns
// errRebootRequired when the next step needs a restart.
func (r *removeWindows) run(confirm bool) error {
	s, err := r.loadState()
	if err != nil {
		return err
	}
	if s == nil {
		if !confirm {
			return refuse("removing Windows needs the person's confirmation")
		}
		if s, err = r.start(); err != nil {
			return err
		}
	}
	for s.Stage != "done" {
		var step func(*rwState) (string, error)
		switch s.Stage {
		case "confirmed":
			step = r.convert
		case "converted":
			step = r.detachArm
		case "detach-armed":
			step = r.verifyDetached
		case "detached":
			step = r.deleteWindows
		case "windows-deleted":
			step = r.createVar
		case "var-armed":
			step = r.verifyVar
		case "var-moved":
			step = r.growRoot
		case "root-grown":
			step = r.clean
		}
		next, err := step(s)
		if next != "" && next != s.Stage {
			s.Stage, s.Reason = next, ""
			if serr := r.saveState(s); serr != nil {
				return serr
			}
			r.say("stage %s", next)
		}
		if err != nil {
			if !errors.Is(err, errRebootRequired) {
				s.Reason = err.Error()
				_ = r.saveState(s)
			}
			return err
		}
	}
	r.say("Windows is removed; Linux has the whole disk")
	return nil
}

func (r *removeWindows) start() (*rwState, error) {
	ms, err := r.mounts()
	if err != nil {
		return nil, err
	}
	var st rwStatus
	if reasons := r.offerReasons(nil, ms, &st); len(reasons) > 0 {
		return nil, refuse("Windows cannot be removed yet: %s", strings.Join(reasons, "; "))
	}
	rec, room, _ := r.graduation()
	ri, _ := r.root(ms)
	s := &rwState{Stage: "confirmed", ConfirmedAt: r.Now().UTC().Format(time.RFC3339), Room: room, Record: *rec, Disk: ri.Disk, Windows: st.Windows, WinRE: st.WinRE}
	// Keep the records on the Linux root: the Windows volume goes away.
	for _, c := range []struct {
		path string
		v    any
	}{{rwRecordCopy, rec}, {rwRoomCopy, room}} {
		data, _ := json.Marshal(c.v)
		if err := os.MkdirAll(filepath.Dir(r.p(c.path)), 0o700); err != nil {
			return nil, err
		}
		if err := plainWrite(r.p(c.path), data); err != nil {
			return nil, err
		}
	}
	if err := r.saveState(s); err != nil {
		return nil, err
	}
	r.say("confirmed; Windows partitions %v, WinRE %v", partNumbers(st.Windows), partNumbers(st.WinRE))
	return s, nil
}

func partNumbers(ps []rwPart) []int {
	var n []int
	for _, p := range ps {
		n = append(n, p.Number)
	}
	return n
}

// convert copies every bridged user folder into Linux with
// wootc-convert-dir, and refuses while any other mount from Windows remains.
func (r *removeWindows) convert(s *rwState) (string, error) {
	ms, err := r.mounts()
	if err != nil {
		return "", err
	}
	devs := hostDevices(ms)
	homes, _ := filepath.Glob(r.p("/var/home/*"))
	for _, home := range homes {
		user := filepath.Base(home)
		for _, folder := range userFolders {
			point := filepath.Join("/var/home", user, folder)
			m, ok := findMount(ms, point)
			if !ok {
				if m, ok = findMount(ms, filepath.Join("/home", user, folder)); !ok {
					continue
				}
			}
			if !devs[m.MajMin] {
				continue
			}
			r.say("copying %s of %s into Linux", folder, user)
			if out, err := r.Sys.Run("wootc-convert-dir", user, folder); err != nil {
				if why := convertBusy(out); why != "" {
					// An app has the folder open. Nothing changed: the bind
					// mount and the copy so far stay, and the next run (or
					// the next boot, through wootc-remove-windows.service)
					// continues from this stage.
					return "", refuse("%s", why)
				}
				if convertEmpty(out) {
					// Nothing to copy: retire the bind mount with an empty folder.
					if _, uerr := r.Sys.Run("umount", m.Point); uerr != nil {
						return "", fmt.Errorf("unmount the empty Windows %s of %s: %w", folder, user, uerr)
					}
					continue
				}
				return "", fmt.Errorf("copy %s of %s: %w", folder, user, err)
			}
			s.Converted = append(s.Converted, user+"/"+folder)
		}
	}
	if ms, err = r.mounts(); err != nil {
		return "", err
	}
	if left := bridged(ms); len(left) > 0 {
		return "", refuse("these folders still come from Windows: %s", strings.Join(left, ", "))
	}
	return "converted", nil
}

// convertBusy returns the plain message wootc-convert-dir prints when an app
// keeps a folder open (its "BUSY: " line, exit 75), or "" for any other
// output.
func convertBusy(out string) string {
	for _, line := range strings.Split(out, "\n") {
		if _, why, ok := strings.Cut(line, "BUSY: "); ok {
			return strings.TrimSpace(why)
		}
	}
	return ""
}

// convertEmpty reports the line that wootc-convert-dir prints for a Windows
// folder with no files. Only that whole line counts. The output also holds
// the copy tool's errors, and those name files: a file name with the words
// "is empty" in a failed copy must not retire a folder that was not copied.
func convertEmpty(out string) bool {
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "[wootc-convert-dir] ERROR: ") &&
			strings.HasSuffix(strings.TrimSpace(line), " exists but is empty (no files to migrate) — nothing to convert") {
			return true
		}
	}
	return false
}

// detachArm turns off the bridge, lets wootc-esp-sync write a native entry
// without wootc.host_uuid= (it reads the stage), and puts the Linux entry
// first in the firmware boot order. Windows stays bootable.
func (r *removeWindows) detachArm(s *rwState) (string, error) {
	for _, unit := range []string{"wootc-passthrough.service", "wootc-host-bind.service"} {
		if err := r.retireUnit(unit); err != nil {
			return "", fmt.Errorf("turn off %s: %w", unit, err)
		}
	}
	s.Stage = "detach-armed"
	if err := r.saveState(s); err != nil {
		return "", err
	}
	if _, err := r.Sys.Run("wootc-esp-sync"); err != nil {
		return "", fmt.Errorf("write the native boot entry without Windows: %w", err)
	}
	if err := r.linuxFirst(); err != nil {
		return "", err
	}
	return "detach-armed", errRebootRequired
}

// retireUnit turns a bridge unit off for good. The deployer installs the
// bridge units as files in /etc/systemd/system, and `systemctl mask` refuses
// to replace a unit file there ("File ... already exists"), so the file and
// its .wants/.requires links go first. The deployer's copy stays under
// /usr/lib/wootc. Running it again after a mask is harmless: the /dev/null
// link is not a regular file and mask accepts it.
func (r *removeWindows) retireUnit(unit string) error {
	dir := r.p("/etc/systemd/system")
	links, _ := filepath.Glob(filepath.Join(dir, "*.wants", unit))
	reqs, _ := filepath.Glob(filepath.Join(dir, "*.requires", unit))
	for _, l := range append(links, reqs...) {
		if err := os.Remove(l); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	file := filepath.Join(dir, unit)
	if fi, err := os.Lstat(file); err == nil && fi.Mode().IsRegular() {
		if err := os.Remove(file); err != nil {
			return err
		}
	}
	_, err := r.Sys.Run("systemctl", "mask", unit)
	return err
}

// linuxFirst puts the firmware entry that starts the wootc menu first in
// BootOrder; Windows Boot Manager stays in the list until step clean.
func (r *removeWindows) linuxFirst() error {
	out, err := r.Sys.Run("efibootmgr", "-v")
	if err != nil {
		return fmt.Errorf("read the firmware boot entries: %w", err)
	}
	ours, order := firmwareEntries(out)
	if ours == "" {
		return refuse("no firmware boot entry starts Linux (an entry for \\EFI\\<vendor>\\shimx64.efi)")
	}
	newOrder := []string{ours}
	for _, n := range order {
		if n != ours {
			newOrder = append(newOrder, n)
		}
	}
	if _, err := r.Sys.Run("efibootmgr", "-o", strings.Join(newOrder, ",")); err != nil {
		return fmt.Errorf("put Linux first in the boot order: %w", err)
	}
	return nil
}

// firmwareEntries parses `efibootmgr -v`: the one entry whose loader is a
// shim outside EFI\Microsoft and EFI\Boot (the wootc entry), and BootOrder.
func firmwareEntries(out string) (ours string, order []string) {
	var cands []string
	for _, line := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(line, "BootOrder: "); ok {
			order = strings.Split(strings.TrimSpace(v), ",")
			continue
		}
		if !strings.HasPrefix(line, "Boot") || len(line) < 9 {
			continue
		}
		num := line[4:8]
		if _, err := strconv.ParseUint(num, 16, 16); err != nil {
			continue
		}
		low := strings.ToLower(line)
		if strings.Contains(low, `\efi\microsoft\`) || strings.Contains(low, `\efi\boot\`) {
			continue
		}
		if strings.Contains(low, `shimx64.efi`) || strings.Contains(low, `shimaa64.efi`) {
			cands = append(cands, num)
		}
	}
	if len(cands) == 1 {
		ours = cands[0]
	}
	return ours, order
}

func windowsEntries(out string) []string {
	var n []string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "Boot") && len(line) >= 9 &&
			strings.Contains(strings.ToLower(line), `\efi\microsoft\boot\bootmgfw.efi`) {
			if _, err := strconv.ParseUint(line[4:8], 16, 16); err == nil {
				n = append(n, line[4:8])
			}
		}
	}
	return n
}

// verifyDetached proves this boot runs without Windows: native, no
// wootc.host_uuid=, no Windows volume mounted.
func (r *removeWindows) verifyDetached(s *rwState) (string, error) {
	args := r.cmdline()
	if _, ok := args["loop"]; ok {
		return "", refuse("this boot started from root.disk, not from the native entry")
	}
	if _, ok := args["wootc.host_uuid"]; ok {
		return "", refuse("this boot still mounted the Windows drive; restart once more")
	}
	ms, err := r.mounts()
	if err != nil {
		return "", err
	}
	if len(hostDevices(ms)) > 0 {
		return "", refuse("the Windows drive is mounted")
	}
	return "detached", nil
}

// deleteWindows is the commit point. It re-identifies the partitions from
// the GPT, refuses when anything differs from the confirmed plan or anything
// holds them, then deletes them in one sfdisk call.
func (r *removeWindows) deleteWindows(s *rwState) (string, error) {
	ms, err := r.mounts()
	if err != nil {
		return "", err
	}
	ri, err := r.root(ms)
	if err != nil {
		return "", err
	}
	win, _, err := windowsParts(ri.Table, s.Room, ri)
	if err != nil {
		if _, ok := ri.Table.find(s.Room.SourceCPartitionGUID); !ok {
			return "windows-deleted", nil // an earlier run deleted them
		}
		return "", refuse("%v", err)
	}
	if !samePlan(win, s.Windows) {
		return "", refuse("the Windows partitions changed since the confirmation")
	}
	if err := r.varFits(ri.Table, win); err != nil {
		return "", err
	}
	args := []string{"--no-reread", "--no-tell-kernel", "--delete", "/dev/" + ri.Disk}
	for _, p := range win {
		name, err := r.partName(ri.Disk, p.Number)
		if err != nil {
			return "", err
		}
		if r.inUse(ms, name) {
			return "", refuse("%s is in use; nothing was deleted", name)
		}
		args = append(args, strconv.Itoa(p.Number))
	}
	r.say("deleting Windows: partitions %v of %s", partNumbers(win), ri.Disk)
	if _, err := r.Sys.Run("sfdisk", args...); err != nil {
		return "", fmt.Errorf("delete the Windows partitions: %w", err)
	}
	for _, p := range win {
		_, _ = r.Sys.Run("partx", "-d", "--nr", strconv.Itoa(p.Number), "/dev/"+ri.Disk)
	}
	return "windows-deleted", nil
}

// varFits refuses, while Windows is still there, when /var cannot move to
// the space of C: (the largest partition to delete, as in freedRegion).
// One eighth of that space is kept for the filesystem itself. After the
// commit point a /var that does not fit could only stay where it is.
func (r *removeWindows) varFits(t gptTable, win []rwPart) error {
	var space uint64
	for _, p := range win {
		if n := (p.LastLBA - p.FirstLBA + 1) * t.SectorSize; n > space {
			space = n
		}
	}
	need, err := treeNeed(r.p("/var"))
	if err != nil {
		return fmt.Errorf("measure /var: %w", err)
	}
	if room := space - space/8; need > room {
		return refuse("the files in /var take %s and the space of Windows has room for %s; nothing was deleted. Remove files, then continue",
			sizeText(need), sizeText(room))
	}
	return nil
}

func sizeText(n uint64) string {
	const gib, mib = 1 << 30, 1 << 20
	if n >= gib {
		return fmt.Sprintf("%.1f GiB", float64(n)/gib)
	}
	return fmt.Sprintf("%d MiB", (n+mib-1)/mib)
}

func samePlan(a, b []rwPart) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (r *removeWindows) partName(disk string, number int) (string, error) {
	dir, err := filepath.EvalSymlinks(r.p("/sys/class/block/" + disk))
	if err != nil {
		return "", err
	}
	names, _ := os.ReadDir(dir)
	for _, n := range names {
		b, err := os.ReadFile(filepath.Join(dir, n.Name(), "partition"))
		if err == nil && strings.TrimSpace(string(b)) == strconv.Itoa(number) {
			return n.Name(), nil
		}
	}
	return "", fmt.Errorf("partition %d of %s is not in sysfs", number, disk)
}

// inUse: mounted, or held by a device-mapper or other holder.
func (r *removeWindows) inUse(ms []mountEntry, name string) bool {
	dev, _ := os.ReadFile(r.p("/sys/class/block/" + name + "/dev"))
	mm := strings.TrimSpace(string(dev))
	for _, m := range ms {
		if mm != "" && m.MajMin == mm {
			return true
		}
	}
	holders, _ := os.ReadDir(r.p("/sys/class/block/" + name + "/holders"))
	return len(holders) > 0
}

// createVar makes one partition over the freed Windows space, formats it
// with the root's filesystem type, and arms the one-time /var copy.
func (r *removeWindows) createVar(s *rwState) (string, error) {
	ms, err := r.mounts()
	if err != nil {
		return "", err
	}
	ri, err := r.root(ms)
	if err != nil {
		return "", err
	}
	if s.VarPartUUID == "" {
		first, last, err := freedRegion(ri.Table, s.Windows)
		if err != nil {
			return "", err
		}
		spec := fmt.Sprintf("start=%d, size=%d, type=%s, name=var\n", first, last-first+1, strings.ToUpper(linuxPartitionType))
		if _, err := r.runInput(spec, "sfdisk", "--no-reread", "--no-tell-kernel", "--append", "/dev/"+ri.Disk); err != nil {
			return "", fmt.Errorf("create the /var partition: %w", err)
		}
		e := &env{SysBlock: r.p("/sys/class/block"), DevDir: r.p("/dev")}
		t, err := e.readTable(ri.Disk)
		if err != nil {
			return "", err
		}
		for _, en := range t.Entries {
			if en.FirstLBA == first && en.Type == linuxPartitionType {
				s.VarPartUUID = en.Unique
				_, _ = r.Sys.Run("partx", "-a", "--nr", strconv.Itoa(en.Number), "/dev/"+ri.Disk)
			}
		}
		if s.VarPartUUID == "" {
			return "", errors.New("the new /var partition is not in the GPT")
		}
		if err := r.saveState(s); err != nil {
			return "", err
		}
	}
	if s.VarFSUUID == "" {
		fs, err := rootFSType(ms)
		if err != nil {
			return "", err
		}
		u, err := newUUID()
		if err != nil {
			return "", err
		}
		_, _ = r.Sys.Run("udevadm", "settle", "--timeout=30")
		dev := "/dev/disk/by-partuuid/" + s.VarPartUUID
		var mkfs []string
		switch fs {
		case "xfs":
			mkfs = []string{"mkfs.xfs", "-f", "-L", "var", "-m", "uuid=" + u, dev}
		case "ext4":
			mkfs = []string{"mkfs.ext4", "-F", "-L", "var", "-U", u, dev}
		default:
			return "", refuse("a %s root is not supported for /var yet", fs)
		}
		if _, err := r.Sys.Run(mkfs[0], mkfs[1:]...); err != nil {
			return "", fmt.Errorf("format /var: %w", err)
		}
		s.VarFSUUID, s.VarFS = u, fs
		if err := r.saveState(s); err != nil {
			return "", err
		}
	}
	if err := r.armVarMove(s); err != nil {
		return "", err
	}
	return "var-armed", errRebootRequired
}

func (r *removeWindows) runInput(input, name string, args ...string) (string, error) {
	if in, ok := r.Sys.(interface {
		RunInput(string, string, ...string) (string, error)
	}); ok {
		return in.RunInput(input, name, args...)
	}
	return r.Sys.Run(name, args...)
}

// freedRegion is the space of C:, the largest deleted partition, aligned to
// 1 MiB. The MSR is small and need not lie next to it, so it is left free.
func freedRegion(t gptTable, deleted []rwPart) (uint64, uint64, error) {
	if len(deleted) == 0 {
		return 0, 0, errors.New("no deleted Windows partitions")
	}
	best := deleted[0]
	for _, p := range deleted {
		if p.LastLBA-p.FirstLBA > best.LastLBA-best.FirstLBA {
			best = p
		}
	}
	for _, e := range t.Entries {
		if e.FirstLBA <= best.LastLBA && e.LastLBA >= best.FirstLBA {
			return 0, 0, fmt.Errorf("partition %d now lies in the space of Windows", e.Number)
		}
	}
	first, last := best.FirstLBA, best.LastLBA
	align := uint64(1<<20) / t.SectorSize
	if first%align != 0 {
		first += align - first%align
	}
	if last <= first+align {
		return 0, 0, errors.New("the freed space is too small")
	}
	return first, last, nil
}

func rootFSType(ms []mountEntry) (string, error) {
	m, ok := findMount(ms, "/sysroot")
	if !ok {
		if m, ok = findMount(ms, "/"); !ok {
			return "", errors.New("no root mount")
		}
	}
	return m.FSType, nil
}

// armVarMove writes the one-time GRUB variable wootc_varmove; the native
// entry turns it into wootc.varmove=<partuuid> (wootc-esp-sync hook).
func (r *removeWindows) armVarMove(s *rwState) error {
	esp, cleanup, err := r.mountESP()
	if err != nil {
		return err
	}
	defer cleanup()
	block, err := grubEnvBlockLinux([][2]string{{"wootc_varmove", s.VarPartUUID}})
	if err != nil {
		return err
	}
	return plainWrite(filepath.Join(esp, "EFI/wootc/grubenv"), block)
}

func grubEnvBlockLinux(vars [][2]string) ([]byte, error) {
	var b strings.Builder
	b.WriteString("# GRUB Environment Block\n")
	for _, kv := range vars {
		if kv[0] == "" || strings.ContainsAny(kv[0]+kv[1], "\n\\") || strings.Contains(kv[0], "=") {
			return nil, fmt.Errorf("invalid GRUB environment entry %q", kv[0])
		}
		b.WriteString(kv[0] + "=" + kv[1] + "\n")
	}
	if b.Len() > 1024 {
		return nil, errors.New("GRUB environment block overflows")
	}
	return []byte(b.String() + strings.Repeat("#", 1024-b.Len())), nil
}

// mountESP mounts the Windows ESP named in /etc/wootc/host-esp.conf.
func (r *removeWindows) mountESP() (string, func(), error) {
	if dir := os.Getenv("WOOTC_ESP_DIR"); dir != "" && r.Root != "" {
		return r.p(dir), func() {}, nil
	}
	conf, err := os.ReadFile(r.p("/etc/wootc/host-esp.conf"))
	if err != nil {
		return "", nil, err
	}
	var uuid string
	for _, line := range strings.Split(string(conf), "\n") {
		if v, ok := strings.CutPrefix(line, "HOST_ESP_UUID="); ok {
			uuid = strings.TrimSpace(v)
		}
	}
	if uuid == "" {
		return "", nil, errors.New("host-esp.conf names no ESP")
	}
	dir := r.p("/run/wootc-remove-windows-esp")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, err
	}
	if _, err := r.Sys.Run("mount", "-t", "vfat", "/dev/disk/by-uuid/"+uuid, dir); err != nil {
		return "", nil, fmt.Errorf("mount the ESP: %w", err)
	}
	return dir, func() { _, _ = r.Sys.Run("umount", dir) }, nil
}

// verifyVar checks that /var is now the new partition.
func (r *removeWindows) verifyVar(s *rwState) (string, error) {
	ms, err := r.mounts()
	if err != nil {
		return "", err
	}
	m, ok := findMount(ms, "/var")
	if ok {
		out, _ := r.Sys.Run("blkid", "-s", "UUID", "-o", "value", m.Source)
		if strings.TrimSpace(out) == s.VarFSUUID {
			return "var-moved", nil
		}
	}
	// The one-time copy did not run (for example GRUB could not keep the
	// variable), or it refused: arm it again, but not without limit. Each
	// try is a restart, and Windows is already gone, so a copy that keeps
	// refusing must not restart the computer forever. After the limit,
	// Linux keeps /var on the root partition, which works, and the removal
	// stops with the reason.
	// A boot counts once; a run started again in the same boot (by hand,
	// or after the ESP could not be mounted) does not use up a try.
	if boot := r.bootID(); boot == "" || boot != s.VarRetryBoot {
		if s.VarRetries >= rwVarRetriesMax {
			why := s.VarMoveError
			if why == "" {
				why = "see journalctl -u wootc-varmove"
			}
			return "", refuse("/var did not move to its own partition after %d tries: %s. Linux keeps /var on the root partition", s.VarRetries+1, why)
		}
		s.VarRetries++
		s.VarRetryBoot = boot
		// The reason belongs to the try that just failed. Clear it so a
		// later try that fails before the copy (and records nothing) does
		// not end on this one's reason.
		s.VarMoveError = ""
		if err := r.saveState(s); err != nil {
			return "", err
		}
	}
	if err := r.armVarMove(s); err != nil {
		return "", err
	}
	return "", errRebootRequired
}

// winreToDelete compares the WinRE partitions on the disk now with the set
// the person confirmed. It returns the set to delete: all of it when the
// disk still has exactly that set, nothing when an earlier run already
// deleted it (sfdisk deletes the set in one GPT write, so a resumed run sees
// all of it or none of it). Any other difference is a refusal, for example
// the recovery partition of another Windows that appeared after the
// confirmation.
func winreToDelete(t gptTable, confirmed []rwPart) ([]rwPart, error) {
	var now []rwPart
	for _, e := range t.Entries {
		if e.Type == typeWinRE {
			now = append(now, rwPart{Number: e.Number, Unique: e.Unique, Type: e.Type, FirstLBA: e.FirstLBA, LastLBA: e.LastLBA})
		}
	}
	switch {
	case len(now) == 0:
		return nil, nil
	case samePlan(now, confirmed):
		return now, nil
	default:
		return nil, refuse("the WinRE partitions changed since the confirmation (now %v, confirmed %v); nothing was deleted",
			partNumbers(now), partNumbers(confirmed))
	}
}

// growRoot deletes the confirmed WinRE set and lets root take the space
// after it.
func (r *removeWindows) growRoot(s *rwState) (string, error) {
	ms, err := r.mounts()
	if err != nil {
		return "", err
	}
	ri, err := r.root(ms)
	if err != nil {
		return "", err
	}
	winre, err := winreToDelete(ri.Table, s.WinRE)
	if err != nil {
		return "", err
	}
	if len(winre) > 0 {
		args := []string{"--no-reread", "--no-tell-kernel", "--delete", "/dev/" + ri.Disk}
		for _, p := range winre {
			name, err := r.partName(ri.Disk, p.Number)
			if err != nil {
				// Without the name there is no in-use check: fail closed,
				// as deleteWindows does.
				return "", refuse("WinRE partition %d cannot be checked (%v); nothing was deleted", p.Number, err)
			}
			if r.inUse(ms, name) {
				return "", refuse("WinRE %s is in use; nothing was deleted", name)
			}
			args = append(args, strconv.Itoa(p.Number))
		}
		if _, err := r.Sys.Run("sfdisk", args...); err != nil {
			return "", fmt.Errorf("delete WinRE: %w", err)
		}
		for _, p := range winre {
			_, _ = r.Sys.Run("partx", "-d", "--nr", strconv.Itoa(p.Number), "/dev/"+ri.Disk)
		}
	}
	// Grow root to the end of the free space after it, then its filesystem.
	if _, err := r.runInput(", +\n", "sfdisk", "--no-reread", "--no-tell-kernel", "-N", strconv.Itoa(ri.Number), "/dev/"+ri.Disk); err != nil {
		return "", fmt.Errorf("grow the root partition: %w", err)
	}
	_, _ = r.Sys.Run("partx", "-u", "--nr", strconv.Itoa(ri.Number), "/dev/"+ri.Disk)
	fs, _ := rootFSType(ms)
	var grow []string
	switch fs {
	case "xfs":
		target := "/sysroot"
		if _, ok := findMount(ms, "/sysroot"); !ok {
			target = "/"
		}
		grow = []string{"xfs_growfs", target}
	case "ext4":
		grow = []string{"resize2fs", ri.Dev}
	}
	if grow != nil {
		if _, err := r.Sys.Run(grow[0], grow[1:]...); err != nil {
			// ostree (and bootc on composefs) mount /sysroot read-only;
			// xfs_growfs and an online resize2fs need it writable for the
			// call, so remount it for the moment and back.
			if _, ok := findMount(ms, "/sysroot"); !ok {
				return "", fmt.Errorf("grow the root filesystem: %w", err)
			}
			if _, rerr := r.Sys.Run("mount", "-o", "remount,rw", "/sysroot"); rerr != nil {
				return "", fmt.Errorf("grow the root filesystem: %w", err)
			}
			_, err = r.Sys.Run(grow[0], grow[1:]...)
			_, _ = r.Sys.Run("mount", "-o", "remount,ro", "/sysroot")
			if err != nil {
				return "", fmt.Errorf("grow the root filesystem: %w", err)
			}
		}
	}
	return "root-grown", nil
}

// clean removes what only served Windows and the way back: the Windows Boot
// Manager entry, EFI/Microsoft (and a Windows fallback loader), the Phase 2
// files, the one-time GRUB variable and the BitLocker key copies.
func (r *removeWindows) clean(s *rwState) (string, error) {
	out, err := r.Sys.Run("efibootmgr", "-v")
	if err != nil {
		return "", err
	}
	for _, n := range windowsEntries(out) {
		if _, err := r.Sys.Run("efibootmgr", "-B", "-b", n); err != nil {
			return "", fmt.Errorf("remove the Windows boot entry %s: %w", n, err)
		}
	}
	esp, cleanup, err := r.mountESP()
	if err != nil {
		return "", err
	}
	defer cleanup()
	ms := filepath.Join(esp, "EFI", "Microsoft")
	if fallback := filepath.Join(esp, "EFI", "Boot", "bootx64.efi"); sameFile(fallback, filepath.Join(ms, "Boot", "bootmgfw.efi")) {
		// The firmware's fallback loader is Windows Boot Manager: put the
		// Linux shim and GRUB there instead.
		vendor := r.loaderVendor(esp)
		if vendor != "" {
			for _, f := range []string{"shimx64.efi", "grubx64.efi", "grub.cfg"} {
				data, err := os.ReadFile(filepath.Join(esp, "EFI", vendor, f))
				if err != nil {
					return "", fmt.Errorf("copy %s as the fallback loader: %w", f, err)
				}
				dst := filepath.Join(esp, "EFI", "Boot", f)
				if f == "shimx64.efi" {
					dst = fallback
				}
				if err := plainWrite(dst, data); err != nil {
					return "", err
				}
			}
		}
	}
	if err := os.RemoveAll(ms); err != nil {
		return "", fmt.Errorf("remove EFI/Microsoft: %w", err)
	}
	for _, f := range []string{"phase2-vmlinuz", "phase2-initramfs.img", "grubenv"} {
		if err := os.Remove(filepath.Join(esp, "EFI", "wootc", f)); err != nil && !os.IsNotExist(err) {
			return "", err
		}
	}
	for _, f := range []string{"/etc/wootc/bitlocker-key", "/etc/wootc/bitlocker-key.cred"} {
		_ = shredFile(r.p(f))
	}
	s.Stage = "done"
	if err := r.saveState(s); err != nil {
		return "", err
	}
	// The menu without the Phase 2 and Windows entries.
	if _, err := r.Sys.Run("wootc-esp-sync"); err != nil {
		return "", fmt.Errorf("rewrite the boot menu: %w", err)
	}
	return "done", nil
}

// loaderVendor is the EFI/<vendor> that holds the wootc grub.cfg next to a
// shim, other than EFI/Boot and EFI/Microsoft.
func (r *removeWindows) loaderVendor(esp string) string {
	cfgs, _ := filepath.Glob(filepath.Join(esp, "EFI", "*", "grub.cfg"))
	for _, c := range cfgs {
		dir := filepath.Dir(c)
		base := strings.ToLower(filepath.Base(dir))
		if base == "boot" || base == "microsoft" || base == "wootc" {
			continue
		}
		data, _ := os.ReadFile(c)
		if _, err := os.Stat(filepath.Join(dir, "shimx64.efi")); err == nil && strings.Contains(string(data), "# wootc") {
			return filepath.Base(dir)
		}
	}
	return ""
}

func sameFile(a, b string) bool {
	x, err1 := os.ReadFile(a)
	y, err2 := os.ReadFile(b)
	return err1 == nil && err2 == nil && len(x) > 0 && string(x) == string(y)
}

func shredFile(path string) error {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() {
		return err
	}
	if f, err := os.OpenFile(path, os.O_WRONLY, 0); err == nil {
		_, _ = f.Write(make([]byte, st.Size()))
		_ = f.Sync()
		f.Close()
	}
	return os.Remove(path)
}
