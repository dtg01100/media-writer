package buildreq

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/projectbluefin/media-writer/helper/internal/catalog"
	"github.com/projectbluefin/media-writer/helper/internal/protocol"
	"github.com/projectbluefin/media-writer/helper/internal/registry"
)

const (
	fixtureRepo   = "projectbluefin/dakota-nvidia"
	fixtureDigest = "sha256:587f3ca08080c0612f363c541e179e73980b9158fc12947ede7dcacc5b98b336"
)

func fixtureFile(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "dakota", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// registryServer serves one repository: a platform manifest, the legacy
// cosign signature tag for it, and the blobs those name.
type registryServer struct {
	repo      string
	manifest  []byte
	signature []byte
	blobs     map[string][]byte
	noSig     bool
}

func (f *registryServer) client(t *testing.T) *registry.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			_, _ = w.Write([]byte(`{"token":"test"}`))
			return
		}
		prefix := "/v2/" + f.repo + "/"
		rest, ok := strings.CutPrefix(r.URL.Path, prefix)
		if !ok {
			http.NotFound(w, r)
			return
		}
		switch {
		case strings.HasPrefix(rest, "manifests/"):
			ref := strings.TrimPrefix(rest, "manifests/")
			switch {
			case ref == "stable" || ref == fixtureDigest:
				_, _ = w.Write(f.manifest)
			case strings.HasSuffix(ref, ".sig") && !f.noSig:
				_, _ = w.Write(f.signature)
			default:
				http.NotFound(w, r)
			}
		case strings.HasPrefix(rest, "blobs/"):
			b, ok := f.blobs[strings.TrimPrefix(rest, "blobs/")]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(b)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return registry.New(srv.URL)
}

func dakotaRegistry(t *testing.T) *registryServer {
	t.Helper()
	payload := fixtureFile(t, "payload.json")
	layerDigest := registry.Digest(payload)
	return &registryServer{
		repo:      fixtureRepo,
		manifest:  fixtureFile(t, "manifest.json"),
		signature: fixtureFile(t, "signature.json"),
		blobs:     map[string][]byte{layerDigest: payload},
	}
}

func dakotaRequest(t *testing.T, image string) []byte {
	t.Helper()
	req := &Request{
		SchemaVersion:  1,
		Kind:           "build-request",
		CustomImage:    false,
		Image:          image,
		Registry:       "https://ghcr.io",
		Target:         &Target{Variant: "dakota-nvidia", Flavor: "gnome-nvidia", Platform: "linux/amd64"},
		ResolvedInputs: &ResolvedInputs{},
		Options:        Options{Label: "DAKOTA_NVIDIA", Packages: []string{}, Flatpaks: []string{}, ExtraRun: []string{}, OutputFilename: "dakota.iso"},
	}
	doc, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func TestVerifySourcePinsTheSignedDigest(t *testing.T) {
	src := dakotaRegistry(t)
	out, err := VerifySource(context.Background(), src.client(t), dakotaRequest(t, "ghcr.io/"+fixtureRepo+":stable"))
	if err != nil {
		t.Fatal(err)
	}
	var got Request
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if got.ResolvedInputs == nil || got.ResolvedInputs.PlatformManifestDigest != fixtureDigest {
		t.Fatalf("platformManifestDigest = %+v, want %s", got.ResolvedInputs, fixtureDigest)
	}
	if got.Image != "ghcr.io/"+fixtureRepo+":stable" || got.Target.Platform != "linux/amd64" {
		t.Fatalf("request changed: %+v", got)
	}
}

func TestVerifySourceRefusesAnUnsignedImage(t *testing.T) {
	src := dakotaRegistry(t)
	src.noSig = true
	_, err := VerifySource(context.Background(), src.client(t), dakotaRequest(t, "ghcr.io/"+fixtureRepo+":stable"))
	kind, _ := protocol.Classify(err)
	if kind != protocol.KindVerifyMismatch {
		t.Fatalf("kind = %s, err %v", kind, err)
	}
}

func TestVerifySourceRefusesATamperedPayload(t *testing.T) {
	src := dakotaRegistry(t)
	payload := fixtureFile(t, "payload.json")
	tampered := bytes.Replace(payload, []byte(fixtureDigest), []byte("sha256:"+strings.Repeat("f", 64)), 1)
	tamperedDigest := registry.Digest(tampered)

	var sig map[string]any
	if err := json.Unmarshal(src.signature, &sig); err != nil {
		t.Fatal(err)
	}
	layers := sig["layers"].([]any)
	layers[0].(map[string]any)["digest"] = tamperedDigest
	src.signature, _ = json.Marshal(sig)
	src.blobs[tamperedDigest] = tampered

	_, err := VerifySource(context.Background(), src.client(t), dakotaRequest(t, "ghcr.io/"+fixtureRepo+":stable"))
	kind, _ := protocol.Classify(err)
	if kind != protocol.KindVerifyMismatch {
		t.Fatalf("kind = %s, err %v", kind, err)
	}
}

func TestVerifySourceRefusesATamperedSignature(t *testing.T) {
	src := dakotaRegistry(t)
	var sig map[string]any
	if err := json.Unmarshal(src.signature, &sig); err != nil {
		t.Fatal(err)
	}
	layer := sig["layers"].([]any)[0].(map[string]any)
	ann := layer["annotations"].(map[string]any)
	raw, err := base64.StdEncoding.DecodeString(ann["dev.cosignproject.cosign/signature"].(string))
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)-1] ^= 0xff
	ann["dev.cosignproject.cosign/signature"] = base64.StdEncoding.EncodeToString(raw)
	src.signature, _ = json.Marshal(sig)

	_, err = VerifySource(context.Background(), src.client(t), dakotaRequest(t, "ghcr.io/"+fixtureRepo+":stable"))
	kind, _ := protocol.Classify(err)
	if kind != protocol.KindVerifyMismatch {
		t.Fatalf("kind = %s, err %v", kind, err)
	}
}

