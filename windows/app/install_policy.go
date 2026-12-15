package main

import (
	"context"
	"fmt"
)

// installPolicy consumes observed facts and explicit platform gates. It owns
// validation, not discovery, UI state, or privileged execution. The shell adapter
// supplies the same observations to initial and consent-time validation.
type installPolicy struct {
	support       SupportPolicy
	images        func() ([]Image, error)
	systemInfo    func() SystemInfo
	checkPlatform func(InstallConfig) error
	checkSpace    func(context.Context, InstallConfig) error
	// checkRoom is the "Replace Windows" space gate (checkLinuxRoom). It runs
	// only for a plan that asks to replace Windows; nil refuses such a plan.
	checkRoom func(context.Context, InstallConfig) error
	profiles  func(string, []ProfileAccount) ([]ProfileAccount, error)
	// detectedApps is the engine's own app detection. A plan may name only
	// Flatpaks it found on this computer; nil means none were detected.
	detectedApps func() []DetectedApp
	// managed is the organization's Group Policy (managed_policy.go); nil
	// means none. policyCatalog maps the policy's catalog ids to refs.
	managed       func() (ManagedPolicy, error)
	policyCatalog func() ([]Image, error)
}

// normalizeBootloader validates the requested boot chain and fills in the
// default. "auto" is the contract the GUI and `headless -bootloader` both
// send: the deployer probes the image and picks the backend, which is what
// took dakota/composefs green. "grub2" and "systemd-boot" are explicit
// Advanced overrides. Anything else is a caller bug, not a user choice.
func normalizeBootloader(v string) (string, error) {
	switch v {
	case "":
		return "auto", nil
	case "auto", "grub2", "systemd-boot":
		return v, nil
	default:
		return "", fmt.Errorf("unsupported bootloader %q", v)
	}
}

// Shared policy calculation accepts observations from the caller. It performs
// no filesystem discovery and does not authorize an operation.
func supportPolicyFor(channel string, brand Branding, driveMode bool) SupportPolicy {
	var pol SupportPolicy
	switch channel {
	case "beta":
		// Full matrix green (the beta bar): everything is on the table; the
		// axes that are still red stay explicitly false until their issue closes.
		pol = SupportPolicy{Channel: "beta", ExperimentalImages: true,
			BitLockerSupported: true, CustomImageAllowed: true,
			Reason: "Beta — most images and scenarios supported."}
	case "stable":
		pol = SupportPolicy{Channel: "stable", ExperimentalImages: true,
			BitLockerSupported: true, CustomImageAllowed: true,
			Reason: ""}
	default: // alpha
		pol = SupportPolicy{Channel: "alpha", ExperimentalImages: false,
			BitLockerSupported: false, CustomImageAllowed: false,
			Reason: "Alpha — only fully-tested images and unencrypted disks are offered. More unlock as testing goes green."}
	}
	// A branded installer installs its own distribution: no custom OCI ref,
	// on any channel. This is the backend side of the brand's
	// hideCustomImage — the frontend hiding the field is not enforcement.
	if brand.HideCustomImage {
		pol.CustomImageAllowed = false
	}
	// A brand build installs the image its owner chose for it (bluefin.exe
	// ships dakota-nvidia, d6f14b28). On alpha that image is experimental, so
	// the channel line must say the brand's own image is still offered; the
	// channel itself keeps admitting green images only.
	if !pol.ExperimentalImages && brand.AdmitExperimentalImages && len(brand.Catalog) != 0 {
		pol.Reason = "Alpha — fully-tested images and unencrypted disks are offered, plus the image this installer ships. More unlock as testing goes green."
	}
	// The E2E harness exists precisely to test images BEFORE they are green;
	// in drive mode the channel gate must not hide them, or a directive for
	// an experimental image finds no card and the run silently installs the
	// default instead (run 32581422435: "bazzite" installed bluefin-lts —
	// the drive loop now also refuses on mismatch, this is the enabling
	// half). Real users never run with this environment variable set.
	// "Replace Windows" (#35) is offered on no channel yet. Stage 1 only
	// takes room from C:; the stages that move Linux into that room and
	// remove Windows are not built. A person who ticks it today gives up
	// space and gets nothing for it. The E2E harness keeps the round trip
	// (make room, give it back on uninstall) under test until they land.
	pol.ReplaceWindowsOffered = false
	if driveMode {
		pol.ExperimentalImages = true
		pol.ReplaceWindowsOffered = true
		// The composefs case of "Replace Windows" (Bluefin Dakota, upstream #232)
		// is built, but no E2E run has carried it through yet. Only the
		// E2E cell may run it until one does.
		pol.replaceWindowsComposefs = true
		// A PC whose only drive is a BitLocker C: gets a new, unencrypted
		// volume for Linux from free space on C:, as setup-wootc.ps1 makes
		// one. Only the E2E cell may run it until an E2E run proves it.
		pol.bitLockerNewVolume = true
	}
	return pol
}

