//! Signature check of the target image before any route installs it (#399).
//!
//! The Project Bluefin images carry a keyless cosign signature from their
//! GitHub Actions release workflow. The USB installer's helper checks that
//! signature before it builds an installer (`helper/internal/buildreq/
//! signers.go`, media-writer #377). This module applies the same per-image
//! signer policy before a migration stages the image:
//!
//! 1. Resolve the tag to the platform manifest digest for this machine.
//! 2. Read the legacy cosign signature tag `sha256-<hex>.sig` and check one of
//!    its layers: the simple-signing payload names that digest and that
//!    repository, the Fulcio certificate chains to the Sigstore trusted root,
//!    the Rekor inclusion promise is signed by a trusted Rekor key and records
//!    this payload, signature and certificate, the certificate was valid when
//!    Rekor logged the entry, and the certificate's identity, issuer, source
//!    repository and source ref match the signer policy.
//! 3. Return the digest, so the route can confirm that what it installed is
//!    the image that was checked, and stop the migration if it is not.
//!
//! This check covers the first installed image only. Later `bootc upgrade`
//! runs on the migrated system are not checked by this tool.
//!
//! Images with no signer policy (another registry, another organization, a
//! local image) keep the old behaviour, with a warning. A Project Bluefin
//! image that fails the check, has no policy, or comes from another registry
//! stops the migration.

use anyhow::{Context, Result, anyhow, bail};
use openssl::asn1::Asn1Time;
use openssl::hash::MessageDigest;
use openssl::pkey::{Id, PKey, Public};
use openssl::sign::Verifier;
use openssl::stack::Stack;
use openssl::x509::{X509, X509StoreContext, store::X509StoreBuilder, verify::X509VerifyFlags};
use serde_json::Value;
use sha2::Digest as _;
use std::cmp::Ordering;

/// Sigstore's public-good trusted root (Fulcio CAs, Rekor logs). The same
/// file as `helper/internal/buildreq/sigstore-trusted-root.json`, copied from
/// github.com/sigstore/root-signing targets/trusted_root.json at commit
/// e49f0191bb84f143d8ef42d217ffc413664a6f19 (2026-12-07). Refresh both
/// copies together when Sigstore rotates a key.
const SIGSTORE_TRUSTED_ROOT: &str = include_str!("sigstore-trusted-root.json");

/// The OIDC issuer a GitHub Actions keyless signature records.
const GITHUB_ISSUER: &str = "https://token.actions.githubusercontent.com";

/// Bound on one simple-signing payload. Real payloads are under a KiB.
const MAX_SIGNATURE_PAYLOAD: u64 = 4 << 20;

const SIMPLE_SIGNING_MEDIA_TYPE: &str = "application/vnd.dev.cosign.simplesigning.v1+json";
const ANNOTATION_SIGNATURE: &str = "dev.cosignproject.cosign/signature";
const ANNOTATION_CERTIFICATE: &str = "dev.sigstore.cosign/certificate";
const ANNOTATION_BUNDLE: &str = "dev.sigstore.cosign/bundle";

/// DER contents of the OID arc 1.3.6.1.4.1.57264.1, under which Fulcio
/// records the OIDC claims in a certificate.
const FULCIO_OID_PREFIX: &[u8] = &[0x2b, 0x06, 0x01, 0x04, 0x01, 0x83, 0xbf, 0x30, 0x01];

/// The certificate identity (SAN URI) a signer must have.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum Identity {
    /// Exactly this workflow ref.
    Exact(&'static str),
    /// Any workflow whose ref starts with one of these.
    Prefix(&'static [&'static str]),
    /// This prefix, then a full 40-character commit hash.
    PinnedCommit(&'static str),
}

impl Identity {
    fn matches(self, uri: &str) -> bool {
        match self {
            Identity::Exact(want) => uri == want,
            Identity::Prefix(prefixes) => prefixes.iter().any(|p| uri.starts_with(p)),
            Identity::PinnedCommit(prefix) => uri.strip_prefix(prefix).is_some_and(is_commit_hash),
        }
    }
}

/// A full 40-character lowercase git commit hash.
fn is_commit_hash(s: &str) -> bool {
    s.len() == 40 && s.bytes().all(|b| matches!(b, b'0'..=b'9' | b'a'..=b'f'))
}

/// The CI run that must have signed an image: the workflow identity, the
/// repository the run belonged to and the ref it ran on. This is the policy
/// of `helper/internal/buildreq/signers.go`; keep the two the same.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
struct Signer {
    identity: Identity,
    source_repository: &'static str,
    source_ref: &'static str,
}

/// ghcr.io/projectbluefin/bluefin and bluefin-nvidia.
const BLUEFIN_SIGNER: Signer = Signer {
    identity: Identity::Prefix(&[
        "https://github.com/projectbluefin/bluefin/.github/workflows/",
        "https://github.com/projectbluefin/actions/.github/workflows/",
    ]),
    source_repository: "https://github.com/projectbluefin/bluefin",
    source_ref: "refs/heads/testing",
};

/// ghcr.io/projectbluefin/dakota and dakota-*.
const DAKOTA_SIGNER: Signer = Signer {
    identity: Identity::Exact(
        "https://github.com/projectbluefin/dakota/.github/workflows/publish.yml@refs/heads/testing",
    ),
    source_repository: "https://github.com/projectbluefin/dakota",
    source_ref: "refs/heads/testing",
};

/// ghcr.io/projectbluefin/utah and utah-nvidia.
const UTAH_SIGNER: Signer = Signer {
    identity: Identity::PinnedCommit(
        "https://github.com/projectbluefin/actions/.github/workflows/reusable-build.yml@",
    ),
    source_repository: "https://github.com/projectbluefin/utah",
    source_ref: "refs/heads/testing",
};

