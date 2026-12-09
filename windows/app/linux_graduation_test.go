package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testGraduationRecord(state string) []byte {
	r := testLinuxRoomReceipt()
	return []byte(`{"schemaVersion":1,"state":"` + state + `","bootPartitionGuid":"` + r.BootPartitionGUID +
		`","rootPartitionGuid":"` + r.RootPartitionGUID + `","filesystem":"xfs","sourceBootUuid":"a","sourceRootUuid":"b","nativeBootUuid":"c","nativeRootUuid":"d"}`)
}

func TestGiveBackRefusesWhileLinuxRunsFromTheRoom(t *testing.T) {
	room := testLinuxRoomReceipt()
	notExist := &os.PathError{Op: "open", Path: "linux-graduation.json", Err: os.ErrNotExist}
	cases := []struct {
		name        string
		record      []byte
		readErr     error
		armed       bool
		removeLinux bool
		refuse      bool
	}{
		{"never armed, no record", nil, notExist, false, false, false},
		{"armed, record lost", nil, notExist, true, false, true},
		{"armed, record lost, remove Linux", nil, notExist, true, true, false},
		{"unreadable record", nil, errors.New("access denied"), true, false, true},
		{"copy interrupted", testGraduationRecord("copying"), nil, true, false, false},
		{"copy failed", testGraduationRecord("failed"), nil, true, false, false},
		{"move refused, nothing written", testGraduationRecord("refused"), nil, true, false, false},
		{"graduated", testGraduationRecord("graduated"), nil, true, false, true},
		{"graduated, remove Linux", testGraduationRecord("graduated"), nil, true, true, false},
		{"unknown state", testGraduationRecord("done"), nil, true, false, true},
		{"corrupt record", []byte(`{"schemaVersion":1,`), nil, true, false, true},
		{"record of other partitions", []byte(strings.Replace(string(testGraduationRecord("failed")), room.RootPartitionGUID, "66666666-6666-6666-6666-666666666666", 1)), nil, true, false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := linuxRoomGiveBackCheck(room, c.record, c.readErr, c.armed, c.removeLinux)
			if (err != nil) != c.refuse {
				t.Fatalf("refused=%v, want %v: %v", err != nil, c.refuse, err)
			}
		})
	}
}

