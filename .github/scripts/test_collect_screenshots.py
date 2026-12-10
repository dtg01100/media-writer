"""collect-screenshots.py: which run is picked, what is copied, what the gallery says.

    python3 -m pytest -q .github/scripts

`gh` is replaced by a fake, so no network and no token are needed.
"""
import importlib.util
import json
from pathlib import Path

import pytest

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("collect_screenshots", HERE / "collect-screenshots.py")
cs = importlib.util.module_from_spec(spec)
spec.loader.exec_module(cs)


def run(run_id, conclusion="success"):
    return {"databaseId": run_id, "headSha": "a" * 40, "createdAt": "2026-12-01T00:00:00Z",
            "event": "push", "url": f"https://github.com/o/r/actions/runs/{run_id}",
            "conclusion": conclusion}


class FakeGh:
    """Answers `gh run list`, the artifact lookup and `gh run download`."""

    def __init__(self, runs, artifacts, files=None):
        self.runs = runs
        self.artifacts = artifacts  # run id -> artifact names that are still live
        self.files = files or {}    # relative path -> bytes written by a download
        self.calls = []

    def __call__(self, *args):
        self.calls.append(args)
        if args[0] == "run" and args[1] == "list":
            return json.dumps(self.runs)
        if args[0] == "api":
            run_id = int(args[1].split("/runs/")[1].split("/")[0])
            return "\n".join(self.artifacts.get(run_id, []))
        if args[0] == "run" and args[1] == "download":
            dest = Path(args[args.index("-D") + 1])
            for rel, data in self.files.items():
                (dest / rel).parent.mkdir(parents=True, exist_ok=True)
                (dest / rel).write_bytes(data)
            return ""
        raise AssertionError(f"unexpected gh call: {args}")


def test_title_from_name_drops_the_order_prefix_and_separators():
    assert cs.title_from_name("01-main-window.png") == "Main window"
    assert cs.title_from_name("07_write_done.PNG") == "Write done"
    assert cs.title_from_name("welcome.png") == "Welcome"
    # Only a leading number with a separator is an order prefix.
    assert cs.title_from_name("4k-view.png") == "4k view"


def test_newest_run_skips_failed_runs_and_runs_without_the_artifact(monkeypatch):
    fake = FakeGh([run(5, "failure"), run(4), run(3), run(2, "cancelled")], {4: ["other"], 3: ["shots"]})
    monkeypatch.setattr(cs, "gh", fake)
    assert cs.newest_run_with_artifact("o/r", "w.yml", "shots")["databaseId"] == 3
    # A failed run is never asked about its artifacts.
    asked = [c[1] for c in fake.calls if c[0] == "api"]
    assert not any("/runs/5/" in a or "/runs/2/" in a for a in asked)


def test_newest_run_is_none_when_no_successful_run_has_the_artifact(monkeypatch):
    monkeypatch.setattr(cs, "gh", FakeGh([run(4), run(3, "failure")], {4: []}))
    assert cs.newest_run_with_artifact("o/r", "w.yml", "shots") is None


def test_captions_come_from_the_artifact_notes(tmp_path):
    (tmp_path / "capture-receipt.json").write_text(json.dumps(
        {"fixtures": [{"file": "a.png", "fixture_state": "Ready"}, {"file": "b.png"}]}))
    (tmp_path / "gallery.json").write_text(json.dumps(
        {"shots": [{"File": "c.png", "Screen": "Home", "Scene": "empty"}, {"File": "d.png"}]}))
    mac = {"id": "macos", "notes": "capture-receipt.json"}
    win = {"id": "windows", "notes": "gallery.json"}
    assert cs.captions(mac, tmp_path) == {"a.png": "Ready", "b.png": ""}
    assert cs.captions(win, tmp_path) == {"c.png": "Home (empty)", "d.png": " ()"}


def test_captions_are_empty_without_notes(tmp_path):
    assert cs.captions({"id": "linux"}, tmp_path) == {}
    # Declared but absent from the artifact: no captions, not a crash.
    assert cs.captions({"id": "macos", "notes": "capture-receipt.json"}, tmp_path) == {}
    (tmp_path / "x.json").write_text("{}")
    assert cs.captions({"id": "website", "notes": "x.json"}, tmp_path) == {}


