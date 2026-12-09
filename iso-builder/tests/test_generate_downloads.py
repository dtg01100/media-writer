"""scripts/generate-downloads.py: which published files the one-click page may link."""
import importlib.util
from pathlib import Path

ROOT = Path(__file__).parents[1]
spec = importlib.util.spec_from_file_location("generate_downloads", ROOT / "scripts/generate-downloads.py")
gen = importlib.util.module_from_spec(spec)
spec.loader.exec_module(gen)


def test_no_prebuilt_iso_is_ever_linked(tmp_path, monkeypatch):
    # R2 holds no ISOs: a link would be a 404 on the main button.
    out = tmp_path / "downloads.json"
    monkeypatch.setattr(gen, "fetch_json", lambda url, token=None: [])
    monkeypatch.setattr(gen.sys, "argv", ["generate-downloads.py", "--out", str(out)])
    assert gen.main() == 0
    doc = gen.json.loads(out.read_text())
    assert doc["schemaVersion"] == 1 and doc["prebuilt"] == {}


def release(tag, assets, draft=False, prerelease=False, repo="media-writer"):
    return {"tag_name": tag, "draft": draft, "prerelease": prerelease, "assets": [
        {"name": name, "size": 1, "state": "uploaded",
         "browser_download_url": f"https://github.com/{'tuna-os' if repo == 'iso-builder' else 'projectbluefin'}/{repo}/releases/download/{tag}/{name}"}
        for name in assets]}


def run_main(tmp_path, monkeypatch, lists):
    out = tmp_path / "downloads.json"
    monkeypatch.setattr(gen, "fetch_json", lambda url, token=None: lists[url])
    monkeypatch.setattr(gen.sys, "argv", ["generate-downloads.py", "--out", str(out)])
    assert gen.main() == 0
    return gen.json.loads(out.read_text())


def test_legacy_iso_builder_release_is_used_until_the_monorepo_publishes(tmp_path, monkeypatch):
    (new_url, _), (old_url, _) = gen.RELEASE_SOURCES
    old = [release("media-writer-v0.2.0", ["Bluefin-Media-Writer-macOS.dmg"], repo="iso-builder")]
    doc = run_main(tmp_path, monkeypatch, {new_url: [], old_url: old})
    assert doc["mediaWriter"]["version"] == "0.2.0" and doc["sources"]["mediaWriter"] == old_url
    assert doc["mediaWriter"]["assets"]["macos"]["url"].startswith("https://github.com/tuna-os/iso-builder/")
    new = [release("media-writer-v0.3.0", ["Bluefin-Media-Writer-macOS.dmg"])]
    doc = run_main(tmp_path, monkeypatch, {new_url: new, old_url: old})
    assert doc["mediaWriter"]["version"] == "0.3.0" and doc["sources"]["mediaWriter"] == new_url


def test_an_asset_must_be_hosted_by_the_release_list_it_came_from():
    (_, new_host), (_, old_host) = gen.RELEASE_SOURCES
    old = [release("media-writer-v0.2.0", ["Bluefin-Media-Writer-macOS.dmg"], repo="iso-builder")]
    assert gen.media_writer_from_releases(old, host=new_host) is None
    assert gen.media_writer_from_releases(old, host=old_host)["version"] == "0.2.0"


def test_media_writer_uses_newest_published_release_with_known_assets():
    releases = [
        release("media-writer-v2.0.0", ["Bluefin-Media-Writer-macOS.dmg"], draft=True),
        release("media-writer-v1.9.0-rc1", ["Bluefin-Media-Writer-macOS.dmg"], prerelease=True),
        release("native-v5", ["Bluefin-Media-Writer-macOS.dmg"]),
        release("media-writer-v1.2.0", ["Bluefin-Media-Writer-Windows-x64.msi", "Bluefin-Media-Writer-Linux-x86_64.flatpak", "notes.txt"]),
        release("media-writer-v1.1.0", ["Bluefin-Media-Writer-macOS.dmg"]),
    ]
    writer = gen.media_writer_from_releases(releases)
    assert writer["version"] == "1.2.0"
    assert sorted(writer["assets"]) == ["linux-x86_64", "windows-x64"]


def test_no_media_writer_release_means_no_app_route():
    assert gen.media_writer_from_releases([release("v1", ["x.zip"])]) is None


def test_assets_hosted_outside_the_media_writer_repository_are_not_linked():
    rel = release("media-writer-v1.0.0", ["Bluefin-Media-Writer-macOS.dmg"])
    rel["assets"][0]["browser_download_url"] = rel["assets"][0]["browser_download_url"].replace(
        "projectbluefin/media-writer", "tuna-os/iso-builder")
    assert gen.media_writer_from_releases([rel]) is None


def test_the_release_checksum_file_is_passed_through_for_the_hint():
    rel = release("media-writer-v1.0.0", ["Bluefin-Media-Writer-Windows-x64.msi", "SHA256SUMS"])
    writer = gen.media_writer_from_releases([rel])
    assert writer["sha256sums"] == ("https://github.com/projectbluefin/media-writer/"
                                    "releases/download/media-writer-v1.0.0/SHA256SUMS")
    without = gen.media_writer_from_releases(
        [release("media-writer-v1.0.0", ["Bluefin-Media-Writer-Windows-x64.msi"])])
    assert without["sha256sums"] is None


def test_only_trusted_signing_hides_the_first_launch_hint():
    rel = release("media-writer-v1.0.0", ["Bluefin-Media-Writer-macOS.dmg", "Bluefin-Media-Writer-Windows-x64.msi",
                                          "Bluefin-Media-Writer-Linux-x86_64.flatpak", "signing.json"])
    signing = {"schemaVersion": 1, "macos": "developer-id-notarized", "windows-x64": "unsigned", "linux-x86_64": "unsigned"}
    writer = gen.media_writer_from_releases([rel], fetch=lambda url: signing)
    assert {k: v["signed"] for k, v in writer["assets"].items()} == {"macos": True, "windows-x64": False, "linux-x86_64": False}

    def broken(url):
        raise OSError("404")
    for fetch in (broken, lambda url: {"macos": "adhoc"}):
        writer = gen.media_writer_from_releases([rel], fetch=fetch)
        assert not any(v["signed"] for v in writer["assets"].values())

    unsigned_release = release("media-writer-v1.0.0", ["Bluefin-Media-Writer-macOS.dmg"])
    assert gen.media_writer_from_releases([unsigned_release], fetch=broken)["assets"]["macos"]["signed"] is False