func TestGrubEnvBlockIsTheFixedSizeGRUBReads(t *testing.T) {
	b, err := grubEnvBlock([][2]string{{"wootc_graduate", "a,b"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(b) != 1024 || !strings.HasPrefix(string(b), "# GRUB Environment Block\nwootc_graduate=a,b\n#") {
		t.Fatalf("block %q (%d bytes)", b[:60], len(b))
	}
	if strings.Trim(string(b[len("# GRUB Environment Block\nwootc_graduate=a,b\n"):]), "#") != "" {
		t.Fatal("padding is not '#'")
	}
	for _, bad := range [][2]string{{"a=b", "c"}, {"x", "line\nbreak"}, {"", "v"}, {"x", strings.Repeat("v", 1100)}} {
		if _, err := grubEnvBlock([][2]string{bad}); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestGraduationArgumentNamesBootThenRoot(t *testing.T) {
	r := testLinuxRoomReceipt()
	arg, err := linuxGraduationArgument(r)
	if err != nil || arg != r.BootPartitionGUID+","+r.RootPartitionGUID {
		t.Fatalf("%q %v", arg, err)
	}
	r.PartitionType = "ebd0a0a2-b9e5-4433-87c0-68b6b72699c7"
	if _, err := linuxGraduationArgument(r); err == nil {
		t.Fatal("an invalid room was armed")
	}
}

func TestOnlyAMenuWithTheHookCanGraduate(t *testing.T) {
	hook := "# wootc Phase 2\n" + grubGraduationHook + "\nmenuentry \"x\" {\n linux /EFI/wootc/phase2-vmlinuz ${wootc_graduate_args}\n}\n"
	if !grubConfigCanGraduate(hook) {
		t.Fatal("hook not recognised")
	}
	for _, cfg := range []string{
		"# wootc Phase 2\nmenuentry \"x\" {\n linux /EFI/wootc/phase2-vmlinuz\n}\n",
		strings.Replace(hook, "${wootc_graduate_args}", "", 1),
		strings.Replace(hook, "# wootc", "# other", 1),
	} {
		if grubConfigCanGraduate(cfg) {
			t.Fatalf("accepted %q", cfg)
		}
	}
}

// The real menus carry the hook the Windows side checks for.
func TestShippedMenusCarryTheGraduationHook(t *testing.T) {
	for _, path := range []string{"../payload/migration/wootc-esp-sync", "../payload/deployer/deploy.sh"} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), grubGraduationHook) || !strings.Contains(string(data), "{wootc_graduate_args}") {
			t.Fatalf("%s lacks the graduation hook", path)
		}
	}
}

// A finished give-back clears the arming marker too, or a later room would
// be refused as "already recorded" and a later give-back as "armed".
func TestFinishedGiveBackClearsTheArmingMarker(t *testing.T) {
	path := filepath.Join(t.TempDir(), linuxRoomReceiptName)
	receipt := testLinuxRoomReceipt()
	for _, suffix := range []string{"", ".removal", ".deleted", linuxGraduationArmedMark} {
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
	if err := finalizeLinuxRoomRemoval(path, receipt, read, os.Remove); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path + linuxGraduationArmedMark); !os.IsNotExist(err) {
		t.Fatalf("arming marker remains: %v", err)
	}
}

// Uninstall removes the native kernel pair and the GRUB environment block
// with the rest of EFI\wootc.
func TestESPCleanupClaimsTheNativeBootFiles(t *testing.T) {
	claims, err := legacyESPCleanupClaims(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"native-vmlinuz", "native-initramfs.img", "grubenv"} {
		if !claims["efi/wootc/"+name] || !legacyUnrecordedProductFile("efi/wootc/"+name) {
			t.Fatalf("%s is not claimed for cleanup", name)
		}
	}
}

func TestHeadlessGraduateArmsAndReports(t *testing.T) {
	if !isHeadlessInvocation([]string{"wootc.exe", "graduate"}) {
		t.Fatal("graduate is not a headless command")
	}
	defer func(saved func() error) { armLinuxGraduationFn = saved }(armLinuxGraduationFn)
	calls := 0
	armLinuxGraduationFn = func() error { calls++; return nil }
	if code := headlessGraduate(nil); code != 0 || calls != 1 {
		t.Fatalf("exit %d after %d arming calls", code, calls)
	}
	armLinuxGraduationFn = func() error { return errors.New("refused") }
	if code := headlessGraduate(nil); code != 1 {
		t.Fatalf("a refused arming exited %d", code)
	}
	if code := headlessGraduate([]string{"-no-such-flag"}); code != 2 {
		t.Fatalf("a bad flag exited %d", code)
	}
}

// The E2E reads this exit code: "kept the partitions" must mean this refusal,
// not any failure of uninstall (run 47502546559 passed on an ACL refusal).
func TestLinuxInRoomRefusalIsIdentifiable(t *testing.T) {
	err := linuxRoomGiveBackCheck(testLinuxRoomReceipt(), testGraduationRecord("graduated"), nil, true, false)
	if !errors.Is(fmt.Errorf("wrapped: %w", err), ErrLinuxInRoom) || exitLinuxInRoom == 1 || exitLinuxInRoom == 0 {
		t.Fatalf("refusal %v is not identifiable", err)
	}
	other := linuxRoomGiveBackCheck(testLinuxRoomReceipt(), nil, errors.New("access denied"), true, false)
	if errors.Is(other, ErrLinuxInRoom) {
		t.Fatal("an unreadable record reads as a graduated system")
	}
}

func TestGraduationRecordWithBootFilesystemDecodes(t *testing.T) {
	r := testLinuxRoomReceipt()
	data := []byte(`{"schemaVersion":1,"state":"graduated","bootPartitionGuid":"` + r.BootPartitionGUID + `","rootPartitionGuid":"` +
		r.RootPartitionGUID + `","filesystem":"xfs","bootFilesystem":"ext4","sourceBootUuid":"a","sourceRootUuid":"b","nativeBootUuid":"c","nativeRootUuid":"d"}`)
	if rec, err := decodeLinuxGraduationRecord(data); err != nil || rec.BootFilesystem != "ext4" {
		t.Fatalf("%+v %v", rec, err)
	}
}

// Run 47532598187: after the native boot the root partition was larger than
// its receipt, and the final give-back refused ("Linux room root size
// changed"). Only a room recorded as graduated may be checked with growth.
func TestOnlyAGraduatedRoomMayHaveGrown(t *testing.T) {
	room := testLinuxRoomReceipt()
	if !recordShowsGraduated(room, testGraduationRecord("graduated")) {
		t.Fatal("a graduated record of this room was not recognised")
	}
	for _, state := range []string{"copying", "failed", "refused"} {
		if recordShowsGraduated(room, testGraduationRecord(state)) {
			t.Fatalf("a %s record allowed growth", state)
		}
	}
	other := room
	other.RootPartitionGUID = "66666666-6666-6666-6666-666666666666"
	if recordShowsGraduated(other, testGraduationRecord("graduated")) {
		t.Fatal("a record of other partitions allowed growth")
	}
	if recordShowsGraduated(room, []byte("{")) {
		t.Fatal("a corrupt record allowed growth")
	}
	if strings.Contains(linuxRoomLocationCall(false), "AllowGrowth") ||
		strings.Contains(linuxRoomRemovalCall(true, false), "AllowGrowth") ||
		strings.Contains(linuxRoomRemovalCall(false, false), "AllowGrowth") {
		t.Fatal("a room that never graduated is checked with growth")
	}
	if !strings.HasSuffix(linuxRoomLocationCall(true), " -AllowGrowth") ||
		linuxRoomRemovalCall(true, true) != "Remove-WootcLinuxRoom -Receipt $receipt -ExplicitRemoval -AllowAbsent -DeferExtension -AllowGrowth" ||
		linuxRoomRemovalCall(false, true) != "Remove-WootcLinuxRoom -Receipt $receipt -ExplicitRemoval -AllowAbsent -AllowGrowth" {
		t.Fatal("a graduated room is not checked with growth")
	}
	// The policy script accepts the switch on both functions.
	policy, err := os.ReadFile("partition-policy-linux-room.ps1")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(policy), "[switch]$AllowGrowth") != 2 {
		t.Fatal("partition-policy-linux-room.ps1 does not take -AllowGrowth on both functions")
	}
}

func TestFinishedGiveBackClearsTheGraduatedMarker(t *testing.T) {
	path := filepath.Join(t.TempDir(), linuxRoomReceiptName)
	receipt := testLinuxRoomReceipt()
	for _, suffix := range []string{"", ".removal", ".deleted", linuxGraduatedMark} {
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
	if err := finalizeLinuxRoomRemoval(path, receipt, read, os.Remove); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path + linuxGraduatedMark); !os.IsNotExist(err) {
		t.Fatalf("graduated marker remains: %v", err)
	}
}
