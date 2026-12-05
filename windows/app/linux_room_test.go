package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testGiB = uint64(1) << 30

func testLinuxRoomReceipt() LinuxRoomReceipt {
	return LinuxRoomReceipt{
		SchemaVersion:          1,
		DiskGUID:               "22222222-2222-2222-2222-222222222222",
		SourceCPartitionGUID:   "33333333-3333-3333-3333-333333333333",
		SourceCSizeBeforeBytes: 200 * testGiB,
		BootPartitionGUID:      "44444444-4444-4444-4444-444444444444",
		BootSizeBytes:          linuxRoomBootBytes,
		RootPartitionGUID:      "55555555-5555-5555-5555-555555555555",
		RootSizeBytes:          40 * testGiB,
		PartitionType:          linuxRoomPartitionType,
		CreatedAt:              "2026-12-04T00:00:00Z",
	}
}

func TestLinuxRoomReceiptRequiresTwoDedicatedLinuxPartitions(t *testing.T) {
	if err := testLinuxRoomReceipt().validate(); err != nil {
		t.Fatalf("valid receipt refused: %v", err)
	}
	tests := map[string]func(*LinuxRoomReceipt){
		"schema":              func(r *LinuxRoomReceipt) { r.SchemaVersion = 2 },
		"zero GUID":           func(r *LinuxRoomReceipt) { r.DiskGUID = "00000000-0000-0000-0000-000000000000" },
		"invalid GUID":        func(r *LinuxRoomReceipt) { r.RootPartitionGUID = "{55555555-5555-5555-5555-555555555555}" },
		"boot is Windows":     func(r *LinuxRoomReceipt) { r.BootPartitionGUID = r.SourceCPartitionGUID },
		"root is Windows":     func(r *LinuxRoomReceipt) { r.RootPartitionGUID = r.SourceCPartitionGUID },
		"boot is root":        func(r *LinuxRoomReceipt) { r.RootPartitionGUID = r.BootPartitionGUID },
		"basic data type":     func(r *LinuxRoomReceipt) { r.PartitionType = "ebd0a0a2-b9e5-4433-87c0-68b6b72699c7" },
		"boot size":           func(r *LinuxRoomReceipt) { r.BootSizeBytes = 512 << 20 },
		"root too small":      func(r *LinuxRoomReceipt) { r.RootSizeBytes = 19 * testGiB },
		"root not whole GiB":  func(r *LinuxRoomReceipt) { r.RootSizeBytes = 40*testGiB + 1 },
		"Windows size":        func(r *LinuxRoomReceipt) { r.SourceCSizeBeforeBytes = 41 * testGiB },
		"timestamp":           func(r *LinuxRoomReceipt) { r.CreatedAt = "yesterday" },
		"uppercase GUID form": func(r *LinuxRoomReceipt) { r.BootPartitionGUID = "AAAAAAAA-4444-4444-4444-444444444444" },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			r := testLinuxRoomReceipt()
			mutate(&r)
			if r.validate() == nil {
				t.Fatal("unsafe receipt accepted")
			}
		})
	}
}

func TestLinuxRoomReceiptRejectsMalformedRecords(t *testing.T) {
	data, err := json.Marshal(testLinuxRoomReceipt())
	if err != nil {
		t.Fatal(err)
	}
	if receipt, err := decodeLinuxRoomReceipt(data); err != nil || receipt != testLinuxRoomReceipt() {
		t.Fatalf("receipt roundtrip: %v", err)
	}
	for _, bad := range [][]byte{
		append(append([]byte{}, data...), []byte(" {}")...),
		[]byte(strings.Repeat(" ", 4097)),
		[]byte(strings.Replace(string(data), `"schemaVersion":1`, `"unknown":true,"schemaVersion":1`, 1)),
		[]byte(`{}`),
	} {
		if _, err := decodeLinuxRoomReceipt(bad); err == nil {
			t.Fatalf("malformed receipt accepted: %.40s", bad)
		}
	}
}

