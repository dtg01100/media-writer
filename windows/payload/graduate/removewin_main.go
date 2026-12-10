package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// execSystem runs tools for remove-windows.
type execSystem struct{}

func (execSystem) Run(name string, args ...string) (string, error) {
	return execSystem{}.RunInput("", name, args...)
}

func (execSystem) RunInput(input, name string, args ...string) (string, error) {
	path, err := exec.LookPath(name)
	if err != nil {
		for _, dir := range []string{"/var/usrlocal/bin", "/usr/local/bin", "/usr/sbin"} {
			if st, e := os.Stat(dir + "/" + name); e == nil && st.Mode()&0o111 != 0 {
				path, err = dir+"/"+name, nil
				break
			}
		}
		if err != nil {
			return "", err
		}
	}
	cmd := exec.Command(path, args...)
	if input != "" {
		cmd.Stdin = strings.NewReader(input)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%s %s: %w (%s)", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// removeWindowsMain is `wootc-graduate remove-windows <command>`:
//
//	status [--json]          what the Linux app shows; read-only
//	run --confirm [--reboot] start after the person's confirmation
//	run --resume [--reboot]  continue (wootc-remove-windows.service)
//	boot                     note a healthy native boot, then resume
//
// --e2e (with WOOTC_E2E_DRIVE=1) drops the wait for 3 boots and 24 hours.
// Exit codes: 0 done or nothing to do, 1 error, 2 usage, 3 refused,
// 10 a restart is needed to continue.
func removeWindowsMain(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: wootc-graduate remove-windows status|run|boot")
		return 2
	}
	fs := flag.NewFlagSet("remove-windows", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "status as JSON")
	confirm := fs.Bool("confirm", false, "the person confirmed the removal")
	resume := fs.Bool("resume", false, "continue a confirmed removal")
	reboot := fs.Bool("reboot", false, "restart when the next step needs it")
	e2e := fs.Bool("e2e", false, "E2E drive mode: no wait (needs WOOTC_E2E_DRIVE=1)")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	r := &removeWindows{Sys: execSystem{}, Now: time.Now, Out: os.Stdout,
		Drive: *e2e && os.Getenv("WOOTC_E2E_DRIVE") == "1"}
	if args[0] == "boot" || args[0] == "run" {
		// These run as root; the Linux app cannot run status itself.
		defer func() {
			if err := r.publishStatus(); err != nil {
				fmt.Fprintln(os.Stderr, "remove-windows: status file:", err)
			}
		}()
	}
	switch args[0] {
	case "status":
		st, err := r.status()
		if err != nil {
			fmt.Fprintln(os.Stderr, "remove-windows:", err)
			return 1
		}
		if *asJSON {
			_ = json.NewEncoder(os.Stdout).Encode(st)
		} else {
			fmt.Printf("offered=%v stage=%q native-boots=%d\n", st.Offered, st.Stage, st.NativeBoots)
			for _, why := range st.Reasons {
				fmt.Println("not yet:", why)
			}
		}
		return 0
	case "boot":
		if !r.bootStep() {
			return 0
		}
		*resume, *reboot = true, true
		fallthrough
	case "run":
		if !*confirm && !*resume {
			fmt.Fprintln(os.Stderr, "remove-windows: run needs --confirm or --resume")
			return 2
		}
		err := r.run(*confirm)
		var ref refusal
		switch {
		case err == nil:
			return 0
		case errors.Is(err, errRebootRequired):
			fmt.Println("restart required")
			if *reboot {
				if _, rerr := r.Sys.Run("systemctl", "reboot"); rerr != nil {
					fmt.Fprintln(os.Stderr, "remove-windows:", rerr)
				}
			}
			return exitRebootRequired
		case errors.As(err, &ref):
			fmt.Fprintln(os.Stderr, "remove-windows: refused:", ref.msg)
			return 3
		default:
			fmt.Fprintln(os.Stderr, "remove-windows:", err)
			return 1
		}
	}
	fmt.Fprintln(os.Stderr, "usage: wootc-graduate remove-windows status|run|boot")
	return 2
}
