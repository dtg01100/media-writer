//go:build linux

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

// The one-time /var move of stage 4 (removewin.go, stage var-armed). It runs
// in the native initramfs (wootc-varmove.service) when the command line has
// wootc.varmove=<PARTUUID>, before sysroot.mount: nothing uses /var, so the
// copy is consistent. Steps:
//
//  1. mount the root partition (root=UUID=) and find the stateroot /var;
//  2. read the stage 4 state there: it must be var-armed for this PARTUUID;
//  3. prove the target: PARTUUID, Linux type, on the root's disk, and the
//     filesystem UUID that stage 4 formatted it with; empty apart from
//     lost+found, or holding the unfinished copy of an earlier try that no
//     fstab names yet, which is removed;
//  4. check that /var fits, copy it with owners, modes, times, hard links,
//     special files and extended attributes (SELinux labels), and compare
//     the two trees;
//  5. add /var to the fstab of each deployment, mark the state var-moved in
//     the copy, and only then empty the old /var.
//
// A failure before step 5 leaves the old /var in use: the next boot is the
// same as this one. The reason is written to the stage 4 state, and stage 4
// arms the move again a limited number of times (verifyVar).

type varMove struct {
	e      *env // SysBlock, DevDir, ByPartUUID, ByUUID, WorkDir, Tools, Log
	cmd    map[string]string
	xattrs xattrCopier
	// free is the room for new files in a mounted filesystem. Tests replace
	// it; nil means statfs.
	free func(dir string) (uint64, error)
}

type xattrCopier interface {
	List(path string) ([]string, error)
	Get(path, name string) ([]byte, error)
	Set(path, name string, value []byte) error
}

func (v *varMove) run() error {
	partUUID := strings.ToLower(v.cmd["wootc.varmove"])
	if !validGUID(partUUID) {
		return refuse("wootc.varmove=%q is not a partition GUID", v.cmd["wootc.varmove"])
	}
	rootUUID := rootUUIDFromCmdline(strings.Join([]string{"root=" + v.cmd["root"]}, " "))
	if rootUUID == "" {
		return refuse("the command line has no root=UUID=")
	}
	rootDev, err := filepath.EvalSymlinks(filepath.Join(v.e.ByUUID, rootUUID))
	if err != nil {
		return refuse("the root filesystem %s is not present", rootUUID)
	}
	rootSig, _, err := v.e.openProbe(rootDev)
	if err != nil || rootSig.UUID != rootUUID {
		return refuse("%s does not carry the root filesystem", rootDev)
	}
	rootDir := filepath.Join(v.e.WorkDir, "root")
	return v.e.withMount(rootDev, rootSig.Type, rootDir, func() error {
		oldVar, deployments, err := findVar(rootDir)
		if err != nil {
			return err
		}
		statePath := filepath.Join(oldVar, "lib/wootc/remove-windows.json")
		var st rwState
		data, err := os.ReadFile(statePath)
		if err != nil || json.Unmarshal(data, &st) != nil {
			return refuse("no stage 4 state in %s", statePath)
		}
		if st.Stage == "var-moved" || stageIndex(st.Stage) > stageIndex("var-moved") {
			return nil
		}
		if st.Stage != "var-armed" || st.VarPartUUID != partUUID || st.VarFSUUID == "" {
			return refuse("stage 4 is at %q for %s, not var-armed for %s", st.Stage, st.VarPartUUID, partUUID)
		}
		varDir := filepath.Join(v.e.WorkDir, "var")
		moved := false
		err = func() error {
			target, err := v.proveTarget(rootDev, partUUID, st)
			if err != nil {
				return err
			}
			return v.e.withMount(target, st.VarFS, varDir, func() error {
				if err := v.copyVar(oldVar, varDir, target, deployments, st); err != nil {
					return err
				}
				moved = true
				v.e.logf("/var is now %s; emptying the old /var", target)
				return emptyDir(oldVar)
			})
		}()
		if err != nil && !moved {
			// The old /var stays in use. Tell stage 4 why, so that it can
			// tell the person and does not restart for ever (verifyVar).
			st.VarMoveError = err.Error()
			if out, merr := json.MarshalIndent(&st, "", "  "); merr == nil {
				_ = plainWrite(statePath, out)
			}
		}
		return err
	})
}