def test_collect_copies_only_images_and_falls_back_to_the_file_name(tmp_path, monkeypatch):
    sources = [{"id": "linux", "title": "Linux", "workflow": "w.yml", "artifact": "shots"}]
    fake = FakeGh([run(9)], {9: ["shots"]}, {
        "01-welcome.png": b"png", "nested/02-done.jpg": b"jpg", "log.txt": b"text", "report.json": b"{}"})
    monkeypatch.setattr(cs, "SOURCES", sources)
    monkeypatch.setattr(cs, "gh", fake)
    manifest = cs.collect("o/r", tmp_path)
    entry = manifest["sources"][0]
    assert entry["run"]["databaseId"] == 9
    assert entry["images"] == [{"file": "01-welcome.png", "caption": "Welcome"},
                               {"file": "02-done.jpg", "caption": "Done"}]
    assert sorted(p.name for p in (tmp_path / "linux").iterdir()) == ["01-welcome.png", "02-done.jpg"]


def test_collect_records_a_source_with_no_run_and_goes_on(tmp_path, monkeypatch, capsys):
    monkeypatch.setattr(cs, "SOURCES", [{"id": "linux", "title": "Linux", "workflow": "w.yml", "artifact": "shots"}])
    monkeypatch.setattr(cs, "gh", FakeGh([], {}))
    manifest = cs.collect("o/r", tmp_path)
    assert manifest["sources"][0]["run"] is None and manifest["sources"][0]["images"] == []
    assert "linux" in capsys.readouterr().err


def test_gallery_links_each_image_and_says_when_a_source_has_none():
    manifest = {"repository": "o/r", "sources": [
        {"id": "linux", "title": "Linux app", "workflow": "linux.yml", "artifact": "shots", "run": run(9),
         "images": [{"file": "a.png", "caption": "Welcome"}]},
        {"id": "macos", "title": "macOS app", "workflow": "mac.yml", "artifact": "gui", "run": None, "images": []}]}
    text = cs.gallery(manifest)
    assert "## Linux app" in text
    assert "[run 9](https://github.com/o/r/actions/runs/9)" in text
    assert "commit `aaaaaaaaaa`" in text
    assert "| Welcome | ![Welcome](linux/a.png) |" in text
    mac = text.split("## macOS app")[1]
    assert "`mac.yml`" in mac and "`gui`" in mac and "|" not in mac


def test_main_rejects_bad_arguments_and_repository(tmp_path, monkeypatch, capsys):
    monkeypatch.setenv("GITHUB_REPOSITORY", "o/r")
    assert cs.main(["collect"]) == 2
    monkeypatch.setenv("GITHUB_REPOSITORY", "not a repo; rm -rf")
    assert cs.main(["collect", str(tmp_path / "out")]) == 2
    monkeypatch.delenv("GITHUB_REPOSITORY")
    assert cs.main(["collect", str(tmp_path / "out")]) == 2
    assert not (tmp_path / "out").exists()


@pytest.mark.parametrize("has_run, expected", [(True, 0), (False, 1)])
def test_main_exit_code_says_whether_any_image_was_collected(tmp_path, monkeypatch, has_run, expected):
    out = tmp_path / "out"
    out.mkdir()
    (out / "stale.png").write_bytes(b"old")
    monkeypatch.setenv("GITHUB_REPOSITORY", "o/r")
    monkeypatch.setattr(cs, "SOURCES", [{"id": "linux", "title": "Linux", "workflow": "w.yml", "artifact": "shots"}])
    monkeypatch.setattr(cs, "gh", FakeGh([run(9)] if has_run else [], {9: ["shots"]}, {"a.png": b"png"}))
    assert cs.main(["collect", str(out)]) == expected
    assert not (out / "stale.png").exists()  # the output folder starts empty
    assert json.loads((out / "manifest.json").read_text())["repository"] == "o/r"
    assert (out / "README.md").read_text().startswith("# Screenshots")
    assert (out / "linux" / "a.png").exists() == has_run
