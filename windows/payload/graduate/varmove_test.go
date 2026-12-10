//go:build linux

package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestCopyTreeKeepsLinksModesTimesAndXattrs(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(src, "home/alice/doc.txt"), []byte("hello"))
	os.Chmod(filepath.Join(src, "home/alice/doc.txt"), 0o640)
	os.Link(filepath.Join(src, "home/alice/doc.txt"), filepath.Join(src, "home/alice/hard.txt"))
	os.Symlink("doc.txt", filepath.Join(src, "home/alice/link"))
	os.MkdirAll(filepath.Join(src, "lib/empty"), 0o711)
	syscall.Mkfifo(filepath.Join(src, "lib/fifo"), 0o600)
	old := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	os.Chtimes(filepath.Join(src, "home/alice/doc.txt"), old, old)
	x := linkXattrs{}
	xattrs := x.Set(filepath.Join(src, "home/alice/doc.txt"), "user.wootc", []byte("label")) == nil

	if err := copyTree(src, dst, x); err != nil {
		t.Fatal(err)
	}
	if err := compareTrees(src, dst); err != nil {
		t.Fatal(err)
	}
	a, _ := os.Stat(filepath.Join(dst, "home/alice/doc.txt"))
	b, _ := os.Stat(filepath.Join(dst, "home/alice/hard.txt"))
	if !os.SameFile(a, b) {
		t.Fatal("a hard link became two files")
	}
	if a.Mode().Perm() != 0o640 || !a.ModTime().Equal(old) {
		t.Fatalf("mode %v time %v", a.Mode(), a.ModTime())
	}
	if l, _ := os.Readlink(filepath.Join(dst, "home/alice/link")); l != "doc.txt" {
		t.Fatalf("symlink -> %q", l)
	}
	if st, _ := os.Stat(filepath.Join(dst, "lib/empty")); st.Mode().Perm() != 0o711 {
		t.Fatalf("directory mode %v", st.Mode())
	}
	if xattrs {
		if v, err := x.Get(filepath.Join(dst, "home/alice/doc.txt"), "user.wootc"); err != nil || string(v) != "label" {
			t.Fatalf("xattr %q %v", v, err)
		}
	}
	// The comparison is real.
	os.WriteFile(filepath.Join(dst, "home/alice/doc.txt"), []byte("HELLO"), 0o640)
	if compareTrees(src, dst) == nil {
		t.Fatal("changed content compared equal")
	}
	os.WriteFile(filepath.Join(dst, "extra"), nil, 0o600)
	os.WriteFile(filepath.Join(dst, "home/alice/doc.txt"), []byte("hello"), 0o640)
	if compareTrees(src, dst) == nil {
		t.Fatal("an extra entry compared equal")
	}
}

// varMoveFixture reuses the graduation fixture: vda3 is the native root
// (xfs), vda2 the new /var (xfs, formatted by stage 4).
func varMoveFixture(t *testing.T) (*fixture, *varMove, string) {
	fx := newFixture(t)
	const rootFS, varFS = "0f0f0f0f-9999-4999-8999-999999999999", "0a0a0a0a-9999-4999-8999-999999999999"
	writeFile(t, fx.dev("vda3"), xfsImage(t, rootFS, 4*mib, 0))
	writeFile(t, fx.dev("vda2"), xfsImage(t, varFS, 2*mib, 0))
	os.Symlink("../../vda3", fx.dev("disk/by-uuid/"+rootFS))
	st, _ := json.Marshal(rwState{SchemaVersion: 1, Stage: "var-armed", VarPartUUID: bootGUID, VarFSUUID: varFS, VarFS: "xfs"})
	fx.tools.trees = map[string]map[string]string{
		fx.dev("vda3"): {
			"ostree/deploy/default/var/lib/wootc/remove-windows.json": string(st),
			"ostree/deploy/default/var/home/alice/Documents/a.txt":    "from Windows",
			"ostree/deploy/default/deploy/abc.0/etc/fstab":            "UUID=x /boot xfs defaults 1 2\n",
		},
		fx.dev("vda2"): {},
	}
	v := &varMove{e: fx.env, cmd: map[string]string{"root": "UUID=" + rootFS, "wootc.varmove": bootGUID}, xattrs: linkXattrs{}}
	return fx, v, varFS
}