// copyVar fills the mounted new /var and makes it the /var of every
// deployment. It changes nothing in the old /var.
func (v *varMove) copyVar(oldVar, varDir, target string, deployments []string, st rwState) error {
	if err := emptyApartFromLostFound(varDir); err != nil {
		// proveTarget showed that this is the filesystem stage 4 made for
		// /var: its partition GUID and type, on the disk of the root, with
		// the filesystem UUID stage 4 chose. So what it holds is an earlier
		// copy that stopped (power lost, disk full, a difference). Without
		// clearing it, every later try refuses, and stage 4 never finishes.
		// A copy that finished records var-moved on the target, and a
		// target that an fstab names may already hold files written after
		// the move: never clear those.
		if movedOnTarget(varDir) || namedInFstab(deployments, st.VarFSUUID) {
			return err
		}
		v.e.logf("the new /var holds a copy that did not finish; clearing it")
		if err := clearApartFromLostFound(varDir); err != nil {
			return fmt.Errorf("clear the copy that did not finish: %w", err)
		}
	}
	need, err := treeNeed(oldVar)
	if err != nil {
		return fmt.Errorf("measure /var: %w", err)
	}
	free := v.free
	if free == nil {
		free = statfsFree
	}
	room, err := free(varDir)
	if err != nil {
		return fmt.Errorf("measure %s: %w", target, err)
	}
	if need+need/32 > room {
		return refuse("the files in /var take %s and the new partition has room for %s", sizeText(need), sizeText(room))
	}
	v.e.logf("copying /var to %s", target)
	if err := copyTree(oldVar, varDir, v.xattrs); err != nil {
		return fmt.Errorf("copy /var: %w", err)
	}
	if err := compareTrees(oldVar, varDir); err != nil {
		return fmt.Errorf("the copy of /var differs: %w", err)
	}
	v.e.logf("/var copied and compared")
	line := fmt.Sprintf("UUID=%s /var %s defaults 0 0\n", st.VarFSUUID, st.VarFS)
	for _, fstab := range deployments {
		// A composefs deployment need not have an fstab yet.
		if _, err := os.Lstat(fstab); errors.Is(err, fs.ErrNotExist) {
			if err := os.WriteFile(fstab, nil, 0o644); err != nil {
				return fmt.Errorf("add /var to %s: %w", fstab, err)
			}
		}
		if err := editFile(fstab, func(s string) string {
			if strings.Contains(s, "UUID="+st.VarFSUUID+" ") {
				return s
			}
			if s != "" && !strings.HasSuffix(s, "\n") {
				s += "\n"
			}
			return s + line
		}); err != nil {
			return fmt.Errorf("add /var to %s: %w", fstab, err)
		}
	}
	st.Stage = "var-moved"
	st.VarMoveError = ""
	out, _ := json.MarshalIndent(&st, "", "  ")
	return plainWrite(filepath.Join(varDir, "lib/wootc/remove-windows.json"), out)
}

// namedInFstab reports whether the fstab of any deployment mounts the
// filesystem with this UUID.
func namedInFstab(fstabs []string, fsUUID string) bool {
	for _, fstab := range fstabs {
		if data, err := os.ReadFile(fstab); err == nil && strings.Contains(string(data), "UUID="+fsUUID+" ") {
			return true
		}
	}
	return false
}

// findVar returns the stateroot /var of an ostree root (exactly one
// stateroot) and the fstab of each of its deployments, the stateroot /var of
// a bootc composefs root (state/os/default/var) and the fstab of each
// deployment under state/deploy, or /var and /etc/fstab of a plain root.
func findVar(root string) (string, []string, error) {
	if st, err := os.Stat(filepath.Join(root, cfsStaterootVar)); err == nil && st.IsDir() {
		etcs, _ := filepath.Glob(filepath.Join(root, "state/deploy/*/etc"))
		if len(etcs) == 0 {
			return "", nil, refuse("no composefs deployment under %s", filepath.Join(root, "state/deploy"))
		}
		fstabs := make([]string, 0, len(etcs))
		for _, etc := range etcs {
			fstabs = append(fstabs, filepath.Join(etc, "fstab"))
		}
		return filepath.Join(root, cfsStaterootVar), fstabs, nil
	}
	vars, _ := filepath.Glob(filepath.Join(root, "ostree/deploy/*/var"))
	if len(vars) > 1 {
		return "", nil, refuse("more than one ostree stateroot: %v", vars)
	}
	if len(vars) == 1 {
		fstabs, _ := filepath.Glob(filepath.Join(filepath.Dir(vars[0]), "deploy/*/etc/fstab"))
		if len(fstabs) == 0 {
			return "", nil, refuse("no deployment fstab under %s", filepath.Dir(vars[0]))
		}
		return vars[0], fstabs, nil
	}
	if st, err := os.Stat(filepath.Join(root, "var")); err == nil && st.IsDir() {
		return filepath.Join(root, "var"), []string{filepath.Join(root, "etc/fstab")}, nil
	}
	return "", nil, refuse("no /var on the root filesystem")
}