func TestVerifySourceRefusesAnotherSigner(t *testing.T) {
	src := dakotaRegistry(t)
	for name, signer := range map[string]Signer{
		"identity": {IdentityRegexp: regexp.MustCompile(`^https://github\.com/example/`), SourceRepository: dakotaSigner.SourceRepository, SourceRef: dakotaSigner.SourceRef},
		"source":   {IdentityRegexp: dakotaSigner.IdentityRegexp, SourceRepository: "https://github.com/projectbluefin/evil", SourceRef: "refs/heads/testing"},
		"ref":      {IdentityRegexp: dakotaSigner.IdentityRegexp, SourceRepository: dakotaSigner.SourceRepository, SourceRef: "refs/heads/main"},
		"subject":  {IdentityRegexp: dakotaSigner.IdentityRegexp, SourceRepository: dakotaSigner.SourceRepository, SourceRef: dakotaSigner.SourceRef},
	} {
		t.Run(name, func(t *testing.T) {
			digest := fixtureDigest
			if name == "subject" {
				digest = "sha256:" + strings.Repeat("0", 64)
			}
			err := verifyImageSignature(context.Background(), src.client(t), fixtureRepo, digest, signer)
			if err == nil {
				t.Fatal("signature verified")
			}
			if !strings.Contains(err.Error(), "signature") && !strings.Contains(err.Error(), "certificate") {
				// sigstore-go's wording differs by check; the point is refusal.
				t.Logf("refused: %v", err)
			}
		})
	}
}

func TestVerifySourceLeavesImagesWithoutAPolicyAlone(t *testing.T) {
	doc := dakotaRequest(t, "ghcr.io/tuna-os/flounder:xfce")
	out, err := VerifySource(context.Background(), nil, doc)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out, doc) {
		t.Fatalf("request changed:\n got %s\nwant %s", out, doc)
	}
}

func TestVerifySourceRefusesAnUnknownProjectBluefinRepository(t *testing.T) {
	doc := dakotaRequest(t, "ghcr.io/projectbluefin/newproduct:stable")
	_, err := VerifySource(context.Background(), nil, doc)
	kind, _ := protocol.Classify(err)
	if kind != protocol.KindVerifyMismatch {
		t.Fatalf("kind = %s, err %v", kind, err)
	}
}