// Stage 3 reads the partition GUIDs under these names; renaming one breaks
// the handoff silently, so the JSON keys are part of the contract.
func TestLinuxRoomReceiptNamesThePartitionGUIDsForLinux(t *testing.T) {
	data, err := json.Marshal(testLinuxRoomReceipt())
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"bootPartitionGuid", "rootPartitionGuid", "diskGuid", "bootSizeBytes", "rootSizeBytes", "partitionType"} {
		if _, ok := fields[key]; !ok {
			t.Errorf("receipt JSON lacks %q", key)
		}
	}
}

func TestLinuxRoomReceiptPreservesExistingAuthority(t *testing.T) {
	path := filepath.Join(t.TempDir(), linuxRoomReceiptName)
	receipt := testLinuxRoomReceipt()
	if err := persistNewLinuxRoomReceipt(path, receipt); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	replacement := receipt
	replacement.RootPartitionGUID = "66666666-6666-6666-6666-666666666666"
	if err := persistNewLinuxRoomReceipt(path, replacement); err == nil {
		t.Fatal("existing ownership replaced")
	}
	if actual, _ := os.ReadFile(path); string(actual) != string(original) {
		t.Fatal("prior authority changed")
	}
	invalid := receipt
	invalid.SchemaVersion = 0
	if err := persistNewLinuxRoomReceipt(filepath.Join(t.TempDir(), "invalid.json"), invalid); err == nil {
		t.Fatal("invalid receipt persisted")
	}
}

func TestLinuxRoomReceiptDoesNotFollowExistingSymlink(t *testing.T) {
	dir := t.TempDir()
	foreign := filepath.Join(dir, "foreign")
	path := filepath.Join(dir, linuxRoomReceiptName)
	if err := os.WriteFile(foreign, []byte("foreign bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(foreign, path); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := persistNewLinuxRoomReceipt(path, testLinuxRoomReceipt()); err == nil {
		t.Fatal("followed symlink")
	}
	if actual, _ := os.ReadFile(foreign); string(actual) != "foreign bytes" {
		t.Fatal("foreign target modified")
	}
}

func TestLinuxRoomReceiptPowerShellDeclarationCarriesTheReceipt(t *testing.T) {
	declaration, err := linuxRoomReceiptPowerShell(testLinuxRoomReceipt())
	if err != nil || !strings.HasPrefix(declaration, "$receipt = ") || strings.Contains(declaration, "\"") {
		t.Fatalf("declaration %q: %v", declaration, err)
	}
	bad := testLinuxRoomReceipt()
	bad.PartitionType = ""
	if _, err := linuxRoomReceiptPowerShell(bad); err == nil {
		t.Fatal("invalid receipt declared to PowerShell")
	}
}

func TestLinuxRoomRemovalCompletionCleanupRetries(t *testing.T) {
	for _, failSuffix := range []string{".removal", ".deleted", "", ".complete"} {
		t.Run("failure-at-"+failSuffix, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), linuxRoomReceiptName)
			receipt := testLinuxRoomReceipt()
			for _, suffix := range []string{"", ".removal", ".deleted"} {
				if err := persistNewLinuxRoomReceipt(path+suffix, receipt); err != nil {
					t.Fatal(err)
				}
			}
			read := func(path string) (LinuxRoomReceipt, error) {
				data, err := os.ReadFile(path)
				if err != nil {
					return LinuxRoomReceipt{}, err
				}
				return decodeLinuxRoomReceipt(data)
			}
			failed := false
			remove := func(candidate string) error {
				if !failed && candidate == path+failSuffix {
					failed = true
					return os.ErrPermission
				}
				return os.Remove(candidate)
			}
			if err := finalizeLinuxRoomRemoval(path, receipt, read, remove); err == nil {
				t.Fatal("cleanup failure was hidden")
			}
			if authority, err := read(path + ".complete"); err != nil || authority != receipt {
				t.Fatalf("verified completion lost: %v", err)
			}
			if err := finalizeLinuxRoomRemoval(path, receipt, read, os.Remove); err != nil {
				t.Fatalf("safe cleanup retry: %v", err)
			}
			for _, suffix := range []string{"", ".removal", ".deleted", ".complete"} {
				if _, err := os.Lstat(path + suffix); !os.IsNotExist(err) {
					t.Fatalf("receipt remains: %s %v", suffix, err)
				}
			}
		})
	}
}

