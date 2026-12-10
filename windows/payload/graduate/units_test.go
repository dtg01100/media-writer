package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRewriteFstabKeepsUnrelatedLines(t *testing.T) {
	in := "UUID=AAAA /boot xfs defaults 1 2\n/dev/disk/by-uuid/bbbb / xfs defaults 0 0\nPARTUUID=cccc /x vfat defaults 0 0\nLABEL=data /data xfs defaults 0 0\n"
	out := rewriteFstab(in, map[string]string{"aaaa": "1111", "bbbb": "2222"}, map[string]bool{"cccc": true})
	want := "UUID=1111 /boot xfs defaults 1 2\n/dev/disk/by-uuid/2222 / xfs defaults 0 0\n# wootc-graduate: this device stays in root.disk: PARTUUID=cccc /x vfat defaults 0 0\nLABEL=data /data xfs defaults 0 0\n"
	if out != want {
		t.Fatalf("got\n%s", out)
	}
}

func TestRewriteBLSDropsLoopArguments(t *testing.T) {
	in := "title x\noptions root=UUID=old rw loop=/wootc/disks/root.disk wootc.graduate=a,b quiet\n"
	out := rewriteBLS(in, "old", "new", "ob", "nb")
	if out != "title x\noptions root=UUID=new rw quiet\n" {
		t.Fatalf("got %q", out)
	}
}

func TestProbeFSRecognisesSignatures(t *testing.T) {
	if s := probeFS(bytes.NewReader(make([]byte, 70000))); s.Type != "" {
		t.Fatalf("zeros probed as %+v", s)
	}
	ext := make([]byte, 4096)
	ext[1024+56], ext[1024+57] = 0x53, 0xef
	copy(ext[1024+104:], []byte{0xde, 0xad, 0xbe, 0xef, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12})
	if s := probeFS(bytes.NewReader(ext)); s.Type != "ext4" || s.UUID != "deadbeef-0102-0304-0506-0708090a0b0c" {
		t.Fatalf("ext4 probed as %+v", s)
	}
	btrfs := make([]byte, 70000)
	copy(btrfs[65536+64:], "_BHRfS_M")
	if s := probeFS(bytes.NewReader(btrfs)); s.Type != "btrfs" {
		t.Fatalf("btrfs probed as %+v", s)
	}
	if s := probeFS(bytes.NewReader(vfatImage(4096))); s.Type != "vfat" || s.UUID != "ABCD-1234" {
		t.Fatalf("vfat probed as %+v", s)
	}
}

func TestParseGraduateArg(t *testing.T) {
	if _, _, err := parseGraduateArg("BBBBBBBB-0000-0000-0000-000000000002,cccccccc-0000-0000-0000-000000000003"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "x,y", bootGUID, bootGUID + "," + bootGUID, bootGUID + "," + rootGUID + ",z"} {
		if _, _, err := parseGraduateArg(bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

// The staged closure runs through its own loader; without a loader the
// initrd's tool (from PATH) is used.
func TestLookToolPrefersTheStagedClosure(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "lib"), 0o755)
	os.WriteFile(filepath.Join(dir, "tune2fs"), []byte("x"), 0o755)
	if _, _, ok := lookToolIn(dir, "tune2fs"); ok {
		if p, _, _ := lookToolIn(dir, "tune2fs"); strings.HasPrefix(p, dir) {
			t.Fatal("a staged tool without its loader was used")
		}
	}
	os.WriteFile(filepath.Join(dir, "lib", "ld.so"), []byte("x"), 0o755)
	path, prefix, ok := lookToolIn(dir, "tune2fs")
	if !ok || path != filepath.Join(dir, "lib", "ld.so") ||
		strings.Join(prefix, " ") != "--library-path "+filepath.Join(dir, "lib")+" "+filepath.Join(dir, "tune2fs") {
		t.Fatalf("%s %v %v", path, prefix, ok)
	}
}
