package buildreq

// This file carries the signer policy for system images the helper builds and
// the keyless cosign check that runs before the engine may fetch one. The
// images publish a legacy cosign signature as the OCI tag sha256-<digest>.sig;
// the layer annotations hold the certificate, the Rekor bundle and the
// signature, and the layer body is the simple-signing payload that names the
// image digest. sigstore-go verifies the certificate chain, the certificate
// transparency log, the Rekor inclusion promise and the signature. The policy
// then checks the identity, issuer, source repository and source ref that the
// certificate records.

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strings"
	"sync"

	"github.com/projectbluefin/media-writer/helper/internal/protocol"
	"github.com/projectbluefin/media-writer/helper/internal/registry"
	protobundle "github.com/sigstore/protobuf-specs/gen/pb-go/bundle/v1"
	protocommon "github.com/sigstore/protobuf-specs/gen/pb-go/common/v1"
	protorekor "github.com/sigstore/protobuf-specs/gen/pb-go/rekor/v1"
	"github.com/sigstore/sigstore-go/pkg/bundle"
	"github.com/sigstore/sigstore-go/pkg/fulcio/certificate"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/verify"
)

// sigstoreTrustedRootJSON is Sigstore's public-good trusted root (Fulcio CAs,
// Rekor logs, certificate transparency logs, timestamp authority), copied from
// github.com/sigstore/root-signing targets/trusted_root.json at commit
// e49f0191bb84f143d8ef42d217ffc413664a6f19 (2026-12-07). It changes only when
// Sigstore rotates a key; refresh it from that file then.
//
//go:embed sigstore-trusted-root.json
var sigstoreTrustedRootJSON []byte

// githubIssuer is the OIDC issuer a GitHub Actions keyless signature records.
const githubIssuer = "https://token.actions.githubusercontent.com"

// maxSignaturePayload bounds the simple-signing payload of one signature.
// Real payloads are under a KiB; the cap only stops a hostile registry from
// making the helper buffer something else.
const maxSignaturePayload = 4 << 20

// Cosign annotation keys on a legacy OCI signature layer.
const (
	annotationSignature   = "dev.cosignproject.cosign/signature"
	annotationCertificate = "dev.sigstore.cosign/certificate"
	annotationChain       = "dev.sigstore.cosign/chain"
	annotationBundle      = "dev.sigstore.cosign/bundle"
)

// verifyMessage is the one sentence the GUIs show for a refused image.
const verifyMessage = "This system image did not come from the signed builds Project Bluefin publishes, so the app will not build it."

// The migration tool applies the same policy before it installs an image:
// bootc-migrate/crates/bootc-migrate-core/src/image_signature.rs. Change the
// two together.

// Signer is the CI run that must have signed a system image: the certificate
// identity (the workflow that holds the signing job), the repository the run
// belonged to and the ref it ran on. The last two are Fulcio extensions that
// tell apart reusable workflows called from different repositories.
type Signer struct {
	IdentityRegexp   *regexp.Regexp
	SourceRepository string
	SourceRef        string
}

// bluefinSigner publishes ghcr.io/projectbluefin/bluefin and bluefin-nvidia.
// Both the product's own workflows and the shared projectbluefin/actions
// workflows sign; that is the same identity the release workflow trusts when
// it promotes the testing digests to stable.
var bluefinSigner = Signer{
	IdentityRegexp:   regexp.MustCompile(`^https://github\.com/projectbluefin/(bluefin|actions)/\.github/workflows/`),
	SourceRepository: "https://github.com/projectbluefin/bluefin",
	SourceRef:        "refs/heads/testing",
}

