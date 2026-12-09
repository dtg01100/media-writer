#!/usr/bin/env python3
"""Tests for scripts/sync-catalog.py: the `verified` gate must hold on the generated path.

Each case breaks one gate in a copy of the shared catalog and expects a
refusal. The first case pins the shipped files as in sync, so a green run is
not a validator that never fails.

  python3 scripts/test_sync_catalog.py
"""
import copy
import importlib.util
import json
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("sync_catalog", HERE / "sync-catalog.py")
sc = importlib.util.module_from_spec(spec)
spec.loader.exec_module(sc)

CORE = json.loads(sc.CORE.read_text())


def mac(doc, entry_id):
    return next(e for e in doc["entries"] if e["id"] == entry_id)["platforms"]["macos-arm64"]


class SyncCatalog(unittest.TestCase):
    def setUp(self):
        self.doc = copy.deepcopy(CORE)

    def test_shipped_outputs_are_in_sync(self):
        self.assertEqual(sc.main(["sync-catalog.py", "--check"]), 0)

    def test_other_platform_entries_are_not_offered_on_macos(self):
        catalog, _ = sc.project(self.doc)
        refs = {e["imgref"] for e in catalog["entries"]}
        self.assertNotIn("ghcr.io/projectbluefin/bluefin:stable", refs)
        self.assertNotIn("ghcr.io/tuna-os/bonito:gnome", refs)

    def test_entries_carry_the_shared_id(self):
        # Managed preferences (AllowedImages, DefaultImage) name images by this ID.
        catalog, _ = sc.project(self.doc)
        self.assertEqual([e["id"] for e in catalog["entries"]], ["bonito-gnome", "grouper-gnome"])

    def test_macos_description_overrides_the_entry_description(self):
        catalog, _ = sc.project(self.doc)
        bonito = next(e for e in catalog["entries"] if e["variant"] == "bonito")
        self.assertEqual(bonito["description"], mac(self.doc, "bonito-gnome")["description"])
        self.assertNotEqual(bonito["description"], next(e for e in self.doc["entries"] if e["id"] == "bonito-gnome")["description"])

    def test_entries_carry_the_display_name_fields(self):
        # The app titles an entry "Bluefin GNOME (Fedora base)" over "Based on Fedora 44".
        catalog, _ = sc.project(self.doc)
        bonito = next(e for e in catalog["entries"] if e["variant"] == "bonito")
        self.assertEqual((bonito["name"], bonito["desktopName"], bonito["base"], bonito["distinguisher"]),
                         ("Bonito", "GNOME", "Fedora 44", "Fedora"))

    def test_verified_without_evidence_is_refused(self):
        del mac(self.doc, "grouper-gnome")["evidence"]
        with self.assertRaisesRegex(sc.CatalogError, "clean N/N"):
            sc.project(self.doc)

    def test_partial_pass_is_refused(self):
        for rate in ("36/37", "0/0", "37/36"):
            with self.subTest(rate=rate):
                doc = copy.deepcopy(CORE)
                mac(doc, "grouper-gnome")["evidence"]["passRate"] = rate
                with self.assertRaisesRegex(sc.CatalogError, "clean N/N"):
                    sc.project(doc)

    def test_unverified_entry_is_emitted_unverified_with_no_record(self):
        m = mac(self.doc, "grouper-gnome")
        m["verified"] = False
        del m["evidence"]
        catalog, records = sc.project(self.doc)
        grouper = next(e for e in catalog["entries"] if e["variant"] == "grouper")
        self.assertIs(grouper["verified"], False)
        self.assertEqual([r["variant"] for r in records["records"]], ["bonito"])

    def test_untrusted_cosign_signer_is_refused(self):
        mac(self.doc, "grouper-gnome")["cosign"]["identity"] = "https://example.com/other@refs/heads/main"
        with self.assertRaisesRegex(sc.CatalogError, "not a trusted signer"):
            sc.project(self.doc)

    def test_shared_signers_must_equal_the_shipped_bootstrap_list(self):
        shipped = json.loads(sc.SIGNERS.read_text())
        sc.check_signers(self.doc, shipped)
        self.doc["trustedSigners"].append({"identity": "https://example.com/x", "issuer": "https://example.com"})
        with self.assertRaisesRegex(sc.CatalogError, "differ"):
            sc.check_signers(self.doc, shipped)


if __name__ == "__main__":
    unittest.main()