/// The signer an image repository must have. `Ok(None)` means the
/// repository has no policy, so the migration keeps its old behaviour. An
/// error means the repository is one we know signs images, but we cannot
/// check it: refuse it rather than install it unchecked.
fn signer_for(host: &str, repo: &str) -> Result<Option<Signer>> {
    let repo = repo.trim().trim_matches('/').to_ascii_lowercase();
    if host != "ghcr.io" {
        if repo.starts_with("projectbluefin/") {
            bail!(
                "{repo} is a Project Bluefin image, but the migration fetches it from {host} \
                 instead of ghcr.io, where its signature is published"
            );
        }
        return Ok(None);
    }
    let signer = match repo.as_str() {
        "projectbluefin/bluefin" | "projectbluefin/bluefin-nvidia" => BLUEFIN_SIGNER,
        "projectbluefin/dakota" => DAKOTA_SIGNER,
        r if r.starts_with("projectbluefin/dakota-") => DAKOTA_SIGNER,
        "projectbluefin/utah" | "projectbluefin/utah-nvidia" => UTAH_SIGNER,
        r if r.starts_with("projectbluefin/") => {
            bail!("{r} publishes images, but the migration has no signer policy for it")
        }
        _ => return Ok(None),
    };
    Ok(Some(signer))
}

/// A registry image name split into its parts. `host` is lowercase and has
/// no port; `reference` is a tag or a `sha256:` digest.
#[derive(Debug, Clone, PartialEq, Eq)]
struct ImageName {
    host: String,
    repo: String,
    reference: String,
}

impl ImageName {
    /// The name in the form the registry client reads.
    fn registry_ref(&self) -> String {
        if self.reference.contains(':') {
            format!("{}/{}@{}", self.host, self.repo, self.reference)
        } else {
            format!("{}/{}:{}", self.host, self.repo, self.reference)
        }
    }
}

/// Transports that name a registry image, longest first.
const REGISTRY_TRANSPORTS: [&str; 6] = [
    "ostree-image-signed:docker://",
    "ostree-unverified-image:docker://",
    "ostree-image-signed:registry:",
    "ostree-unverified-registry:",
    "registry:",
    "docker://",
];

/// Transports that name an image outside a registry.
const LOCAL_TRANSPORTS: [&str; 6] = [
    "containers-storage:",
    "oci:",
    "oci-archive:",
    "docker-archive:",
    "dir:",
    "ostree-",
];

/// Parse a target image as given on the command line. `None` for an image
/// that does not come from a registry (local storage, an archive, a dir).
fn parse_image_name(target_image: &str) -> Option<ImageName> {
    let mut image = target_image.trim();
    for transport in REGISTRY_TRANSPORTS {
        if let Some(rest) = image.strip_prefix(transport) {
            image = rest;
            break;
        }
    }
    if LOCAL_TRANSPORTS.iter().any(|t| image.starts_with(t)) {
        return None;
    }
    let (first, rest) = image.split_once('/')?;
    let (host, path) = if first.contains('.') || first.contains(':') || first == "localhost" {
        (first, rest)
    } else {
        ("docker.io", image)
    };
    let (repo, reference) = if let Some((repo, digest)) = path.split_once('@') {
        (repo, digest)
    } else {
        match path.rfind(':') {
            Some(colon) if !path[colon..].contains('/') => (&path[..colon], &path[colon + 1..]),
            _ => (path, "latest"),
        }
    };
    if repo.is_empty() || reference.is_empty() {
        return None;
    }
    Some(ImageName {
        host: normalize_host(host),
        repo: repo.to_string(),
        reference: reference.to_string(),
    })
}

/// Lowercase, without a port or a trailing dot: `ghcr.io:443` is ghcr.io.
fn normalize_host(host: &str) -> String {
    let lower = host.to_ascii_lowercase();
    let name = match lower.rsplit_once(':') {
        Some((name, port)) if !port.is_empty() && port.bytes().all(|b| b.is_ascii_digit()) => name,
        _ => lower.as_str(),
    };
    name.trim_matches(['[', ']'])
        .trim_end_matches('.')
        .to_string()
}

/// The repository part of a docker reference, without the registry host.
fn canonical_repo(reference: &str) -> String {
    let reference = reference.trim().to_ascii_lowercase();
    let reference = reference
        .strip_prefix("https://")
        .or_else(|| reference.strip_prefix("http://"))
        .unwrap_or(&reference)
        .to_string();
    match reference.split_once('/') {
        Some((first, rest)) if first.contains('.') || first.contains(':') => rest.to_string(),
        _ => reference,
    }
}

/// Where the signature check reads manifests and blobs. The registry client
/// implements it; the tests use a fixed set of files.
pub(crate) trait SignatureSource {
    /// The manifest named by `reference` (a tag or a digest), exactly as
    /// served. A digest reference must be checked against its digest.
    fn manifest(&self, reference: &str) -> Result<Vec<u8>>;
    /// The blob named by `digest`, checked against it, at most `max_bytes`.
    fn blob(&self, digest: &str, max_bytes: u64) -> Result<Vec<u8>>;
}

/// A target image whose signature was checked.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct VerifiedImage {
    /// `host/repo@sha256:…` of the signed platform manifest.
    pub reference: String,
    /// The platform manifest digest the signature covers.
    pub digest: String,
    /// The index digest the tag named, when the image is multi-arch. The
    /// index is content-addressed, so it selects the signed platform manifest.
    pub index_digest: Option<String>,
}

impl VerifiedImage {
    /// Stop unless `installed` (the digest a route pulled or staged) is the
    /// image whose signature was checked. `what` names the source of that
    /// digest for the error message.
    pub fn check_installed(&self, what: &str, installed: Option<&str>) -> Result<()> {
        match installed {
            Some(d) if d == self.digest || self.index_digest.as_deref() == Some(d) => Ok(()),
            Some(d) => bail!(
                "{what} is {d}, but the signature check covered {}. The migration stops \
                 because the installed image is not the image that was checked. The tag can \
                 have moved during the migration: run it again",
                self.digest
            ),
            None => bail!(
                "{what} has no digest to compare with the signed image {}. The migration stops",
                self.digest
            ),
        }
    }
}

