package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
)

// The embedded catalog is generated from the shared catalog; this pins wootc's
// offer set so a shared catalog edit cannot silently promote entries or add
// products without a reviewed change here too.
func TestEmbeddedCatalogStatusesAreReviewed(t *testing.T) {
	if embeddedCatalogErr != nil {
		t.Fatal(embeddedCatalogErr)
	}
	wantStatuses := map[string]string{
		"bluefin": "green", "dakota": "experimental", "dakota-nvidia": "experimental",
		"dakota-gaming": "experimental", "dakota-nvidia-gaming": "experimental",
		"yellowfin-gnome": "green",
		"yellowfin-kde":   "green", "bonito-gnome": "green", "bonito-kde": "green",
		"yellowfin-xfce": "green", "bonito-xfce": "experimental", "bonito-niri": "green",
		"skipjack-gnome": "green", "albacore-gnome": "green",
		"marlin-niri": "experimental", "marlin-gnome": "experimental", "aurora": "green",
		"bazzite": "green", "bazzite-deck": "experimental",
		"bazzite-nvidia-open": "experimental", "bazzite-nvidia": "experimental", "flounder-gnome": "experimental",
		"grouper-gnome": "green", "flounder-gnome-sid": "green",
	}
	if len(embeddedCatalog) != len(wantStatuses) {
		t.Fatalf("catalog membership changed without wootc review: %d", len(embeddedCatalog))
	}
	for _, image := range embeddedCatalog {
		if image.Status != wantStatuses[image.ID] {
			t.Errorf("%s status = %q, want %q", image.ID, image.Status, wantStatuses[image.ID])
		}
		if (image.ComposeFS && image.Bootloader != "systemd-boot") || (!image.ComposeFS && image.Bootloader != "grub2") {
			t.Errorf("%s: unsupported boot stack composeFs=%v bootloader=%q", image.ID, image.ComposeFS, image.Bootloader)
		}
		if image.ID == "dakota" && (image.ImageRef != "ghcr.io/projectbluefin/dakota:stable" || !image.ComposeFS) {
			t.Fatalf("Dakota reviewed identity/stack changed: %+v", image)
		}
	}
}

func TestEmbeddedCatalogRejectsEmptyAndUnknownFields(t *testing.T) {
	for _, data := range []string{`[]`, `[{"id":"x","surprise":1}]`, `[{"id":"x"}] []`, `{broken`} {
		if _, err := decodeEmbeddedCatalog([]byte(data)); err == nil {
			t.Errorf("decodeEmbeddedCatalog(%s) accepted it", data)
		}
	}
}

func TestTunaOSSnapshotProvenance(t *testing.T) {
	data, err := os.ReadFile("data/catalog-provenance.json")
	if err != nil {
		t.Fatal(err)
	}
	var provenance struct {
		TunaOS struct {
			URL            string `json:"url"`
			GeneratedAt    string `json:"generatedAt"`
			SnapshotDigest string `json:"snapshotDigest"`
			SHA256         string `json:"sha256"`
		} `json:"tunaosSnapshot"`
	}
	if err := decodeStrictJSON(data, &provenance); err != nil {
		t.Fatal(err)
	}
	snapshot, err := os.ReadFile("data/tunaos-catalog-snapshot.json")
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(snapshot)
	if provenance.TunaOS.URL != "https://iso.tunaos.org/catalog-snapshot.json" || provenance.TunaOS.GeneratedAt == "" ||
		!strings.HasPrefix(provenance.TunaOS.SnapshotDigest, "sha256:") || provenance.TunaOS.SHA256 != hex.EncodeToString(digest[:]) {
		t.Fatalf("TunaOS snapshot drifted from its pin: %+v", provenance.TunaOS)
	}
}

