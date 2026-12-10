package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// imageNeedsMok reports whether the embedded catalog requires MOK enrollment.
func imageNeedsMok(ref string) bool {
	catalog, err := catalogForBrand(brandFS, brandID)
	if err != nil {
		return false
	}
	for _, img := range catalog {
		if img.ImageRef == ref {
			return img.MokEnroll != ""
		}
	}
	return false
}

// GetImages resolves enterprise overrides, offline bundles, branding, the
// active release-channel gate and the AllowedImages policy into the catalog
// exposed through Wails.
func (a *App) GetImages() ([]Image, error) {
	return imagesAt(wootcDir())
}

func imagesAt(root string) ([]Image, error) {
	images, err := channelImagesAt(root)
	if err != nil {
		return nil, err
	}
	m, err := managedPolicyReader()
	if err != nil {
		return nil, err
	}
	return m.filterImages(images), nil
}

func channelImagesAt(root string) ([]Image, error) {
	if override, ok := overrideImagesAt(root); ok {
		return override, nil
	}
	return resolveImageCatalogue(brandFS, brandID, effectiveBrandingAt(root), supportPolicyAt(root), readBundleInfoAt(filepath.Join(root, "bundle")))
}

// overrideImagesAt is the enterprise images.json override, when present.
func overrideImagesAt(root string) ([]Image, bool) {
	data, err := os.ReadFile(filepath.Join(root, "images.json"))
	if err != nil {
		return nil, false
	}
	var override []Image
	if json.Unmarshal(data, &override) != nil || len(override) == 0 {
		return nil, false
	}
	return override, true
}

// Resolve the existing catalogue with explicit metadata observations. Both
// legacy and native callers use this policy; callers own trusted reads.
func resolveImageCatalogue(assets fs.FS, id string, brand Branding, policy SupportPolicy, bundle *BundleInfo) ([]Image, error) {
	catalog, err := catalogForBrand(assets, id)
	if err != nil {
		return nil, err
	}

	if b := bundle; b != nil && b.Source != "predownload" {
		for _, img := range catalog {
			if img.ImageRef == b.Image {
				return []Image{img}, nil
			}
		}
		return []Image{{
			ID: "bundled", Name: "Included with this installer", Emoji: "📦",
			ImageRef: b.Image, Status: "green",
			Description: "Included with this installer — no download needed.",
			Bootloader:  "auto",
		}}, nil
	}

	brandScoped := false
	offered := catalog
	if ids := brand.Catalog; len(ids) > 0 {
		offered = brandCatalogImages(catalog, ids)
		if len(offered) == 0 {
			return nil, fmt.Errorf("brand catalog contains no known images")
		}
		brandScoped = true
	}
	admitted := channelAdmitted(offered, policy)
	// A brand whose preferred images are not admitted on this channel offers
	// the alternate list it names (bluefin.exe ships dakota-nvidia; on alpha
	// that image is experimental, so the green Bluefin image is offered). The
	// fallback passes the same channel gate and needs a brand catalog, so it
	// cannot offer an image the channel refuses or open the shared catalog.
	if len(admitted) == 0 && brandScoped && len(brand.FallbackCatalog) > 0 {
		admitted = channelAdmitted(brandCatalogImages(catalog, brand.FallbackCatalog), policy)
	}
	return admitted, nil
}

func channelAdmitted(catalog []Image, policy SupportPolicy) []Image {
	if policy.ExperimentalImages {
		return catalog
	}
	green := make([]Image, 0, len(catalog))
	for _, img := range catalog {
		if img.Status == "green" {
			green = append(green, img)
		}
	}
	return green
}

// A distro may embed its catalog beside its brand without editing the shared
// upstream catalog. A malformed override must not fall back to another distro.
func catalogForBrand(assets fs.FS, id string) ([]Image, error) {
	data, err := fs.ReadFile(assets, "branding/"+id+"/images.json")
	if errors.Is(err, fs.ErrNotExist) {
		// Callers filter in place; never expose the cached canonical slice.
		return append([]Image(nil), embeddedCatalog...), embeddedCatalogErr
	} else if err != nil {
		return nil, err
	}
	var catalog []Image
	if err := json.Unmarshal(data, &catalog); err != nil {
		return nil, fmt.Errorf("parse brand catalog: %w", err)
	}
	if len(catalog) == 0 {
		return nil, fmt.Errorf("brand catalog is empty")
	}
	return catalog, nil
}

// brandCatalogImages preserves the configured brand order and skips stale IDs.
func brandCatalogImages(catalog []Image, ids []string) []Image {
	if len(ids) == 0 {
		return nil
	}
	byID := make(map[string]Image, len(catalog))
	for _, img := range catalog {
		byID[img.ID] = img
	}
	picked := make([]Image, 0, len(ids))
	for _, id := range ids {
		if img, ok := byID[id]; ok {
			picked = append(picked, img)
		}
	}
	return picked
}
