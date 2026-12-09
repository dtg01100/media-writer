import pytest

from tunaos_media_writer import protocol, strings
from tunaos_media_writer.catalog import Catalog
from tunaos_media_writer.flow import (
    BUILD_PHASE_ORDER,
    DriveDestination,
    FileDestination,
    Flow,
    InvalidTransition,
    Notice,
    Part,
    Source,
    Stage,
    Step,
    error_text,
    stage_for_phase,
)

DRIVE = protocol.Drive("usb-1", "/dev/sdb", "Stick", 16_000_000_000, "usb", True)
SOURCE = Source(label="GNOME on Kitten", save_name="tunaos-yellowfin-gnome.iso", target_id="yellowfin:gnome:linux/amd64")


def at_destination():
    flow = Flow()
    flow.catalog_loaded(Catalog([], [], []))
    flow.choose(SOURCE)
    return flow


def progress(phase, current=1, total=2):
    return protocol.Progress(phase, current, total)


def test_happy_path_to_usb():
    flow = Flow()
    seen = []
    flow.connect(lambda f: seen.append((f.step, f.stage)))
    flow.catalog_loaded(Catalog([], [], []))
    flow.choose(SOURCE)
    flow.start(DriveDestination(DRIVE, "Stick"))
    assert (flow.step, flow.stage) == (Step.PROGRESS, Stage.PREPARING)
    flow.on_progress(progress("download"))
    assert flow.stage is Stage.DOWNLOADING and flow.fraction == 0.5
    flow.on_progress(progress("erofs", 1, 0))
    assert flow.stage is Stage.BUILDING and flow.fraction is None
    flow.build_done(protocol.Done(path="/c/x.iso"))
    assert (flow.step, flow.stage) == (Step.PROGRESS, Stage.WAITING_PERMISSION)
    flow.write_started()
    flow.on_progress(progress("write", 3, 4))
    assert flow.stage is Stage.WRITING and flow.fraction == 0.75
    flow.on_progress(progress("verify"))
    assert flow.stage is Stage.VERIFYING
    flow.write_done(protocol.Done(device="/dev/sdb", verified=True))
    assert flow.step is Step.DONE and flow.result.verified
    assert seen[0] == (Step.CHOOSE, Stage.PREPARING) and seen[-1][0] is Step.DONE
    flow.start_over()
    assert flow.step is Step.CHOOSE and flow.source is None


def test_save_iso_only_finishes_after_build():
    flow = at_destination()
    flow.start(FileDestination("/home/u/Downloads/x.iso"))
    flow.build_done(protocol.Done(path="/home/u/Downloads/x.iso"))
    assert flow.step is Step.DONE and not flow.writes_drive


def test_back_from_destination():
    flow = at_destination()
    flow.back()
    assert flow.step is Step.CHOOSE and flow.source is SOURCE


def test_cancel_returns_to_destination_with_notice_and_ignores_late_events():
    flow = at_destination()
    flow.start(DriveDestination(DRIVE, "Stick"))
    flow.cancel()
    flow.on_progress(progress("download"))
    flow.build_done(protocol.Done(path="/x"))
    assert flow.stage is Stage.CANCELLING
    flow.fail("cancelled", "")
    assert flow.step is Step.DESTINATION and flow.destination is None
    assert flow.take_notice() is Notice.CANCELLED
    assert flow.take_notice() is None


def test_error_and_retry_targets():
    flow = Flow()
    flow.fail("network", "offline")
    assert flow.step is Step.ERROR and flow.error == protocol.Error("network", "offline")
    flow.retry()
    assert flow.step is Step.LOADING

    flow = at_destination()
    flow.start(DriveDestination(DRIVE, "Stick"))
    flow.fail("verify-mismatch", "mismatch")
    flow.retry()
    assert flow.step is Step.DESTINATION and flow.source is SOURCE and flow.error is None


@pytest.mark.parametrize(
    "action",
    [
        lambda f: f.choose(SOURCE),
        lambda f: f.back(),
        lambda f: f.start(FileDestination("/x")),
        lambda f: f.on_progress(progress("download")),
        lambda f: f.cancel(),
        lambda f: f.retry(),
        lambda f: f.start_over(),
    ],
)
def test_invalid_transitions_while_loading(action):
    with pytest.raises(InvalidTransition):
        action(Flow())