// The TunaOS brand shows only green entries of the shared catalog, unchanged.
// catalog_sync.py --check proves each one also has an install run.
func TestTunaOSBrandCatalogShowsOnlyGreenSharedImages(t *testing.T) {
	brand, err := catalogForBrand(brandFS, "tunaos")
	if err != nil || len(brand) == 0 {
		t.Fatalf("TunaOS brand catalog: %v (%d images)", err, len(brand))
	}
	shared := map[string]Image{}
	for _, image := range embeddedCatalog {
		shared[image.ID] = image
	}
	for _, image := range brand {
		if image.Status != "green" || !reflect.DeepEqual(image, shared[image.ID]) {
			t.Errorf("TunaOS brand offers %q that is not a green shared entry: %+v", image.ID, image)
		}
	}
}

func TestPrivateBrandOverridesKeepThePublicImageContract(t *testing.T) {
	// Partner catalogs still use the public Image format and may intentionally
	// supply identities/backends outside the shared catalog.
	assets := fstest.MapFS{"branding/acme/images.json": {Data: []byte(`[{"id":"acme","name":"Acme","imageRef":"registry.example/private:release","composeFs":true,"bootloader":"custom","status":"experimental"}]`)}}
	got, err := resolveImageCatalogue(assets, "acme", Branding{Catalog: []string{"acme"}}, SupportPolicy{ExperimentalImages: true}, nil)
	if err != nil || len(got) != 1 || got[0].ImageRef != "registry.example/private:release" || got[0].Bootloader != "custom" || !got[0].ComposeFS {
		t.Fatalf("private brand override lost: %+v, %v", got, err)
	}
	got, err = resolveImageCatalogue(assets, "acme", Branding{}, SupportPolicy{}, nil)
	if err != nil || len(got) != 0 {
		t.Fatalf("private brand bypassed channel gate: %+v, %v", got, err)
	}
}

// A brand whose preferred image is not admitted on this channel offers the
// alternate list it names (bluefin.exe ships dakota-nvidia; alpha offers the
// green Bluefin image instead, #182). The fallback passes the same channel
// gate, so it can never offer an experimental image on alpha.
func TestBrandCatalogFallbackHonorsTheChannel(t *testing.T) {
	assets := fstest.MapFS{"branding/acme/images.json": {Data: []byte(`[
		{"id":"preferred","name":"Preferred","imageRef":"registry.example/preferred:1","status":"experimental"},
		{"id":"fallback","name":"Fallback","imageRef":"registry.example/fallback:1","status":"green"},
		{"id":"unstable","name":"Unstable","imageRef":"registry.example/unstable:1","status":"experimental"}]`)}}
	brand := Branding{Catalog: []string{"preferred"}, FallbackCatalog: []string{"fallback"}}
	got, err := resolveImageCatalogue(assets, "acme", brand, supportPolicyFor("alpha", brand, false), nil)
	if err != nil || len(got) != 1 || got[0].ID != "fallback" {
		t.Fatalf("alpha catalogue = %+v, %v", got, err)
	}
	got, err = resolveImageCatalogue(assets, "acme", brand, supportPolicyFor("beta", brand, false), nil)
	if err != nil || len(got) != 1 || got[0].ID != "preferred" {
		t.Fatalf("beta catalogue = %+v, %v", got, err)
	}
	// The fallback cannot promote an experimental image on alpha.
	unstable := Branding{Catalog: []string{"preferred"}, FallbackCatalog: []string{"unstable"}}
	got, err = resolveImageCatalogue(assets, "acme", unstable, supportPolicyFor("alpha", unstable, false), nil)
	if err != nil || len(got) != 0 {
		t.Fatalf("alpha fallback admitted an experimental image: %+v, %v", got, err)
	}
	// A fallback is an alternate list, not an extra one: it cannot add an
	// image while the brand's catalog is already admitted.
	scoped := Branding{Catalog: []string{"fallback"}, FallbackCatalog: []string{"unstable"}}
	got, err = resolveImageCatalogue(assets, "acme", scoped, supportPolicyFor("alpha", scoped, false), nil)
	if err != nil || len(got) != 1 || got[0].ID != "fallback" {
		t.Fatalf("fallback widened an admitted catalog: %+v, %v", got, err)
	}
}

