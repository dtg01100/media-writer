#!/usr/bin/env python3
"""Project the monorepo's shared Migrate catalog into wootc's generated catalogs.

  python3 app/catalog_sync.py --check        # offline drift check (CI)
  python3 app/catalog_sync.py                # regenerate after a ../catalog/catalog.json edit
  python3 app/catalog_sync.py --snapshot     # review and pin the current iso.tunaos.org snapshot
  python3 app/catalog_sync.py --candidates   # list TunaOS candidates and their wootc proof

Source of truth: ../catalog/catalog.json. Only its `windows-x86_64` blocks are
read; ../catalog/scripts/validate-catalog.py owns the cross-platform offer
gate (green needs evidence). This script adds wootc's own reviewed rules: a
ghcr.io identity, and the supported boot stack per backend (ostree + grub2,
composefs + systemd-boot).

Generated, never edited by hand:
  app/data/images.json             the catalog the app embeds and packaging/E2E read
  app/branding/tunaos/images.json  the TunaOS brand catalog

The TunaOS brand shows a TunaOS image only when its evidence is a passing
install run of this installer (a tuna-os/wootc or projectbluefin/media-writer
Actions run) and the image is a generic amd64 target of the pinned
iso.tunaos.org catalog snapshot; the snapshot never grants support.
"""
import argparse
import hashlib
import json
from pathlib import Path
import re
import sys
from urllib.request import Request, urlopen

ROOT = Path(__file__).resolve().parents[1]
PLATFORM = "windows-x86_64"
SNAPSHOT_URL = "https://iso.tunaos.org/catalog-snapshot.json"
SNAPSHOT_FILE = "tunaos-catalog-snapshot.json"
TUNAOS_BRAND_CATALOG = "app/branding/tunaos/images.json"
TUNAOS_REPOSITORY_PREFIX = "ghcr.io/tuna-os/"
# Repositories whose Actions runs are install runs of this installer: wootc's
# own before the monorepo, then the monorepo (brand/brand.json "repository").
INSTALL_REPOSITORIES = ("tuna-os/wootc", "projectbluefin/media-writer")
INSTALL_RUN = re.compile(r"https://github\.com/(?:%s)/actions/runs/([1-9][0-9]*)"
                         % "|".join(re.escape(repository) for repository in INSTALL_REPOSITORIES))
# Flavor tokens that need hardware a generic Windows PC does not have: an NVIDIA
# GPU, hardware-enablement kernels, the CachyOS kernel, Apple silicon or T2
# Macs, the ThinkPad X13s, or a ZFS root.
HARDWARE_FLAVOR_TOKENS = frozenset(("nvidia", "hwe", "cachyos", "asahi", "x13s", "t2", "zfs"))
# The snapshot fact that names the image's deployment backend. The catalog
# producer must observe it with the deployer's own probe
# (payload/deployer/deploy.sh, "Resolve deployment backend"); see snapshot_backend.
SNAPSHOT_BACKEND_FACT = "bootBackend"
IMAGE_FIELDS = (
    "id", "name", "emoji", "base", "desktop", "desktopName", "distinguisher", "imageRef",
    "description", "bootloader", "composeFs", "family", "status", "mokEnroll",
)
ENTRY_FIELDS = ("id", "name", "emoji", "base", "desktop", "desktopName", "distinguisher", "description", "family")
OFFER_FIELDS = ("imageRef", "bootloader", "status", "mokEnroll")
# wootc's explicitly reviewed supported stacks. This is not upstream boot evidence.
SUPPORTED_STACKS = (("ostree", "grub2"), ("composefs", "systemd-boot"))


def require(condition, message):
    if not condition:
        raise ValueError(message)


def valid_ref(ref):
    return (isinstance(ref, str) and len(ref) <= 200
            and re.fullmatch(r"ghcr\.io/[A-Za-z0-9._/:-]+", ref) is not None)


def install_run(offer):
    """Return the install run ID the evidence names, or None."""
    match = INSTALL_RUN.fullmatch((offer.get("evidence") or {}).get("ref", ""))
    return int(match[1]) if match else None


