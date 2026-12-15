package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const cfsDigest = "v1-sha512-12:703c0c33"

// newComposefsFixture is the Dakota layout: root.disk has an ESP and one
// ext4 root, with bootc's entries in the /boot folder of root and the fstab
// of each deployment under state/deploy (run 49226101782).
func newComposefsFixture(t *testing.T) *fixture {
	fx := newFixture(t)
	os.Remove(filepath.Join(fx.root, "sys/class/block/loop0p3"))
	os.RemoveAll(filepath.Join(fx.root, "sys/devices/virtual/loop0/loop0p3"))
	os.Remove(fx.dev("loop0p3"))
	os.Remove(fx.dev("disk/by-uuid/" + srcRootFS))
	writeGPT(t, fx.dev("loop0"), "99999999-0000-0000-0000-000000000000", []part{
		{espType, "dddddddd-0000-0000-0000-000000000001", 2048, 2048},
		{"4f68bce3-e8cd-4db1-96e7-fbcaf984b709", "dddddddd-0000-0000-0000-000000000003", 4096, 6144},
	}, 10240+2048)
	writeFile(t, fx.dev("loop0p2"), ext4Image(t, srcRootFS, 3*mib, 0xc0))
	os.Symlink("../../loop0p2", fx.dev("disk/by-uuid/"+srcRootFS))
	fx.env.Cmdline = "BOOT_IMAGE=/EFI/wootc/deployer-vmlinuz root=UUID=" + srcRootFS + " rw composefs.digest=" + cfsDigest +
		" wootc.host_uuid=0123 loop=/wootc/disks/root.disk wootc.graduate=" + bootGUID + "," + rootGUID
	fx.tools.trees = map[string]map[string]string{
		fx.dev("vda3"): {
			"state/deploy/703c0c33/etc/fstab": "UUID=" + strings.ToLower(espVolID) + " /boot/efi vfat umask=0077 0 2\n",
			"boot/loader/entries/bootc_composefs-1.conf": "title Bluefin\nlinux /boot/bootc_composefs-703c0c33/vmlinuz\n" +
				"initrd /boot/bootc_composefs-703c0c33/initrd\n" +
				"options root=UUID=" + srcRootFS + " rw composefs.digest=" + cfsDigest + " wootc.host_uuid=0123 loop=/wootc/disks/root.disk\n",
		},
	}
	return fx
}

func TestComposefsGraduationMovesRootOnly(t *testing.T) {
	fx := newComposefsFixture(t)
	srcRoot := fx.read("loop0p2")
	emptyBoot := fx.read("vda2")
	mustRun(t, fx)
	rec := fx.record()
	if rec.State != stateGraduated || rec.Filesystem != "ext4" || rec.SourceRootUUID != srcRootFS {
		t.Fatalf("record %+v", rec)
	}
	// No /boot filesystem moved: the /boot pair of the record stays empty,
	// which wootc-esp-sync and the harness read as a composefs system.
	if rec.BootFilesystem != "" || rec.SourceBootUUID != "" || rec.NativeBootUUID != "" {
		t.Fatalf("a composefs record names a /boot copy: %+v", rec)
	}
	if !validGUID(rec.NativeRootUUID) || rec.NativeRootUUID == srcRootFS {
		t.Fatalf("root copy UUID %q", rec.NativeRootUUID)
	}
	if !bytes.Equal(fx.read("vda2"), emptyBoot) {
		t.Fatal("the /boot partition of the room changed")
	}
	got := fx.read("vda3")
	if probeFS(bytes.NewReader(got)).UUID != rec.NativeRootUUID {
		t.Fatal("the root copy does not carry its new UUID")
	}
	// Byte for byte the source apart from the ext4 UUID field.
	if !bytes.Equal(got[:1024+104], srcRoot[:1024+104]) || !bytes.Equal(got[1024+120:len(srcRoot)], srcRoot[1024+120:]) {
		t.Fatal("the root partition is not a copy of root.disk's root")
	}
	if !bytes.Equal(fx.read("loop0p2"), srcRoot) {
		t.Fatal("the graduation changed root.disk")
	}
	files := fx.tools.files[fx.dev("vda3")]
	bls := files["boot/loader/entries/bootc_composefs-1.conf"]
	want := "options root=UUID=" + rec.NativeRootUUID + " rw composefs.digest=" + cfsDigest + " wootc.host_uuid=0123\n"
	if !strings.Contains(bls, want) || !strings.Contains(bls, "linux /boot/bootc_composefs-703c0c33/vmlinuz\n") {
		t.Fatalf("boot entry not updated:\n%s", bls)
	}
	if fstab := files["state/deploy/703c0c33/etc/fstab"]; !strings.HasPrefix(fstab, "# wootc-graduate: this device stays in root.disk: UUID=abcd-1234 /boot/efi") {
		t.Fatalf("the deployment fstab still mounts root.disk's ESP:\n%s", fstab)
	}
	calls := strings.Join(fx.tools.calls, ";")
	if calls != "mount vda3;umount vda3;uuid vda3 "+rec.NativeRootUUID {
		t.Fatalf("calls %s", calls)
	}
}

func TestWithoutComposefsAMissingBootStillRefuses(t *testing.T) {
	fx := newComposefsFixture(t)
	fx.env.Cmdline = strings.Replace(fx.env.Cmdline, " composefs.digest="+cfsDigest, "", 1)
	expectRefusal(t, fx, "0 /boot candidates")
}

func TestComposefsRefusesWhenTheBootPartitionIsNotEmpty(t *testing.T) {
	fx := newComposefsFixture(t)
	writeFile(t, fx.dev("vda2"), ext4Image(t, "12345678-1234-4234-8234-123456789abc", 2*mib, 0))
	expectRefusal(t, fx, "not empty")
}

func TestComposefsCopyWithoutBootEntriesFails(t *testing.T) {
	fx := newComposefsFixture(t)
	delete(fx.tools.trees[fx.dev("vda3")], "boot/loader/entries/bootc_composefs-1.conf")
	if err := fx.env.run(); err == nil || !strings.Contains(err.Error(), "no boot entries") {
		t.Fatalf("want the missing entries to fail the move, got %v", err)
	}
	if rec := fx.record(); rec.State != stateFailed {
		t.Fatalf("record %+v", rec)
	}
	if probeFS(bytes.NewReader(fx.read("vda3"))).Type != "" {
		t.Fatal("a failed move left a recognisable root copy")
	}
}

func TestComposefsCmdline(t *testing.T) {
	for cmd, want := range map[string]bool{
		"root=UUID=x composefs=abc":           true,
		"root=UUID=x composefs.digest=v1:abc": true,
		"root=UUID=x ostree=/ostree/boot.1/x": false,
		"root=UUID=x composefs_extra=1 rw":    false,
	} {
		if composefsCmdline(cmd) != want {
			t.Errorf("%q: want %v", cmd, want)
		}
	}
}