func (v *varMove) proveTarget(rootDev, partUUID string, st rwState) (string, error) {
	real, err := filepath.EvalSymlinks(filepath.Join(v.e.ByPartUUID, partUUID))
	if err != nil {
		return "", refuse("the /var partition %s is not present", partUUID)
	}
	name, rootName := filepath.Base(real), filepath.Base(rootDev)
	disk, err := v.e.parentOf(name)
	if err != nil {
		return "", refuse("%s has no parent disk", real)
	}
	if rootDisk, err := v.e.parentOf(rootName); err != nil || rootDisk != disk {
		return "", refuse("the /var partition is not on the disk of the root")
	}
	t, err := v.e.readTable(disk)
	if err != nil {
		return "", refuse("the GPT of %s: %v", disk, err)
	}
	en, ok := t.find(partUUID)
	if !ok || en.Type != linuxPartitionType {
		return "", refuse("the GPT of %s has no Linux partition %s", disk, partUUID)
	}
	if num, err := v.e.sysfsUint(name, "partition"); err != nil || int(num) != en.Number {
		return "", refuse("the kernel's %s is not GPT entry %s", real, partUUID)
	}
	sig, _, err := v.e.openProbe(real)
	if err != nil || sig.UUID != st.VarFSUUID {
		return "", refuse("%s does not carry the /var filesystem %s that stage 4 made", real, st.VarFSUUID)
	}
	return real, nil
}

func emptyApartFromLostFound(dir string) error {
	names, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, n := range names {
		if n.Name() != "lost+found" {
			return refuse("the new /var is not empty: it holds %s", n.Name())
		}
	}
	return nil
}

// movedOnTarget reports whether the stage 4 record on the new /var says the
// move finished.
func movedOnTarget(varDir string) bool {
	data, err := os.ReadFile(filepath.Join(varDir, "lib/wootc/remove-windows.json"))
	if err != nil {
		return false
	}
	var st rwState
	if json.Unmarshal(data, &st) != nil {
		return false
	}
	return stageIndex(st.Stage) >= stageIndex("var-moved")
}

// clearApartFromLostFound removes everything in dir except lost+found.
func clearApartFromLostFound(dir string) error {
	names, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, n := range names {
		if n.Name() == "lost+found" {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, n.Name())); err != nil {
			return err
		}
	}
	return nil
}

// treeNeed is the room that a copy of dir takes. copyFileData writes every
// byte of a file, so a sparse file counts at its full length. A hard link
// counts once. Each entry counts one more block for its inode, directory
// entry and attributes. It does not enter another filesystem, as the copy
// in the initramfs does not: nothing is mounted in /var there.
func treeNeed(dir string) (uint64, error) {
	const block = 4096
	top, err := os.Lstat(dir)
	if err != nil {
		return 0, err
	}
	topSt, ok := top.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, fmt.Errorf("%s: no stat", dir)
	}
	seen := map[uint64]bool{}
	var need uint64
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil // removed while the walk ran
			}
			return err
		}
		info, err := os.Lstat(path)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return fmt.Errorf("%s: no stat", path)
		}
		if st.Dev != topSt.Dev {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		need += block
		if info.Mode().IsRegular() {
			if st.Nlink > 1 {
				if seen[st.Ino] {
					return nil
				}
				seen[st.Ino] = true
			}
			size := uint64(info.Size())
			need += (size + block - 1) / block * block
		}
		return nil
	})
	return need, err
}

func statfsFree(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return st.Bavail * uint64(st.Bsize), nil
}

func emptyDir(dir string) error {
	names, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, n := range names {
		if err := os.RemoveAll(filepath.Join(dir, n.Name())); err != nil {
			return err
		}
	}
	return nil
}