/// Check the signature of `target_image` before a route stages it.
///
/// `Ok(Some(_))`: the image is signed by its policy's signer; the route must
/// confirm with [`VerifiedImage::check_installed`] that it installed that
/// digest. `Ok(None)`: the image has no signer policy; a warning is printed
/// and the route keeps its old behaviour. `Err`: stop the migration.
pub fn verify_target_image(target_image: &str) -> Result<Option<VerifiedImage>> {
    let Some(name) = parse_image_name(target_image) else {
        eprintln!(
            "[signature] WARNING: {target_image} does not come from a registry, so its \
             signature is not checked."
        );
        return Ok(None);
    };
    let signer = signer_for(&name.host, &name.repo)
        .with_context(|| format!("refusing to install {target_image}"))?;
    let Some(signer) = signer else {
        eprintln!(
            "[signature] WARNING: there is no signer policy for {}/{}, so it is installed \
             without a signature check.",
            name.host, name.repo
        );
        return Ok(None);
    };
    println!("[signature] checking the signature of {target_image}...");
    let registry = crate::registry::ImageRegistry::open(&name.registry_ref())
        .context("could not reach the registry to check the image signature")?;
    let refusal = format!(
        "refusing to install {target_image}: it does not carry a valid signature from {}",
        signer.source_repository
    );
    let verified = verify_with(&registry, &name, signer, host_architecture()).context(refusal)?;
    println!(
        "[signature] {} is signed by {}",
        verified.reference, signer.source_repository
    );
    Ok(Some(verified))
}

/// The OCI architecture name of this machine.
fn host_architecture() -> &'static str {
    match std::env::consts::ARCH {
        "x86_64" => "amd64",
        "aarch64" => "arm64",
        other => other,
    }
}

fn verify_with<S: SignatureSource + ?Sized>(
    source: &S,
    name: &ImageName,
    signer: Signer,
    arch: &str,
) -> Result<VerifiedImage> {
    let top = source.manifest(&name.reference)?;
    let top_digest = format!("sha256:{}", sha256_hex(&top));
    if name.reference.contains(':') && name.reference != top_digest {
        bail!(
            "the registry answered {} with manifest {top_digest}",
            name.reference
        );
    }
    let json: Value = serde_json::from_slice(&top).context("the image manifest is not JSON")?;
    let (digest, index_digest) = if is_index(&json) {
        (platform_digest(&json, arch)?, Some(top_digest))
    } else {
        (top_digest, None)
    };
    let trust = TrustedRoot::parse(SIGSTORE_TRUSTED_ROOT).context("Sigstore trusted root")?;
    verify_signature(source, &name.repo, &digest, signer, &trust)?;
    Ok(VerifiedImage {
        reference: format!("{}/{}@{digest}", name.host, name.repo),
        digest,
        index_digest,
    })
}

fn is_index(manifest: &Value) -> bool {
    match manifest.get("mediaType").and_then(Value::as_str) {
        Some(mt) => mt.contains("manifest.list") || mt.contains("image.index"),
        None => manifest.get("manifests").is_some(),
    }
}

/// The digest of the `linux/<arch>` entry of an image index.
fn platform_digest(index: &Value, arch: &str) -> Result<String> {
    let entries = index
        .get("manifests")
        .and_then(Value::as_array)
        .ok_or_else(|| anyhow!("the image index has no manifests"))?;
    let entry = entries
        .iter()
        .find(|m| {
            str_at(m, "/platform/architecture") == Some(arch)
                && str_at(m, "/platform/os").is_none_or(|os| os == "linux")
        })
        .ok_or_else(|| anyhow!("the image index has no linux/{arch} image"))?;
    let digest = str_at(entry, "/digest").unwrap_or("");
    if !is_sha256_digest(digest) {
        bail!("the image index names an invalid digest {digest:?}");
    }
    Ok(digest.to_string())
}

/// Check at least one keyless cosign signature on `digest`. Each layer of
/// the signature manifest is a separately signed payload, so a bad layer
/// does not hide a good one.
fn verify_signature<S: SignatureSource + ?Sized>(
    source: &S,
    repo: &str,
    digest: &str,
    signer: Signer,
    trust: &TrustedRoot,
) -> Result<()> {
    let tag = format!("{}.sig", digest.replace(':', "-"));
    let body = source
        .manifest(&tag)
        .with_context(|| format!("{repo}@{digest} has no signature"))?;
    let manifest: Value =
        serde_json::from_slice(&body).context("the signature manifest is not JSON")?;
    let layers = manifest
        .get("layers")
        .and_then(Value::as_array)
        .filter(|layers| !layers.is_empty())
        .ok_or_else(|| anyhow!("the signature manifest {repo}:{tag} has no layers"))?;
    let mut last = None;
    for layer in layers {
        match verify_layer(source, repo, digest, signer, trust, layer) {
            Ok(()) => return Ok(()),
            Err(e) => last = Some(e),
        }
    }
    Err(last.unwrap_or_else(|| anyhow!("{repo}@{digest} has no usable signature")))
}