func TestSignerPolicyCoversCatalogProjectBluefinTargets(t *testing.T) {
	c, err := catalog.EmbeddedCatalog()
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, e := range c.Snapshot.Targets {
		ref := e.Publication.Ref
		if !strings.HasPrefix(ref, "ghcr.io/projectbluefin/") {
			continue
		}
		repo, _ := imageRepoTag(ref)
		signer, err := signerFor("https://ghcr.io", repo)
		if err != nil {
			t.Errorf("%s: %v", ref, err)
			continue
		}
		if signer.IdentityRegexp == nil {
			t.Errorf("%s has no signer policy", ref)
		}
		seen++
	}
	if seen == 0 {
		t.Fatal("no projectbluefin targets in the embedded catalog")
	}
}

func TestImageRepoTag(t *testing.T) {
	for _, c := range []struct{ image, repo, tag string }{
		{"ghcr.io/projectbluefin/dakota:stable", "projectbluefin/dakota", "stable"},
		{"dakota-nvidia:stable", "dakota-nvidia", "stable"},
		{"ghcr.io/tuna-os/flounder@sha256:" + strings.Repeat("a", 64), "tuna-os/flounder", "sha256:" + strings.Repeat("a", 64)},
		{"ghcr.io/projectbluefin/dakota", "projectbluefin/dakota", ""},
	} {
		repo, tag := imageRepoTag(c.image)
		if repo != c.repo || tag != c.tag {
			t.Errorf("%s: got %q %q, want %q %q", c.image, repo, tag, c.repo, c.tag)
		}
	}
}

func TestRegistryHostNormalizesTheDefaultPort(t *testing.T) {
	for _, c := range []struct{ raw, want string }{
		{"https://ghcr.io", "ghcr.io"},
		{"https://ghcr.io:443", "ghcr.io"},
		{"http://ghcr.io:80/", "ghcr.io"},
		{"https://GHCR.IO.", "ghcr.io"},
		{"ghcr.io:443/projectbluefin/utah", "ghcr.io"},
	} {
		if got := registryHost(c.raw); got != c.want {
			t.Errorf("registryHost(%q) = %q, want %q", c.raw, got, c.want)
		}
	}
}

// A request can name a projectbluefin image while telling the helper to fetch
// it from another registry. That host cannot be allowed to skip the signer
// policy: a mirror without the .sig tag, or one that serves different bytes,
// would otherwise build unverified.
func TestSignerForRefusesProjectBluefinImageFromAnotherHost(t *testing.T) {
	for _, reg := range []string{"https://mirror.example.com", "https://ghcr.io.example.com"} {
		if _, err := signerFor(reg, "projectbluefin/bluefin"); err == nil {
			t.Errorf("signerFor(%q, projectbluefin/bluefin) allowed the build", reg)
		}
	}
	if _, err := signerFor("https://mirror.example.com", "tuna-os/flounder"); err != nil {
		t.Errorf("a custom image from another registry should stay allowed: %v", err)
	}
}

func TestVerifySourceRefusesProjectBluefinImageFromAnotherRegistry(t *testing.T) {
	req := &Request{
		SchemaVersion:  1,
		Kind:           "build-request",
		Image:          "ghcr.io/projectbluefin/dakota:stable",
		Registry:       "https://mirror.example.com",
		Target:         &Target{Platform: "linux/amd64"},
		ResolvedInputs: &ResolvedInputs{},
	}
	doc, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	_, err = VerifySource(context.Background(), nil, doc)
	kind, _ := protocol.Classify(err)
	if kind != protocol.KindVerifyMismatch {
		t.Fatalf("kind = %s, err %v", kind, err)
	}
}

