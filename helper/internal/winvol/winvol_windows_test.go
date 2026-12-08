package winvol

import (
	"math"
	"os"
	"slices"
	"strings"
	"testing"
)

// These tests only read volume and disk information, apart from
// TestLockDiskWithoutVolumes, which asks to lock a disk number that holds no
// volume. None of them locks, dismounts or writes a real volume.

// systemRoot is the root of the volume Windows runs from, such as C:\.
func systemRoot() string {
	d := os.Getenv("SystemDrive")
	if d == "" {
		d = "C:"
	}
	return d + `\`
}

// systemDisks returns the physical disks under the system volume. The drive
// list leaves these disks out, so they must never come back empty.
func systemDisks(t *testing.T) []uint32 {
	t.Helper()
	disks, err := DisksOfPath(systemRoot())
	if err != nil {
		t.Fatalf("DisksOfPath(%q): %v", systemRoot(), err)
	}
	if len(disks) == 0 {
		t.Fatalf("DisksOfPath(%q) found no disk", systemRoot())
	}
	return disks
}

func hasPath(paths []string, want string) bool {
	return slices.ContainsFunc(paths, func(p string) bool { return strings.EqualFold(p, want) })
}

func TestDisksOfPathFindsSystemDisk(t *testing.T) {
	systemDisks(t)
}

func TestDisksOfPathRejectsInvalidPath(t *testing.T) {
	if disks, err := DisksOfPath("C:\x00"); err == nil {
		t.Fatalf("DisksOfPath with a NUL byte = %v, want an error", disks)
	}
}

func TestVolumesListsSystemVolume(t *testing.T) {
	want := systemDisks(t)
	vols, err := Volumes()
	if err != nil {
		t.Fatalf("Volumes: %v", err)
	}
	for _, v := range vols {
		if !hasPath(v.MountPaths, systemRoot()) {
			continue
		}
		if !strings.HasPrefix(v.GUIDPath, `\\?\Volume{`) {
			t.Errorf("system volume GUID path = %q, want a \\\\?\\Volume{...} path", v.GUIDPath)
		}
		if !slices.Equal(v.Disks, want) {
			t.Errorf("system volume disks = %v, DisksOfPath = %v", v.Disks, want)
		}
		return
	}
	t.Fatalf("Volumes lists no volume mounted at %q (got %d volumes)", systemRoot(), len(vols))
}

func TestMountPathsOfDiskIncludesSystemRoot(t *testing.T) {
	for _, d := range systemDisks(t) {
		if paths := MountPathsOfDisk(d); hasPath(paths, systemRoot()) {
			return
		}
	}
	t.Fatalf("no system disk lists %q among its mount paths", systemRoot())
}

func TestMountPathsOfDiskUnknownDisk(t *testing.T) {
	if paths := MountPathsOfDisk(math.MaxUint32); len(paths) != 0 {
		t.Fatalf("MountPathsOfDisk(no such disk) = %v, want none", paths)
	}
}

func TestLockDiskWithoutVolumes(t *testing.T) {
	release, err := LockDisk(math.MaxUint32)
	if err != nil {
		t.Fatalf("LockDisk(no such disk): %v", err)
	}
	if release == nil {
		t.Fatal("LockDisk returned a nil release")
	}
	release()
}
