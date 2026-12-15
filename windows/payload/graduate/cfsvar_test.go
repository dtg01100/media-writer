//go:build linux

package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The stage 4 /var move on a bootc composefs root: /var is the stateroot
// state/os/default/var, and each deployment has its own etc/fstab (which
// need not exist yet).
func TestVarMoveOnComposefsUsesTheStaterootVar(t *testing.T) {
	fx, v, varFS := varMoveFixture(t)
	st, _ := json.Marshal(rwState{SchemaVersion: 1, Stage: "var-armed", VarPartUUID: bootGUID, VarFSUUID: varFS, VarFS: "ext4"})
	fx.tools.trees[fx.dev("vda3")] = map[string]string{
		"state/os/default/var/lib/wootc/remove-windows.json": string(st),
		"state/os/default/var/home/alice/Documents/a.txt":    "from Windows",
		"state/deploy/703c/etc/fstab":                        "# no /var yet\n",
		"state/deploy/9e1f/etc/os-release":                   "ID=dakota\n",
		"boot/loader/entries/bootc_composefs-1.conf":         "title x\n",
	}
	if err := v.run(); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(fx.logs, "\n"))
	}
	newVar, root := fx.tools.files[fx.dev("vda2")], fx.tools.files[fx.dev("vda3")]
	if newVar["home/alice/Documents/a.txt"] != "from Windows" {
		t.Fatalf("/var was not copied: %v", newVar)
	}
	line := "UUID=" + varFS + " /var ext4 defaults 0 0\n"
	for _, f := range []string{"state/deploy/703c/etc/fstab", "state/deploy/9e1f/etc/fstab"} {
		if !strings.Contains(root[f], line) {
			t.Fatalf("%s: %q", f, root[f])
		}
	}
	for path := range root {
		if strings.HasPrefix(path, "state/os/default/var/") {
			t.Fatalf("the old /var still holds %s", path)
		}
	}
}

func TestVarMoveOnComposefsNeedsADeployment(t *testing.T) {
	fx, v, varFS := varMoveFixture(t)
	st, _ := json.Marshal(rwState{SchemaVersion: 1, Stage: "var-armed", VarPartUUID: bootGUID, VarFSUUID: varFS, VarFS: "ext4"})
	fx.tools.trees[fx.dev("vda3")] = map[string]string{
		"state/os/default/var/lib/wootc/remove-windows.json": string(st),
	}
	var r refusal
	if err := v.run(); !errors.As(err, &r) || !strings.Contains(r.msg, "no composefs deployment") {
		t.Fatalf("want a refusal, got %v", err)
	}
}

type cfsVarFixture struct {
	c       *cfsVar
	sysroot string
	mounts  []string
}

func newCfsVarFixture(t *testing.T, fstab string) *cfsVarFixture {
	f := &cfsVarFixture{sysroot: t.TempDir()}
	dev := t.TempDir()
	os.MkdirAll(filepath.Join(f.sysroot, cfsStaterootVar), 0o755)
	writeFile(t, filepath.Join(f.sysroot, "state/deploy/703c/etc/fstab"), []byte(fstab))
	writeFile(t, filepath.Join(f.sysroot, "state/deploy/0000/etc/fstab"), []byte("UUID=0bad /var xfs defaults 0 0\n"))
	os.MkdirAll(filepath.Join(dev, "disk/by-uuid"), 0o755)
	// A character device stands in for the block device of /var.
	os.Symlink("/dev/null", filepath.Join(dev, "disk/by-uuid/0a0a-var"))
	f.c = &cfsVar{
		Sysroot: f.sysroot, Cmdline: "root=UUID=x rw composefs.digest=v1-sha512-12:703c", DevDir: dev,
		Mounted: func(string) bool { return false },
		Mount: func(d, fsType, dir string) error {
			f.mounts = append(f.mounts, d+" "+fsType+" "+dir)
			return nil
		},
		Settle: func() {}, Log: func(string) {},
	}
	return f
}

func TestCfsVarMountsTheVarOfTheBootedDeployment(t *testing.T) {
	f := newCfsVarFixture(t, "# UUID=old /var ext4\nUUID=0A0A-VAR /var ext4 defaults 0 0\n")
	if err := f.c.run(); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(f.c.DevDir, "disk/by-uuid/0a0a-var") + " ext4 " + filepath.Join(f.sysroot, cfsStaterootVar)
	if len(f.mounts) != 1 || f.mounts[0] != want {
		t.Fatalf("mounts %v, want %s", f.mounts, want)
	}
}

func TestCfsVarDoesNothingWithoutAVarLineOrComposefs(t *testing.T) {
	f := newCfsVarFixture(t, "UUID=abc /boot/efi vfat defaults 0 2\n")
	os.Remove(filepath.Join(f.sysroot, "state/deploy/0000/etc/fstab"))
	if err := f.c.run(); err != nil || len(f.mounts) != 0 {
		t.Fatalf("err %v mounts %v", err, f.mounts)
	}
	f = newCfsVarFixture(t, "UUID=0a0a-var /var ext4 defaults 0 0\n")
	os.RemoveAll(filepath.Join(f.sysroot, "state/os"))
	if err := f.c.run(); err != nil || len(f.mounts) != 0 {
		t.Fatalf("an ostree root: err %v mounts %v", err, f.mounts)
	}
	f = newCfsVarFixture(t, "UUID=0a0a-var /var ext4 defaults 0 0\n")
	f.c.Mounted = func(string) bool { return true }
	if err := f.c.run(); err != nil || len(f.mounts) != 0 {
		t.Fatalf("already mounted: err %v mounts %v", err, f.mounts)
	}
}

func TestCfsVarFailsWhenTheVarDeviceIsMissing(t *testing.T) {
	// The home folder is in /var: the boot must stop rather than show an
	// empty one.
	f := newCfsVarFixture(t, "UUID=ffff-gone /var ext4 defaults 0 0\n")
	if err := f.c.run(); err == nil || !strings.Contains(err.Error(), "not present") {
		t.Fatalf("want a failure, got %v", err)
	}
	f = newCfsVarFixture(t, "UUID=0a0a-var /var ext4 defaults 0 0\n")
	f.c.Mount = func(string, string, string) error { return os.ErrPermission }
	if err := f.c.run(); err == nil {
		t.Fatal("a failed mount passed")
	}
	f = newCfsVarFixture(t, "LABEL=var /var ext4 defaults 0 0\n")
	if err := f.c.run(); err == nil {
		t.Fatal("an unknown device spec passed")
	}
}