func TestVerifySourceAcceptsTheDefaultPortForGHCR(t *testing.T) {
	src := dakotaRegistry(t)
	req := &Request{
		SchemaVersion:  1,
		Kind:           "build-request",
		Image:          "ghcr.io/" + fixtureRepo + ":stable",
		Registry:       "https://ghcr.io:443",
		Target:         &Target{Platform: "linux/amd64"},
		ResolvedInputs: &ResolvedInputs{},
	}
	doc, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	out, err := VerifySource(context.Background(), src.client(t), doc)
	if err != nil {
		t.Fatalf("https://ghcr.io:443 should be ghcr.io: %v", err)
	}
	if !bytes.Contains(out, []byte(`"platformManifestDigest":"`+fixtureDigest+`"`)) {
		t.Fatalf("request was not pinned to the signed digest:\n%s", out)
	}
}

// signatureLayers decodes the fixture signature manifest so a test can change
// its layers and write it back with setSignatureLayers.
func signatureLayers(t *testing.T, src *registryServer) (map[string]any, []any) {
	t.Helper()
	var sig map[string]any
	if err := json.Unmarshal(src.signature, &sig); err != nil {
		t.Fatal(err)
	}
	return sig, sig["layers"].([]any)
}

func setSignatureLayers(t *testing.T, src *registryServer, sig map[string]any, layers []any) {
	t.Helper()
	sig["layers"] = layers
	b, err := json.Marshal(sig)
	if err != nil {
		t.Fatal(err)
	}
	src.signature = b
}

// A valid Dakota signature names the repository it was made for. The same
// signer publishes every dakota* repository, so the certificate alone would
// also pass for a sibling repository; only the payload's docker-reference
// stops a signature copied from dakota-nvidia from vouching for dakota.
func TestVerifySourceRefusesASignatureMadeForAnotherRepository(t *testing.T) {
	src := dakotaRegistry(t)
	src.repo = "projectbluefin/dakota"
	_, err := VerifySource(context.Background(), src.client(t), dakotaRequest(t, "ghcr.io/projectbluefin/dakota:stable"))
	if err == nil {
		t.Fatal("a signature made for dakota-nvidia verified projectbluefin/dakota")
	}
	kind, _ := protocol.Classify(err)
	if kind != protocol.KindVerifyMismatch {
		t.Fatalf("kind = %s, err %v", kind, err)
	}
}

// Each signature layer is checked on its own, so a broken layer ahead of a
// good one must not refuse the image.
func TestVerifySourceAcceptsAGoodLayerAfterABrokenOne(t *testing.T) {
	src := dakotaRegistry(t)
	sig, layers := signatureLayers(t, src)
	broken := map[string]any{
		"mediaType": "application/vnd.dev.cosign.simplesigning.v1+json",
		"digest":    "sha256:" + strings.Repeat("a", 64),
		"annotations": map[string]any{
			"dev.cosignproject.cosign/signature": "bm90IGEgc2lnbmF0dXJl",
		},
	}
	setSignatureLayers(t, src, sig, append([]any{broken}, layers...))

	out, err := VerifySource(context.Background(), src.client(t), dakotaRequest(t, "ghcr.io/"+fixtureRepo+":stable"))
	if err != nil {
		t.Fatalf("good layer after a broken one was refused: %v", err)
	}
	var got Request
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if got.ResolvedInputs == nil || got.ResolvedInputs.PlatformManifestDigest != fixtureDigest {
		t.Fatalf("platformManifestDigest = %+v, want %s", got.ResolvedInputs, fixtureDigest)
	}
}

// The layer media type is not part of what Sigstore signs, so the helper
// checks it itself: a layer that does not claim to be a simple-signing payload
// is refused even when its signature is otherwise valid.
func TestVerifySourceRefusesALayerWithAnotherMediaType(t *testing.T) {
	src := dakotaRegistry(t)
	sig, layers := signatureLayers(t, src)
	layers[0].(map[string]any)["mediaType"] = "application/vnd.oci.image.layer.v1.tar"
	setSignatureLayers(t, src, sig, layers)

	_, err := VerifySource(context.Background(), src.client(t), dakotaRequest(t, "ghcr.io/"+fixtureRepo+":stable"))
	if err == nil {
		t.Fatal("a layer with another media type verified")
	}
	kind, _ := protocol.Classify(err)
	if kind != protocol.KindVerifyMismatch {
		t.Fatalf("kind = %s, err %v", kind, err)
	}
}