def test_stage_for_phase():
    assert stage_for_phase("download") is Stage.DOWNLOADING
    for phase in ("unpack", "overlay", "erofs", "esp", "iso", "something-new"):
        assert stage_for_phase(phase) is Stage.BUILDING
    assert stage_for_phase("write") is Stage.WRITING
    assert stage_for_phase("verify") is Stage.VERIFYING


def test_source_from_target_and_request(tmp_path):
    catalog = Catalog.from_event(
        {
            "desktops": [{"id": "gnome", "label": "GNOME"}],
            "bases": [{"id": "yellowfin", "label": "AlmaLinux Kitten 10"}],
            "targets": [{"id": "t", "base": "yellowfin", "desktop": "gnome", "platform": "linux/amd64"}],
        }
    )
    source = Source.from_target(catalog, catalog.targets[0])
    assert source.label == "Bluefin GNOME · based on AlmaLinux Kitten 10"
    assert source.build_args() == ["--target", "t"]
    assert source.save_name == "tunaos-yellowfin-gnome.iso"

    path = str(tmp_path / "build-request.json")
    request = Source.from_request(
        path, {"schemaVersion": 1, "image": "ghcr.io/tuna-os/yellowfin:gnome",
               "options": {"label": "My Bluefin", "outputFilename": "../evil/my.iso"}}
    )
    assert request.build_args() == ["--request", path]
    assert (request.label, request.save_name) == ("My Bluefin", "my.iso")
    plain = Source.from_request(path, {"schemaVersion": 1, "image": "x"})
    assert (plain.label, plain.save_name) == ("build-request.json", "build-request.iso")
    for bad in ({}, [], {"schemaVersion": 2, "image": "x"}, {"schemaVersion": 1, "image": ""}):
        with pytest.raises(ValueError):
            Source.from_request(path, bad)


def test_open_target_before_catalog_waits_then_selects(catalog_event):
    flow = Flow()
    flow.open_target("yellowfin:kde:linux/amd64")
    assert flow.step is Step.LOADING and flow.source is None
    flow.catalog_loaded(Catalog.from_event(catalog_event))
    assert flow.step is Step.DESTINATION and flow.pending_target is None
    assert flow.source.build_args() == ["--target", "yellowfin:kde:linux/amd64"]
    assert flow.destination is None  # waits for the user; nothing started
    flow.back()
    assert flow.step is Step.CHOOSE


def test_open_target_any_catalog_target(catalog_event):
    flow = Flow()
    flow.catalog_loaded(Catalog.from_event(catalog_event))
    flow.open_target("albacore:gnome-hwe:linux/amd64/v2")
    assert flow.step is Step.DESTINATION and flow.source.target_id == "albacore:gnome-hwe:linux/amd64/v2"


def test_open_unknown_target_selects_nothing(catalog_event):
    flow = Flow()
    flow.catalog_loaded(Catalog.from_event(catalog_event))
    flow.open_target("yellowfin:nope:linux/amd64")
    assert flow.step is Step.CHOOSE and flow.source is None
    assert flow.take_notice() is Notice.LINK_UNKNOWN_TARGET


def test_link_rejected_is_a_notice():
    flow = at_destination()
    flow.link_rejected()
    assert flow.step is Step.DESTINATION and flow.source is SOURCE
    assert flow.take_notice() is Notice.LINK_INVALID


def test_open_target_replaces_choice_but_never_interrupts_a_job(catalog_event):
    flow = Flow()
    flow.catalog_loaded(Catalog.from_event(catalog_event))
    flow.open_target("yellowfin:kde:linux/amd64")
    flow.open_target("yellowfin:gnome:linux/amd64")
    assert flow.source.target_id == "yellowfin:gnome:linux/amd64"
    flow.start(FileDestination("/x.iso"))
    flow.open_target("yellowfin:kde:linux/amd64")
    assert flow.step is Step.PROGRESS and flow.source.target_id == "yellowfin:gnome:linux/amd64"
    assert flow.take_notice() is Notice.LINK_BUSY
    flow.build_done(protocol.Done(path="/x.iso"))
    flow.open_target("yellowfin:kde:linux/amd64")  # from Done: straight to the new system
    assert flow.step is Step.DESTINATION and flow.result is None
    assert flow.source.target_id == "yellowfin:kde:linux/amd64"