// copyTree copies src into the existing directory dst without following
// symbolic links. Hard links stay hard links.
func copyTree(src, dst string, x xattrCopier) error {
	links := map[[2]uint64]string{}
	type dirMeta struct {
		path string
		st   *syscall.Stat_t
		mode fs.FileMode
	}
	var dirs []dirMeta
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		out := filepath.Join(dst, rel)
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return fmt.Errorf("%s: no stat", path)
		}
		mode := info.Mode()
		switch {
		case mode.IsDir():
			if rel != "." {
				if err := os.Mkdir(out, 0o700); err != nil {
					return err
				}
			}
			dirs = append(dirs, dirMeta{out, st, mode})
			return copyXattrs(x, path, out)
		case mode&fs.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			if err := os.Symlink(target, out); err != nil {
				return err
			}
		case mode.IsRegular():
			key := [2]uint64{uint64(st.Dev), st.Ino}
			if st.Nlink > 1 {
				if first, ok := links[key]; ok {
					return os.Link(first, out)
				}
				links[key] = out
			}
			if err := copyFileData(path, out); err != nil {
				return err
			}
		default: // device, fifo, socket
			if err := syscall.Mknod(out, st.Mode, int(st.Rdev)); err != nil {
				return err
			}
		}
		if err := os.Lchown(out, int(st.Uid), int(st.Gid)); err != nil && !errors.Is(err, syscall.EPERM) {
			return err
		}
		if mode&fs.ModeSymlink == 0 {
			if err := syscall.Chmod(out, st.Mode&0o7777); err != nil {
				return err
			}
			if err := syscall.UtimesNano(out, []syscall.Timespec{st.Atim, st.Mtim}); err != nil {
				return err
			}
		}
		return copyXattrs(x, path, out)
	})
	if err != nil {
		return err
	}
	// Directories last, deepest first, so their times survive the copy.
	for i := len(dirs) - 1; i >= 0; i-- {
		d := dirs[i]
		if err := os.Lchown(d.path, int(d.st.Uid), int(d.st.Gid)); err != nil && !errors.Is(err, syscall.EPERM) {
			return err
		}
		if err := syscall.Chmod(d.path, d.st.Mode&0o7777); err != nil {
			return err
		}
		if err := syscall.UtimesNano(d.path, []syscall.Timespec{d.st.Atim, d.st.Mtim}); err != nil {
			return err
		}
	}
	return nil
}

func copyFileData(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func copyXattrs(x xattrCopier, src, dst string) error {
	if x == nil {
		return nil
	}
	names, err := x.List(src)
	if err != nil {
		return nil // a filesystem without xattrs has none to copy
	}
	for _, n := range names {
		v, err := x.Get(src, n)
		if err != nil {
			return fmt.Errorf("read %s of %s: %w", n, src, err)
		}
		if err := x.Set(dst, n, v); err != nil {
			return fmt.Errorf("write %s of %s: %w", n, dst, err)
		}
	}
	return nil
}

// compareTrees checks that dst has every entry of src with the same type,
// mode, owner, size, link target and content.
func compareTrees(src, dst string) error {
	seen := map[string]bool{}
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		seen[rel] = true
		a, err := os.Lstat(path)
		if err != nil {
			return err
		}
		b, err := os.Lstat(filepath.Join(dst, rel))
		if err != nil {
			return fmt.Errorf("%s is missing", rel)
		}
		sa, sb := a.Sys().(*syscall.Stat_t), b.Sys().(*syscall.Stat_t)
		if a.Mode() != b.Mode() || sa.Uid != sb.Uid || sa.Gid != sb.Gid {
			return fmt.Errorf("%s differs in type, mode or owner", rel)
		}
		switch {
		case a.Mode()&fs.ModeSymlink != 0:
			x, _ := os.Readlink(path)
			y, _ := os.Readlink(filepath.Join(dst, rel))
			if x != y {
				return fmt.Errorf("%s points elsewhere", rel)
			}
		case a.Mode().IsRegular():
			if a.Size() != b.Size() {
				return fmt.Errorf("%s differs in size", rel)
			}
			ha, err1 := fileHash(path)
			hb, err2 := fileHash(filepath.Join(dst, rel))
			if err1 != nil || err2 != nil || !bytes.Equal(ha, hb) {
				return fmt.Errorf("%s differs in content", rel)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	var extra []string
	_ = filepath.WalkDir(dst, func(path string, d fs.DirEntry, err error) error {
		if err == nil {
			rel, _ := filepath.Rel(dst, path)
			if !seen[rel] && rel != "lost+found" && !strings.HasPrefix(rel, "lost+found/") {
				extra = append(extra, rel)
			}
		}
		return nil
	})
	if len(extra) > 0 {
		sort.Strings(extra)
		return fmt.Errorf("the copy has entries the source lacks: %v", extra)
	}
	return nil
}

func fileHash(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, err
	}
	return h.Sum(nil), nil
}

// varMoveMain is `wootc-graduate var-move`, run by wootc-varmove.service.
// Like the graduation it always exits 0: the old /var stays in use on a
// refusal, and stage 4 arms the move again.
func varMoveMain() {
	cmdline, err := os.ReadFile("/proc/cmdline")
	if err != nil {
		return
	}
	log := &logger{}
	v := &varMove{
		e: &env{SysBlock: "/sys/class/block", DevDir: "/dev", ByPartUUID: "/dev/disk/by-partuuid",
			ByUUID: "/dev/disk/by-uuid", WorkDir: "/run/wootc-varmove", Tools: systemTools{}, Log: log.write1},
		cmd:    cmdlineArgs(string(cmdline)),
		xattrs: linkXattrs{},
	}
	if err := v.run(); err != nil {
		log.write1("var-move: " + err.Error())
	}
}
