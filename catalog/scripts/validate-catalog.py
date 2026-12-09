#!/usr/bin/env python3
"""Validate catalog.json: schema shape plus the cross-field safety rules.

This is the conformance gate both apps run. It generalises bootsahi's
scripts/validate-catalog.sh (verified => clean harness pass, signer trusted) and
wootc's `status: green` gate (green => evidence), so neither app can offer an
image the other platform's rules would refuse.

Usage: validate-catalog.py [catalog.json]   (default: catalog.json beside schema/)
Exit 0 = valid, 1 = invalid, 2 = unreadable input.
"""
from __future__ import annotations

import json
import re
import sys
from pathlib import Path

from jsonschema import Draft202012Validator

ROOT = Path(__file__).resolve().parent.parent
SCHEMA = ROOT / "schema" / "catalog.schema.json"
DEFAULT_CATALOG = ROOT / "catalog.json"

PASS_RATE = re.compile(r"^(\d+)/(\d+)$")
# Offer order. Every app lists entries in catalog order, so the catalog keeps
# the most proven entries first: green on Windows, then verified on macOS, then
# everything else (experimental).
OFFER_RANKS = ("green", "verified", "experimental")
# A TunaOS image (README.md "Display names"): the apps title it by its desktop.
TUNAOS_REGISTRY = "ghcr.io/tuna-os/"


def is_tunaos(entry: dict) -> bool:
    return any(offer["imageRef"].startswith(TUNAOS_REGISTRY) for offer in entry["platforms"].values())


def name_errors(entries: list[dict]) -> list[str]:
    """One title per system. Two TunaOS images with the same desktop both carry
    a `distinguisher`, and no two carry the same one. The code name stays out
    of the title."""
    errors: list[str] = []
    by_desktop: dict[str, list[dict]] = {}
    for entry in entries:
        if is_tunaos(entry):
            by_desktop.setdefault(entry.get("desktopName") or entry["name"], []).append(entry)
        elif "distinguisher" in entry:
            errors.append(f"{entry['id']}: distinguisher is for TunaOS images; the apps title this image by its name")
    for desktop, group in by_desktop.items():
        seen: dict[str, str] = {}
        for entry in group:
            mark = entry.get("distinguisher")
            if len(group) == 1:
                if mark is not None:
                    errors.append(f"{entry['id']}: distinguisher not needed; no other TunaOS image is {desktop}")
                continue
            if mark is None:
                others = ", ".join(e["id"] for e in group if e is not entry)
                errors.append(f"{entry['id']}: needs a distinguisher; {others} also show as TunaOS {desktop}")
                continue
            if entry["name"].casefold() in mark.casefold():
                errors.append(f"{entry['id']}: distinguisher {mark!r} names the code name; use the base")
            prior = seen.setdefault(mark.casefold(), entry["id"])
            if prior != entry["id"]:
                errors.append(f"{entry['id']}: distinguisher {mark!r} already used by {prior} for {desktop}")
    return errors


def offer_rank(entry: dict) -> int:
    platforms = entry["platforms"]
    if platforms.get("windows-x86_64", {}).get("status") == "green":
        return 0
    if platforms.get("macos-arm64", {}).get("verified") is True:
        return 1
    return 2


def schema_errors(doc: dict, schema: dict) -> list[str]:
    validator = Draft202012Validator(schema)
    return [
        f"schema: {'/'.join(str(p) for p in e.absolute_path) or '<root>'}: {e.message}"
        for e in sorted(validator.iter_errors(doc), key=lambda e: list(e.absolute_path))
    ]


def rule_errors(doc: dict) -> list[str]:
    errors: list[str] = []
    signers = {(s["identity"], s["issuer"]) for s in doc["trustedSigners"]}
    seen_ids: set[str] = set()
    seen_refs: dict[tuple[str, str], str] = {}

    for entry in doc["entries"]:
        eid = entry["id"]
        if eid in seen_ids:
            errors.append(f"{eid}: duplicate id")
        seen_ids.add(eid)

        for platform, offer in entry["platforms"].items():
            where = f"{eid}/{platform}"
            ref = offer["imageRef"]

            # One ref must not map to two entries on the same platform: the app
            # would show two rows that install the same thing with different gates.
            prior = seen_refs.setdefault((platform, ref), eid)
            if prior != eid:
                errors.append(f"{where}: imageRef {ref} already offered by {prior}")

            if ref.endswith(":latest"):
                errors.append(f"{where}: imageRef must not use :latest")

            evidence = offer.get("evidence")
            rate = evidence.get("passRate") if evidence else None
            if rate is not None:
                m = PASS_RATE.match(rate)
                passed, total = (int(m[1]), int(m[2])) if m else (0, 0)
                if total == 0 or passed != total:
                    errors.append(f"{where}: evidence passRate {rate!r} is not a clean pass")

            if platform == "macos-arm64":
                signer = (offer["cosign"]["identity"], offer["cosign"]["issuer"])
                if signer not in signers:
                    errors.append(
                        f"{where}: cosign signer {signer[0]!r} is not in trustedSigners; "
                        "the bootstrap agent would refuse it at first boot, after repartitioning"
                    )

    errors.extend(name_errors(doc["entries"]))

    ranks = [offer_rank(entry) for entry in doc["entries"]]
    for prev, cur, entry in zip(ranks, ranks[1:], doc["entries"][1:]):
        if cur < prev:
            errors.append(
                f"{entry['id']}: listed after a less proven entry ({OFFER_RANKS[cur]} after {OFFER_RANKS[prev]}); "
                "order entries green, then verified, then experimental (the apps keep catalog order)"
            )
    return errors


def validate(doc: dict, schema: dict) -> list[str]:
    errors = schema_errors(doc, schema)
    if errors:
        # Rule checks index into fields the schema guarantees; skip on shape errors.
        return errors
    return rule_errors(doc)


def main(argv: list[str]) -> int:
    path = Path(argv[1]) if len(argv) > 1 else DEFAULT_CATALOG
    try:
        doc = json.loads(path.read_text())
        schema = json.loads(SCHEMA.read_text())
    except (OSError, json.JSONDecodeError) as exc:
        print(f"ERROR: {exc}", file=sys.stderr)
        return 2
    errors = validate(doc, schema)
    for e in errors:
        print(f"FAIL: {e}")
    if errors:
        return 1
    print(f"ok: {path} ({len(doc['entries'])} entries)")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
