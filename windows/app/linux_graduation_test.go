package main

import (
	"context"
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

// After the move, a plain uninstall would delete the boot entry and
// EFI\wootc that start Linux. Every uninstall refuses unless the person
// chose to give the space back and remove Linux (-remove-partition
// -remove-linux); -remove-linux alone does not delete the room and must
// still refuse.
func TestEveryUninstallRefusesWhileLinuxRunsFromTheRoom(t *testing.T) {
	room := testLinuxRoomReceipt()
	read := func() (LinuxRoomReceipt, error) { return room, nil }
	graduated := func(r LinuxRoomReceipt) error {
		return linuxRoomGiveBackCheck(r, testGraduationRecord("graduated"), nil, true, false)
	}
	for _, opts := range []UninstallOptions{
		{},
		{RemovePartition: true},
		{RemoveLinux: true},
		{DeleteRootDisk: true, RemoveLinux: true},
	} {
		if err := guardLinuxInRoom(read, graduated, opts); !errors.Is(err, ErrLinuxInRoom) {
			t.Fatalf("uninstall %+v over a graduated room was not refused: %v", opts, err)
		}
	}
	if err := guardLinuxInRoom(read, graduated, UninstallOptions{RemovePartition: true, RemoveLinux: true}); err != nil {
		t.Fatalf("giving the space back with -remove-linux was refused: %v", err)
	}
	armedMissingRecord := func(r LinuxRoomReceipt) error {
		return linuxRoomGiveBackCheck(r, nil, os.ErrNotExist, true, false)
	}
	if err := guardLinuxInRoom(read, armedMissingRecord, UninstallOptions{RemoveLinux: true}); err == nil {
		t.Fatal("-remove-linux without -remove-partition bypassed an armed room with a missing record")
	}
	if err := guardLinuxInRoom(read, armedMissingRecord, UninstallOptions{RemovePartition: true, RemoveLinux: true}); err != nil {
		t.Fatalf("-remove-partition -remove-linux over an armed room with a missing record was refused: %v", err)
	}
	for _, state := range []string{"failed", "refused"} {
		noLinux := func(r LinuxRoomReceipt) error {
			return linuxRoomGiveBackCheck(r, testGraduationRecord(state), nil, true, false)
		}
		if err := guardLinuxInRoom(read, noLinux, UninstallOptions{}); err != nil {
			t.Fatalf("a %s room without Linux in it blocked uninstall: %v", state, err)
		}
	}
	none := func() (LinuxRoomReceipt, error) { return LinuxRoomReceipt{}, os.ErrNotExist }
	if err := guardLinuxInRoom(none, graduated, UninstallOptions{}); err != nil {
		t.Fatalf("a PC without a room blocked uninstall: %v", err)
	}
	unsafe := func() (LinuxRoomReceipt, error) { return LinuxRoomReceipt{}, errors.New("not a regular file") }
	for _, opts := range []UninstallOptions{{}, {RemoveLinux: true}} {
		if err := guardLinuxInRoom(unsafe, graduated, opts); err == nil || errors.Is(err, ErrLinuxInRoom) {
			t.Fatalf("an unsafe room record with %+v: %v", opts, err)
		}
	}
}

func TestHeadlessUninstallExitsWithLinuxInRoomCode(t *testing.T) {
	defer func(saved func(context.Context, UninstallOptions) error) {
		uninstallWithFn = saved
	}(uninstallWithFn)

	var got UninstallOptions
	uninstallWithFn = func(_ context.Context, opts UninstallOptions) error {
		got = opts
		return guardLinuxInRoom(
			func() (LinuxRoomReceipt, error) { return testLinuxRoomReceipt(), nil },
			func(r LinuxRoomReceipt) error {
				return linuxRoomGiveBackCheck(r, testGraduationRecord("graduated"), nil, true, false)
			},
			opts,
		)
	}
	if code := headlessUninstall(nil); code != exitLinuxInRoom {
		t.Fatalf("plain uninstall exited %d, want %d", code, exitLinuxInRoom)
	}
	if got.RemoveLinux || got.RemovePartition {
		t.Fatalf("unexpected options on plain uninstall: %+v", got)
	}
	if code := headlessUninstall([]string{"-remove-partition"}); code != exitLinuxInRoom || !got.RemovePartition || got.RemoveLinux {
		t.Fatalf("uninstall -remove-partition exited %d with opts %+v, want %d", code, got, exitLinuxInRoom)
	}
	if code := headlessUninstall([]string{"-remove-linux"}); code != exitLinuxInRoom || !got.RemoveLinux || got.RemovePartition {
		t.Fatalf("uninstall -remove-linux exited %d with opts %+v, want %d", code, got, exitLinuxInRoom)
	}
	if code := headlessUninstall([]string{"-remove-partition", "-remove-linux"}); code != 0 || !got.RemovePartition || !got.RemoveLinux {
		t.Fatalf("uninstall -remove-partition -remove-linux exited %d with opts %+v", code, got)
	}

	uninstallWithFn = func(_ context.Context, _ UninstallOptions) error {
		return fmt.Errorf("wrapped: %w", ErrLinuxInRoom)
	}
	if code := headlessUninstall(nil); code != exitLinuxInRoom {
		t.Fatalf("wrapped ErrLinuxInRoom exited %d, want %d", code, exitLinuxInRoom)
	}

	uninstallWithFn = func(_ context.Context, _ UninstallOptions) error {
		return errors.New("other uninstall failure")
	}
	if code := headlessUninstall(nil); code != 1 {
		t.Fatalf("other failure exited %d, want 1", code)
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

// Run 48453878595: the installer leaves its deployer menu in EFI\redhat
// (written, never claimed); on a classic install the deployer claims and
// rewrites EFI\{<vendor>,fedora,wootc} only, so EFI\redhat keeps a menu
// without the hook that no boot reads. Only the menus wootc claims decide.
func TestUnclaimedStaleMenuDoesNotBlockGraduation(t *testing.T) {
	esp := t.TempDir()
	good := "# wootc Phase 2\n" + grubGraduationHook + "\nmenuentry \"x\" {\n linux /EFI/wootc/phase2-vmlinuz ${wootc_graduate_args}\n}\n"
	stale := "# wootc deployer\nmenuentry \"deploy\" {\n linux /EFI/wootc/deployer-vmlinuz\n}\n"
	write := func(rel, data string) {
		p := filepath.Join(esp, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, v := range []string{"almalinux", "fedora", "wootc"} {
		write("EFI/"+v+"/grub.cfg", good)
	}
	write("EFI/redhat/grub.cfg", stale)

	// No manifest (an install older than it): every wootc menu decides.
	if err := espMenuCanGraduate(esp); err == nil || !strings.Contains(err.Error(), "redhat") {
		t.Fatalf("without a manifest the stale menu must refuse, got %v", err)
	}
	write("EFI/wootc/wootc-owned.txt", "EFI/almalinux/grub.cfg\nEFI/fedora/grub.cfg\nEFI/wootc/grub.cfg\n")
	if err := espMenuCanGraduate(esp); err != nil {
		t.Fatalf("an unclaimed stale menu blocked graduation: %v", err)
	}
	// A claimed menu without the hook still refuses.
	write("EFI/fedora/grub.cfg", stale)
	if err := espMenuCanGraduate(esp); err == nil || !strings.Contains(err.Error(), "fedora") {
		t.Fatalf("a claimed stale menu must refuse, got %v", err)
	}
	// A manifest that claims no wootc menu falls back to every wootc menu.
	write("EFI/fedora/grub.cfg", good)
	write("EFI/wootc/wootc-owned.txt", "EFI/wootc/phase2-vmlinuz\n")
	if err := espMenuCanGraduate(esp); err == nil || !strings.Contains(err.Error(), "redhat") {
		t.Fatalf("with no claimed menu every wootc menu must decide, got %v", err)
	}
}

// A composefs system (Bluefin Dakota, upstream #232) boots Phase 2 through the
// deployer kernel and phase2-overlay.cpio; wootc-cfs-boot writes its menu.
func TestComposefsPhase2MenuCanGraduate(t *testing.T) {
	esp := t.TempDir()
	cfs := wootcGrubOwnership + " Phase 2 (composefs): bootc's entries\nset default=0\n" +
		"if [ -f /EFI/wootc/grubenv ]; then\n    " + grubGraduationHook + " wootc_varmove\nfi\n" +
		"menuentry 'Bluefin' {\n    linux /EFI/wootc/deployer-vmlinuz root=UUID=x rw loop=/wootc/disks/root.disk ${wootc_graduate_args}\n" +
		"    initrd /EFI/wootc/phase2-overlay.cpio /EFI/wootc/bootc_composefs-a-initrd\n}\n"
	cfgPath := filepath.Join(esp, "EFI", "fedora", "grub.cfg")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte(cfs), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := espMenuCanGraduate(esp); err != nil {
		t.Fatalf("the composefs menu was refused: %v", err)
	}
	old := strings.Replace(cfs, " ${wootc_graduate_args}", "", 1)
	if err := os.WriteFile(cfgPath, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := espMenuCanGraduate(esp); err == nil {
		t.Fatal("a composefs menu without the hook was accepted")
	}
}

// The composefs move copies root only: the record's /boot pair is empty.
func TestComposefsGraduationRecordDecodes(t *testing.T) {
	r := testLinuxRoomReceipt()
	data := []byte(`{"schemaVersion":1,"state":"graduated","bootPartitionGuid":"` + r.BootPartitionGUID + `","rootPartitionGuid":"` +
		r.RootPartitionGUID + `","filesystem":"ext4","sourceBootUuid":"","sourceRootUuid":"b","nativeBootUuid":"","nativeRootUuid":"d"}`)
	if !recordShowsGraduated(r, data) {
		t.Fatal("a graduated composefs record does not read as graduated")
	}
}
