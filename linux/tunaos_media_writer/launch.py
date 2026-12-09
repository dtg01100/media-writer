"""Links from projectbluefin.io that open the app on a catalog target.

Two equivalent forms (see helper/PROTOCOL.md, "Opening the app on a target"):

    bluefin-media-writer --target yellowfin:gnome:linux/amd64
    bluefin-media-writer 'bluefin-media-writer://build?target=yellowfin%3Agnome%3Alinux%2Famd64'

This module only checks the form. Whether the catalog offers the target is
the flow's decision (Flow.open_target).
"""

from __future__ import annotations

import re
from urllib.parse import parse_qs, urlsplit

SCHEME = "bluefin-media-writer"
ACTION = "build"

# base:desktop:os/arch[/variant], as the catalog's target ids are spelled.
_TARGET_ID = re.compile(r"[a-z0-9][a-z0-9._-]*:[a-z0-9][a-z0-9._-]*:[a-z0-9]+(?:/[a-z0-9._-]+)+")

# A manifest digest pins the exact image bytes the link means.
_DIGEST = re.compile(r"sha256:[0-9a-fA-F]{64}")

# A cell in a link is a registry reference and nothing else: host/path:tag or
# host/path@sha256:... (the form the website checks with OCI_REF_RE in
# write-medium.js). A folder on this computer, an option of the engine and a
# path with ".." do not have this form.
_CELL_REF = re.compile(
    r"[a-z0-9.-]*[a-z0-9][a-z0-9.-]*"
    r"(?::[0-9]{1,5})?"
    r"(?:/[a-z0-9]+(?:[._-][a-z0-9]+)*)+"
    r"(?::[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}|@sha256:[0-9a-f]{64})"
)

class LinkError(ValueError):
    """The argument is not a link or target id this app understands."""


def cell_ref(value: str) -> str:
    """A cell must be a registry reference and nothing else.

    `host/path:tag` or `host/path@sha256:...`, the form the website checks
    with OCI_REF_RE in write-medium.js. A folder on this computer, an option
    of the engine and a path with ".." do not have this form.
    """
    if len(value) > 1024 or not _CELL_REF.fullmatch(value):
        raise LinkError(f"{value!r} is not a cell reference")
    return value


def target_id(value: str) -> str:
    """The `--target` value, checked for the shape of a catalog target id."""
    if not _TARGET_ID.fullmatch(value):
        raise LinkError(f"{value!r} is not a catalog target id (base:desktop:os/arch)")
    return value


def target_from_uri(uri: str) -> str:
    """The target id of a `bluefin-media-writer://build?target=ID` link."""
    parts = urlsplit(uri)
    if parts.scheme.lower() != SCHEME:
        raise LinkError(f"{uri!r} is not a {SCHEME}:// link")
    if parts.netloc.lower() != ACTION or parts.path not in ("", "/"):
        raise LinkError(f"{uri!r}: unknown action (expected {SCHEME}://{ACTION}?target=ID)")
    values = parse_qs(parts.query).get("target", [])
    if len(values) != 1:
        raise LinkError(f"{uri!r}: needs exactly one target=ID")
    return target_id(values[0])


def cell_and_digest(uri: str) -> tuple[str, str]:
    """The optional `cell` and `digest` of a build link ("" when absent).

    A cell names the prepared installer image to fetch instead of building.
    A digest pins its manifest; the fetch fails if it differs.
    """
    query = parse_qs(urlsplit(uri).query)
    cells = query.get("cell", [])
    digests = query.get("digest", [])
    if len(cells) > 1 or len(digests) > 1:
        raise LinkError(f"{uri!r}: at most one cell= and one digest=")
    cell = cells[0] if cells else ""
    digest = digests[0] if digests else ""
    if cell:
        cell_ref(cell)
    if digest and not _DIGEST.fullmatch(digest):
        raise LinkError(f"{digest!r} is not a manifest digest (sha256:...)")
    if digest and not cell:
        raise LinkError(f"{uri!r}: digest= needs cell=")
    return cell, digest


def cell_in_namespace(cell: str, image: str) -> bool:
    """Is the cell in the registry and organization of the image?

    A link or a downloaded request is not a source of trust. A link may name
    a prepared image only under the registry and organization of the target's
    own image in the catalog (`ghcr.io/tuna-os/` for a
    `ghcr.io/tuna-os/yellowfin:gnome` target); a request names its image, and
    its cell must sit under that image's registry and organization. Without
    this, a page or a file could put its own image behind the name of a
    catalog system.
    """
    parts = image.split("/")
    if len(parts) < 3 or not all(parts[:2]):
        return False
    return cell.startswith(f"{parts[0]}/{parts[1]}/")