func (p installPolicy) gateScenario(cfg InstallConfig) error {
	pol := p.support
	si := p.systemInfo()
	// BitLocker/FDE path is not green yet (#34).
	if !pol.BitLockerSupported {
		if si.BitLockerOn {
			return fmt.Errorf("BitLocker drive encryption isn't supported in the %s yet — "+
				"we're finishing testing so your files stay safe. It's coming soon; "+
				"for now, %s works on PCs where drive encryption is off", pol.Channel, productName())
		}
	}
	// Secure Boot: can this firmware launch the shim we stage? (#322)
	// Checked here, before a single byte is written, because the failure it
	// prevents ("bad shim signature") happens after the reboot, where the
	// user has no way to find out why Windows came back.
	if v := secureBootChainVerdict(si); v.Blocked {
		return fmt.Errorf("%s", v.Message)
	}
	// Only offer images the channel permits. Enterprise images.json override
	// (custom refs) is trusted; a custom ref typed by the user is gated.
	if !pol.ExperimentalImages {
		imgs, err := p.images()
		if err != nil {
			return fmt.Errorf("read tested image catalogue: %w", err)
		}
		ok := false
		for _, img := range imgs {
			if img.ImageRef == cfg.ImageRef {
				ok = true
				break
			}
		}
		if !ok && !pol.CustomImageAllowed {
			return fmt.Errorf("this image isn't in the tested set for the %s yet. "+
				"Please pick one of the offered images — more become available as testing goes green", pol.Channel)
		}
	}
	return nil
}