fn verify_layer<S: SignatureSource + ?Sized>(
    source: &S,
    repo: &str,
    digest: &str,
    signer: Signer,
    trust: &TrustedRoot,
    layer: &Value,
) -> Result<()> {
    let media_type = str_at(layer, "/mediaType").unwrap_or("");
    if !media_type.is_empty() && media_type != SIMPLE_SIGNING_MEDIA_TYPE {
        bail!("signature layer has media type {media_type:?}");
    }
    let layer_digest = str_at(layer, "/digest").unwrap_or("");
    let (Some(signature), Some(certificate), Some(bundle)) = (
        annotation(layer, ANNOTATION_SIGNATURE),
        annotation(layer, ANNOTATION_CERTIFICATE),
        annotation(layer, ANNOTATION_BUNDLE),
    ) else {
        bail!("signature layer {layer_digest} lacks a signature, certificate or Rekor bundle");
    };
    let payload = source.blob(layer_digest, MAX_SIGNATURE_PAYLOAD)?;
    if format!("sha256:{}", sha256_hex(&payload)) != layer_digest {
        bail!("signature payload does not match its digest {layer_digest}");
    }
    check_payload(&payload, repo, digest)?;
    let signature = decode_base64(signature).context("signature")?;
    let leaf = X509::from_pem(certificate.as_bytes()).context("signature certificate")?;
    let entry = RekorEntry::parse(bundle)?;
    entry.check_body(&payload, &signature, &leaf)?;
    let logged_at = trust.check_inclusion_promise(&entry)?;
    trust.check_certificate(&leaf, &logged_at)?;
    let key = leaf.public_key().context("signature certificate key")?;
    if !verify_with_key(&key, &payload, &signature)? {
        bail!("the signature does not match the payload");
    }
    check_identity(&leaf, signer)
}

fn annotation<'a>(layer: &'a Value, key: &str) -> Option<&'a str> {
    layer
        .get("annotations")
        .and_then(|a| a.get(key))
        .and_then(Value::as_str)
        .filter(|v| !v.is_empty())
}

/// The simple-signing payload must name this digest and this repository.
fn check_payload(payload: &[u8], repo: &str, digest: &str) -> Result<()> {
    let p: Value = serde_json::from_slice(payload).context("the signature payload is not JSON")?;
    let kind = str_at(&p, "/critical/type").unwrap_or("");
    if kind != "cosign container image signature" {
        bail!("signature payload type {kind:?}");
    }
    let signed = str_at(&p, "/critical/image/docker-manifest-digest")
        .unwrap_or("")
        .trim();
    if signed != digest {
        bail!("the signature covers {signed}, not {digest}");
    }
    let named = str_at(&p, "/critical/identity/docker-reference").unwrap_or("");
    if canonical_repo(named) != canonical_repo(repo) {
        bail!("the signature names {named}, not {repo}");
    }
    Ok(())
}

/// The certificate's identity, issuer, source repository and source ref
/// must be the signer's.
fn check_identity(leaf: &X509, signer: Signer) -> Result<()> {
    let uris: Vec<String> = leaf
        .subject_alt_names()
        .map(|names| {
            names
                .iter()
                .filter_map(|n| n.uri().map(str::to_string))
                .collect()
        })
        .unwrap_or_default();
    if !uris.iter().any(|uri| signer.identity.matches(uri)) {
        bail!("the certificate identity {uris:?} is not the signer of this image");
    }
    let ext = FulcioExtensions::read(&leaf.to_der()?)?;
    let issuer = ext.issuer.or(ext.issuer_v1).unwrap_or_default();
    if issuer != GITHUB_ISSUER {
        bail!("the certificate issuer is {issuer:?}, not {GITHUB_ISSUER}");
    }
    let source_repository = ext.source_repository.unwrap_or_default();
    if source_repository != signer.source_repository {
        bail!("the certificate source repository is {source_repository:?}");
    }
    let source_ref = ext.source_ref.unwrap_or_default();
    if source_ref != signer.source_ref {
        bail!("the certificate source ref is {source_ref:?}");
    }
    Ok(())
}

/// The legacy Rekor bundle cosign stores in a signature annotation.
#[derive(Debug)]
struct RekorEntry {
    body_b64: String,
    body: Vec<u8>,
    integrated_time: i64,
    log_index: i64,
    log_id: String,
    signed_entry_timestamp: Vec<u8>,
}

impl RekorEntry {
    fn parse(bundle: &str) -> Result<Self> {
        let b: Value = serde_json::from_str(bundle).context("the Rekor bundle is not JSON")?;
        let body_b64 = str_at(&b, "/Payload/body").unwrap_or("");
        let set = str_at(&b, "/SignedEntryTimestamp").unwrap_or("");
        let log_id = str_at(&b, "/Payload/logID").unwrap_or("");
        let integrated_time = b.pointer("/Payload/integratedTime").and_then(Value::as_i64);
        let log_index = b.pointer("/Payload/logIndex").and_then(Value::as_i64);
        let (Some(integrated_time), Some(log_index)) = (integrated_time, log_index) else {
            bail!("the Rekor bundle is incomplete");
        };
        if body_b64.is_empty() || set.is_empty() || log_id.is_empty() {
            bail!("the Rekor bundle is incomplete");
        }
        // The body is embedded verbatim in the signed JSON below; base64
        // decoding proves it holds no quote or backslash.
        let body = decode_base64(body_b64).context("Rekor entry")?;
        decode_hex(log_id).context("Rekor log id")?;
        Ok(Self {
            body_b64: body_b64.to_string(),
            body,
            integrated_time,
            log_index,
            log_id: log_id.to_string(),
            signed_entry_timestamp: decode_base64(set).context("Rekor signed entry timestamp")?,
        })
    }

    /// The canonical JSON that the signed entry timestamp signs.
    fn signed_entry(&self) -> String {
        format!(
            r#"{{"body":"{}","integratedTime":{},"logID":"{}","logIndex":{}}}"#,
            self.body_b64, self.integrated_time, self.log_id, self.log_index
        )
    }

    /// The logged entry must record this payload, signature and certificate.
    fn check_body(&self, payload: &[u8], signature: &[u8], leaf: &X509) -> Result<()> {
        let e: Value = serde_json::from_slice(&self.body).context("the Rekor entry is not JSON")?;
        if str_at(&e, "/kind") != Some("hashedrekord") {
            bail!("the Rekor entry is not a hashedrekord");
        }
        if str_at(&e, "/spec/data/hash/algorithm") != Some("sha256")
            || str_at(&e, "/spec/data/hash/value") != Some(sha256_hex(payload).as_str())
        {
            bail!("the Rekor entry records another payload");
        }
        let logged_signature = str_at(&e, "/spec/signature/content").unwrap_or("");
        if decode_base64(logged_signature).context("Rekor entry signature")? != signature {
            bail!("the Rekor entry records another signature");
        }
        let logged_pem = str_at(&e, "/spec/signature/publicKey/content").unwrap_or("");
        let logged_pem = decode_base64(logged_pem).context("Rekor entry certificate")?;
        let logged = X509::from_pem(&logged_pem).context("Rekor entry certificate")?;
        if logged.to_der()? != leaf.to_der()? {
            bail!("the Rekor entry records another certificate");
        }
        Ok(())
    }
}

