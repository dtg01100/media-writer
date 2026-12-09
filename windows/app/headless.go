package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
)

// ── Headless CLI ─────────────────────────────────────────────────────────────
// `wootc.exe install --image ... --username ... --password ...` runs the
// exact production pipeline without a display, so E2E can drive Phase 1
// over QGA and enterprises get unattended installs. `wootc.exe status`
// prints the lifecycle state for test assertions; "healthy" only once the
// first-boot evidence matches this install (firstboot_evidence.go). `assess`
// and `install --managed` serve managed fleets (headless_managed.go). No
// subcommand → GUI.

func isHeadlessInvocation(args []string) bool {
	if len(args) < 2 {
		return false
	}
	switch args[1] {
	case "install", "status", "uninstall", "recover", "serve", "assess", "graduate":
		return true
	}
	return false
}

// runHeadless dispatches the CLI subcommand and returns the process exit
// code. It never launches the webview.
func runHeadless(args []string) int {
	// serve owns its inherited pipes; attaching a console replaces the
	// standard handles and sends protocol data to the terminal instead.
	if args[1] != "serve" {
		attachParentConsole()
	}
	switch args[1] {
	case "serve":
		return runServe()
	case "install":
		return headlessInstall(args[2:])
	case "assess":
		return headlessAssess(args[2:])
	case "status":
		return headlessStatus()
	case "uninstall":
		return headlessUninstall(args[2:])
	case "recover":
		return headlessRecover(args[2:])
	case "graduate":
		return headlessGraduate(args[2:])
	}
	return 2
}

var uninstallWithFn = uninstallWith

func headlessUninstall(args []string) int {
	fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	deleteRootDisk := fs.Bool("delete-root-disk", false, "delete root.disk (loses Linux data)")
	removePartition := fs.Bool("remove-partition", false, "remove the "+productName()+" data partition and extend C:")
	removeLinux := fs.Bool("remove-linux", false, "with -remove-partition: also delete the Linux system that moved into the space set aside for it")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	opts := UninstallOptions{
		DeleteRootDisk:  *deleteRootDisk,
		RemovePartition: *removePartition,
		RemoveLinux:     *removeLinux,
	}
	if err := uninstallWithFn(context.Background(), opts); err != nil {
		fmt.Fprintf(os.Stderr, "uninstall: %v\n", err)
		if errors.Is(err, ErrLinuxInRoom) {
			return exitLinuxInRoom
		}
		return 1
	}
	fmt.Println("uninstalled")
	return 0
}

// headlessGraduate is `wootc.exe graduate`: it arms the one-time move of
// Linux from root.disk into the space "Replace Windows" set aside
// (media-writer#35, stage 3). No screen offers it yet; E2E drives it.
var armLinuxGraduationFn = armLinuxGraduation

func headlessGraduate(args []string) int {
	fs := newHeadlessFlagSet("graduate", os.Stderr)
	reboot := fs.Bool("reboot", false, "restart into Linux after arming")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if err := armLinuxGraduationFn(); err != nil {
		fmt.Fprintf(os.Stderr, "graduate: %v\n", err)
		return 1
	}
	fmt.Println("graduation armed")
	if *reboot {
		if err := rebootWindows(); err != nil {
			fmt.Fprintf(os.Stderr, "graduate: %v\n", err)
			return 1
		}
	}
	return 0
}

// headlessSystemInfo is getSystemInfo, swappable so tests can stand in a
// firmware the build host does not have.
var headlessSystemInfo = getSystemInfo

// headlessDetectedApps is detectInstalledApps, swappable so tests can stand
// in Windows programs the build host does not have.
var headlessDetectedApps = detectInstalledApps

