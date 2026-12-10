package main

import (
	"fmt"
	"regexp"
	"strings"
)

// GPU steering for the Bazzite images. Bazzite ships one image per GPU
// family; the wrong pick is a broken first boot. This check reads the PCI
// display controllers Windows reports and compares them with the chosen image.

const (
	bazziteRepoPrefix = "ghcr.io/ublue-os/bazzite"
	bazziteNvidiaOpen = "ghcr.io/ublue-os/bazzite-nvidia-open:stable"
	bazziteNvidia     = "ghcr.io/ublue-os/bazzite-nvidia:stable"
	pciVendorNVIDIA   = "10DE"
	// First NVIDIA PCI device id of the Turing family (RTX 20, GTX 16). The
	// open kernel module supports Turing and newer; Pascal, Maxwell and older
	// sit below this id. Volta (0x1D81) is below it too and is not supported.
	nvidiaOpenFirstDeviceID = 0x1E00
)

var gpuModaliasPattern = regexp.MustCompile(`(?i)^pci:v0000([0-9A-F]{4})d0000([0-9A-F]{4})`)

// nvidiaGPUs returns the PCI device ids of the NVIDIA display controllers.
func nvidiaGPUs(host HostHardware) []uint16 {
	var ids []uint16
	for _, device := range host.Devices {
		if device.Bus != "pci" || device.PCIClass == nil || *device.PCIClass>>16 != 0x03 {
			continue
		}
		match := gpuModaliasPattern.FindStringSubmatch(device.Modalias)
		if match == nil || !strings.EqualFold(match[1], pciVendorNVIDIA) {
			continue
		}
		var id uint16
		if _, err := fmt.Sscanf(match[2], "%04X", &id); err == nil {
			ids = append(ids, id)
		}
	}
	return ids
}

// bazziteNvidiaImage names the Bazzite image that matches the NVIDIA GPUs:
// the open driver image only when every NVIDIA GPU is Turing or newer.
func bazziteNvidiaImage(ids []uint16) string {
	for _, id := range ids {
		if id < nvidiaOpenFirstDeviceID {
			return bazziteNvidia
		}
	}
	return bazziteNvidiaOpen
}

func isBazziteRef(ref string) bool { return strings.HasPrefix(ref, bazziteRepoPrefix) }

func bazziteRefHasNvidia(ref string) bool {
	return strings.Contains(ref, "-nvidia")
}

// gpuSteeringFindings warns when a Bazzite image does not match this PC's
// NVIDIA GPU. It says nothing for other images and for PCs without NVIDIA.
func gpuSteeringFindings(host HostHardware, imageRef string) []HardwareFinding {
	if !isBazziteRef(imageRef) {
		return nil
	}
	ids := nvidiaGPUs(host)
	if len(ids) == 0 {
		return nil
	}
	want := bazziteNvidiaImage(ids)
	base := imageRef
	if i := strings.IndexByte(base, ':'); i >= 0 {
		base = base[:i]
	}
	wantBase := want[:strings.IndexByte(want, ':')]
	if base == wantBase {
		return nil
	}
	// A deck, GNOME or other variant of the right driver family is the
	// user's own choice; only warn when the driver family is wrong.
	if bazziteRefHasNvidia(imageRef) {
		open := strings.Contains(imageRef, "-nvidia-open")
		if open == (want == bazziteNvidiaOpen) {
			return nil
		}
		if open {
			return []HardwareFinding{{Severity: HardwareWarning, Subject: "NVIDIA graphics card (older generation)",
				Detail: "this PC has an NVIDIA card older than the RTX 20 and GTX 16 series. The open driver in this image does not support it. Choose Bazzite (NVIDIA Legacy), " + bazziteNvidia + "."}}
		}
		return []HardwareFinding{{Severity: HardwareWarning, Subject: "NVIDIA graphics card",
			Detail: "this PC has an NVIDIA RTX 20, GTX 16 or newer card. Bazzite (NVIDIA Open), " + bazziteNvidiaOpen + ", fits it better than the legacy driver in this image."}}
	}
	return []HardwareFinding{{Severity: HardwareWarning, Subject: "NVIDIA graphics card",
		Detail: "this PC has an NVIDIA graphics card, but this Bazzite image is for AMD and Intel graphics. It can fail to start the desktop. Choose " + want + " instead."}}
}
