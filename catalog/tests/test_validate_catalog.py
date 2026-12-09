"""Each test breaks one safety rule in a known-good catalog and expects a failure.

A validator that never fails proves nothing, so the first test pins the real
catalog as valid and every other test mutates a copy of it.
"""
import copy
import importlib.util
import json
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location("validate_catalog", ROOT / "scripts" / "validate-catalog.py")
vc = importlib.util.module_from_spec(spec)
spec.loader.exec_module(vc)

SCHEMA = json.loads((ROOT / "schema" / "catalog.schema.json").read_text())
CATALOG = json.loads((ROOT / "catalog.json").read_text())


def entry(doc, eid):
    return next(e for e in doc["entries"] if e["id"] == eid)


@pytest.fixture
def doc():
    return copy.deepcopy(CATALOG)


def errors(doc):
    return vc.validate(doc, SCHEMA)


def test_shipped_catalog_is_valid():
    assert errors(copy.deepcopy(CATALOG)) == []


def test_shipped_catalog_serves_every_platform_from_shared_entries():
    platforms = [set(e["platforms"]) for e in CATALOG["entries"]]
    assert any("windows-x86_64" in p for p in platforms)
    assert any("macos-arm64" in p for p in platforms)
    assert any("linux" in p for p in platforms)
    assert any(p == {"windows-x86_64", "macos-arm64", "linux"} for p in platforms)


def test_green_windows_entry_without_evidence_is_rejected(doc):
    del entry(doc, "bazzite")["platforms"]["windows-x86_64"]["evidence"]
    assert any("evidence" in e for e in errors(doc))


def test_verified_macos_entry_without_evidence_is_rejected(doc):
    del entry(doc, "grouper-gnome")["platforms"]["macos-arm64"]["evidence"]
    assert any("evidence" in e for e in errors(doc))


def test_verified_macos_entry_needs_a_pass_rate(doc):
    del entry(doc, "grouper-gnome")["platforms"]["macos-arm64"]["evidence"]["passRate"]
    assert any("passRate" in e for e in errors(doc))


@pytest.mark.parametrize("rate", ["36/37", "0/0", "37/36"])
def test_partial_pass_rate_is_not_a_clean_pass(doc, rate):
    entry(doc, "grouper-gnome")["platforms"]["macos-arm64"]["evidence"]["passRate"] = rate
    assert any("not a clean pass" in e for e in errors(doc))


def test_flipping_verified_alone_is_rejected(doc):
    # The #70 failure: an unverified entry flipped to true with nothing else changed.
    mac = entry(doc, "bonito-gnome")["platforms"]["macos-arm64"]
    mac["verified"] = False
    del mac["evidence"]
    assert errors(doc) == []  # unverified without evidence is legal...
    mac["verified"] = True
    assert errors(doc) != []  # ...flipping it alone is not


def test_untrusted_cosign_signer_is_rejected(doc):
    entry(doc, "grouper-gnome")["platforms"]["macos-arm64"]["cosign"]["identity"] = "https://example.com/other@refs/heads/main"
    assert any("trustedSigners" in e for e in errors(doc))


def test_latest_tag_is_rejected(doc):
    entry(doc, "bluefin")["platforms"]["windows-x86_64"]["imageRef"] = "ghcr.io/projectbluefin/bluefin:latest"
    assert any(":latest" in e for e in errors(doc))


def test_untagged_ref_is_rejected(doc):
    entry(doc, "bluefin")["platforms"]["windows-x86_64"]["imageRef"] = "ghcr.io/projectbluefin/bluefin"
    assert errors(doc) != []


def test_duplicate_id_is_rejected(doc):
    doc["entries"].append(copy.deepcopy(entry(doc, "bluefin")))
    assert any("duplicate id" in e for e in errors(doc))


def test_same_ref_under_two_ids_on_one_platform_is_rejected(doc):
    other = copy.deepcopy(entry(doc, "bluefin"))
    other["id"] = "bluefin-copy"
    doc["entries"].append(other)
    assert any("already offered" in e for e in errors(doc))


def test_unknown_status_is_rejected(doc):
    entry(doc, "bluefin")["platforms"]["windows-x86_64"]["status"] = "stable"
    assert errors(doc) != []


def test_entry_with_no_platform_is_rejected(doc):
    entry(doc, "bluefin")["platforms"] = {}
    assert errors(doc) != []


def test_shipped_catalog_lists_proven_entries_first():
    ranks = [vc.offer_rank(e) for e in CATALOG["entries"]]
    assert ranks == sorted(ranks)
    assert ranks[0] == 0 and ranks[-1] == 2


def test_experimental_entry_before_a_green_one_is_rejected(doc):
    dakota = entry(doc, "dakota")
    doc["entries"].remove(dakota)
    doc["entries"].insert(0, dakota)
    assert "bluefin: listed after a less proven entry (green after experimental)" in "\n".join(errors(doc))


def test_verified_macos_entry_sorts_between_green_and_experimental(doc):
    windows = entry(doc, "grouper-gnome")["platforms"]["windows-x86_64"]
    windows["status"] = "experimental"
    del windows["evidence"]
    assert "flounder-gnome-sid: listed after a less proven entry (green after verified)" in "\n".join(errors(doc))
    grouper = entry(doc, "grouper-gnome")
    doc["entries"].remove(grouper)
    doc["entries"].insert(next(i for i, e in enumerate(doc["entries"]) if vc.offer_rank(e) == 2), grouper)
    assert errors(doc) == []


def test_cli_exit_codes(tmp_path, doc):
    good = tmp_path / "good.json"
    good.write_text(json.dumps(doc))
    assert vc.main(["x", str(good)]) == 0
    entry(doc, "bluefin")["platforms"]["windows-x86_64"]["imageRef"] = "ghcr.io/a/b:latest"
    bad = tmp_path / "bad.json"
    bad.write_text(json.dumps(doc))
    assert vc.main(["x", str(bad)]) == 1
    assert vc.main(["x", str(tmp_path / "missing.json")]) == 2


# One title per system (README.md "Display names").
def test_shared_desktop_without_distinguisher_is_rejected(doc):
    del entry(doc, "bonito-gnome")["distinguisher"]
    assert any(e.startswith("bonito-gnome:") and "distinguisher" in e for e in errors(doc))


def test_two_images_with_one_distinguisher_are_rejected(doc):
    entry(doc, "grouper-gnome")["distinguisher"] = entry(doc, "bonito-gnome")["distinguisher"]
    assert any("bonito-gnome" in e and "grouper-gnome" in e for e in errors(doc))


def test_distinguisher_on_a_unique_desktop_is_rejected(doc):
    entry(doc, "ohio")["distinguisher"] = "GNOME OS"
    assert any(e.startswith("ohio:") for e in errors(doc))


def test_distinguisher_on_another_product_is_rejected(doc):
    entry(doc, "bluefin")["distinguisher"] = "Fedora"
    assert any(e.startswith("bluefin:") for e in errors(doc))


def test_code_name_in_distinguisher_is_rejected(doc):
    entry(doc, "bonito-gnome")["distinguisher"] = "Bonito"
    assert any(e.startswith("bonito-gnome:") for e in errors(doc))


def test_shipped_titles_are_unique():
    titles = [(e.get("desktopName") or e["name"], e.get("distinguisher")) if vc.is_tunaos(e) else e["name"]
              for e in CATALOG["entries"]]
    assert len(titles) == len(set(titles))