/// A validity window from the trusted root. A missing end is open.
struct Validity {
    start: Option<Asn1Time>,
    end: Option<Asn1Time>,
}

impl Validity {
    fn parse(v: Option<&Value>) -> Result<Self> {
        let time = |key: &str| -> Result<Option<Asn1Time>> {
            v.and_then(|v| v.get(key))
                .and_then(Value::as_str)
                .map(parse_rfc3339)
                .transpose()
        };
        Ok(Self {
            start: time("start")?,
            end: time("end")?,
        })
    }

    fn covers(&self, t: &Asn1Time) -> Result<bool> {
        if let Some(start) = &self.start
            && start.compare(t)? == Ordering::Greater
        {
            return Ok(false);
        }
        if let Some(end) = &self.end
            && end.compare(t)? == Ordering::Less
        {
            return Ok(false);
        }
        Ok(true)
    }
}

/// `2022-04-13T20:06:15Z` (fractions dropped) as an ASN.1 time.
fn parse_rfc3339(s: &str) -> Result<Asn1Time> {
    let whole = s.split(['.', 'Z']).next().unwrap_or("");
    let digits: String = whole.chars().filter(char::is_ascii_digit).collect();
    if digits.len() != 14 {
        bail!("invalid time {s:?}");
    }
    Asn1Time::from_str(&format!("{digits}Z")).with_context(|| format!("invalid time {s:?}"))
}

/// One Fulcio CA: its chain (intermediates first, root last).
struct CertificateAuthority {
    chain: Vec<X509>,
    valid: Validity,
}

/// One Rekor log key.
struct TransparencyLog {
    key_id: Vec<u8>,
    key: PKey<Public>,
    valid: Validity,
}

struct TrustedRoot {
    authorities: Vec<CertificateAuthority>,
    logs: Vec<TransparencyLog>,
}

impl TrustedRoot {
    fn parse(json: &str) -> Result<Self> {
        let root: Value = serde_json::from_str(json)?;
        let mut authorities = Vec::new();
        for ca in array_at(&root, "/certificateAuthorities") {
            let mut chain = Vec::new();
            for cert in array_at(ca, "/certChain/certificates") {
                let der = decode_base64(str_at(cert, "/rawBytes").unwrap_or(""))?;
                chain.push(X509::from_der(&der)?);
            }
            if !chain.is_empty() {
                authorities.push(CertificateAuthority {
                    chain,
                    valid: Validity::parse(ca.get("validFor"))?,
                });
            }
        }
        let mut logs = Vec::new();
        for log in array_at(&root, "/tlogs") {
            let der = decode_base64(str_at(log, "/publicKey/rawBytes").unwrap_or(""))?;
            logs.push(TransparencyLog {
                key_id: decode_base64(str_at(log, "/logId/keyId").unwrap_or(""))?,
                key: PKey::public_key_from_der(&der)?,
                valid: Validity::parse(log.pointer("/publicKey/validFor"))?,
            });
        }
        if authorities.is_empty() || logs.is_empty() {
            bail!("the trusted root has no Fulcio CA or no Rekor log");
        }
        Ok(Self { authorities, logs })
    }

    /// Check the Rekor inclusion promise and return the time Rekor logged
    /// the entry.
    fn check_inclusion_promise(&self, entry: &RekorEntry) -> Result<Asn1Time> {
        let log_id = decode_hex(&entry.log_id)?;
        let logged_at = Asn1Time::from_unix(entry.integrated_time)?;
        let log = self
            .logs
            .iter()
            .find(|log| log.key_id == log_id)
            .ok_or_else(|| anyhow!("Rekor log {} is not in the trusted root", entry.log_id))?;
        if !log.valid.covers(&logged_at)? {
            bail!("the Rekor log key was not valid when the entry was logged");
        }
        let signed = entry.signed_entry();
        if !verify_with_key(&log.key, signed.as_bytes(), &entry.signed_entry_timestamp)? {
            bail!("the Rekor inclusion promise does not verify");
        }
        Ok(logged_at)
    }

    /// The certificate must be valid at `logged_at` and chain to a Fulcio CA
    /// that was valid then.
    fn check_certificate(&self, leaf: &X509, logged_at: &Asn1Time) -> Result<()> {
        if leaf.not_before().compare(logged_at)? == Ordering::Greater
            || leaf.not_after().compare(logged_at)? == Ordering::Less
        {
            bail!("the certificate was not valid when Rekor logged the signature");
        }
        for ca in &self.authorities {
            if ca.valid.covers(logged_at)? && chains_to(leaf, ca)? {
                return Ok(());
            }
        }
        bail!("the certificate was not issued by a trusted Sigstore Fulcio CA")
    }
}

/// Whether `leaf` chains to the root of `ca` through its intermediates. The
/// short-lived certificate has expired by now, so the clock is not checked
/// here; [`TrustedRoot::check_certificate`] checks the time of the log entry.
fn chains_to(leaf: &X509, ca: &CertificateAuthority) -> Result<bool> {
    let Some((root, intermediates)) = ca.chain.split_last() else {
        return Ok(false);
    };
    let mut builder = X509StoreBuilder::new()?;
    builder.add_cert(root.clone())?;
    builder.set_flags(X509VerifyFlags::NO_CHECK_TIME)?;
    let store = builder.build();
    let mut chain = Stack::new()?;
    for cert in intermediates {
        chain.push(cert.clone())?;
    }
    let mut context = X509StoreContext::new()?;
    Ok(context.init(&store, leaf, &chain, |c| c.verify_cert())?)
}