// nativeImageAdmission accepts a fallback image the catalogue offered and
// still refuses images outside the brand's two lists.
func TestNativeImageAdmissionHonorsTheBrandFallback(t *testing.T) {
	fallback := Image{ID: "fallback", Name: "Fallback", ImageRef: "registry.example/fallback:1", Status: "green"}
	brand := Branding{Catalog: []string{"preferred"}, FallbackCatalog: []string{"fallback"}}
	if ok, reason := nativeImageAdmission(fallback, brand, SupportPolicy{Channel: "alpha"}); !ok {
		t.Fatalf("fallback image blocked: %s", reason)
	}
	other := Image{ID: "other", Name: "Other", ImageRef: "registry.example/other:1", Status: "green"}
	if ok, _ := nativeImageAdmission(other, brand, SupportPolicy{Channel: "alpha"}); ok {
		t.Fatal("brand admission leaked outside both brand lists")
	}
	unstable := Image{ID: "unstable", Name: "Unstable", ImageRef: "registry.example/unstable:1", Status: "experimental"}
	experimentalFallback := Branding{Catalog: []string{"preferred"}, FallbackCatalog: []string{"unstable"}}
	if ok, _ := nativeImageAdmission(unstable, experimentalFallback, SupportPolicy{Channel: "alpha"}); ok {
		t.Fatal("fallback admitted an experimental image on alpha")
	}
}

// bluefin.exe is the Dakota NVIDIA installer (d6f14b28). On alpha that image
// is not admitted, so the brand offers its green fallback; beta still offers
// the configured Dakota NVIDIA image (#182).
func TestBluefinBrandFallsBackToGreenOnAlpha(t *testing.T) {
	brand := embeddedBrandJSON(t, "bluefin")
	alpha, err := resolveImageCatalogue(brandFS, "bluefin", brand, supportPolicyFor("alpha", brand, false), nil)
	if err != nil || len(alpha) != 1 || alpha[0].ID != "bluefin" {
		t.Fatalf("bluefin alpha catalogue = %+v, %v", alpha, err)
	}
	beta, err := resolveImageCatalogue(brandFS, "bluefin", brand, supportPolicyFor("beta", brand, false), nil)
	if err != nil || len(beta) != 1 || beta[0].ID != "dakota-nvidia" {
		t.Fatalf("bluefin beta catalogue = %+v, %v", beta, err)
	}
}

func TestEmbeddedCatalogCachedResultsCannotBeMutatedByCallers(t *testing.T) {
	first, err := catalogForBrand(fstest.MapFS{}, "wootc")
	if err != nil || len(first) == 0 {
		t.Fatalf("embedded catalog unavailable: %v", err)
	}
	want := first[0]
	first[0].ImageRef = "changed by caller"
	second, err := catalogForBrand(fstest.MapFS{}, "wootc")
	if err != nil || len(second) == 0 || second[0] != want {
		t.Fatalf("caller changed cached catalog: %+v, %v", second, err)
	}
}

func TestEnterpriseOverrideRemainsAuthoritative(t *testing.T) {
	asBrandBuild(t, "wootc")
	t.Setenv("WOOTC_CHANNEL", "alpha")
	root := t.TempDir()
	path := filepath.Join(root, "images.json")
	data := `[{"id":"enterprise","name":"Enterprise","imageRef":"registry.example/private:release","composeFs":true,"bootloader":"custom","status":"experimental"}]`
	if err := os.WriteFile(path, []byte(data), 0644); err != nil {
		t.Fatal(err)
	}
	got, err := imagesAt(root)
	if err != nil || len(got) != 1 || got[0].ID != "enterprise" || got[0].Bootloader != "custom" || !got[0].ComposeFS {
		t.Fatalf("trusted enterprise catalog no longer overrides shared policy: %+v, %v", got, err)
	}
}
