package main

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"image"
	_ "image/png"
	"slices"

	"fyne.io/fyne/v2"
)

//go:embed assets/*.png catalog-snapshot.json
var catalogAssetsFS embed.FS

// curatedImage is one entry in the hand-picked image list — the guided
// picker's alternative to typing raw recipe JSON (see
// tuna-os/iso-builder#3's Guided/Advanced split). Beyond TunaOS's own
// variant×desktop matrix, this also curates real, verified images from
// three other bootc/ublue-style projects — see buildExternalCatalog's
// doc comment for why "verified" matters here specifically.
type curatedImage struct {
	Name                string
	Image               string // <repo>:<tag>
	Org                 string // display grouping — project/publisher, not TunaOS's own desktop-variant axis
	Description         string
	LogoAsset           string   // filename under assets/, e.g. "tunaos.png" — "" falls back to no icon
	Base                string   // searchable base/variant identifier
	Desktop             string   // searchable desktop identifier (gnome, kde, ...)
	Architectures       []string // architectures advertised by the image
	Platforms           []string // canonical OCI platforms from CatalogSnapshot v1
	QualificationStatus string   // qualified | local-only | unqualified | unsupported
	External            bool     // true for third-party/external references
}

// desktopName maps a desktop ID to its display name — shared with
// ../app/public/app.js's DESKTOPS map.
var desktopName = map[string]string{
	"gnome":  "GNOME",
	"kde":    "KDE Plasma",
	"cosmic": "COSMIC",
	"niri":   "Niri",
	"xfce":   "XFCE",
}

var desktopOrder = []string{"gnome", "kde", "cosmic", "niri", "xfce"}

type variantMeta struct {
	id   string
	name string
}

// pickerVariantOrder must list the same ids, names and order as the "base"
// facet in app/public/builder-config.json: catalog_variants_test.go compares
// the two pickers.
var pickerVariantOrder = []variantMeta{
	{id: "dakota", name: "Bluefin Dakota"},
	{id: "dakota-nvidia", name: "Bluefin Dakota NVIDIA"},
	{id: "dakota-gaming", name: "Bluefin Dakota Gaming"},
	{id: "dakota-nvidia-gaming", name: "Bluefin Dakota NVIDIA Gaming"},
}

// variant is one base OS in the image matrix, derived from the shared
// CatalogSnapshot v1 (catalog-snapshot.json) that both app/public/app.js
// and native/catalog.go consume.
type variant struct {
	id       string
	name     string
	desktops []string
}

type catalogSnapshotDoc struct {
	SchemaVersion  int                  `json:"schemaVersion"`
	Kind           string               `json:"kind"`
	CoverageDigest string               `json:"coverageDigest"`
	SnapshotDigest string               `json:"snapshotDigest"`
	Targets        []catalogTargetEntry `json:"targets"`
}

type catalogTargetEntry struct {
	TargetKey string `json:"targetKey"`
	Required  bool   `json:"required"`
	Scheduled bool   `json:"scheduled"`
	Target    struct {
		Variant       string `json:"variant"`
		Flavor        string `json:"flavor"`
		Platform      string `json:"platform"`
		CPUBaseline   string `json:"cpuBaseline"`
		HardwareScope string `json:"hardwareScope"`
	} `json:"target"`
	Publication struct {
		Repository string `json:"repository"`
		Tag        string `json:"tag"`
		Ref        string `json:"ref"`
	} `json:"publication"`
	Availability struct {
		Available   bool `json:"available"`
		OCIPlatform struct {
			OS           string  `json:"os"`
			Architecture string  `json:"architecture"`
			Variant      *string `json:"variant"`
		} `json:"ociPlatform"`
	} `json:"availability"`
	Qualification struct {
		Status string  `json:"status"`
		Reason *string `json:"reason"`
	} `json:"qualification"`
}

func loadEmbeddedCatalogSnapshot() (*catalogSnapshotDoc, error) {
	data, err := catalogAssetsFS.ReadFile("catalog-snapshot.json")
	if err != nil {
		return nil, fmt.Errorf("read embedded catalog-snapshot.json: %w", err)
	}
	var doc catalogSnapshotDoc
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("decode catalog-snapshot.json: %w", err)
	}
	if doc.SchemaVersion != 1 || doc.Kind != "catalog-snapshot" || len(doc.Targets) == 0 {
		return nil, fmt.Errorf("invalid catalog-snapshot.json header (schemaVersion=%d kind=%q targets=%d)",
			doc.SchemaVersion, doc.Kind, len(doc.Targets))
	}
	return &doc, nil
}