// Completion needs an observed deletion that names the same partitions.
func TestLinuxRoomRemovalCompletionNeedsAMatchingDeletion(t *testing.T) {
	path := filepath.Join(t.TempDir(), linuxRoomReceiptName)
	receipt := testLinuxRoomReceipt()
	if err := persistNewLinuxRoomReceipt(path, receipt); err != nil {
		t.Fatal(err)
	}
	read := func(path string) (LinuxRoomReceipt, error) {
		data, err := os.ReadFile(path)
		if err != nil {
			return LinuxRoomReceipt{}, err
		}
		return decodeLinuxRoomReceipt(data)
	}
	if err := finalizeLinuxRoomRemoval(path, receipt, read, os.Remove); err == nil {
		t.Fatal("completion recorded without an observed deletion")
	}
	other := receipt
	other.RootPartitionGUID = "66666666-6666-6666-6666-666666666666"
	if err := persistNewLinuxRoomReceipt(path+".deleted", other); err != nil {
		t.Fatal(err)
	}
	if err := finalizeLinuxRoomRemoval(path, receipt, read, os.Remove); err == nil {
		t.Fatal("completion recorded for another deletion")
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("creation receipt lost after a refused completion: %v", err)
	}
}

func TestLinuxRoomSpaceDecision(t *testing.T) {
	const disk = 40
	room := linuxRoomBytes(disk)
	if room != linuxRoomBootBytes+disk*testGiB+linuxRoomSlackBytes {
		t.Fatalf("room = %d", room)
	}
	headroom := uint64(linuxRoomWindowsHeadroomGiB) * testGiB
	alsoOnC := uint64(disk+22) * testGiB
	exact := room + alsoOnC + headroom
	if err := checkLinuxRoomWith(disk, exact, alsoOnC); err != nil {
		t.Fatalf("exact fit refused: %v", err)
	}
	for name, c := range map[string]struct{ free, also uint64 }{
		"one byte short":       {exact - 1, alsoOnC},
		"room only, too small": {room + headroom - 1, 0},
	} {
		err := checkLinuxRoomWith(disk, c.free, c.also)
		if err == nil {
			t.Fatalf("%s: accepted", name)
		}
		// The person is not technical: the refusal names no partitions.
		if strings.Contains(strings.ToLower(err.Error()), "partition") {
			t.Fatalf("%s: refusal uses partition jargon", name)
		}
	}
	if err := checkLinuxRoomWith(19, 1<<62, 0); err == nil {
		t.Fatal("a Linux disk below the minimum was accepted")
	}
}

func TestCheckLinuxRoomRefusesARecordedRoomAndCountsRootDiskOnC(t *testing.T) {
	t.Setenv("WOOTC_PRELOAD", "0")
	oldFree, oldLookup, oldRecorded := storageFreeBytesFn, imageSizeLookup, linuxRoomRecordedFn
	defer func() { storageFreeBytesFn, imageSizeLookup, linuxRoomRecordedFn = oldFree, oldLookup, oldRecorded }()
	imageSizeLookup = func(context.Context, string) (int64, error) { return deckCompressedBytes, nil }
	var asked []string
	free := uint64(0)
	storageFreeBytesFn = func(drive string) (uint64, bool) { asked = append(asked, drive); return free, true }
	linuxRoomRecordedFn = func() (bool, error) { return false, nil }

	cfg := InstallConfig{ImageRef: "ghcr.io/tuna-os/yellowfin:gnome", DiskSizeGB: 40, StorageDrive: "D", ReplaceWindows: true}
	roomOnly := linuxRoomBytes(40) + uint64(linuxRoomWindowsHeadroomGiB)*testGiB
	free = roomOnly
	if err := checkLinuxRoom(context.Background(), cfg); err != nil {
		t.Fatalf("root.disk on D: still counted against C:: %v", err)
	}
	if len(asked) != 1 || asked[0] != "C" {
		t.Fatalf("free space read from %v, want C", asked)
	}
	cfg.StorageDrive = "C"
	if err := checkLinuxRoom(context.Background(), cfg); err == nil {
		t.Fatal("root.disk and its working space on C: were not counted")
	}
	free = 1 << 50
	if err := checkLinuxRoom(context.Background(), cfg); err != nil {
		t.Fatalf("ample space refused: %v", err)
	}

	linuxRoomRecordedFn = func() (bool, error) { return true, nil }
	if err := checkLinuxRoom(context.Background(), cfg); err == nil {
		t.Fatal("a second room was accepted while an earlier one is recorded")
	}
	unreadable := errors.New("receipt directory unsafe")
	linuxRoomRecordedFn = func() (bool, error) { return false, unreadable }
	if err := checkLinuxRoom(context.Background(), cfg); !errors.Is(err, unreadable) {
		t.Fatalf("unreadable record not refused: %v", err)
	}
}

