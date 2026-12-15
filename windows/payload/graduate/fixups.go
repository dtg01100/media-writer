package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// fixups edits the copies before they get their own UUIDs:
//   - each fstab of the copied root (every ostree deployment, and /etc/fstab)
//     names the native /boot and root; a line for another partition of
//     root.disk (its ESP) is commented out, because root.disk is not attached
//     on a native boot;
//   - each boot entry on the copied /boot boots root=UUID=<native root> and
//     has no loop= or wootc.graduate=.
//
// A composefs system (no srcBoot) has its fstab in each deployment
// (state/deploy/<digest>/etc/fstab) and its boot entries in the /boot folder
// of root (wootc-cfs-boot adopt), so all the fix-ups happen on the root copy.
func (e *env) fixups(plan graduationRecord, srcBoot, srcRoot, tBoot, tRoot device, loopParts []device) error {
	rootOnly := srcBoot.Path == ""
	repl := map[string]string{strings.ToLower(srcRoot.Sig.UUID): plan.NativeRootUUID}
	if !rootOnly {
		repl[strings.ToLower(srcBoot.Sig.UUID)] = plan.NativeBootUUID
	}
	drop := map[string]bool{}
	for _, p := range loopParts {
		if p.Path == srcBoot.Path || p.Path == srcRoot.Path {
			if p.PartUUID != "" {
				drop[strings.ToLower(p.PartUUID)] = true // PARTUUIDs of root.disk do not move
			}
			continue
		}
		for _, id := range []string{p.Sig.UUID, p.PartUUID} {
			if id != "" {
				drop[strings.ToLower(id)] = true
			}
		}
	}
	rootDir := filepath.Join(e.WorkDir, "root")
	if err := e.withMount(tRoot.Path, plan.Filesystem, rootDir, func() error {
		files, _ := filepath.Glob(filepath.Join(rootDir, "ostree/deploy/*/deploy/*/etc/fstab"))
		cfs, _ := filepath.Glob(filepath.Join(rootDir, "state/deploy/*/etc/fstab"))
		files = append(files, cfs...)
		if extra := filepath.Join(rootDir, "etc/fstab"); fileExists(extra) {
			files = append(files, extra)
		}
		for _, f := range files {
			if err := editFile(f, func(s string) string { return rewriteFstab(s, repl, drop) }); err != nil {
				return err
			}
			e.logf("updated %s", strings.TrimPrefix(f, rootDir))
		}
		if rootOnly {
			return e.fixEntries(filepath.Join(rootDir, "boot"), "the /boot folder of the copied root", plan, srcBoot, srcRoot)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("fix up the copied root: %w", err)
	}
	if rootOnly {
		return nil
	}
	bootDir := filepath.Join(e.WorkDir, "boot")
	return e.withMount(tBoot.Path, plan.BootFilesystem, bootDir, func() error {
		return e.fixEntries(bootDir, "the copied /boot", plan, srcBoot, srcRoot)
	})
}

// fixEntries points every boot entry under dir at the native root (and
// /boot) and drops the Phase 2 arguments. No entry is an error: the native
// menu is made from these entries.
func (e *env) fixEntries(dir, what string, plan graduationRecord, srcBoot, srcRoot device) error {
	entries, _ := filepath.Glob(filepath.Join(dir, "loader*/entries/*.conf"))
	base, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return fmt.Errorf("%s has no boot entries: %w", what, err)
	}
	seen := map[string]bool{}
	n := 0
	for _, f := range entries {
		real, err := filepath.EvalSymlinks(f)
		// A link out of the copy (an absolute link resolves in this
		// initramfs) is never followed.
		if err != nil || seen[real] || !strings.HasPrefix(real, base+string(filepath.Separator)) {
			continue
		}
		seen[real] = true
		if err := editFile(real, func(s string) string {
			return rewriteBLS(s, srcRoot.Sig.UUID, plan.NativeRootUUID, srcBoot.Sig.UUID, plan.NativeBootUUID)
		}); err != nil {
			return err
		}
		n++
	}
	if n == 0 {
		return fmt.Errorf("%s has no boot entries", what)
	}
	e.logf("updated %d boot entries in %s", n, what)
	return nil
}

func (e *env) withMount(dev, fsType, dir string, fn func() error) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := e.Tools.Mount(dev, fsType, dir); err != nil {
		return fmt.Errorf("mount %s: %w", dev, err)
	}
	err := fn()
	if uerr := e.Tools.Unmount(dir); uerr != nil && err == nil {
		err = fmt.Errorf("unmount %s: %w", dev, uerr)
	}
	return err
}

func fileExists(p string) bool {
	st, err := os.Lstat(p)
	return err == nil && st.Mode().IsRegular()
}

// editFile rewrites a regular file in place through a temporary file and a
// rename, keeping its mode. A symbolic link is refused.
func editFile(path string, fn func(string) string) error {
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	out := fn(string(data))
	if out == string(data) {
		return nil
	}
	tmp := path + ".wootc-graduate"
	if err := os.WriteFile(tmp, []byte(out), st.Mode().Perm()); err != nil {
		return err
	}
	if f, err := os.Open(tmp); err == nil {
		_ = f.Sync()
		f.Close()
	}
	return os.Rename(tmp, path)
}

// specID returns the identifier an fstab device field names, lower case.
func specID(spec string) string {
	for _, p := range []string{"UUID=", "PARTUUID=", "/dev/disk/by-uuid/", "/dev/disk/by-partuuid/"} {
		if len(spec) > len(p) && strings.EqualFold(spec[:len(p)], p) {
			return strings.ToLower(strings.Trim(spec[len(p):], `"`))
		}
	}
	return ""
}

func rewriteFstab(content string, repl map[string]string, drop map[string]bool) string {
	lines := strings.SplitAfter(content, "\n")
	for i, line := range lines {
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		id := specID(fields[0])
		switch {
		case id == "":
		case repl[id] != "":
			newSpec := fields[0][:strings.LastIndexAny(fields[0], "=/")+1] + repl[id]
			lines[i] = strings.Replace(line, fields[0], newSpec, 1)
		case drop[id]:
			lines[i] = "# wootc-graduate: this device stays in root.disk: " + line
		}
	}
	return strings.Join(lines, "")
}

func rewriteBLS(content, oldRoot, newRoot, oldBoot, newBoot string) string {
	lines := strings.SplitAfter(content, "\n")
	for i, line := range lines {
		if !strings.HasPrefix(line, "options ") && !strings.HasPrefix(line, "options\t") {
			continue
		}
		nl := ""
		if strings.HasSuffix(line, "\n") {
			nl = "\n"
		}
		var out []string
		for _, tok := range strings.Fields(line)[1:] {
			k, v, _ := strings.Cut(tok, "=")
			switch {
			case k == "loop" || k == "wootc.graduate":
				continue
			case k == "root" && strings.EqualFold(v, "UUID="+oldRoot):
				tok = "root=UUID=" + newRoot
			case k == "boot" && oldBoot != "" && strings.EqualFold(v, "UUID="+oldBoot):
				tok = "boot=UUID=" + newBoot
			}
			out = append(out, tok)
		}
		lines[i] = "options " + strings.Join(out, " ") + nl
	}
	return strings.Join(lines, "")
}
