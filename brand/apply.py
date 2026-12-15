#!/usr/bin/env python3
"""Apply brand/brand.json to the repository, or check that it is applied.

  python3 brand/apply.py           # rewrite the brand surface from the committed brand
  python3 brand/apply.py --from OLD.json
  python3 brand/apply.py --check   # CI: brand.json is valid and applied everywhere

To make your own Media Writer, edit brand/brand.json, run this script and
commit the result (brand/README.md). The script replaces every value of the
previous brand (by default `git show HEAD:brand/brand.json`) with the new one
in the files of SURFACE, and renames files whose path holds the app ID or the
URL scheme. It never touches copyright or licence lines, or lines marked
`<!-- brand:keep -->`: a fork keeps the original notices and historical names.

--check fails when a value of brand.json is missing from its surface (the
file was edited without running this script), or when a distinctive brand
value is hard-coded in a non-Markdown file outside the surface (a new place
that a fork would miss). Add such a file to SURFACE.
"""
from __future__ import annotations

import argparse
import fnmatch
import json
import re
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
BRAND = ROOT / "brand" / "brand.json"

FIELDS = {
    # Display name of the operating system the apps install.
    "osName": r"[^\s\"<>]+(?: [^\s\"<>]+)*",
    "productName": r"[^\"<>]+",
    # Reverse-DNS ID: Flatpak ID, macOS bundle ID, cache directory names.
    "appId": r"[A-Za-z][A-Za-z0-9-]*(?:\.[A-Za-z][A-Za-z0-9-]*){2,}",
    # Link scheme (`<scheme>://build?...`); also the Linux command name.
    "urlScheme": r"[a-z][a-z0-9-]*",
    # Release asset file-name prefix (`<prefix>-macOS.dmg`).
    "assetPrefix": r"[A-Za-z0-9][A-Za-z0-9._-]*",
    "homepage": r"https://[A-Za-z0-9.-]+",
    # Host that serves the write-mode catalog (catalog-snapshot.json, ...).
    "catalogSite": r"[A-Za-z0-9.-]+\.[A-Za-z]{2,}",
    # GitHub owner/repo of this repository: releases, issues, module path.
    "repository": r"[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+",
    # Windows Group Policy key under HKLM\SOFTWARE\Policies (`Vendor\Product`).
    # JSON files hold it with an escaped backslash; ESCAPED handles that form.
    "policyKey": r"[A-Za-z0-9]+(?:\\[A-Za-z0-9]+)*",
}
ESCAPED = frozenset({"policyKey"})
ALL = frozenset(FIELDS)

