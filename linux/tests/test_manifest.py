"""Flatpak manifest source invariants (standard library only so it runs inside
the GNOME Platform runtime without PyYAML)."""

import json
import os
import posixpath
import re
from urllib.parse import urlparse

from conftest import HERE

LINUX_DIR = os.path.dirname(HERE)
REPO = os.path.dirname(LINUX_DIR)
BRAND_JSON = os.path.join(REPO, "brand", "brand.json")
SHA256_RE = re.compile(r"^[0-9a-f]{64}$")


def parse_archive_sources(manifest_text: str) -> list[dict]:
    """Extract `- type: archive` blocks (url, mirror-urls, sha256, dest)."""
    archives: list[dict] = []
    current: dict | None = None
    in_mirrors = False
    item_indent: int | None = None

    for raw_line in manifest_text.splitlines():
        stripped = raw_line.strip()
        if not stripped or stripped.startswith("#"):
            continue
        indent = len(raw_line) - len(raw_line.lstrip(" "))

        if current is not None and item_indent is not None:
            if indent < item_indent or (indent == item_indent and stripped.startswith("- ")):
                archives.append(current)
                current = None
                in_mirrors = False
                item_indent = None

        if current is None:
            if stripped == "- type: archive":
                current = {"mirror-urls": []}
                item_indent = indent
                in_mirrors = False
            continue

        field_indent = item_indent + 2
        if in_mirrors and indent > field_indent and stripped.startswith("- "):
            current["mirror-urls"].append(stripped[2:].strip().strip("'\""))
            continue

        if indent == field_indent and ":" in stripped:
            in_mirrors = False
            key, _, value = stripped.partition(":")
            key = key.strip()
            value = value.strip().strip("'\"")
            if key == "mirror-urls":
                in_mirrors = True
            else:
                current[key] = value

    if current is not None:
        archives.append(current)
    return archives


def manifest_path() -> str:
    with open(BRAND_JSON, encoding="utf-8") as fh:
        app_id = json.load(fh)["appId"]
    return os.path.join(LINUX_DIR, f"{app_id}.yml")


def test_parse_archive_sources_extracts_mirrors():
    sample = """
modules:
  - name: example
    sources:
      - type: dir
        path: ../src
      - type: archive
        url: https://example.org/releases/foo-1.0.tar.gz
        # fallback mirrors
        mirror-urls:
          - https://mirror1.example.net/foo-1.0.tar.gz
          - https://mirror2.example.com/pkg/foo-1.0.tar.gz
        sha256: 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
        dest: foo-src
      - type: file
        path: icon.svg
"""
    archives = parse_archive_sources(sample)
    assert len(archives) == 1
    assert archives[0]["dest"] == "foo-src"
    assert archives[0]["mirror-urls"] == [
        "https://mirror1.example.net/foo-1.0.tar.gz",
        "https://mirror2.example.com/pkg/foo-1.0.tar.gz",
    ]


def test_musl_archive_has_https_fallback_mirrors_matching_pinned_tarball():
    """musl.libc.org is a single origin without a CDN and times out on cold
    caches; keep independent HTTPS mirror-urls pinned to the same tarball."""
    with open(manifest_path(), encoding="utf-8") as fh:
        archives = parse_archive_sources(fh.read())

    by_dest = {a.get("dest"): a for a in archives}
    assert "musl-src" in by_dest
    musl = by_dest["musl-src"]

    primary = urlparse(musl["url"])
    assert primary.scheme == "https" and primary.hostname
    tarball = posixpath.basename(primary.path)
    assert tarball.startswith("musl-") and tarball.endswith(".tar.gz")
    assert SHA256_RE.match(musl.get("sha256", ""))

    mirrors = musl["mirror-urls"]
    assert len(mirrors) >= 2
    mirror_hosts = set()
    for mirror in mirrors:
        parsed = urlparse(mirror)
        assert parsed.scheme == "https" and parsed.hostname
        assert parsed.hostname != primary.hostname
        assert posixpath.basename(parsed.path) == tarball
        mirror_hosts.add(parsed.hostname)
    assert len(mirror_hosts) == len(mirrors)
