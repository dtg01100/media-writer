package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// cfsStaterootVar is where bootc keeps /var on a composefs root. In the
// initramfs, bootc-root-setup.service bind-mounts it onto the /var of the
// deployment; systemd later finds /var already mounted and does not mount
// the /var line of the fstab. So once stage 4 moved /var to its own
// partition (varmove.go), that partition must be on this folder before
// bootc-root-setup runs. bootc-migrate does the same for a separate /var.
const cfsStaterootVar = "state/os/default/var"

// cfsVar mounts the /var partition that the fstab of the booted composefs
// deployment names on <sysroot>/state/os/default/var. It runs from
// wootc-cfs-var.service in the initramfs, after sysroot.mount. Without a
// /var line it does nothing. An error fails the unit, and the boot stops
// before the person sees an empty /var (their home folder is in it).
type cfsVar struct {
	Sysroot string
	Cmdline string
	DevDir  string // /dev
	Mounted func(dir string) bool
	Mount   func(dev, fsType, dir string) error
	Settle  func()
	Wait    time.Duration
	Log     func(string)
}

func (c *cfsVar) run() error {
	dir := filepath.Join(c.Sysroot, cfsStaterootVar)
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return nil
	}
	if c.Mounted(dir) {
		c.Log("the composefs /var is already mounted")
		return nil
	}
	spec, fsType, fstab, err := c.varLine()
	if err != nil || spec == "" {
		return err
	}
	dev, err := c.device(spec)
	if err != nil {
		return err
	}
	deadline := time.Now().Add(c.Wait)
	for {
		if st, err := os.Stat(dev); err == nil && st.Mode()&os.ModeDevice != 0 {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the /var device %s of %s is not present", spec, fstab)
		}
		c.Settle()
		time.Sleep(time.Second)
	}
	if err := c.Mount(dev, fsType, dir); err != nil {
		return fmt.Errorf("mount %s (%s) on %s: %w", spec, fsType, dir, err)
	}
	c.Log(fmt.Sprintf("mounted the /var partition %s on %s", spec, dir))
	return nil
}

// varLine reads the /var line from the fstab of the booted deployment
// (composefs.digest=<algo>:<hex> names state/deploy/<hex>), else from the
// first deployment that has one: stage 4 writes it into every deployment.
func (c *cfsVar) varLine() (spec, fsType, fstab string, err error) {
	var paths []string
	args := cmdlineArgs(c.Cmdline)
	for _, k := range []string{"composefs.digest", "composefs"} {
		if v := args[k]; v != "" {
			if _, hex, ok := strings.Cut(v, ":"); ok {
				v = hex
			}
			if !strings.ContainsAny(v, "/.") {
				paths = append(paths, filepath.Join(c.Sysroot, "state/deploy", v, "etc/fstab"))
			}
		}
	}
	all, _ := filepath.Glob(filepath.Join(c.Sysroot, "state/deploy/*/etc/fstab"))
	for _, p := range append(paths, all...) {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			fields := strings.Fields(sc.Text())
			if len(fields) >= 3 && !strings.HasPrefix(fields[0], "#") && fields[1] == "/var" {
				f.Close()
				return fields[0], fields[2], p, nil
			}
		}
		f.Close()
	}
	return "", "", "", nil
}

func (c *cfsVar) device(spec string) (string, error) {
	for _, p := range []struct{ prefix, dir string }{{"UUID=", "disk/by-uuid"}, {"PARTUUID=", "disk/by-partuuid"}} {
		if v, ok := strings.CutPrefix(spec, p.prefix); ok && v != "" && !strings.ContainsAny(v, "/") {
			return filepath.Join(c.DevDir, p.dir, strings.ToLower(v)), nil
		}
	}
	if strings.HasPrefix(spec, "/dev/") && !strings.Contains(spec, "..") {
		return spec, nil
	}
	return "", fmt.Errorf("the /var line names %q, which is not a device this boot can find", spec)
}

func cfsVarMain() int {
	cmdline, _ := os.ReadFile("/proc/cmdline")
	log := &logger{}
	c := &cfsVar{
		Sysroot: "/sysroot", Cmdline: string(cmdline), DevDir: "/dev",
		Mounted: isMountpoint, Mount: mountFS,
		Settle: func() { _, _ = run("udevadm", "settle", "--timeout=10") },
		Wait:   60 * time.Second, Log: func(s string) { log.write1("cfs-var: " + s) },
	}
	if err := c.run(); err != nil {
		log.write1("cfs-var: ERROR: " + err.Error())
		return 1
	}
	return 0
}
