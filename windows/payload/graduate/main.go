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
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// graduateTools is where the Phase 2 overlay puts the deployer's e2fsprogs
// as a private closure, with their loader at lib/ld.so
// (payload/deployer/phase2-overlay.sh stage_graduate_tools).
const graduateTools = "/usr/lib/wootc/graduate-tools"

type systemTools struct{}

// lookTool returns the program to run and the arguments in front of the
// tool's own: the staged closure through its loader, else the initrd's tool.
func lookTool(name string) (string, []string, bool) {
	return lookToolIn(graduateTools, name)
}

func lookToolIn(dir, name string) (string, []string, bool) {
	staged := filepath.Join(dir, name)
	loader := filepath.Join(dir, "lib", "ld.so")
	if st, err := os.Stat(staged); err == nil && st.Mode().IsRegular() {
		if ld, err := os.Stat(loader); err == nil && ld.Mode().IsRegular() {
			return loader, []string{"--library-path", filepath.Join(dir, "lib"), staged}, true
		}
	}
	if p, err := exec.LookPath(name); err == nil {
		return p, nil, true
	}
	return "", nil, false
}

// run runs a tool and returns its exit code with the error.
func run(name string, args ...string) (int, error) {
	path, prefix, ok := lookTool(name)
	if !ok {
		return -1, fmt.Errorf("%s is not in this initramfs", name)
	}
	out, err := exec.Command(path, append(prefix, args...)...).CombinedOutput()
	if err != nil {
		code := -1
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		}
		return code, fmt.Errorf("%s %s: %w (%s)", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return 0, nil
}

func have(name string) bool { _, _, ok := lookTool(name); return ok }

func uuidTools(fsType string) [][]string {
	switch fsType {
	case "xfs":
		return [][]string{{"xfs_admin"}, {"xfs_db"}} // either one
	case "ext4":
		return [][]string{{"e2fsck", "tune2fs"}} // both
	case "btrfs":
		return [][]string{{"btrfstune"}}
	}
	return nil
}

func (systemTools) CanSetUUID(fsType string) error {
	sets := uuidTools(fsType)
	if sets == nil {
		return fmt.Errorf("no UUID tool for %s", fsType)
	}
	var missing []string
	for _, set := range sets {
		ok := true
		for _, tool := range set {
			if !have(tool) {
				ok = false
				missing = append(missing, tool)
			}
		}
		if ok {
			return nil
		}
	}
	return fmt.Errorf("missing %s", strings.Join(missing, ", "))
}

func (systemTools) SetUUID(fsType, dev, uuid string) error {
	switch fsType {
	case "xfs":
		if have("xfs_admin") {
			_, err := run("xfs_admin", "-U", uuid, dev)
			return err
		}
		_, err := run("xfs_db", "-x", "-c", "uuid "+uuid, dev)
		return err
	case "ext4":
		// tune2fs refuses to rewrite checksummed metadata until a full check
		// is newer than the last mount (the fix-ups mounted the copy).
		// e2fsck exit 1 means it corrected something, which is still a pass.
		if code, err := run("e2fsck", "-f", "-p", dev); err != nil && code != 1 {
			return err
		}
		_, err := run("tune2fs", "-U", uuid, dev)
		return err
	case "btrfs":
		_, err := run("btrfstune", "-f", "-U", uuid, dev)
		return err
	}
	return fmt.Errorf("no UUID tool for %s", fsType)
}

func (systemTools) Mount(dev, fsType, dir string) error { return mountFS(dev, fsType, dir) }
func (systemTools) Unmount(dir string) error            { return unmountFS(dir) }

func (systemTools) Settle() { _, _ = run("udevadm", "settle", "--timeout=30") }

func (systemTools) Retrigger(dev string) { _, _ = run("udevadm", "trigger", "--action=change", dev) }

func (systemTools) SignatureType(dev string) string {
	if !have("blkid") {
		return ""
	}
	out, _ := exec.Command("blkid", "-p", "-o", "value", "-s", "TYPE", dev).Output()
	return strings.TrimSpace(string(out))
}

// logger writes where a failed boot can be read: the console and kmsg (as
// the attach script's say() does) and linux-graduation.log on the Windows
// volume, which the Windows app and the E2E harness read. The log file is
// rewritten whole through the protected writer, so it carries a descriptor
// that Windows trusts; if that is not possible it is not written at all.
type logger struct {
	file  string
	write func(string, []byte) error
	lines []string
	off   bool
}

func loadPriorLogLines(path string) []string {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() == 0 {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	const maxRead = 64 * 1024
	partial := false
	if st.Size() > maxRead {
		if _, err := f.Seek(st.Size()-maxRead, io.SeekStart); err == nil {
			partial = true
		}
	}
	old, err := io.ReadAll(io.LimitReader(f, maxRead))
	if err != nil || len(old) == 0 {
		return nil
	}
	text := strings.TrimRight(string(old), "\r\n")
	if partial {
		if _, rest, ok := strings.Cut(text, "\n"); ok {
			text = rest
		}
	}
	if text == "" {
		return nil
	}
	prev := strings.Split(text, "\n")
	if len(prev) > 200 {
		prev = prev[len(prev)-200:]
	}
	return prev
}

func (l *logger) write1(msg string) {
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
	if l.file == "" || l.off {
		return
	}
	l.lines = append(l.lines, line)
	if err := l.write(l.file, []byte(strings.Join(l.lines, "\n")+"\n")); err != nil {
		l.off = true
		l.write1("the log stays off the Windows volume: " + err.Error())
	}
}

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "remove-windows":
			os.Exit(removeWindowsMain(os.Args[2:]))
		case "var-move":
			varMoveMain()
			return
		case "cfs-var":
			os.Exit(cfsVarMain())
		}
	}
	cmdline, err := os.ReadFile(envOr("WOOTC_GRADUATE_CMDLINE", "/proc/cmdline"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "wootc-graduate:", err)
		os.Exit(0)
	}
	loop, _ := os.ReadFile("/run/wootc-loop-device")
	write := protectedWriter(sysXattrs{}, "/run/initramfs/wootc-host/wootc/state.json")
	log := &logger{write: write}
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
		Log:        log.write1,
		Write:      write,
	}
	if dir, err := e.installDir(); err == nil {
		log.file = filepath.Join(dir, graduationLogName)
		log.lines = loadPriorLogLines(log.file)
		// The template is <host>/wootc/state.json, staged by Windows.
		write = protectedWriter(sysXattrs{}, filepath.Join(filepath.Dir(dir), "state.json"))
		log.write, e.Write = write, write
	}
	// Always exit 0: whatever happens here, Phase 2 boots from root.disk.
	// The record and the log are the observable result.
	if err := e.run(); err != nil {
		var r refusal
		if errors.As(err, &r) {
			log.write1("REFUSED, nothing was written to the partitions: " + r.msg)
		} else {
			log.write1("ERROR: " + err.Error())
		}
	}
}

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}