func loadVariantsFromSnapshot(doc *catalogSnapshotDoc) []variant {
	if doc == nil {
		return nil
	}
	offered := make(map[string]map[string]bool)
	for _, entry := range doc.Targets {
		vid := entry.Target.Variant
		fid := entry.Target.Flavor
		if _, ok := desktopName[fid]; !ok {
			continue
		}
		if !entry.Scheduled && !entry.Availability.Available {
			continue
		}
		if offered[vid] == nil {
			offered[vid] = make(map[string]bool)
		}
		offered[vid][fid] = true
	}
	var out []variant
	for _, vm := range pickerVariantOrder {
		desMap := offered[vm.id]
		if len(desMap) == 0 {
			continue
		}
		var des []string
		for _, de := range desktopOrder {
			if desMap[de] {
				des = append(des, de)
			}
		}
		if len(des) > 0 {
			out = append(out, variant{id: vm.id, name: vm.name, desktops: des})
		}
	}
	return out
}

var embeddedSnapshot, _ = loadEmbeddedCatalogSnapshot()
var variants = loadVariantsFromSnapshot(embeddedSnapshot)

var curatedImages = append(buildCuratedImages(), buildExternalCatalog()...)

func buildCuratedImages() []curatedImage {
	var out []curatedImage
	for _, v := range variants {
		for _, de := range v.desktops {
			name := desktopName[de]
			if name == "" {
				name = de
			}
			pubRef, arches, plats, qualStatus := snapshotTargetMetadata(embeddedSnapshot, v.id, de)
			if pubRef == "" {
				pubRef = fmt.Sprintf("ghcr.io/projectbluefin/%s:stable", v.id)
			}
			out = append(out, curatedImage{
				Name:                v.name + " — " + name,
				Image:               pubRef,
				Org:                 "Project Bluefin",
				Description:         "Bluefin Dakota image from the Project Bluefin catalog.",
				LogoAsset:           "projectbluefin.png",
				Base:                v.id,
				Desktop:             de,
				Architectures:       arches,
				Platforms:           plats,
				QualificationStatus: qualStatus,
				External:            false,
			})
		}
	}
	return out
}

func snapshotTargetMetadata(doc *catalogSnapshotDoc, variantID, desktopID string) (pubRef string, arches, platforms []string, qualStatus string) {
	qualStatus = "unqualified"
	if doc != nil {
		for _, entry := range doc.Targets {
			if entry.Target.Variant != variantID || entry.Target.Flavor != desktopID {
				continue
			}
			if !entry.Scheduled && !entry.Availability.Available {
				continue
			}
			if pubRef == "" && entry.Publication.Ref != "" {
				pubRef = entry.Publication.Ref
			}
			plat := entry.Target.Platform
			if plat != "" && !slices.Contains(platforms, plat) {
				platforms = append(platforms, plat)
			}
			arch := entry.Availability.OCIPlatform.Architecture
			if arch != "" && !slices.Contains(arches, arch) {
				arches = append(arches, arch)
			}
			if entry.Qualification.Status == "qualified" {
				qualStatus = "qualified"
			} else if qualStatus != "qualified" && entry.Qualification.Status != "" {
				qualStatus = entry.Qualification.Status
			}
		}
	}
	if len(arches) == 0 {
		arches = []string{"amd64"}
	}
	return pubRef, arches, platforms, qualStatus
}

// buildExternalCatalog returns no third-party images: this fork installs
// Bluefin Dakota (ghcr.io/projectbluefin/dakota*) only.
func buildExternalCatalog() []curatedImage {
	return nil
}

// catalogLogoCache avoids re-decoding the same embedded PNG on every list
// row redraw — Fyne's widget.List recreates/reuses row widgets
// aggressively as the user scrolls, so this gets called often for the
// same handful of logos.
var catalogLogoCache = map[string]fyne.Resource{}

// catalogLogo returns a Fyne resource for an embedded logo asset, or nil
// if assetName is empty or the asset can't be loaded — callers should
// treat nil as "render no icon for this row" rather than erroring, since
// a missing logo shouldn't block the whole catalog from being usable.
func catalogLogo(assetName string) fyne.Resource {
	if assetName == "" {
		return nil
	}
	if r, ok := catalogLogoCache[assetName]; ok {
		return r
	}
	data, err := catalogAssetsFS.ReadFile("assets/" + assetName)
	if err != nil {
		return nil
	}
	if _, _, err := image.Decode(bytes.NewReader(data)); err != nil {
		return nil
	}
	r := fyne.NewStaticResource(assetName, data)
	catalogLogoCache[assetName] = r
	return r
}