// dakotaSigner publishes the dakota images. The identity is the release
// workflow's own: publish.yml on testing, which is what projectbluefin/dakota
// checks before it moves stable. A merge-queue run signs under
// refs/heads/gh-readonly-queue/..., which the SourceRef pin below already
// refuses; it is not part of the policy.
var dakotaSigner = Signer{
	IdentityRegexp:   regexp.MustCompile(`^https://github\.com/projectbluefin/dakota/\.github/workflows/publish\.yml@refs/heads/testing$`),
	SourceRepository: "https://github.com/projectbluefin/dakota",
	SourceRef:        "refs/heads/testing",
}

// utahSigner publishes the utah images through the shared reusable build
// workflow at a pinned commit.
var utahSigner = Signer{
	IdentityRegexp:   regexp.MustCompile(`^https://github\.com/projectbluefin/actions/\.github/workflows/reusable-build\.yml@[0-9a-f]{40}$`),
	SourceRepository: "https://github.com/projectbluefin/utah",
	SourceRef:        "refs/heads/testing",
}

// signerFor returns the signer a ghcr.io repository must have. A nil error
// and a zero Signer mean the repository has no declared policy, so the build
// keeps its old behaviour. An error means the repository is one we know signs
// images but has no policy yet: refuse it rather than build it unverified.
func signerFor(registryURL, repo string) (Signer, error) {
	host := registryHost(registryURL)
	if host == "" {
		host = "ghcr.io"
	}
	repo = strings.ToLower(strings.Trim(strings.TrimSpace(repo), "/"))
	if host != "ghcr.io" {
		// A request may name the ghcr.io projectbluefin image but fetch it from
		// another registry. Verification would still be sound (the payload
		// names the digest), but a mirror that drops the .sig tag, or a
		// registry that answers with another image, would turn a missing
		// policy into a silent build. Refuse it; custom images are still
		// allowed from anywhere.
		if strings.HasPrefix(repo, "projectbluefin/") {
			return Signer{}, fmt.Errorf("%s is a Project Bluefin image, but the request fetches it from %s instead of ghcr.io", repo, host)
		}
		return Signer{}, nil
	}
	switch {
	case repo == "projectbluefin/bluefin", repo == "projectbluefin/bluefin-nvidia":
		return bluefinSigner, nil
	case repo == "projectbluefin/dakota", strings.HasPrefix(repo, "projectbluefin/dakota-"):
		return dakotaSigner, nil
	case repo == "projectbluefin/utah", repo == "projectbluefin/utah-nvidia":
		return utahSigner, nil
	case strings.HasPrefix(repo, "projectbluefin/"):
		return Signer{}, fmt.Errorf("%s publishes images, but this app has no signer policy for it", repo)
	}
	return Signer{}, nil
}

func registryHost(raw string) string {
	s := strings.TrimSpace(strings.ToLower(raw))
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	if i := strings.Index(s, "/"); i >= 0 {
		s = s[:i]
	}
	if h, _, err := net.SplitHostPort(s); err == nil {
		s = h
	}
	return strings.TrimSuffix(strings.Trim(s, "[]"), ".")
}

// imageRepoTag splits an image reference into repository and tag. A digest
// reference keeps the digest as the tag so the registry resolves it directly.
func imageRepoTag(image string) (repo, tag string) {
	img := strings.TrimSpace(image)
	img = strings.TrimPrefix(img, "https://")
	img = strings.TrimPrefix(img, "http://")
	if first, rest, ok := strings.Cut(img, "/"); ok && strings.ContainsAny(first, ".:") {
		img = rest
	}
	if i := strings.Index(img, "@"); i >= 0 {
		return img[:i], img[i+1:]
	}
	if i := strings.LastIndex(img, ":"); i > strings.LastIndex(img, "/") {
		return img[:i], img[i+1:]
	}
	return img, ""
}

// canonicalRepo is the repository part of a docker-reference, without the
// registry host.
func canonicalRepo(ref string) string {
	ref = strings.ToLower(strings.TrimSpace(ref))
	ref = strings.TrimPrefix(ref, "https://")
	ref = strings.TrimPrefix(ref, "http://")
	if first, rest, ok := strings.Cut(ref, "/"); ok && strings.ContainsAny(first, ".:") {
		ref = rest
	}
	return ref
}

