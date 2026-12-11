#!/usr/bin/env python3
"""Generate the browser ISO builder's CatalogSnapshot v1 from catalog/dakota.toml.

Reads the in-repo target matrix (default: catalog/dakota.toml), queries the
public OCI registry (GHCR anonymous pull token + manifest/config GETs, no
credentials and no external CLI required), and writes a CatalogSnapshot v1 JSON
document that scripts/sync-catalog-snapshot.py imports into all catalog copies.

Targets without a committed qualification receipt are listed and marked
`unqualified` with reason `no-qualification-receipt`. This script never invents
qualification receipts.

Usage:
  generate-catalog-snapshot.py --output /tmp/catalog-snapshot.json [--prior OLD]
  generate-catalog-snapshot.py --offline --prior OLD --output /tmp/catalog-snapshot.json
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import subprocess
import sys
import time
import tomllib
import urllib.error
import urllib.request
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timezone
from pathlib import Path
from typing import Any, Callable

ROOT = Path(__file__).resolve().parent.parent
DEFAULT_CONFIG = ROOT / "catalog" / "dakota.toml"

# platform -> (OCI architecture, OCI variant, CPU baseline)
PLATFORMS: dict[str, tuple[str, str | None, str]] = {
    "linux/amd64": ("amd64", None, "x86-64"),
    "linux/amd64/v2": ("amd64", "v2", "x86-64-v2"),
    "linux/amd64/v3": ("amd64", "v3", "x86-64-v3"),
    "linux/arm64": ("arm64", None, "armv8-a"),
}
BASELINE_VARIANTS: dict[str, set[str | None]] = {
    "amd64": {None, "v1"},
    "arm64": {None, "v8"},
}
INDEX_TYPES = frozenset({
    "application/vnd.oci.image.index.v1+json",
    "application/vnd.docker.distribution.manifest.list.v2+json",
})
MANIFEST_ACCEPT = ", ".join([
    "application/vnd.oci.image.index.v1+json",
    "application/vnd.docker.distribution.manifest.list.v2+json",
    "application/vnd.oci.image.manifest.v1+json",
    "application/vnd.docker.distribution.manifest.v2+json",
])
STATUSES = ("qualified", "local-only", "unqualified", "unsupported")
FACT_KEYS = (
    "bootBackend", "bootc", "compressedSize", "desktop", "digest",
    "hasSdBoot", "kernelVer", "layerCount", "pkgManager", "repoFamily",
)
REPO_FAMILIES = {
    "dnf": "fedora",
    "zypper": "opensuse",
    "pacman": "arch",
    "apt": "debian",
    "emerge": "gentoo",
}
TIMEOUT = 20
RETRIES = 3

# Fetch(repository, ref_or_digest, is_blob) -> bytes | None (None = 404 absent)
Fetch = Callable[[str, str, bool], "bytes | None"]


class CatalogError(RuntimeError):
    """The snapshot cannot be generated truthfully from these inputs."""


class Inconclusive(RuntimeError):
    """A registry lookup failed for a reason other than an absent manifest."""


def canonical(value: Any) -> bytes:
    return json.dumps(
        value, sort_keys=True, separators=(",", ":"),
        ensure_ascii=True, allow_nan=False,
    ).encode("utf-8")


def sha256(data: bytes) -> str:
    return "sha256:" + hashlib.sha256(data).hexdigest()


def hardware_scope(flavor: str) -> str:
    tokens = flavor.split("-")
    if "asahi" in tokens:
        return "apple-silicon"
    if "t2" in tokens:
        return "apple-t2"
    return "generic"


def cpu_baseline(platform: str) -> str:
    return PLATFORMS[platform][2]


def is_base(flavor: str) -> bool:
    return flavor == "base" or flavor.startswith("base-")


def default_desktop(flavor: str) -> str:
    return "" if is_base(flavor) else flavor.split("-")[0]


def target_key(target: dict[str, str]) -> str:
    return f"{target['variant']}:{target['flavor']}:{target['platform']}"


def oci_platform(platform: str) -> dict[str, str | None]:
    arch, variant, _ = PLATFORMS[platform]
    return {"architecture": arch, "os": "linux", "variant": variant}


def load_config(path: Path) -> dict[str, Any]:
    try:
        data = tomllib.loads(path.read_text(encoding="utf-8"))
    except (OSError, UnicodeDecodeError, tomllib.TOMLDecodeError) as exc:
        raise CatalogError(f"cannot read target matrix {path}: {exc}") from exc
    if data.get("schema_version") != 1:
        raise CatalogError(f"{path}: schema_version must be 1")
    variants = data.get("variants")
    if not isinstance(variants, dict) or not variants:
        raise CatalogError(f"{path}: variants must be a non-empty table")
    return data


def publish_destination(config: dict[str, Any]) -> str:
    pub = config.get("publish") or {}
    registry = os.environ.get("IMAGE_REGISTRY") or pub.get("registry") or "ghcr.io"
    org = os.environ.get("REPO_ORGANIZATION") or pub.get("organization")
    if not org:
        raise CatalogError("publish.organization is required (or set REPO_ORGANIZATION)")
    return f"{registry.rstrip('/')}/{org.strip('/')}"


def built_targets(config: dict[str, Any], destination: str) -> list[dict[str, Any]]:
    """Every built <variant>:<flavor>:<platform> with its publication."""
    global_platforms = (config.get("build") or {}).get("global_platforms") or []
    records = []
    for variant_id, variant in config["variants"].items():
        if not isinstance(variant, dict):
            raise CatalogError(f"variant {variant_id!r} must be a table")
        name = variant.get("publish_name") or variant_id
        suffix = variant.get("tag_suffix") or ""
        variant_tag = variant.get("publish_tag") or ""
        repository = f"{destination}/{name}"
        flavors = variant.get("flavors")
        if not isinstance(flavors, list) or not flavors:
            raise CatalogError(f"variant {variant_id!r} has no flavors")
        for flavor in flavors:
            if flavor.get("build_image") is not True:
                continue
            flavor_id = flavor.get("id")
            if not isinstance(flavor_id, str) or not flavor_id:
                raise CatalogError(f"variant {variant_id!r} has a flavor without id")
            platforms = flavor.get("platforms") or variant.get("platforms") or global_platforms
            if not platforms:
                raise CatalogError(f"{variant_id}:{flavor_id} builds no platform")
            explicit_tag = flavor.get("publish_tag") or variant_tag
            if explicit_tag:
                tag = explicit_tag
            else:
                tag = f"{flavor_id}-{suffix}" if suffix else flavor_id
            for platform in platforms:
                if platform not in PLATFORMS:
                    raise CatalogError(f"{variant_id}:{flavor_id}: unknown platform {platform!r}")
                records.append({
                    "target": {
                        "variant": variant_id,
                        "flavor": flavor_id,
                        "platform": platform,
                        "cpuBaseline": cpu_baseline(platform),
                        "hardwareScope": hardware_scope(flavor_id),
                    },
                    "required": True,
                    "scheduled": True,
                    "publication": {"repository": repository, "tag": tag},
                })
    records.sort(key=lambda r: target_key(r["target"]))
    keys = [target_key(r["target"]) for r in records]
    if not keys:
        raise CatalogError("target matrix lists zero built targets")
    if len(set(keys)) != len(keys):
        raise CatalogError("target matrix lists one target twice")
    return records


def variant_metadata(config: dict[str, Any]) -> dict[str, tuple[str, str]]:
    """variant_id -> (pkg_manager, repo_family)."""
    out: dict[str, tuple[str, str]] = {}
    for variant_id, variant in config["variants"].items():
        manager = str(variant.get("pkg_manager") or "")
        family = str(variant.get("repo_family") or REPO_FAMILIES.get(manager, ""))
        out[variant_id] = (manager, family)
    return out


# ── registry ────────────────────────────────────────────────────────────────


def _pull_token(host: str, repo_path: str) -> str | None:
    url = f"https://{host}/token?scope=repository:{repo_path}:pull&service={host}"
    try:
        with urllib.request.urlopen(url, timeout=TIMEOUT) as resp:
            return json.load(resp).get("token")
    except (urllib.error.URLError, ValueError, TimeoutError):
        return None


def registry_fetch() -> Fetch:
    """Fetch raw manifest or blob bytes over OCI Distribution HTTP API."""
    token_cache: dict[tuple[str, str], str] = {}

    def fetch(repository: str, reference: str, is_blob: bool) -> bytes | None:
        host, sep, repo_path = repository.partition("/")
        if not sep or not host or not repo_path:
            raise Inconclusive(f"invalid repository {repository!r}")
        kind = "blobs" if is_blob else "manifests"
        url = f"https://{host}/v2/{repo_path}/{kind}/{reference}"
        last = "no attempt made"
        for attempt in range(RETRIES):
            if attempt:
                time.sleep(2 ** attempt)
            token = token_cache.get((host, repo_path))
            if token is None:
                token = _pull_token(host, repo_path)
                if token is None:
                    last = "could not obtain an anonymous pull token"
                    continue
                token_cache[(host, repo_path)] = token
            headers = {"Authorization": f"Bearer {token}"}
            if not is_blob:
                headers["Accept"] = MANIFEST_ACCEPT
            req = urllib.request.Request(url, headers=headers)
            try:
                with urllib.request.urlopen(req, timeout=TIMEOUT) as resp:
                    return resp.read()
            except urllib.error.HTTPError as err:
                if err.code == 404:
                    return None
                if err.code == 401:
                    token_cache.pop((host, repo_path), None)
                last = f"HTTP {err.code}"
            except (urllib.error.URLError, TimeoutError) as err:
                last = str(err)
        raise Inconclusive(f"{repository} ({reference}): {last}")

    return fetch


def _platform_of(entry: dict[str, Any]) -> tuple[str | None, str | None, str | None]:
    os_name = entry.get("os")
    arch = entry.get("architecture")
    variant = entry.get("variant")
    if isinstance(arch, str) and "/" in arch:
        arch, _, variant = arch.partition("/")
    return os_name, arch, variant


def _matches(entry: dict[str, Any], platform: str) -> bool:
    os_name, arch, variant = _platform_of(entry)
    want_arch, want_variant, _ = PLATFORMS[platform]
    if os_name != "linux" or arch != want_arch:
        return False
    if want_variant is None:
        return variant in BASELINE_VARIANTS[want_arch]
    return variant == want_variant


def _json(data: bytes, what: str) -> dict[str, Any]:
    try:
        value = json.loads(data)
    except (UnicodeDecodeError, json.JSONDecodeError) as exc:
        raise Inconclusive(f"{what} is not JSON: {exc}") from exc
    if not isinstance(value, dict):
        raise Inconclusive(f"{what} is not a JSON object")
    return value


def resolve(fetch: Fetch, repository: str, index_raw: bytes, platform: str) -> dict[str, Any] | None:
    """Descriptor facts for one platform of a published tag, or None if absent."""
    top = _json(index_raw, f"{repository} manifest")
    if top.get("mediaType") in INDEX_TYPES or "manifests" in top:
        index_digest: str | None = sha256(index_raw)
        found = [
            d for d in top.get("manifests") or []
            if _matches(d.get("platform") or {}, platform)
        ]
        if not found:
            return None
        if len(found) > 1:
            raise Inconclusive(f"{repository} index lists {platform} {len(found)} times")
        digest = found[0].get("digest")
        if not isinstance(digest, str):
            raise Inconclusive(f"{repository} index descriptor lacks digest")
        manifest_raw = fetch(repository, digest, False)
        if manifest_raw is None:
            return None
        if sha256(manifest_raw) != digest:
            raise Inconclusive(f"{repository}@{digest} bytes do not hash to their digest")
    else:
        index_digest = None
        manifest_raw = index_raw
        digest = sha256(manifest_raw)
    manifest = _json(manifest_raw, f"{repository}@{digest}")
    config_digest = (manifest.get("config") or {}).get("digest")
    if not isinstance(config_digest, str):
        raise Inconclusive(f"{repository}@{digest} lacks config.digest")
    config_raw = fetch(repository, config_digest, True)
    if config_raw is None:
        return None
    if sha256(config_raw) != config_digest:
        raise Inconclusive(f"{repository} config {config_digest} bytes do not hash to their digest")
    config = _json(config_raw, f"{repository}@{digest} config")
    if index_digest is None and not _matches(config, platform):
        return None
    layers = manifest.get("layers") or []
    labels = (config.get("config") or {}).get("Labels") or {}
    return {
        "indexDigest": index_digest,
        "platformManifestDigest": digest,
        "configDigest": config_digest,
        "layerCount": len(layers),
        "compressedSize": sum(int(layer.get("size") or 0) for layer in layers),
        "bootc": labels.get("containers.bootc") == "1",
    }


def observe_registry(
    records: list[dict[str, Any]], fetch: Fetch, jobs: int,
) -> dict[str, dict[str, Any] | None | Inconclusive]:
    """targetKey -> descriptor facts, None (absent) or the Inconclusive error."""
    refs = sorted({(r["publication"]["repository"], r["publication"]["tag"]) for r in records})

    def get_index(item: tuple[str, str]) -> tuple[tuple[str, str], bytes | None | Inconclusive]:
        repo, tag = item
        try:
            return item, fetch(repo, tag, False)
        except Inconclusive as exc:
            return item, exc

    with ThreadPoolExecutor(max_workers=jobs) as pool:
        indexes = dict(pool.map(get_index, refs))

    def get_target(record: dict[str, Any]) -> tuple[str, dict[str, Any] | None | Inconclusive]:
        pub = record["publication"]
        key = target_key(record["target"])
        index_raw = indexes[(pub["repository"], pub["tag"])]
        if index_raw is None or isinstance(index_raw, Inconclusive):
            return key, index_raw
        try:
            return key, resolve(fetch, pub["repository"], index_raw, record["target"]["platform"])
        except Inconclusive as exc:
            return key, exc

    with ThreadPoolExecutor(max_workers=jobs) as pool:
        return dict(pool.map(get_target, records))


# ── snapshot ────────────────────────────────────────────────────────────────


def prior_observation(entry: dict[str, Any] | None, publication_ref: str) -> dict[str, Any] | None:
    if not entry or (entry.get("publication") or {}).get("ref") != publication_ref:
        return None
    available = (entry.get("availability") or {}).get("available") is True
    facts = entry.get("facts") or {}
    digest = facts.get("digest")
    if not available or not isinstance(digest, str):
        return {"available": False}
    inputs = entry.get("resolvedInputs") or {}
    same = inputs.get("platformManifestDigest") == digest
    return {
        "available": True,
        "indexDigest": inputs.get("indexDigest") if same else None,
        "platformManifestDigest": digest,
        "configDigest": inputs.get("configDigest") if same else None,
        "facts": {key: facts.get(key) for key in FACT_KEYS},
    }


def build_facts(
    target: dict[str, str],
    observed: dict[str, Any] | None,
    manager: str,
    repo_family: str,
) -> dict[str, Any]:
    if observed is None or not observed.get("available"):
        return {
            "bootBackend": None,
            "bootc": False,
            "compressedSize": 0,
            "desktop": default_desktop(target["flavor"]),
            "digest": None,
            "hasSdBoot": False,
            "kernelVer": "",
            "layerCount": 0,
            "pkgManager": "",
            "repoFamily": "",
        }
    if "facts" in observed:
        return dict(observed["facts"])
    return {
        "bootBackend": None,
        "bootc": observed["bootc"],
        "compressedSize": observed["compressedSize"],
        "desktop": default_desktop(target["flavor"]),
        "digest": observed["platformManifestDigest"],
        "hasSdBoot": False,
        "kernelVer": "",
        "layerCount": observed["layerCount"],
        "pkgManager": manager,
        "repoFamily": repo_family,
    }


def unqualified(reason: str, status: str = "unqualified") -> dict[str, Any]:
    return {
        "browser": None,
        "qualifiedAt": None,
        "reason": reason,
        "receiptDigest": None,
        "resources": None,
        "status": status,
    }


def qualify(target: dict[str, str], digest: str | None) -> dict[str, Any]:
    if target["hardwareScope"] != "generic" or is_base(target["flavor"]):
        return unqualified("hardware-scope-unsupported", "unsupported")
    if digest is None:
        return unqualified("missing-platform-descriptor")
    return unqualified("no-qualification-receipt")


def build_snapshot(
    config: dict[str, Any],
    *,
    destination: str,
    observed: dict[str, dict[str, Any] | None],
    generated_at: str,
    producer_revision: str,
) -> dict[str, Any]:
    records = built_targets(config, destination)
    coverage = sha256(canonical(records))
    meta = variant_metadata(config)
    entries = []
    for record in records:
        target = record["target"]
        key = target_key(target)
        pub = record["publication"]
        obs = observed.get(key)
        available = bool(obs and obs.get("available"))
        digest = (obs or {}).get("platformManifestDigest") if available else None
        manager, repo_family = meta.get(target["variant"], ("", ""))
        source = obs if available else None
        entries.append({
            "availability": {
                "available": available,
                "ociPlatform": oci_platform(target["platform"]),
            },
            "facts": build_facts(target, obs, manager, repo_family),
            "publication": {"ref": f"{pub['repository']}:{pub['tag']}", **pub},
            "qualification": qualify(target, digest),
            "required": record["required"],
            "resolvedInputs": {
                "configDigest": source.get("configDigest") if source else None,
                "engineRevision": None,
                "indexDigest": source.get("indexDigest") if source else None,
                "installerRevision": None,
                "liveOverlayBaseDigest": None,
                "liveOverlayDigest": None,
                "platformManifestDigest": source["platformManifestDigest"] if source else None,
            },
            "scheduled": record["scheduled"],
            "target": target,
            "targetKey": key,
        })
    return {
        "coverageDigest": coverage,
        "generatedAt": generated_at,
        "kind": "catalog-snapshot",
        "producerRevision": producer_revision,
        "schemaVersion": 1,
        "snapshotDigest": sha256(canonical(entries)),
        "targets": entries,
    }


def render(snapshot: dict[str, Any]) -> str:
    return json.dumps(snapshot, indent=2, sort_keys=True, ensure_ascii=True) + "\n"


def load_prior(path: Path) -> dict[str, Any]:
    try:
        doc = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, UnicodeDecodeError, json.JSONDecodeError) as exc:
        raise CatalogError(f"cannot read prior snapshot {path}: {exc}") from exc
    if (
        not isinstance(doc, dict)
        or doc.get("schemaVersion") != 1
        or doc.get("kind") != "catalog-snapshot"
        or not isinstance(doc.get("targets"), list)
    ):
        raise CatalogError(f"{path} is not a CatalogSnapshot v1 document")
    return doc


def producer_revision_default(config_path: Path) -> str:
    head = subprocess.run(
        ["git", "-C", str(ROOT), "rev-parse", "HEAD"],
        capture_output=True, text=True, check=False,
    ).stdout.strip()
    if len(head) == 40:
        return f"{config_path.name}@{head}"
    return f"{config_path.name}@{sha256(config_path.read_bytes())}"


def parse_args(argv: list[str] | None) -> argparse.Namespace:
    parser = argparse.ArgumentParser(
        description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter,
    )
    parser.add_argument("--config", type=Path, default=DEFAULT_CONFIG)
    parser.add_argument(
        "--offline", action="store_true",
        help="keep the --prior snapshot's availability, digests and facts; read no registry",
    )
    parser.add_argument(
        "--prior", type=Path,
        help="previous catalog-snapshot.json (required with --offline)",
    )
    parser.add_argument(
        "--generated-at",
        help="YYYY-MM-DDTHH:MM:SSZ (default: now; offline: the prior's)",
    )
    parser.add_argument(
        "--producer-revision",
        help="default: <config filename>@<HEAD commit>",
    )
    parser.add_argument("--output", type=Path, help="write here instead of stdout")
    parser.add_argument("--jobs", type=int, default=8)
    args = parser.parse_args(argv)
    if args.offline and args.prior is None:
        parser.error("--offline needs --prior")
    return args


def main(argv: list[str] | None = None) -> int:
    args = parse_args(argv)
    try:
        config = load_config(args.config)
        destination = publish_destination(config)
        prior = load_prior(args.prior) if args.prior else None
        prior_by_key = {e.get("targetKey"): e for e in (prior or {}).get("targets") or []}
        records = built_targets(config, destination)
        fetch = registry_fetch()
        live: dict[str, Any] = {} if args.offline else observe_registry(records, fetch, max(1, args.jobs))
        observed: dict[str, dict[str, Any] | None] = {}
        undetermined = []
        for record in records:
            key = target_key(record["target"])
            pub = record["publication"]
            result = live.get(key) if not args.offline else Inconclusive("offline")
            if isinstance(result, Inconclusive):
                kept = prior_observation(prior_by_key.get(key), f"{pub['repository']}:{pub['tag']}")
                if kept is None:
                    undetermined.append(f"{key}: {result}")
                observed[key] = kept
            else:
                observed[key] = None if result is None else {"available": True, **result}
        generated_at = args.generated_at or (
            prior["generatedAt"] if args.offline and prior
            else datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
        )
        snapshot = build_snapshot(
            config,
            destination=destination,
            observed=observed,
            generated_at=generated_at,
            producer_revision=args.producer_revision or producer_revision_default(args.config),
        )
    except CatalogError as exc:
        print(f"generate-catalog-snapshot: {exc}", file=sys.stderr)
        return 1
    body = render(snapshot)
    if args.output:
        args.output.write_text(body, encoding="utf-8")
    else:
        sys.stdout.write(body)
    counts = {status: 0 for status in STATUSES}
    for entry in snapshot["targets"]:
        counts[entry["qualification"]["status"]] += 1
    available = sum(entry["availability"]["available"] for entry in snapshot["targets"])
    print(
        f"{len(snapshot['targets'])} targets, {available} available: "
        + ", ".join(f"{n} {s}" for s, n in counts.items()),
        file=sys.stderr,
    )
    for line in undetermined:
        print(f"availability undetermined: {line}", file=sys.stderr)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
