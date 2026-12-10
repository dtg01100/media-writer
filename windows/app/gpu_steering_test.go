package main

import "testing"

func gpuHost(vendor, device string) HostHardware {
	class := uint32(0x030000)
	return HostHardware{Devices: []HostDevice{{Bus: "pci", PCIClass: &class,
		Modalias: "pci:v0000" + vendor + "d0000" + device + "sv00000000sd00000000bc03sc00i00"}}}
}

func TestGPUSteering(t *testing.T) {
	cases := []struct {
		name, vendor, device, ref string
		warn                      bool
	}{
		{"nvidia on amd/intel image", "10DE", "2684", "ghcr.io/ublue-os/bazzite:stable", true},
		{"rtx on open image", "10DE", "2684", "ghcr.io/ublue-os/bazzite-nvidia-open:stable", false},
		{"pascal on open image", "10DE", "1B80", "ghcr.io/ublue-os/bazzite-nvidia-open:stable", true},
		{"pascal on legacy image", "10DE", "1B80", "ghcr.io/ublue-os/bazzite-nvidia:stable", false},
		{"turing on legacy image", "10DE", "1F82", "ghcr.io/ublue-os/bazzite-nvidia:stable", true},
		{"amd on amd image", "1002", "73BF", "ghcr.io/ublue-os/bazzite:stable", false},
		{"nvidia on other distro", "10DE", "2684", "ghcr.io/tuna-os/yellowfin:gnome", false},
	}
	for _, c := range cases {
		got := gpuSteeringFindings(gpuHost(c.vendor, c.device), c.ref)
		if (len(got) > 0) != c.warn {
			t.Errorf("%s: findings = %v, want warn=%v", c.name, got, c.warn)
		}
		for _, f := range got {
			if f.Severity != HardwareWarning {
				t.Errorf("%s: severity %v, want warning", c.name, f.Severity)
			}
		}
	}
}

func TestBazziteNvidiaImage(t *testing.T) {
	if bazziteNvidiaImage([]uint16{0x2684}) != bazziteNvidiaOpen {
		t.Error("RTX 4090 should pick the open image")
	}
	if bazziteNvidiaImage([]uint16{0x2684, 0x1B80}) != bazziteNvidia {
		t.Error("a Pascal card in the mix needs the legacy image")
	}
}