func (p installPolicy) validate(ctx context.Context, cfg InstallConfig) (InstallConfig, error) {
	// Organization policy first: a refused migration does not reach a
	// single probe of this computer.
	cfg, err := p.gatePolicy(cfg)
	if err != nil {
		return InstallConfig{}, err
	}
	// Green-gate (docs/RELEASING.md): refuse scenarios the active channel has
	// not proven, so an alpha user can never be walked into a known-red path.
	// The frontend gates the UI too; this is the authoritative backstop.
	if err := p.gateScenario(cfg); err != nil {
		return InstallConfig{}, err
	}
	if err := newVolumeRefusal(cfg, p.support); err != nil {
		return InstallConfig{}, err
	}
	bootloader, err := normalizeBootloader(cfg.Bootloader)
	if err != nil {
		return InstallConfig{}, err
	}
	cfg.Bootloader = bootloader
	if cfg.Encryption == "" {
		cfg.Encryption = "none"
	}
	switch cfg.Encryption {
	case "none":
	case "tpm2-luks":
		// The deployer's verification step cannot open a TPM-sealed root
		// (fisherman stages TPM enrollment for first boot and only emits a
		// recovery key the deployer never captures), so every such install
		// aborts at verification, and the user is never shown the key the
		// first boot asks for (#551, #33). Refuse it until that path works.
		return InstallConfig{}, fmt.Errorf("TPM auto-unlock is not available yet: the install cannot " +
			"verify a TPM-sealed disk and would not show you its recovery key (#551). " +
			"Choose no encryption, or a passphrase")
	case "luks-passphrase":
		if cfg.LuksPassphrase == "" {
			return InstallConfig{}, fmt.Errorf("a LUKS passphrase is required for passphrase encryption")
		}
	default:
		return InstallConfig{}, fmt.Errorf("unsupported Linux disk encryption mode %q", cfg.Encryption)
	}
	if err := p.checkPlatform(cfg); err != nil {
		return InstallConfig{}, err
	}
	// root.disk AND the deployer's scratch for this image must fit on the
	// storage drive. The deployer checks too, but only after the reboot.
	if err := p.checkSpace(ctx, cfg); err != nil {
		return InstallConfig{}, err
	}
	// "Replace Windows" also takes space from C: for the Linux partitions.
	if cfg.ReplaceWindows {
		if !p.support.ReplaceWindowsOffered {
			return InstallConfig{}, fmt.Errorf("replacing Windows is not offered in the %s yet", p.support.Channel)
		}
		if (cfg.ComposeFS || cfg.Bootloader == "systemd-boot") && !p.support.replaceWindowsComposefs {
			// A composefs image (systemd-boot in the catalog) boots through the
			// signed GRUB on Windows. Its move is root only (payload/graduate);
			// any other layout refuses in Linux before it writes.
			return InstallConfig{}, fmt.Errorf("Replacing Windows is not available yet for this system image. You can still install Linux beside Windows.")
		}
		if p.checkRoom == nil {
			return InstallConfig{}, fmt.Errorf("replacing Windows is not available in this installer")
		}
		if err := p.checkRoom(ctx, cfg); err != nil {
			return InstallConfig{}, err
		}
	}
	accounts, err := p.profiles(cfg.Username, cfg.ProfileAccounts)
	if err != nil {
		return InstallConfig{}, err
	}
	cfg.ProfileAccounts = accounts
	// Only read the registry when the plan names apps: an empty list is
	// always valid and needs no detection.
	if len(cfg.Flatpaks) != 0 {
		var detected []DetectedApp
		if p.detectedApps != nil {
			detected = p.detectedApps()
		}
		if err := validateFlatpakSelection(cfg.Flatpaks, detected); err != nil {
			return InstallConfig{}, err
		}
	}
	return cfg, nil
}

// gatePolicy applies DisableMigrate, AllowedImages and DiskSizeGB. A policy
// that exists but cannot be read refuses: an organization's restriction must
// not lapse because of a read error.
func (p installPolicy) gatePolicy(cfg InstallConfig) (InstallConfig, error) {
	if p.managed == nil {
		return cfg, nil
	}
	m, err := p.managed()
	if err != nil {
		return cfg, &policyRefusal{Code: reasonPolicyUnreadable,
			Message: "Your organization's policy for this installer could not be read: " + err.Error()}
	}
	var catalog []Image
	if m.restrictsImages() && p.policyCatalog != nil {
		if catalog, err = p.policyCatalog(); err != nil {
			return cfg, fmt.Errorf("read image catalogue: %w", err)
		}
	}
	return m.gateInstall(cfg, catalog)
}

// newVolumeRefusal keeps the new volume for Linux (native_storage_offer.go)
// to the cases the policy allows. "Replace Windows" stores Linux on a volume
// that already exists; a plan that would first make one is not proven.
func newVolumeRefusal(cfg InstallConfig, pol SupportPolicy) error {
	if !cfg.newVolume {
		return nil
	}
	if !pol.BitLockerSupported || !pol.bitLockerNewVolume {
		return fmt.Errorf("making a new drive for Linux from space on drive C: is not available in the %s yet", pol.Channel)
	}
	if cfg.ReplaceWindows {
		return fmt.Errorf("Replacing Windows is not available yet when the install first makes a new drive for Linux. You can still install Linux beside Windows.")
	}
	return nil
}