CELL = "ghcr.io/tuna-os/example-installer:stable"
DIGEST = "sha256:" + "5d" * 32


def test_source_cell_key_and_args():
    plain = Source(label="L", save_name="x.iso", target_id="t")
    assert plain.build_args() == ["--target", "t"]
    cell = Source(label="L", save_name="x.iso", target_id="t", cell=CELL, digest=DIGEST)
    assert cell.build_args() == ["--cell", CELL]
    assert cell.key != plain.key


def test_source_from_request_with_cell(tmp_path):
    path = str(tmp_path / "build-request.json")
    image = "ghcr.io/tuna-os/yellowfin:gnome"
    source = Source.from_request(path, {"schemaVersion": 1, "image": image, "cell": CELL, "digest": DIGEST})
    assert (source.cell, source.digest) == (CELL, DIGEST)
    assert source.build_args() == ["--cell", CELL]
    pinned = "ghcr.io/tuna-os/example-installer@sha256:" + "5d" * 32
    assert Source.from_request(path, {"schemaVersion": 1, "image": image, "cell": pinned}).cell == pinned
    old = Source.from_request(path, {"schemaVersion": 1, "image": "x"})
    assert (old.cell, old.digest, old.build_args()) == ("", "", ["--request", path])
    with pytest.raises(ValueError):
        Source.from_request(path, {"schemaVersion": 1, "image": image, "cell": CELL, "digest": "sha256:xyz"})


@pytest.mark.parametrize("cell", [
    "/tmp/fake-cell",
    "--force-overwrite",
    "../installer:latest",
    "registry.example.net/someone/else:latest",
    "ghcr.io/someone/else:latest",
    "ghcr.io/tuna-os-evil/example-installer:stable",
    "ghcr.io/tuna-os/example-installer",
])
def test_source_from_request_refuses_cell_outside_the_image_namespace(tmp_path, cell):
    path = str(tmp_path / "build-request.json")
    with pytest.raises(ValueError):
        Source.from_request(path, {"schemaVersion": 1, "image": "ghcr.io/tuna-os/yellowfin:gnome", "cell": cell})


def test_source_from_request_cell_needs_a_qualified_image(tmp_path):
    path = str(tmp_path / "build-request.json")
    with pytest.raises(ValueError):
        Source.from_request(path, {"schemaVersion": 1, "image": "yellowfin:gnome", "cell": CELL})


def test_open_target_with_cell_and_digest(catalog_event):
    flow = Flow()
    flow.catalog_loaded(Catalog.from_event(catalog_event))
    flow.open_target("yellowfin:gnome:linux/amd64", CELL, DIGEST)
    assert flow.step is Step.DESTINATION
    assert flow.source is not None and (flow.source.cell, flow.source.digest) == (CELL, DIGEST)


@pytest.mark.parametrize("cell", [
    "registry.example.net/someone/else:latest",
    "ghcr.io/someone/else:latest",
    "ghcr.io/tuna-os-evil/example-installer:stable",
])
def test_open_target_refuses_cell_outside_the_catalog_namespace(catalog_event, cell):
    flow = Flow()
    flow.catalog_loaded(Catalog.from_event(catalog_event))
    flow.open_target("yellowfin:gnome:linux/amd64", cell, DIGEST)
    assert flow.source is None and flow.step is Step.CHOOSE
    assert flow.take_notice() is Notice.LINK_INVALID


def test_source_cell_text_names_the_image():
    assert Source(label="L", save_name="x", target_id="t", cell=CELL).cell_text == CELL
    text = Source(label="L", save_name="x", target_id="t", cell=CELL, digest=DIGEST).cell_text
    assert CELL in text and DIGEST in text


def test_open_target_cell_waits_for_catalog(catalog_event):
    flow = Flow()
    flow.open_target("yellowfin:gnome:linux/amd64", CELL, DIGEST)
    assert flow.pending_target == ("yellowfin:gnome:linux/amd64", CELL, DIGEST)
    flow.catalog_loaded(Catalog.from_event(catalog_event))
    assert flow.source is not None and flow.source.cell == CELL


class Clock:
    def __init__(self):
        self.now = 100.0

    def __call__(self):
        return self.now