// parseFlatpakFlag splits -flatpaks: comma-separated IDs, blanks ignored.
func parseFlatpakFlag(value string) []string {
	ids := []string{}
	for _, id := range strings.Split(value, ",") {
		if id = strings.TrimSpace(id); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

func newHeadlessFlagSet(name string, output io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(output)
	return fs
}

func headlessInstall(args []string) int {
	fs := newHeadlessFlagSet("install", os.Stderr)
	var cfg InstallConfig
	fs.StringVar(&cfg.ImageRef, "image", "", "bootc image reference (required)")
	fs.IntVar(&cfg.DiskSizeGB, "disk-size", defaultHeadlessDiskSizeGB, "root disk virtual size in GB (the DiskSizeGB policy fixes it)")
	fs.StringVar(&cfg.Username, "username", "", "initial user name (required)")
	fs.StringVar(&cfg.Password, "password", "", "initial user password (required; hashed before persisting)")
	fs.StringVar(&cfg.Hostname, "hostname", "tunaos", "target hostname")
	fs.StringVar(&cfg.Bootloader, "bootloader", "auto", "bootloader chain (auto|grub2|systemd-boot; auto lets the deployer detect the image's backend)")
	fs.StringVar(&cfg.FaultInject, "fault-inject", "", "inject simulated fault at boundary (root-disk|image-pull|efi-staging|bcd-arming|pre-reboot)")
	noReboot := fs.Bool("no-reboot", true, "do not reboot after arming (default true; pass -no-reboot=false to reboot)")
	flatpaks := fs.String("flatpaks", "", "comma-separated Flathub IDs of detected Windows apps to pre-install (default none)")
	managed := fs.Bool("managed", false, "take every choice from the ManagedInstall Group Policy (docs/group-policy.md)")
	passwordStdin := fs.Bool("password-stdin", false, "with -managed: read the password from one line of standard input")
	asJSON := fs.Bool("json", false, "with -managed: print one JSON result object")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *managed {
		flags := managedInstallFlags{passwordStdin: *passwordStdin, json: *asJSON}
		fs.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "managed", "password-stdin", "json":
			default:
				flags.explicit = append(flags.explicit, f.Name)
			}
		})
		return runManagedInstall(headlessManagedDeps(), flags, os.Stdout, os.Stderr)
	}
	if *passwordStdin || *asJSON {
		fmt.Fprintln(os.Stderr, "install: -password-stdin and -json need -managed")
		return 2
	}
	if cfg.ImageRef == "" || cfg.Username == "" || cfg.Password == "" {
		fmt.Fprintln(os.Stderr, "install: -image, -username and -password are required")
		fs.Usage()
		return 2
	}
	diskSizeSet := false
	fs.Visit(func(f *flag.Flag) { diskSizeSet = diskSizeSet || f.Name == "disk-size" })
	gated, code := headlessPolicyGate(cfg, diskSizeSet, managedPolicyReader, func() ([]Image, error) { return policyCatalogAt(wootcDir()) })
	if code != 0 {
		return code
	}
	cfg = gated
	// headless bypasses StartInstall, so validate the chain here too rather
	// than letting a typo'd -bootloader fall through to the auto path.
	bootloader, err := normalizeBootloader(cfg.Bootloader)
	if err != nil {
		fmt.Fprintf(os.Stderr, "install: %v\n", err)
		return 2
	}
	cfg.Bootloader = bootloader
	// The same check the GUI plan gets: only apps detected on this computer.
	cfg.Flatpaks = parseFlatpakFlag(*flatpaks)
	if err := validateFlatpakSelection(cfg.Flatpaks, headlessDetectedApps()); err != nil {
		fmt.Fprintf(os.Stderr, "install: %v\n", err)
		return 2
	}

	// headless bypasses StartInstall, and with it gateScenario's Secure Boot
	// check (#322). An unattended install is the one with nobody watching
	// the reboot, so it needs the refusal more than the GUI does, not less.
	if v := secureBootChainVerdict(headlessSystemInfo()); v.Blocked {
		fmt.Fprintf(os.Stderr, "install: %s\n", v.Message)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	err = newInstallEngine().Run(ctx, cfg, func(e ProgressEvent) {
		if e.Error != "" {
			fmt.Fprintf(os.Stderr, "[wootc %3.0f%%] ERROR %s: %s\n", e.Percent, e.Step, e.Error)
			return
		}
		fmt.Printf("[wootc %3.0f%%] %s\n", e.Percent, e.Message)
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "install failed: %v\n", err)
		return 1
	}

	fmt.Println("install complete: system is armed to boot the deployer on next restart")
	if !*noReboot {
		if err := rebootWindows(); err != nil {
			fmt.Fprintf(os.Stderr, "reboot: %v\n", err)
			return 1
		}
	}
	return 0
}

// headlessPolicyGate applies DisableMigrate, AllowedImages and DiskSizeGB
// to a plain `install`, as installPolicy does for the shell. Without an
// explicit -disk-size the policy size applies. Exit 10 is a policy refusal.
func headlessPolicyGate(cfg InstallConfig, diskSizeSet bool, policy func() (ManagedPolicy, error), catalog func() ([]Image, error)) (InstallConfig, int) {
	m, err := policy()
	if err != nil {
		fmt.Fprintf(os.Stderr, "install: %v\n", err)
		return cfg, 1
	}
	var images []Image
	if m.restrictsImages() {
		if images, err = catalog(); err != nil {
			fmt.Fprintf(os.Stderr, "install: %v\n", err)
			return cfg, 1
		}
	}
	if !diskSizeSet && m.DiskSizeGB != 0 {
		cfg.DiskSizeGB = 0
	}
	gated, err := m.gateInstall(cfg, images)
	if err != nil {
		fmt.Fprintf(os.Stderr, "install: %v (%s)\n", err, policyReasonCode(err))
		return cfg, exitManagedPolicy
	}
	return gated, 0
}

func headlessStatus() int {
	return headlessStatusWithReader(readStatusState, verifyReportedLinuxHealth)
}