def resolve_entries(shared):
    """Return (image, backend, install run) for each Windows offer, in catalog order."""
    require(isinstance(shared, dict) and shared.get("schemaVersion") == 1, "unsupported shared catalog")
    result, ids, refs = [], set(), set()
    for entry in shared.get("entries", []):
        offer = entry["platforms"].get(PLATFORM)
        if offer is None:
            continue
        identifier = entry["id"]
        require(identifier not in ids, f"duplicate wootc catalog ID {identifier!r}")
        backend = entry["backend"]
        image = {key: entry[key] for key in ENTRY_FIELDS if key in entry}
        image.update({key: offer[key] for key in OFFER_FIELDS if key in offer})
        image["composeFs"] = backend == "composefs"
        require(valid_ref(image["imageRef"]), f"{identifier}: wootc offers only ghcr.io images")
        require(image["status"] != "green" or offer.get("evidence"), f"{identifier}: green without evidence")
        require((backend, image["bootloader"]) in SUPPORTED_STACKS,
                f"{identifier}: reviewed wootc bootloader conflicts with source backend {backend}")
        require(image["imageRef"] not in refs, f"duplicate wootc image reference {image['imageRef']}")
        ids.add(identifier)
        refs.add(image["imageRef"])
        result.append(({key: image[key] for key in IMAGE_FIELDS if key in image}, backend, install_run(offer)))
    require(result, f"no {PLATFORM} offers in the shared catalog")
    return result


def resolve(shared):
    return [image for image, _, _ in resolve_entries(shared)]


def hardware_specific(flavor):
    return any(token in HARDWARE_FLAVOR_TOKENS for token in flavor.split("-"))


def snapshot_backend(facts):
    """Return the backend the snapshot observed, or None when it cannot say.

    Only the explicit observed fact counts. hasSdBoot and repoFamily are not
    backend evidence: the producer writes hasSdBoot=false for every target it
    did not probe (kernelVer, from the same probe, is empty on every target of
    the 2026-11 snapshots), and marlin is composefs in the reviewed source with
    hasSdBoot=false. repoFamily follows the build route, not the boot payload.
    None makes the candidate unprovable here; it never defaults to ostree.
    """
    require(isinstance(facts, dict), "snapshot target facts must be an object")
    value = facts.get(SNAPSHOT_BACKEND_FACT)
    if value is None:
        return None
    require(value in ("ostree", "composefs"), f"unknown snapshot {SNAPSHOT_BACKEND_FACT} {value!r}")
    return value


def snapshot_candidates(snapshot):
    """Map an iso.tunaos.org catalog snapshot to installable TunaOS candidates."""
    require(isinstance(snapshot, dict) and snapshot.get("kind") == "catalog-snapshot"
            and type(snapshot.get("schemaVersion")) is int and snapshot["schemaVersion"] == 1,
            "unsupported TunaOS catalog snapshot")
    targets = snapshot.get("targets")
    require(isinstance(targets, list) and 0 < len(targets) <= 2048, "invalid TunaOS snapshot target count")
    candidates, refs = [], set()
    for entry in targets:
        require(isinstance(entry, dict), "invalid TunaOS snapshot target")
        key = entry.get("targetKey")
        target, availability, publication = (entry.get(name) for name in ("target", "availability", "publication"))
        require(isinstance(key, str) and all(isinstance(value, dict) for value in (target, availability, publication)),
                f"incomplete TunaOS snapshot target {key!r}")
        flavor = target.get("flavor")
        require(isinstance(flavor, str) and flavor and isinstance(target.get("variant"), str),
                f"TunaOS snapshot target {key!r} needs a variant and flavor")
        if (target.get("platform") != "linux/amd64" or availability.get("available") is not True
                or target.get("hardwareScope") != "generic" or hardware_specific(flavor)):
            continue
        ref = publication.get("ref")
        require(valid_ref(ref) and ref.startswith(TUNAOS_REPOSITORY_PREFIX)
                and ref == f"{publication.get('repository')}:{publication.get('tag')}",
                f"invalid publication for TunaOS snapshot target {key!r}")
        require(ref not in refs, f"duplicate TunaOS snapshot publication {ref}")
        refs.add(ref)
        candidates.append({"targetKey": key, "imageRef": ref, "backend": snapshot_backend(entry.get("facts"))})
    require(candidates, "TunaOS snapshot has no generic linux/amd64 candidates")
    return candidates


