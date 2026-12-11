"""Unit tests for scripts/generate-catalog-snapshot.py and catalog/dakota.toml."""

from __future__ import annotations

import hashlib
import importlib.util
import json
import subprocess
import sys
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parent.parent
GEN_PATH = ROOT / "scripts" / "generate-catalog-snapshot.py"
VERIFY_PATH = ROOT / "scripts" / "verify-catalog.py"
DAKOTA_TOML = ROOT / "catalog" / "dakota.toml"
COMMITTED_SNAPSHOT = ROOT / "app" / "public" / "catalog-snapshot.json"


def _load(name: str, path: Path):
    spec = importlib.util.spec_from_file_location(name, path)
    assert spec and spec.loader
    mod = importlib.util.module_from_spec(spec)
    sys.modules[name] = mod
    spec.loader.exec_module(mod)
    return mod


@pytest.fixture()
def gen():
    return _load("generate_catalog_snapshot", GEN_PATH)


@pytest.fixture()
def vc():
    return _load("verify_catalog_for_gen", VERIFY_PATH)


def _sha256(data: bytes) -> str:
    return "sha256:" + hashlib.sha256(data).hexdigest()


def test_dakota_toml_lists_only_the_four_dakota_images(gen):
    cfg = gen.load_config(DAKOTA_TOML)
    dest = gen.publish_destination(cfg)
    assert dest == "ghcr.io/projectbluefin"
    records = gen.built_targets(cfg, dest)
    refs = sorted(f"{r['publication']['repository']}:{r['publication']['tag']}" for r in records)
    assert refs == [
        "ghcr.io/projectbluefin/dakota-gaming:stable",
        "ghcr.io/projectbluefin/dakota-nvidia-gaming:stable",
        "ghcr.io/projectbluefin/dakota-nvidia:stable",
        "ghcr.io/projectbluefin/dakota:stable",
    ]
    assert all(r["target"]["platform"] == "linux/amd64" for r in records)


def test_offline_regeneration_reproduces_committed_snapshot_without_network(tmp_path, vc):
    prior = json.loads(COMMITTED_SNAPSHOT.read_text(encoding="utf-8"))
    out = tmp_path / "catalog-snapshot.json"
    result = subprocess.run(
        [
            sys.executable, str(GEN_PATH),
            "--config", str(DAKOTA_TOML),
            "--offline",
            "--prior", str(COMMITTED_SNAPSHOT),
            "--producer-revision", prior["producerRevision"],
            "--output", str(out),
        ],
        capture_output=True, text=True, check=False,
    )
    assert result.returncode == 0, result.stderr
    regenerated = vc.validate_snapshot(out)
    assert regenerated == prior
    assert all(t["publication"]["ref"].startswith("ghcr.io/projectbluefin/dakota") for t in regenerated["targets"])
    assert all(t["qualification"]["status"] == "unqualified" for t in regenerated["targets"])
    assert all(t["qualification"]["reason"] == "no-qualification-receipt" for t in regenerated["targets"])


def test_resolve_handles_single_platform_manifest_and_oci_index(gen):
    cfg_bytes = json.dumps({
        "os": "linux",
        "architecture": "amd64",
        "config": {"Labels": {"containers.bootc": "1"}},
    }).encode()
    cfg_digest = _sha256(cfg_bytes)
    manifest_bytes = json.dumps({
        "mediaType": "application/vnd.oci.image.manifest.v1+json",
        "config": {"digest": cfg_digest, "size": len(cfg_bytes)},
        "layers": [{"digest": "sha256:" + "a" * 64, "size": 100}, {"digest": "sha256:" + "b" * 64, "size": 250}],
    }).encode()
    manifest_digest = _sha256(manifest_bytes)
    index_bytes = json.dumps({
        "mediaType": "application/vnd.oci.image.index.v1+json",
        "manifests": [
            {"digest": manifest_digest, "platform": {"os": "linux", "architecture": "amd64"}},
        ],
    }).encode()
    index_digest = _sha256(index_bytes)

    blobs = {cfg_digest: cfg_bytes}
    manifests = {manifest_digest: manifest_bytes}

    def fake_fetch(repo: str, ref: str, is_blob: bool) -> bytes | None:
        return blobs.get(ref) if is_blob else manifests.get(ref)

    single = gen.resolve(fake_fetch, "ghcr.io/projectbluefin/dakota", manifest_bytes, "linux/amd64")
    assert single == {
        "indexDigest": None,
        "platformManifestDigest": manifest_digest,
        "configDigest": cfg_digest,
        "layerCount": 2,
        "compressedSize": 350,
        "bootc": True,
    }
    assert gen.resolve(fake_fetch, "ghcr.io/projectbluefin/dakota", manifest_bytes, "linux/arm64") is None

    indexed = gen.resolve(fake_fetch, "ghcr.io/projectbluefin/dakota", index_bytes, "linux/amd64")
    assert indexed == {
        "indexDigest": index_digest,
        "platformManifestDigest": manifest_digest,
        "configDigest": cfg_digest,
        "layerCount": 2,
        "compressedSize": 350,
        "bootc": True,
    }
    assert gen.resolve(fake_fetch, "ghcr.io/projectbluefin/dakota", index_bytes, "linux/arm64") is None


def test_absent_target_is_marked_unavailable_and_unqualified(gen, vc, tmp_path):
    cfg = gen.load_config(DAKOTA_TOML)
    snap = gen.build_snapshot(
        cfg,
        destination="ghcr.io/projectbluefin",
        observed={},
        generated_at="2026-12-11T00:00:00Z",
        producer_revision="dakota.toml@test",
    )
    out = tmp_path / "snap.json"
    out.write_text(gen.render(snap), encoding="utf-8")
    validated = vc.validate_snapshot(out)
    assert len(validated["targets"]) == 4
    for entry in validated["targets"]:
        assert entry["availability"]["available"] is False
        assert entry["qualification"]["status"] == "unqualified"
        assert entry["qualification"]["reason"] == "missing-platform-descriptor"