# (path globs, fields replaced there). Globs match repository-relative paths.
SURFACE: list[tuple[tuple[str, ...], frozenset[str]]] = [
    (("linux/*", "linux/**"), ALL),
    (("helper/*", "helper/**"), ALL - {"osName"}),
    (("macos/macos-app/Bootsahi/*", "macos/macos-app/Bootsahi/**",
      "macos/scripts/build-app.sh", "macos/scripts/make-dmg.sh", "macos/scripts/build-media-helper.sh"), ALL),
    # The WinUI shell's display names come from wootc's own brands
    # (windows/app/branding/<id>/brand.json), so osName is not replaced here.
    (("windows/shell/*", "windows/shell/**"), ALL - {"osName"}),
    (("windows/app/branding/tunaos/brand.json",), frozenset({"productName", "policyKey"})),
    (("windows/app/catalog_sync.py", "windows/app/catalog_sync_test.py"), frozenset({"repository"})),
    (("catalog/schema/catalog.schema.json",), frozenset({"productName"})),
    ((".github/workflows/release.yml", ".github/workflows/linux.yml", ".github/workflows/helper.yml",
      ".github/workflows/macos-bootsahi-app-build.yml"), ALL),
    # Only the link scheme here: the TunaOS-Installer names are wootc's brand,
    # and the MSI's release file name is read from brand/brand.json at run time.
    ((".github/workflows/windows-winui-preview.yml",), frozenset({"urlScheme"})),
    (("README.md",), ALL),
    # The E2E walkthrough gallery and the workflow that publishes it show the
    # product name to people who watch a run, and the player page links this
    # repository.
    ((".github/workflows/windows-e2e-gui.yml",), frozenset({"productName"})),
    (("windows/pages/e2e/latest/index.html",), frozenset({"productName", "repository"})),
    # The package-route E2E installs the Linux app's Flatpak and drives it.
    ((".github/workflows/bootc-migrate-e2e-single.yml", "bootc-migrate/tests/run-e2e.sh",
      "bootc-migrate/tests/app-way-back-driver.py"), frozenset({"appId", "assetPrefix"})),
    # Their screenshot sections link this repository's `screenshots` branch.
    (("windows/README.md", "iso-builder/README.md"), frozenset({"repository"})),
    # The ISO-builder website names the writer, its downloads and its own site.
    # Its text about the distribution (TunaOS images, tunaos.org) is site content.
    (("iso-builder/app/*", "iso-builder/e2e/*", "iso-builder/tests/*", "iso-builder/scripts/generate-downloads.py",
      ".github/workflows/iso-builder-*.yml"),
     frozenset({"productName", "appId", "urlScheme", "assetPrefix", "catalogSite", "repository"})),
]
# Never rewritten: generated copies, upstream data, test fixtures of other projects.
EXCLUDE = (
    "brand/*",
    "*/testdata/*",
    "*/fixtures/*",
    "helper/internal/catalog/embedded/*",
    "linux/tunaos_media_writer/data/catalog.json",
    "macos/macos-app/Bootsahi/Sources/Bootsahi/Resources/catalog.json",
)
# Distinctive values that must not appear outside the surface (outside Markdown).
GUARDED = ("productName", "appId", "assetPrefix")
NOTICE = re.compile(r"copyright|spdx-license|licen[cs]e[d ]|contributors", re.IGNORECASE)


class BrandError(Exception):
    pass


def load(text: str, source: str) -> dict:
    try:
        brand = json.loads(text)
    except json.JSONDecodeError as exc:
        raise BrandError(f"{source}: {exc}") from exc
    if brand.get("schemaVersion") != 1:
        raise BrandError(f"{source}: schemaVersion must be 1")
    missing = [f for f in FIELDS if f not in brand]
    unknown = [k for k in brand if k not in FIELDS and k != "schemaVersion"]
    if missing or unknown:
        raise BrandError(f"{source}: missing {missing}, unknown {unknown}")
    for field, pattern in FIELDS.items():
        value = brand[field]
        if not isinstance(value, str) or not re.fullmatch(pattern, value):
            raise BrandError(f"{source}: {field} {value!r} does not match {pattern}")
    return brand


def tracked() -> list[str]:
    out = subprocess.run(["git", "ls-files", "-z"], cwd=ROOT, check=True, capture_output=True).stdout
    return [p for p in out.decode().split("\0") if p]


def matches(path: str, globs) -> bool:
    return any(fnmatch.fnmatchcase(path, g) for g in globs)


def surface_fields(path: str) -> frozenset[str]:
    if matches(path, EXCLUDE):
        return frozenset()
    fields: set[str] = set()
    for globs, names in SURFACE:
        if matches(path, globs):
            fields |= names
    return frozenset(fields)


def token(value: str) -> str:
    # Whole values only: `TunaOS` must not match inside `TunaOSMediaWriter`.
    return rf"(?<![A-Za-z0-9]){re.escape(value)}(?![A-Za-z0-9])"


def replacer(pairs: dict[str, str]):
    if not pairs:
        return None
    # Longest first, so `TunaOS Media Writer` wins over `TunaOS` at one position.
    olds = sorted(pairs, key=len, reverse=True)
    pattern = re.compile("|".join(token(o) for o in olds))
    return lambda text: pattern.sub(lambda m: pairs[m.group(0)], text)


def read_text(path: Path) -> str | None:
    try:
        return path.read_text(encoding="utf-8")
    except (UnicodeDecodeError, IsADirectoryError, FileNotFoundError):
        return None