func TestVarMoveCopiesVarAndAddsItToFstab(t *testing.T) {
	fx, v, varFS := varMoveFixture(t)
	if err := v.run(); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(fx.logs, "\n"))
	}
	newVar, root := fx.tools.files[fx.dev("vda2")], fx.tools.files[fx.dev("vda3")]
	if newVar["home/alice/Documents/a.txt"] != "from Windows" {
		t.Fatalf("/var was not copied: %v", newVar)
	}
	var st rwState
	if json.Unmarshal([]byte(newVar["lib/wootc/remove-windows.json"]), &st) != nil || st.Stage != "var-moved" {
		t.Fatalf("the copy does not record var-moved: %s", newVar["lib/wootc/remove-windows.json"])
	}
	if !strings.Contains(root["ostree/deploy/default/deploy/abc.0/etc/fstab"], "UUID="+varFS+" /var xfs defaults 0 0\n") {
		t.Fatalf("fstab: %q", root["ostree/deploy/default/deploy/abc.0/etc/fstab"])
	}
	for path := range root {
		if strings.HasPrefix(path, "ostree/deploy/default/var/") {
			t.Fatalf("the old /var still holds %s", path)
		}
	}
}

// A copy that stopped (power lost, disk full) leaves files on the partition
// that stage 4 made. The next try clears them and copies again; without that,
// every later try refused and stage 4 restarted the computer forever.
func TestVarMoveClearsACopyThatDidNotFinish(t *testing.T) {
	fx, v, _ := varMoveFixture(t)
	fx.tools.trees[fx.dev("vda2")] = map[string]string{
		"home/alice/Documents/half.txt": "from the copy that stopped",
		"lost+found/keep":               "fsck",
	}
	if err := v.run(); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(fx.logs, "\n"))
	}
	newVar := fx.tools.files[fx.dev("vda2")]
	if newVar["home/alice/Documents/a.txt"] != "from Windows" {
		t.Fatalf("/var was not copied: %v", newVar)
	}
	if _, ok := newVar["home/alice/Documents/half.txt"]; ok {
		t.Fatal("the copy that did not finish is still there")
	}
	if newVar["lost+found/keep"] != "fsck" {
		t.Fatal("lost+found was cleared")
	}
}

// wootc-varmove.service runs only on a boot armed with wootc.varmove=. Even
// then, without the confirmed state file it copies nothing.
func TestVarMoveWithoutStateDoesNothing(t *testing.T) {
	fx, v, _ := varMoveFixture(t)
	delete(fx.tools.trees[fx.dev("vda3")], "ostree/deploy/default/var/lib/wootc/remove-windows.json")
	err := v.run()
	var r refusal
	if !errors.As(err, &r) || !strings.Contains(r.msg, "no stage 4 state") {
		t.Fatalf("not refused: %v", err)
	}
	if got := fx.tools.files[fx.dev("vda2")]; len(got) != 0 {
		t.Fatalf("the /var partition was written: %v", got)
	}
	if old := fx.tools.files[fx.dev("vda3")]; old != nil && old["ostree/deploy/default/var/home/alice/Documents/a.txt"] == "" {
		t.Fatal("the old /var changed")
	}
}

func TestVarMoveRefusals(t *testing.T) {
	cases := map[string]func(fx *fixture, v *varMove){
		"another partition": func(fx *fixture, v *varMove) { v.cmd["wootc.varmove"] = rootGUID },
		"not armed": func(fx *fixture, v *varMove) {
			st, _ := json.Marshal(rwState{SchemaVersion: 1, Stage: "windows-deleted", VarPartUUID: bootGUID, VarFSUUID: "x", VarFS: "xfs"})
			fx.tools.trees[fx.dev("vda3")]["ostree/deploy/default/var/lib/wootc/remove-windows.json"] = string(st)
		},
		"target filesystem is not the one stage 4 made": func(fx *fixture, v *varMove) {
			writeFile(t, fx.dev("vda2"), xfsImage(t, "12345678-1234-4234-8234-123456789abc", 2*mib, 0))
		},
		"target holds a finished move": func(fx *fixture, v *varMove) {
			moved, _ := json.Marshal(rwState{SchemaVersion: 1, Stage: "var-moved"})
			fx.tools.trees[fx.dev("vda2")] = map[string]string{"lib/wootc/remove-windows.json": string(moved), "home/x": "x"}
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			fx, v, _ := varMoveFixture(t)
			change(fx, v)
			err := v.run()
			var r refusal
			if !errors.As(err, &r) {
				t.Fatalf("not refused: %v", err)
			}
			if old := fx.tools.files[fx.dev("vda3")]; old != nil && old["ostree/deploy/default/var/home/alice/Documents/a.txt"] == "" {
				t.Fatal("a refusal emptied the old /var")
			}
		})
	}
}