// verifyHealthy proves a reported healthy state against the installed boot's
// own evidence before status repeats it.
func headlessStatusWithReader(read func() (StatusReport, bool, error), verifyHealthy func() error) int {
	s, ok, err := read()
	if err != nil {
		fmt.Fprintln(os.Stderr, "status: cannot safely read installation state")
		return 1
	}
	if !ok {
		fmt.Println(`{"state":"absent"}`)
		return 0
	}
	if s.State == StateHealthy {
		if err := verifyHealthy(); err != nil {
			fmt.Fprintf(os.Stderr, "status: installed Linux boot is unverified: %v\n", err)
			return 1
		}
	}
	data, err := marshalJSON(s)
	if err != nil {
		fmt.Fprintf(os.Stderr, "status: %v\n", err)
		return 1
	}
	fmt.Println(string(data))
	return 0
}

func headlessRecover(args []string) int {
	fs := flag.NewFlagSet("recover", flag.ContinueOnError)
	startup := fs.Bool("startup", false, "run startup recovery guard logic (decision table)")
	prompt := fs.Bool("prompt", false, "run logon recovery prompt check")
	status := fs.Bool("status", false, "print recovery verdict JSON")
	classify := fs.Bool("classify", false, "print the interrupted-install classification JSON (read-only)")
	prepareResume := fs.Bool("prepare-resume", false, "discard an unfinished attempt's own root.disk, keeping the verified download")
	tryAgain := fs.Bool("try-again", false, "re-arm from armed.json and reboot")
	repairBoot := fs.Bool("repair-boot", false, "re-stage ESP, re-arm BCD and reboot (refuses when ownership is uncertain)")
	inspect := fs.Bool("inspect", false, "print the observed boot state and safe repair actions as JSON; changes nothing")
	restoreWindows := fs.Bool("restore-windows", false, "take "+productName()+" out of the boot order so Windows starts; keeps files for a retry")
	remove := fs.Bool("remove", false, "uninstall "+productName())
	noReboot := fs.Bool("no-reboot", false, "do not reboot after try-again or repair-boot")

	if err := fs.Parse(args); err != nil {
		return 2
	}

	if *startup {
		if err := runRecoverStartup(); err != nil {
			fmt.Fprintf(os.Stderr, "recover startup: %v\n", err)
			return 1
		}
		fmt.Println("recover startup complete")
		return 0
	}

	if *prompt {
		if err := runRecoverPrompt(); err != nil {
			fmt.Fprintf(os.Stderr, "recover prompt: %v\n", err)
			return 1
		}
		return 0
	}

	if *status {
		v, err := readRecoveryVerdict()
		if err != nil {
			fmt.Println(`{"verdict":"none"}`)
			return 0
		}
		data, err := marshalJSON(v)
		if err != nil {
			fmt.Fprintf(os.Stderr, "recover status: %v\n", err)
			return 1
		}
		fmt.Println(string(data))
		return 0
	}

	if *classify {
		data, err := marshalJSON(inspectInstallRecovery())
		if err != nil {
			fmt.Fprintf(os.Stderr, "recover classify: %v\n", err)
			return 1
		}
		fmt.Println(string(data))
		return 0
	}

	if *inspect {
		report, _ := inspectBoot()
		data, err := marshalJSON(report)
		if err != nil {
			fmt.Fprintf(os.Stderr, "recover inspect: %v\n", err)
			return 1
		}
		fmt.Println(string(data))
		return 0
	}

	if *prepareResume {
		p, err := prepareResumeAt(wootcDir(), processAlive)
		if err != nil {
			fmt.Fprintf(os.Stderr, "recover prepare-resume: %v\n", err)
			return 1
		}
		data, err := marshalJSON(p)
		if err != nil {
			fmt.Fprintf(os.Stderr, "recover prepare-resume: %v\n", err)
			return 1
		}
		fmt.Println(string(data))
		return 0
	}

	if *restoreWindows {
		report, err := restoreWindowsBoot()
		if data, merr := marshalJSON(report); merr == nil {
			fmt.Println(string(data))
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "recover restore-windows: %v\n", err)
			return 1
		}
		return 0
	}

	if *tryAgain {
		if err := tryAgainFromArmed(*noReboot); err != nil {
			fmt.Fprintf(os.Stderr, "recover try-again: %v\n", err)
			return 1
		}
		fmt.Println("try-again complete")
		return 0
	}

	if *repairBoot {
		if err := repairBootFromArmed(*noReboot); err != nil {
			fmt.Fprintf(os.Stderr, "recover repair-boot: %v\n", err)
			return 1
		}
		fmt.Println("repair-boot complete")
		return 0
	}

	if *remove {
		if err := uninstall(context.Background()); err != nil {
			fmt.Fprintf(os.Stderr, "recover remove: %v\n", err)
			return 1
		}
		fmt.Println("removed")
		return 0
	}

	// Default when no flag provided: run startup logic
	if err := runRecoverStartup(); err != nil {
		fmt.Fprintf(os.Stderr, "recover: %v\n", err)
		return 1
	}
	return 0
}
