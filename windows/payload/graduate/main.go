// wootc-graduate moves the Phase 2 system from root.disk into the partitions
// that "Replace Windows" set aside (media-writer#35, stage 3). See
// graduate.go. It runs from wootc-graduate.service in the Phase 2 initramfs.
//
// It is a static Go binary on purpose: it runs in the initrd of the TARGET
// image, which may lack dd, cmp or blockdev, and a static binary brings no
// library closure across the image boundary.
package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type systemTools struct{}

func run(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %w (%s)", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func have(name string) bool { _, err := exec.LookPath(name); return err == nil }

func (systemTools) SetUUID(fsType, dev, uuid string) error {
	switch fsType {
	case "xfs":
		if have("xfs_admin") {
			return run("xfs_admin", "-U", uuid, dev)
		}
		return run("xfs_db", "-x", "-c", "uuid "+uuid, dev)
	case "ext4":
		if err := run("tune2fs", "-U", uuid, dev); err == nil {
			return nil
		}
		// tune2fs asks for a fresh check before it rewrites checksummed metadata.
		if err := run("e2fsck", "-f", "-p", dev); err != nil {
			return err
		}
		return run("tune2fs", "-U", uuid, dev)
	case "btrfs":
		return run("btrfstune", "-f", "-U", uuid, dev)
	}
	return fmt.Errorf("no UUID tool for %s", fsType)
}

func (systemTools) Mount(dev, fsType, dir string) error { return mountFS(dev, fsType, dir) }
func (systemTools) Unmount(dir string) error            { return unmountFS(dir) }

func (systemTools) Settle() { _ = run("udevadm", "settle", "--timeout=30") }

func (systemTools) Retrigger(dev string) { _ = run("udevadm", "trigger", "--action=change", dev) }

func (systemTools) SignatureType(dev string) string {
	if !have("blkid") {
		return ""
	}
	out, _ := exec.Command("blkid", "-p", "-o", "value", "-s", "TYPE", dev).Output()
	return strings.TrimSpace(string(out))
}

// logger writes where a failed boot can be read: the console and kmsg (as
// the attach script's say() does) and a log file on the Windows volume, which
// the Windows app and the E2E harness read.
type logger struct{ file string }

func (l *logger) write(msg string) {
	line := "wootc: graduate: " + msg
	for _, p := range []string{"/dev/console", "/dev/kmsg"} {
		prefix := ""
		if p == "/dev/kmsg" {
			prefix = "<27>"
		}
		if f, err := os.OpenFile(p, os.O_WRONLY, 0); err == nil {
			fmt.Fprintln(f, prefix+line)
			f.Close()
		}
	}
	if l.file != "" {
		if f, err := os.OpenFile(l.file, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
			fmt.Fprintln(f, line)
			_ = f.Sync()
			f.Close()
		}
	}
}

func main() {
	cmdline, err := os.ReadFile(envOr("WOOTC_GRADUATE_CMDLINE", "/proc/cmdline"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "wootc-graduate:", err)
		os.Exit(0)
	}
	loop, _ := os.ReadFile("/run/wootc-loop-device")
	log := &logger{}
	e := &env{
		Cmdline:    string(cmdline),
		HostDir:    "/run/initramfs/wootc-host",
		LoopDevice: strings.TrimSpace(string(loop)),
		SysBlock:   "/sys/class/block",
		DevDir:     "/dev",
		ByPartUUID: "/dev/disk/by-partuuid",
		ByUUID:     "/dev/disk/by-uuid",
		WorkDir:    "/run/wootc-graduate",
		Tools:      systemTools{},
		Log:        log.write,
	}
	if dir, err := e.installDir(); err == nil {
		log.file = filepath.Join(dir, graduationLogName)
	}
	// Always exit 0: whatever happens here, Phase 2 boots from root.disk.
	// The record and the log are the observable result.
	if err := e.run(); err != nil {
		var r refusal
		if errors.As(err, &r) {
			log.write("REFUSED, nothing was written to the partitions: " + r.msg)
		} else {
			log.write("ERROR: " + err.Error())
		}
	}
}

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}