def test_stage_list_marks_the_running_stage():
    flow = at_destination()
    flow.start(DriveDestination(DRIVE, "Stick"))
    assert flow.parts == [Part.DOWNLOAD, Part.BUILD, Part.WRITE, Part.CHECK] and flow.part is Part.DOWNLOAD
    flow.on_progress(progress("unpack"))
    assert flow.part is Part.BUILD
    flow.build_done(protocol.Done(path="/x.iso"))
    assert flow.part is Part.WRITE  # waiting for permission to write
    flow.on_progress(progress("verify"))
    flow.cancel()
    assert flow.part is Part.CHECK  # kept while cancelling

    saving = at_destination()
    saving.start(FileDestination("/x.iso"))
    assert saving.parts == [Part.DOWNLOAD, Part.BUILD]

    cell = Flow()
    cell.catalog_loaded(Catalog([], [], []))
    cell.choose(Source(label="L", save_name="x.img", target_id="t", cell="ghcr.io/x:y"))
    cell.start(DriveDestination(DRIVE, "Stick"))
    assert cell.parts == [Part.DOWNLOAD, Part.WRITE, Part.CHECK]
    cell.on_progress(progress("iso"))
    assert cell.part is Part.DOWNLOAD  # fetching a prepared image builds nothing


def test_build_names_its_phase_and_never_sits_at_100_percent():
    flow = at_destination()
    flow.start(FileDestination("/x.iso"))
    flow.on_progress(progress("download", 99, 100))
    assert flow.fraction == 0.99 and flow.build_step is None
    flow.on_progress(progress("download", 100, 100))
    assert flow.fraction is None  # done downloading, still working: pulse
    flow.on_progress(progress("erofs", 0, 0))
    assert flow.stage is Stage.BUILDING and flow.fraction is None
    assert flow.build_step == (3, len(BUILD_PHASE_ORDER), "erofs")
    flow.on_progress(progress("iso", 4, 4))
    assert flow.fraction is None and flow.build_step == (5, 5, "iso")


def test_download_time_left():
    clock = Clock()
    flow = Flow(clock)
    flow.catalog_loaded(Catalog([], [], []))
    flow.choose(SOURCE)
    flow.start(FileDestination("/x.iso"))
    flow.on_progress(protocol.Progress("download", 100, 1100, "bytes"))
    assert flow.seconds_left is None
    clock.now += 2
    flow.on_progress(protocol.Progress("download", 300, 1100, "bytes"))
    assert flow.seconds_left is None  # too early to tell
    clock.now += 3
    flow.on_progress(protocol.Progress("download", 600, 1100, "bytes"))
    assert flow.seconds_left == pytest.approx(5.0)  # 500 bytes in 5 s, 500 to go
    flow.on_progress(progress("unpack"))
    assert flow.seconds_left is None


def test_error_text_names_the_space_and_the_next_step():
    storage = protocol.Error("storage", "raw", required_bytes=25_100_000_000, available_bytes=14_900_000_000,
                             path="/c")
    amounts = strings.ERROR_STORAGE_AMOUNTS.format(required=26, available=14)
    assert error_text(storage) == (strings.ERROR_TITLE["storage"], f"{amounts} {strings.ERROR_STORAGE_NEXT}")
    assert error_text(protocol.Error("storage", "Out of space.")) == (strings.ERROR_TITLE["storage"], "Out of space.")
    title, body = error_text(protocol.Error("image-mismatch", "The installer is out of date."))
    assert title == strings.ERROR_TITLE["image-mismatch"]
    assert body == f"The installer is out of date. {strings.ERROR_IMAGE_MISMATCH_NEXT}"
    assert error_text(protocol.Error("new-kind", "m")) == (strings.ERROR_TITLE_FALLBACK, "m")
    assert error_text(None) == (strings.ERROR_TITLE_FALLBACK, "")


def test_fail_with_keeps_the_whole_event_and_choose_another():
    flow = at_destination()
    flow.start(DriveDestination(DRIVE, "Stick"))
    error = protocol.Error("storage", "m", 2, 1, "/c")
    flow.fail_with(error)
    assert flow.step is Step.ERROR and flow.error is error
    flow.choose_another()
    assert flow.step is Step.CHOOSE and flow.error is None and flow.destination is None