func TestInstallPolicyChecksTheRoomOnlyForReplaceWindows(t *testing.T) {
	var roomChecks int
	refused := errors.New("room refused")
	policy := installPolicy{
		support:       SupportPolicy{ExperimentalImages: true, BitLockerSupported: true, ReplaceWindowsOffered: true},
		systemInfo:    func() SystemInfo { return SystemInfo{} },
		checkPlatform: func(InstallConfig) error { return nil },
		checkSpace:    func(context.Context, InstallConfig) error { return nil },
		checkRoom:     func(context.Context, InstallConfig) error { roomChecks++; return refused },
		profiles:      func(string, []ProfileAccount) ([]ProfileAccount, error) { return nil, nil },
	}
	if _, err := policy.validate(context.Background(), InstallConfig{Username: "alice"}); err != nil || roomChecks != 0 {
		t.Fatalf("beside-Windows plan: err=%v room checks=%d", err, roomChecks)
	}
	if _, err := policy.validate(context.Background(), InstallConfig{Username: "alice", ReplaceWindows: true}); !errors.Is(err, refused) || roomChecks != 1 {
		t.Fatalf("replace-Windows plan: err=%v room checks=%d", err, roomChecks)
	}
	policy.checkRoom = nil
	if _, err := policy.validate(context.Background(), InstallConfig{Username: "alice", ReplaceWindows: true}); err == nil {
		t.Fatal("replace-Windows plan accepted without a room check")
	}
}

// "Replace Windows" is offered on no channel until the stages that use the
// room exist (#35); only the E2E drive mode offers it, to keep it tested.
func TestReplaceWindowsIsOfferedOnlyInDriveMode(t *testing.T) {
	for _, channel := range []string{"alpha", "beta", "stable"} {
		if supportPolicyFor(channel, Branding{}, false).ReplaceWindowsOffered {
			t.Fatalf("%s offers Replace Windows to people", channel)
		}
		if !supportPolicyFor(channel, Branding{}, true).ReplaceWindowsOffered {
			t.Fatalf("%s drive mode does not offer Replace Windows to the E2E", channel)
		}
	}
	var roomChecks int
	policy := installPolicy{
		support:       supportPolicyFor("stable", Branding{}, false),
		systemInfo:    func() SystemInfo { return SystemInfo{} },
		checkPlatform: func(InstallConfig) error { return nil },
		checkSpace:    func(context.Context, InstallConfig) error { return nil },
		checkRoom:     func(context.Context, InstallConfig) error { roomChecks++; return nil },
		profiles:      func(string, []ProfileAccount) ([]ProfileAccount, error) { return nil, nil },
	}
	if _, err := policy.validate(context.Background(), InstallConfig{Username: "alice", ReplaceWindows: true}); err == nil || roomChecks != 0 {
		t.Fatalf("a plan the policy does not offer was accepted: err=%v room checks=%d", err, roomChecks)
	}
}