/// Verify `signature` over `data`: ECDSA with SHA-256, or Ed25519.
fn verify_with_key(key: &PKey<Public>, data: &[u8], signature: &[u8]) -> Result<bool> {
    if key.id() == Id::ED25519 {
        let mut verifier = Verifier::new_without_digest(key)?;
        return Ok(verifier.verify_oneshot(signature, data).unwrap_or(false));
    }
    let mut verifier = Verifier::new(MessageDigest::sha256(), key)?;
    verifier.update(data)?;
    Ok(verifier.verify(signature).unwrap_or(false))
}

/// The Fulcio OIDC claims of a certificate.
#[derive(Debug, Default)]
struct FulcioExtensions {
    /// 1.3.6.1.4.1.57264.1.1, the raw issuer string (deprecated).
    issuer_v1: Option<String>,
    /// 1.3.6.1.4.1.57264.1.8, the issuer as a DER string.
    issuer: Option<String>,
    /// 1.3.6.1.4.1.57264.1.12, the source repository URI.
    source_repository: Option<String>,
    /// 1.3.6.1.4.1.57264.1.14, the source repository ref.
    source_ref: Option<String>,
}

impl FulcioExtensions {
    fn read(cert_der: &[u8]) -> Result<Self> {
        let bad = || anyhow!("the certificate is not valid DER");
        let (_, certificate, _) = der_element(cert_der).ok_or_else(bad)?;
        let (_, mut tbs, _) = der_element(certificate).ok_or_else(bad)?;
        let mut extensions = None;
        while !tbs.is_empty() {
            let (tag, content, rest) = der_element(tbs).ok_or_else(bad)?;
            if tag == 0xa3 {
                extensions = Some(content);
            }
            tbs = rest;
        }
        let extensions = extensions.ok_or_else(|| anyhow!("the certificate has no extensions"))?;
        let (_, mut list, _) = der_element(extensions).ok_or_else(bad)?;
        let mut out = Self::default();
        while !list.is_empty() {
            let (_, extension, rest) = der_element(list).ok_or_else(bad)?;
            list = rest;
            let (tag, oid, tail) = der_element(extension).ok_or_else(bad)?;
            if tag != 0x06 {
                continue;
            }
            let Some(&[arc]) = oid.strip_prefix(FULCIO_OID_PREFIX) else {
                continue;
            };
            let (mut tag, mut value, rest) = der_element(tail).ok_or_else(bad)?;
            if tag == 0x01 {
                // The optional `critical` flag.
                (tag, value, _) = der_element(rest).ok_or_else(bad)?;
            }
            if tag != 0x04 {
                continue;
            }
            match arc {
                1 => out.issuer_v1 = Some(String::from_utf8(value.to_vec())?),
                8 => out.issuer = Some(der_string(value)?),
                12 => out.source_repository = Some(der_string(value)?),
                14 => out.source_ref = Some(der_string(value)?),
                _ => {}
            }
        }
        Ok(out)
    }
}

/// One DER element of `input`: its tag, its contents and what follows it.
fn der_element(input: &[u8]) -> Option<(u8, &[u8], &[u8])> {
    let (&tag, rest) = input.split_first()?;
    let (&first, rest) = rest.split_first()?;
    let (len, rest) = if first < 0x80 {
        (usize::from(first), rest)
    } else {
        let n = usize::from(first & 0x7f);
        if n == 0 || n > 4 || rest.len() < n {
            return None;
        }
        let mut len = 0usize;
        for &b in &rest[..n] {
            len = (len << 8) | usize::from(b);
        }
        (len, &rest[n..])
    };
    if rest.len() < len {
        return None;
    }
    Some((tag, &rest[..len], &rest[len..]))
}

/// The text of a DER string (UTF8String or another string type).
fn der_string(value: &[u8]) -> Result<String> {
    let bad = || anyhow!("invalid certificate extension");
    let (_, content, _) = der_element(value).ok_or_else(bad)?;
    Ok(String::from_utf8(content.to_vec())?)
}

fn str_at<'a>(v: &'a Value, pointer: &str) -> Option<&'a str> {
    v.pointer(pointer).and_then(Value::as_str)
}

/// The array at `pointer`, or nothing.
fn array_at<'a>(v: &'a Value, pointer: &str) -> &'a [Value] {
    v.pointer(pointer)
        .and_then(Value::as_array)
        .map(Vec::as_slice)
        .unwrap_or_default()
}

fn decode_base64(s: &str) -> Result<Vec<u8>> {
    if s.is_empty() {
        bail!("empty base64 value");
    }
    openssl::base64::decode_block(s).context("invalid base64")
}

fn decode_hex(s: &str) -> Result<Vec<u8>> {
    let nibble = |b: u8| {
        char::from(b)
            .to_digit(16)
            .and_then(|d| u8::try_from(d).ok())
            .ok_or_else(|| anyhow!("invalid hex {s:?}"))
    };
    s.as_bytes()
        .chunks(2)
        .map(|pair| match *pair {
            [hi, lo] => Ok((nibble(hi)? << 4) | nibble(lo)?),
            _ => bail!("invalid hex {s:?}"),
        })
        .collect()
}

fn sha256_hex(bytes: &[u8]) -> String {
    sha2::Sha256::digest(bytes)
        .iter()
        .map(|b| format!("{b:02x}"))
        .collect()
}