var (
	trustOnce  sync.Once
	trustRoot  root.TrustedMaterial
	trustError error
)

func trustedRoot() (root.TrustedMaterial, error) {
	trustOnce.Do(func() {
		trustRoot, trustError = root.NewTrustedRootFromJSON(sigstoreTrustedRootJSON)
	})
	return trustRoot, trustError
}

// VerifySource checks the keyless cosign signature of a BuildRequest's source
// image and pins the request to the platform manifest digest that was signed.
// Images without a declared signer policy are returned unchanged. Every
// failure is reported before the engine runs, so a refused image writes
// nothing.
func VerifySource(ctx context.Context, c *registry.Client, doc []byte) ([]byte, error) {
	var r Request
	if err := json.Unmarshal(doc, &r); err != nil {
		return nil, err
	}
	if strings.TrimSpace(r.Image) == "" {
		return doc, nil
	}
	registryURL := r.Registry
	if strings.TrimSpace(registryURL) == "" {
		registryURL = DirectRegistry
	}
	repo, tag := imageRepoTag(r.Image)
	signer, err := signerFor(registryURL, repo)
	if err != nil {
		return nil, protocol.Wrap(protocol.KindVerifyMismatch, err, verifyMessage)
	}
	if signer.IdentityRegexp == nil {
		return doc, nil
	}
	platform := "linux/amd64"
	if r.Target != nil && strings.TrimSpace(r.Target.Platform) != "" {
		platform = r.Target.Platform
	}
	ref := tag
	if r.ResolvedInputs != nil {
		if pinned := strings.TrimSpace(r.ResolvedInputs.PlatformManifestDigest); pinned != "" {
			ref = pinned
		}
	}
	if ref == "" {
		return nil, protocol.Wrap(protocol.KindVerifyMismatch, fmt.Errorf("%s has no tag or digest", r.Image), verifyMessage)
	}
	_, digest, err := c.ResolvePlatform(ctx, repo, ref, platform)
	if err != nil {
		if registry.IsNotFound(err) || errors.Is(err, registry.PlatformNotFound) {
			return nil, protocol.Wrap(protocol.KindVerifyMismatch, err, "The system image is not available on the server, so the app will not build it.")
		}
		return nil, protocol.Wrap(protocol.KindNetwork, err, "Could not check the system image on the server. Check your internet connection and try again.")
	}
	if err := verifyImageSignature(ctx, c, repo, digest, signer); err != nil {
		if isNetworkError(err) {
			return nil, protocol.Wrap(protocol.KindNetwork, err, "Could not check the system image's signature. Check your internet connection and try again.")
		}
		return nil, protocol.Wrap(protocol.KindVerifyMismatch, err, verifyMessage)
	}
	var m map[string]any
	if err := json.Unmarshal(doc, &m); err != nil {
		return nil, err
	}
	ri, _ := m["resolvedInputs"].(map[string]any)
	if ri == nil {
		ri = map[string]any{}
		m["resolvedInputs"] = ri
	}
	ri["platformManifestDigest"] = digest
	if idx, _ := ri["indexDigest"].(string); idx == digest {
		ri["indexDigest"] = ""
	}
	out, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// isNetworkError distinguishes a registry that could not be reached from a
// signature that did not verify. A registry 4xx is an answer, not a network
// failure; a 5xx and transport errors are worth retrying.
func isNetworkError(err error) bool {
	var se *registry.StatusError
	if errors.As(err, &se) {
		return se.Status >= 500
	}
	var ne net.Error
	return errors.As(err, &ne)
}

func signatureError(format string, a ...any) error {
	return fmt.Errorf(format, a...)
}

// cosignLayer is one layer of a legacy cosign signature manifest.
type cosignLayer struct {
	MediaType   string            `json:"mediaType"`
	Digest      string            `json:"digest"`
	Annotations map[string]string `json:"annotations"`
}

type cosignManifest struct {
	Layers []cosignLayer `json:"layers"`
}

// simpleSigning is the payload a cosign signature covers.
type simpleSigning struct {
	Critical struct {
		Identity struct {
			DockerReference string `json:"docker-reference"`
		} `json:"identity"`
		Image struct {
			DockerManifestDigest string `json:"docker-manifest-digest"`
		} `json:"image"`
		Type string `json:"type"`
	} `json:"critical"`
}

// rekorBundle is the legacy Rekor bundle cosign stores in an annotation.
type rekorBundle struct {
	SignedEntryTimestamp string `json:"SignedEntryTimestamp"`
	Payload              struct {
		Body           string `json:"body"`
		IntegratedTime int64  `json:"integratedTime"`
		LogIndex       int64  `json:"logIndex"`
		LogID          string `json:"logID"`
	} `json:"Payload"`
}

// verifyImageSignature verifies at least one keyless cosign signature on the
// platform manifest digest against signer. The signature artifact is the
// repository's sha256-<hex>.sig tag; each layer is a separately signed payload,
// so a bad layer does not hide a good one.
func verifyImageSignature(ctx context.Context, c *registry.Client, repo, digest string, signer Signer) error {
	tag := strings.ReplaceAll(digest, ":", "-") + ".sig"
	body, _, err := c.ManifestBytes(ctx, repo, tag)
	if err != nil {
		if registry.IsNotFound(err) {
			return signatureError("%s@%s has no signature: %v", repo, digest, err)
		}
		return err
	}
	var m cosignManifest
	if err := json.Unmarshal(body, &m); err != nil {
		return signatureError("signature manifest %s:%s: %v", repo, tag, err)
	}
	if len(m.Layers) == 0 {
		return signatureError("signature manifest %s:%s has no layers", repo, tag)
	}
	roots, err := trustedRoot()
	if err != nil {
		return signatureError("Sigstore trusted root: %v", err)
	}
	v, err := verify.NewVerifier(roots,
		verify.WithSignedCertificateTimestamps(1),
		verify.WithTransparencyLog(1),
		verify.WithObserverTimestamps(1),
	)
	if err != nil {
		return signatureError("signature verifier: %v", err)
	}
	var last error
	for _, l := range m.Layers {
		if err := verifyLayer(ctx, c, repo, digest, signer, v, l); err != nil {
			last = err
			continue
		}
		return nil
	}
	if last == nil {
		last = signatureError("%s@%s has no usable signature", repo, digest)
	}
	return last
}

func verifyLayer(ctx context.Context, c *registry.Client, repo, digest string, signer Signer, v *verify.Verifier, l cosignLayer) error {
	if l.MediaType != "" && l.MediaType != "application/vnd.dev.cosign.simplesigning.v1+json" {
		return signatureError("layer %s has media type %q", l.Digest, l.MediaType)
	}
	ann := l.Annotations
	if ann[annotationSignature] == "" || ann[annotationCertificate] == "" || ann[annotationBundle] == "" {
		return signatureError("layer %s lacks a signature, certificate or Rekor bundle", l.Digest)
	}
	payload, err := c.Blob(ctx, repo, l.Digest, maxSignaturePayload)
	if err != nil {
		return err
	}
	var p simpleSigning
	if err := json.Unmarshal(payload, &p); err != nil {
		return signatureError("signature payload %s: %v", l.Digest, err)
	}
	if p.Critical.Type != "cosign container image signature" {
		return signatureError("signature payload type %q", p.Critical.Type)
	}
	if got := strings.TrimSpace(p.Critical.Image.DockerManifestDigest); got != digest {
		return signatureError("signature covers %s, not %s", got, digest)
	}
	if got := canonicalRepo(p.Critical.Identity.DockerReference); got != canonicalRepo(repo) {
		return signatureError("signature names %s, not %s", p.Critical.Identity.DockerReference, repo)
	}
	certs, err := parseCertificates(ann[annotationCertificate])
	if err != nil {
		return signatureError("signature certificate: %v", err)
	}
	if len(certs) == 0 {
		return signatureError("signature layer has no certificate")
	}
	if chain := ann[annotationChain]; chain != "" {
		more, err := parseCertificates(chain)
		if err != nil {
			return signatureError("certificate chain: %v", err)
		}
		certs = append(certs, more...)
	}
	var rb rekorBundle
	if err := json.Unmarshal([]byte(ann[annotationBundle]), &rb); err != nil {
		return signatureError("Rekor bundle: %v", err)
	}
	if rb.Payload.Body == "" || rb.SignedEntryTimestamp == "" || rb.Payload.LogID == "" {
		return signatureError("Rekor bundle is incomplete")
	}
	entryBody, err := base64.StdEncoding.DecodeString(rb.Payload.Body)
	if err != nil {
		return signatureError("Rekor entry: %v", err)
	}
	set, err := base64.StdEncoding.DecodeString(rb.SignedEntryTimestamp)
	if err != nil {
		return signatureError("Rekor signed entry timestamp: %v", err)
	}
	logID, err := hex.DecodeString(rb.Payload.LogID)
	if err != nil {
		return signatureError("Rekor log id: %v", err)
	}
	sig, err := base64.StdEncoding.DecodeString(ann[annotationSignature])
	if err != nil {
		return signatureError("signature: %v", err)
	}
	sum := sha256.Sum256(payload)
	pb := &protobundle.Bundle{
		MediaType: "application/vnd.dev.sigstore.bundle+json;version=0.1",
		VerificationMaterial: &protobundle.VerificationMaterial{
			Content: &protobundle.VerificationMaterial_X509CertificateChain{
				X509CertificateChain: &protocommon.X509CertificateChain{Certificates: certs},
			},
			TlogEntries: []*protorekor.TransparencyLogEntry{{
				LogIndex:          rb.Payload.LogIndex,
				LogId:             &protocommon.LogId{KeyId: logID},
				KindVersion:       &protorekor.KindVersion{Kind: "hashedrekord", Version: "0.0.1"},
				IntegratedTime:    rb.Payload.IntegratedTime,
				InclusionPromise:  &protorekor.InclusionPromise{SignedEntryTimestamp: set},
				CanonicalizedBody: entryBody,
			}},
		},
		Content: &protobundle.Bundle_MessageSignature{
			MessageSignature: &protocommon.MessageSignature{
				MessageDigest: &protocommon.HashOutput{Algorithm: protocommon.HashAlgorithm_SHA2_256, Digest: sum[:]},
				Signature:     sig,
			},
		},
	}
	b, err := bundle.NewBundle(pb)
	if err != nil {
		return signatureError("Sigstore bundle: %v", err)
	}
	policy := verify.NewPolicy(
		verify.WithArtifactDigest("sha256", sum[:]),
		verify.WithCertificateIdentity(verify.CertificateIdentity{
			SubjectAlternativeName: verify.SubjectAlternativeNameMatcher{Regexp: *signer.IdentityRegexp},
			Issuer:                 verify.IssuerMatcher{Issuer: githubIssuer},
			Extensions: certificate.Extensions{
				SourceRepositoryURI: signer.SourceRepository,
				SourceRepositoryRef: signer.SourceRef,
			},
		}),
	)
	if _, err := v.Verify(b, policy); err != nil {
		return signatureError("%v", err)
	}
	return nil
}

func parseCertificates(raw string) ([]*protocommon.X509Certificate, error) {
	var out []*protocommon.X509Certificate
	rest := []byte(raw)
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			return nil, err
		}
		out = append(out, &protocommon.X509Certificate{RawBytes: block.Bytes})
	}
	if len(out) == 0 {
		return nil, errors.New("no PEM certificate")
	}
	return out, nil
}