def tunaos_catalog(candidates, entries):
    """Proven-only: a TunaOS candidate is shown only with a passing install run.

    The backend is the reviewed one from the shared catalog. A snapshot backend
    fact, when present, must agree with it.
    """
    by_ref = {candidate["imageRef"]: candidate for candidate in candidates}
    shown = []
    for image, backend, run in entries:
        if run is None or image["status"] != "green" or not image["imageRef"].startswith(TUNAOS_REPOSITORY_PREFIX):
            continue
        candidate = by_ref.get(image["imageRef"])
        require(candidate is not None,
                f"{image['id']}: proven image is not a generic amd64 target of the TunaOS snapshot")
        require(candidate["backend"] in (None, backend),
                f"{image['id']}: snapshot backend {candidate['backend']} conflicts with reviewed backend {backend}")
        shown.append(image)
    require(shown, "no TunaOS snapshot candidate has a passing install run")
    return shown


def render(value):
    return (json.dumps(value, ensure_ascii=False, indent=2) + "\n").encode("utf-8")


def snapshot_pin(raw):
    snapshot = json.loads(raw)
    require(isinstance(snapshot, dict) and isinstance(snapshot.get("generatedAt"), str)
            and re.fullmatch(r"sha256:[0-9a-f]{64}", str(snapshot.get("snapshotDigest"))),
            "TunaOS snapshot needs generatedAt and snapshotDigest")
    return {"url": SNAPSHOT_URL, "generatedAt": snapshot["generatedAt"],
            "snapshotDigest": snapshot["snapshotDigest"], "sha256": hashlib.sha256(raw).hexdigest()}


def validate_provenance(provenance, snapshot_raw):
    require(isinstance(provenance, dict) and set(provenance) == {"tunaosSnapshot"},
            "catalog-provenance.json must hold exactly the tunaosSnapshot pin")
    require(provenance["tunaosSnapshot"] == snapshot_pin(snapshot_raw),
            "TunaOS snapshot drifted from its pinned generatedAt, digest or hash")


def fetch(url):
    # iso.tunaos.org refuses urllib's default User-Agent with 403.
    with urlopen(Request(url, headers={"User-Agent": "wootc-catalog-sync"}), timeout=30) as response:
        return response.read()


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--check", action="store_true", help="offline drift check; never write files")
    mode.add_argument("--snapshot", action="store_true", help="fetch and pin the current TunaOS catalog snapshot")
    mode.add_argument("--candidates", action="store_true", help="list TunaOS candidates and their wootc proof")
    parser.add_argument("--root", type=Path, default=ROOT, help=argparse.SUPPRESS)
    parser.add_argument("--catalog", type=Path, default=None, help=argparse.SUPPRESS)
    args = parser.parse_args(argv)
    data = args.root / "app/data"
    brand_path = args.root / TUNAOS_BRAND_CATALOG
    shared_path = args.catalog or args.root.parent / "catalog" / "catalog.json"
    provenance = json.loads((data / "catalog-provenance.json").read_bytes())
    if args.snapshot:
        snapshot_raw = fetch(SNAPSHOT_URL)
        provenance = {"tunaosSnapshot": snapshot_pin(snapshot_raw)}
    else:
        snapshot_raw = (data / SNAPSHOT_FILE).read_bytes()
    validate_provenance(provenance, snapshot_raw)
    entries = resolve_entries(json.loads(shared_path.read_bytes()))
    candidates = snapshot_candidates(json.loads(snapshot_raw))
    generated = render([image for image, _, _ in entries])
    brand = render(tunaos_catalog(candidates, entries))
    if args.candidates:
        proof = {image["imageRef"]: run for image, _, run in entries if run}
        for candidate in candidates:
            run = proof.get(candidate["imageRef"])
            print("\t".join((candidate["targetKey"], candidate["imageRef"], candidate["backend"] or "unknown",
                             f"proven:{run}" if run else "unproven")))
    elif args.check:
        require((data / "images.json").read_bytes() == generated,
                "generated images.json drift; run python3 app/catalog_sync.py and review the diff")
        require(brand_path.read_bytes() == brand,
                f"generated {TUNAOS_BRAND_CATALOG} drift; run python3 app/catalog_sync.py and review the diff")
        print(f"Catalog synchronized with {shared_path.name}; "
              f"TunaOS snapshot {provenance['tunaosSnapshot']['generatedAt']}")
    else:
        # Resolve everything before changing any file: a rejected catalog or
        # snapshot fails without modifying the pin.
        if args.snapshot:
            (data / SNAPSHOT_FILE).write_bytes(snapshot_raw)
            (data / "catalog-provenance.json").write_bytes(render(provenance))
        (data / "images.json").write_bytes(generated)
        brand_path.write_bytes(brand)
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (OSError, ValueError, TypeError, KeyError) as error:
        print(f"catalog: {error}", file=sys.stderr)
        sys.exit(1)