func TestNativeInstallPlanCarriesReplaceWindows(t *testing.T) {
	with := strings.Replace(nativeInstallPlanFixture, `"windowsLook":false`, `"windowsLook":false,"replaceWindows":true`, 1)
	plan, err := decodeNativeInstallPlan(json.RawMessage(with))
	if err != nil || !plan.ReplaceWindows {
		t.Fatalf("replace-Windows plan: %+v %v", plan, err)
	}
	plan, err = decodeNativeInstallPlan(json.RawMessage(nativeInstallPlanFixture))
	if err != nil || plan.ReplaceWindows {
		t.Fatalf("plan without the choice must install beside Windows: %+v %v", plan, err)
	}
	for _, bad := range []string{
		strings.Replace(nativeInstallPlanFixture, `"windowsLook":false`, `"windowsLook":false,"replaceWindows":null`, 1),
		strings.Replace(nativeInstallPlanFixture, `"windowsLook":false`, `"windowsLook":false,"replaceWindows":"yes"`, 1),
		strings.Replace(nativeInstallPlanFixture, `"windowsLook":false`, `"windowsLook":false,"replaceWindows":true,"replaceWindows":true`, 1),
	} {
		if _, err := decodeNativeInstallPlan(json.RawMessage(bad)); err == nil {
			t.Fatalf("malformed choice accepted: %s", bad)
		}
	}
}

func TestNativeMaintenanceGivesBackTheLinuxRoomOnlyWhenVerified(t *testing.T) {
	plan := NativeMaintenancePlan{Action: nativeMaintenanceUninstall, RemovePartition: true}
	info := UninstallInfo{Found: true, Orphaned: true, StorageDrive: "C"}
	if _, err := admitNativeMaintenance(plan, nativeMaintenanceObservation{Info: info}); err == nil {
		t.Fatal("give-back admitted without any verified space")
	}
	info.LinuxRoomReason = "kept for a reason"
	if _, err := admitNativeMaintenance(plan, nativeMaintenanceObservation{Info: info}); err == nil || !strings.Contains(err.Error(), info.LinuxRoomReason) {
		t.Fatalf("the engine's reason was not passed on: %v", err)
	}
	info.LinuxRoomReason = ""
	info.LinuxRoom, info.LinuxRoomGB = true, 41
	facts, err := admitNativeMaintenance(plan, nativeMaintenanceObservation{Info: info})
	if err != nil {
		t.Fatalf("verified space refused: %v", err)
	}
	changed := info
	changed.LinuxRoomGB = 61
	if other, _ := admitNativeMaintenance(plan, nativeMaintenanceObservation{Info: changed}); other == facts {
		t.Fatal("a changed room does not change the admitted facts")
	}
	if got := linuxRoomGrantGB(plan, info); got != 41 {
		t.Fatalf("grant names %v GB", got)
	}
	if got := linuxRoomGrantGB(NativeMaintenancePlan{Action: nativeMaintenanceUninstall}, info); got != 0 {
		t.Fatalf("a keep-the-space uninstall names %v GB", got)
	}
}

// The room's file on the storage volume is an install output, and the data
// partition audit must know it as a product file.
func TestLinuxRoomHandoffIsAKnownInstallFile(t *testing.T) {
	root := t.TempDir()
	if hasInstallAttempt(root) {
		t.Fatal("empty root reported as an install attempt")
	}
	if err := os.MkdirAll(filepath.Join(root, "install"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "install", linuxRoomHandoffName), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !hasInstallAttempt(root) {
		t.Fatal("the Linux room copy is not an install attempt")
	}
	policy, err := os.ReadFile("partition-policy.ps1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(policy), "'wootc/install/"+linuxRoomHandoffName+"'") {
		t.Fatal("the partition contents audit does not list the Linux room copy")
	}
}

// Windows passes the embedded policy on the powershell.exe command line,
// which holds at most 32767 characters.
func TestLinuxRoomPolicyFitsTheWindowsCommandLine(t *testing.T) {
	total := 0
	for _, name := range []string{"partition-policy.ps1", "partition-policy-linux-room.ps1"} {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range data {
			if b > 0x7e || (b < 0x20 && b != '\n' && b != '\r' && b != '\t') {
				t.Fatalf("%s holds a byte that is not printable ASCII", name)
			}
		}
		total += len(data)
	}
	if total > 28000 {
		t.Fatalf("policy scripts are %d bytes; the command line leaves too little room", total)
	}
}