fn is_sha256_digest(digest: &str) -> bool {
    digest
        .strip_prefix("sha256:")
        .is_some_and(|hex| hex.len() == 64 && hex.bytes().all(|b| b.is_ascii_hexdigit()))
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::collections::HashMap;

    // A real signature of ghcr.io/projectbluefin/dakota-nvidia, the same
    // fixture as the helper's signers_test.go.
    const MANIFEST: &[u8] = include_bytes!("../testdata/image-signature/manifest.json");
    const PAYLOAD: &[u8] = include_bytes!("../testdata/image-signature/payload.json");
    const SIGNATURE: &str = include_str!("../testdata/image-signature/signature.json");
    const DIGEST: &str = "sha256:587f3ca08080c0612f363c541e179e73980b9158fc12947ede7dcacc5b98b336";
    const PAYLOAD_DIGEST: &str =
        "sha256:34383bb059cf6edbb3bc0ba5c17d1a0925452aa9a1bc978590a7ba10854cbefe";
    const IMAGE: &str = "ghcr.io/projectbluefin/dakota-nvidia:stable";

    /// A registry that serves one tag, the signature of `DIGEST`, and the
    /// signature payload.
    struct FakeRegistry {
        manifests: HashMap<String, Vec<u8>>,
        blobs: HashMap<String, Vec<u8>>,
    }

    impl FakeRegistry {
        fn dakota() -> Self {
            let mut manifests = HashMap::new();
            manifests.insert("stable".to_string(), MANIFEST.to_vec());
            manifests.insert(DIGEST.to_string(), MANIFEST.to_vec());
            manifests.insert(sig_tag(DIGEST), SIGNATURE.as_bytes().to_vec());
            let mut blobs = HashMap::new();
            blobs.insert(PAYLOAD_DIGEST.to_string(), PAYLOAD.to_vec());
            Self { manifests, blobs }
        }
    }

    impl SignatureSource for FakeRegistry {
        fn manifest(&self, reference: &str) -> Result<Vec<u8>> {
            self.manifests
                .get(reference)
                .cloned()
                .ok_or_else(|| anyhow!("manifest {reference} not found"))
        }

        fn blob(&self, digest: &str, _max_bytes: u64) -> Result<Vec<u8>> {
            self.blobs
                .get(digest)
                .cloned()
                .ok_or_else(|| anyhow!("blob {digest} not found"))
        }
    }

    fn sig_tag(digest: &str) -> String {
        format!("{}.sig", digest.replace(':', "-"))
    }

    fn verify(registry: &FakeRegistry, image: &str, signer: Signer) -> Result<VerifiedImage> {
        let name = parse_image_name(image).unwrap();
        verify_with(registry, &name, signer, "amd64")
    }

    #[test]
    fn a_signed_image_verifies_and_pins_the_signed_digest() {
        let verified = verify(&FakeRegistry::dakota(), IMAGE, DAKOTA_SIGNER).unwrap();
        assert_eq!(verified.digest, DIGEST);
        assert_eq!(verified.index_digest, None);
        assert_eq!(
            verified.reference,
            format!("ghcr.io/projectbluefin/dakota-nvidia@{DIGEST}")
        );
    }

    #[test]
    fn an_unsigned_image_stops_the_migration() {
        let mut registry = FakeRegistry::dakota();
        registry.manifests.remove(&sig_tag(DIGEST));
        assert!(verify(&registry, IMAGE, DAKOTA_SIGNER).is_err());
    }

    #[test]
    fn a_swapped_image_with_a_copied_signature_stops_the_migration() {
        // The tag now names another manifest; the registry replays the
        // signature of the real image for it.
        let mut registry = FakeRegistry::dakota();
        let mut swapped = MANIFEST.to_vec();
        swapped.push(b'\n');
        let swapped_digest = format!("sha256:{}", sha256_hex(&swapped));
        registry.manifests.insert("stable".into(), swapped);
        registry
            .manifests
            .insert(sig_tag(&swapped_digest), SIGNATURE.as_bytes().to_vec());
        assert!(verify(&registry, IMAGE, DAKOTA_SIGNER).is_err());
    }

    #[test]
    fn a_digest_reference_must_match_the_served_manifest() {
        let mut registry = FakeRegistry::dakota();
        let other = format!("sha256:{}", "f".repeat(64));
        registry.manifests.insert(other.clone(), MANIFEST.to_vec());
        let image = format!("ghcr.io/projectbluefin/dakota-nvidia@{other}");
        assert!(verify(&registry, &image, DAKOTA_SIGNER).is_err());
    }

    #[test]
    fn a_tampered_inclusion_promise_stops_the_migration() {
        let mut registry = FakeRegistry::dakota();
        let tampered = SIGNATURE.replacen("MEUCIQCHybeRPJXK", "MEUCIQCHybeRPJXL", 1);
        assert_ne!(tampered, SIGNATURE);
        registry
            .manifests
            .insert(sig_tag(DIGEST), tampered.into_bytes());
        assert!(verify(&registry, IMAGE, DAKOTA_SIGNER).is_err());
    }

    #[test]
    fn a_tampered_signature_stops_the_migration() {
        let mut registry = FakeRegistry::dakota();
        let tampered = SIGNATURE.replacen(
            "\"dev.cosignproject.cosign/signature\":\"MEUCIQCL",
            "\"dev.cosignproject.cosign/signature\":\"MEUCIQCM",
            1,
        );
        assert_ne!(tampered, SIGNATURE);
        registry
            .manifests
            .insert(sig_tag(DIGEST), tampered.into_bytes());
        assert!(verify(&registry, IMAGE, DAKOTA_SIGNER).is_err());
    }

    #[test]
    fn another_signer_stops_the_migration() {
        let registry = FakeRegistry::dakota();
        assert!(verify(&registry, IMAGE, BLUEFIN_SIGNER).is_err());
        assert!(verify(&registry, IMAGE, UTAH_SIGNER).is_err());
        let other_ref = Signer {
            source_ref: "refs/heads/main",
            ..DAKOTA_SIGNER
        };
        assert!(verify(&registry, IMAGE, other_ref).is_err());
    }

    #[test]
    fn an_index_resolves_to_this_machines_platform_manifest() {
        let mut registry = FakeRegistry::dakota();
        let arm64 = format!("sha256:{}", "0".repeat(64));
        let index = serde_json::json!({
            "schemaVersion": 2,
            "mediaType": "application/vnd.oci.image.index.v1+json",
            "manifests": [
                {"digest": arm64, "platform": {"os": "linux", "architecture": "arm64"}},
                {"digest": DIGEST, "platform": {"os": "linux", "architecture": "amd64"}}
            ]
        });
        let index = serde_json::to_vec(&index).unwrap();
        let index_digest = format!("sha256:{}", sha256_hex(&index));
        registry.manifests.insert("stable".into(), index);
        let verified = verify(&registry, IMAGE, DAKOTA_SIGNER).unwrap();
        assert_eq!(verified.digest, DIGEST);
        assert_eq!(
            verified.index_digest.as_deref(),
            Some(index_digest.as_str())
        );
        // The arm64 image has no signature.
        let name = parse_image_name(IMAGE).unwrap();
        assert!(verify_with(&registry, &name, DAKOTA_SIGNER, "arm64").is_err());
    }

    #[test]
    fn the_installed_digest_must_be_the_verified_one() {
        // PAYLOAD_DIGEST stands in for the digest of an index.
        let v = VerifiedImage {
            reference: format!("ghcr.io/projectbluefin/dakota@{DIGEST}"),
            digest: DIGEST.into(),
            index_digest: Some(PAYLOAD_DIGEST.into()),
        };
        assert!(v.check_installed("staged", Some(DIGEST)).is_ok());
        assert!(v.check_installed("staged", Some(PAYLOAD_DIGEST)).is_ok());
        let other = format!("sha256:{}", "f".repeat(64));
        assert!(v.check_installed("staged", Some(&other)).is_err());
        assert!(v.check_installed("staged", None).is_err());
    }

    #[test]
    fn the_signer_policy_matches_the_helper() {
        let signer = signer_for;
        assert_eq!(
            signer("ghcr.io", "projectbluefin/dakota").unwrap(),
            Some(DAKOTA_SIGNER)
        );
        assert_eq!(
            signer("ghcr.io", "projectbluefin/dakota-nvidia").unwrap(),
            Some(DAKOTA_SIGNER)
        );
        assert_eq!(
            signer("ghcr.io", "ProjectBluefin/Bluefin").unwrap(),
            Some(BLUEFIN_SIGNER)
        );
        assert_eq!(
            signer("ghcr.io", "projectbluefin/utah-nvidia").unwrap(),
            Some(UTAH_SIGNER)
        );
        assert_eq!(signer("ghcr.io", "ublue-os/aurora").unwrap(), None);
        assert_eq!(signer("quay.io", "fedora/fedora-bootc").unwrap(), None);
        assert_eq!(signer("127.0.0.1", "my-dakota").unwrap(), None);
        // Known publisher, no policy: refuse rather than skip the check.
        assert!(signer("ghcr.io", "projectbluefin/unknown").is_err());
        // A Project Bluefin image from a mirror: refuse.
        assert!(signer("mirror.example", "projectbluefin/dakota").is_err());
    }

    #[test]
    fn identities_match_like_the_helper_regexps() {
        let dakota_workflows = "https://github.com/projectbluefin/dakota/.github/workflows";
        let actions = "https://github.com/projectbluefin/actions/.github/workflows";
        let dakota = DAKOTA_SIGNER.identity;
        assert!(dakota.matches(&format!(
            "{dakota_workflows}/publish.yml@refs/heads/testing"
        )));
        assert!(!dakota.matches(&format!(
            "{dakota_workflows}/publish.yml@refs/heads/testing2"
        )));
        let utah = UTAH_SIGNER.identity;
        let commit = "0123456789abcdef0123456789abcdef01234567";
        assert!(utah.matches(&format!("{actions}/reusable-build.yml@{commit}")));
        assert!(!utah.matches(&format!("{actions}/reusable-build.yml@refs/heads/main")));
        assert!(!utah.matches(&format!("{actions}/reusable-build.yml@{commit}0")));
        let bluefin = BLUEFIN_SIGNER.identity;
        assert!(bluefin.matches(&format!("{actions}/x.yml@refs/heads/main")));
        assert!(!bluefin.matches("https://github.com/someone/bluefin/.github/workflows/x.yml"));
    }

    #[test]
    fn image_names_parse_like_the_command_line_takes_them() {
        let parsed = |s: &str| parse_image_name(s).map(|n| (n.host, n.repo, n.reference));
        let own = |h: &str, r: &str, t: &str| Some((h.to_string(), r.to_string(), t.to_string()));
        assert_eq!(
            parsed("ghcr.io/projectbluefin/dakota:stable"),
            own("ghcr.io", "projectbluefin/dakota", "stable")
        );
        assert_eq!(
            parsed("docker://ghcr.io:443/projectbluefin/dakota"),
            own("ghcr.io", "projectbluefin/dakota", "latest")
        );
        assert_eq!(
            parsed("ostree-unverified-registry:ghcr.io/projectbluefin/bluefin:gts"),
            own("ghcr.io", "projectbluefin/bluefin", "gts")
        );
        assert_eq!(
            parsed(&format!("ghcr.io/projectbluefin/dakota@{DIGEST}")),
            own("ghcr.io", "projectbluefin/dakota", DIGEST)
        );
        assert_eq!(
            parsed("localhost:5000/ns/image:test"),
            own("localhost", "ns/image", "test")
        );
        assert_eq!(
            parsed("library/fedora"),
            own("docker.io", "library/fedora", "latest")
        );
        assert_eq!(parsed("containers-storage:localhost/my-image"), None);
        assert_eq!(parsed("oci:/var/tmp/image"), None);
    }

    #[test]
    fn the_embedded_trusted_root_parses() {
        let root = TrustedRoot::parse(SIGSTORE_TRUSTED_ROOT).unwrap();
        assert!(!root.authorities.is_empty());
        assert!(!root.logs.is_empty());
    }
}