def rewrite(text: str, sub) -> str:
    lines = text.splitlines(keepends=True)
    return "".join(line if NOTICE.search(line) or "<!-- brand:keep -->" in line else sub(line) for line in lines)


def apply(old: dict, new: dict, files: list[str]) -> list[str]:
    changed: list[str] = []
    renames: list[tuple[str, str]] = []
    for rel in files:
        fields = surface_fields(rel)
        pairs = {old[f]: new[f] for f in fields if old[f] != new[f]}
        for f in fields & ESCAPED:
            if old[f] != new[f]:
                pairs[json.dumps(old[f])[1:-1]] = json.dumps(new[f])[1:-1]
        if "urlScheme" in fields and old["urlScheme"] != new["urlScheme"]:
            # Link parsers are case-insensitive, and their tests say so in capitals.
            pairs[old["urlScheme"].upper()] = new["urlScheme"].upper()
        sub = replacer(pairs)
        if sub is None:
            continue
        path = ROOT / rel
        text = read_text(path)
        if text is not None:
            updated = rewrite(text, sub)
            if updated != text:
                path.write_text(updated, encoding="utf-8")
                changed.append(rel)
        path_sub = replacer({old[f]: new[f] for f in fields & {"appId", "urlScheme"} if old[f] != new[f]})
        if path_sub is not None:
            target = path_sub(rel)
            if target != rel:
                renames.append((rel, target))
    for src, dst in renames:
        (ROOT / dst).parent.mkdir(parents=True, exist_ok=True)
        subprocess.run(["git", "mv", src, dst], cwd=ROOT, check=True)
        changed.append(f"{src} -> {dst}")
    return changed


def check(brand: dict, files: list[str]) -> list[str]:
    problems: list[str] = []
    found = {f: False for f in FIELDS}
    guarded = {f: re.compile(token(brand[f])) for f in GUARDED}
    for rel in files:
        fields = surface_fields(rel)
        text = read_text(ROOT / rel)
        if text is None:
            continue
        if fields:
            for f in fields:
                forms = {brand[f], json.dumps(brand[f])[1:-1]} if f in ESCAPED else {brand[f]}
                if not found[f] and any(re.search(token(v), text) for v in forms):
                    found[f] = True
        elif not rel.endswith(".md") and not matches(rel, EXCLUDE):
            for f, rx in guarded.items():
                for n, line in enumerate(text.splitlines(), 1):
                    if rx.search(line) and not NOTICE.search(line):
                        problems.append(f"{rel}:{n}: hard-coded {f} {brand[f]!r} outside the brand surface; "
                                        "add the file to SURFACE in brand/apply.py")
    for f, ok in found.items():
        if not ok:
            problems.append(f"{f} {brand[f]!r} appears nowhere in the brand surface; run python3 brand/apply.py")
    return problems


def main(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--check", action="store_true")
    parser.add_argument("--from", dest="old", type=Path, help="previous brand.json (default: HEAD's)")
    args = parser.parse_args(argv[1:])
    try:
        new = load(BRAND.read_text(encoding="utf-8"), "brand/brand.json")
        files = tracked()
        if args.check:
            problems = check(new, files)
            for p in problems:
                print(f"FAIL: {p}", file=sys.stderr)
            if not problems:
                print(f"ok: brand {new['productName']!r} is applied")
            return 1 if problems else 0
        if args.old:
            old = load(args.old.read_text(encoding="utf-8"), str(args.old))
        else:
            head = subprocess.run(["git", "show", "HEAD:brand/brand.json"], cwd=ROOT,
                                  capture_output=True, text=True, check=True).stdout
            old = load(head, "HEAD:brand/brand.json")
        changed = apply(old, new, files)
    except (BrandError, OSError, subprocess.CalledProcessError) as exc:
        print(f"FAIL: {exc}", file=sys.stderr)
        return 1
    for c in changed:
        print(f"updated {c}")
    print(f"{len(changed)} change(s); review the diff, replace brand/icon.svg and brand/icon-192.png, then commit")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
