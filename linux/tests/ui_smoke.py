#!/usr/bin/env python3
"""UI smoke run: walks all four steps of "Write a USB installer" against the
fake helper, then every page of "Move this computer to Bluefin" against the
fake host, and saves a PNG of the window at each one. Needs a display (CI:
xvfb-run + dbus-run-session).

    python3 tests/ui_smoke.py --out screenshots/

The app starts with `--target` (a link from projectbluefin.io) and ends with
two more launches of the app that must forward their links to this instance.

Run inside the Flatpak to test the installed code instead of the checkout:
    flatpak run --filesystem=$PWD --env=PYTHONPATH=/app/share/bluefin-media-writer \
        --command=python3 io.projectbluefin.MediaWriter tests/ui_smoke.py --out $PWD/screenshots
"""

import argparse
import os
import subprocess
import sys
import tempfile
import time
from urllib.parse import quote

HERE = os.path.dirname(os.path.abspath(__file__))
# Appended, so an installed copy on PYTHONPATH wins over the checkout.
sys.path.append(os.path.dirname(HERE))

os.environ.setdefault("GSK_RENDERER", "cairo")
os.environ["FAKE_HELPER_DELAY"] = "0.1"
os.environ["FAKE_HELPER_ISO_BYTES"] = str(8 * 1024 * 1024)
os.environ["FAKE_HELPER_DIR"] = tempfile.mkdtemp(prefix="mw-smoke-drives-")
os.environ.pop("FAKE_HELPER_FAIL", None)

import fake_host  # noqa: E402

_host_dir = tempfile.mkdtemp(prefix="mw-smoke-host-")
FAKE_HOST_INFO = fake_host.install(_host_dir)
os.environ["PATH"] = os.path.join(_host_dir, "bin") + os.pathsep + os.environ["PATH"]
for _name in ("BOOTC", "BOOTED", "PKEXEC", "SCAN", "REBASE", "REBOOT", "DELAY", "ROOT", "LOG"):
    os.environ.pop(f"FAKE_HOST_{_name}", None)

import tunaos_media_writer  # noqa: E402
from tunaos_media_writer import strings  # noqa: E402
from tunaos_media_writer.app import Application  # noqa: E402
from tunaos_media_writer.flow import Stage, Step  # noqa: E402
from tunaos_media_writer.host import Host  # noqa: E402
from tunaos_media_writer.migrate import MigrateStep, WayBack  # noqa: E402
from tunaos_media_writer.modes import Mode  # noqa: E402
from tunaos_media_writer.window import Gtk  # noqa: E402

from gi.repository import GLib, Graphene  # noqa: E402

TIMEOUT = 60
LAUNCH_TARGET = "yellowfin:gnome:linux/amd64"  # the catalog default: step 1 looks as without a link
LINK_TARGET = "yellowfin:kde:linux/amd64"


def launch_again(*args: str) -> subprocess.Popen:
    """A second `bluefin-media-writer ARGS`, as a browser opening a link does."""
    root = os.path.dirname(os.path.dirname(os.path.abspath(tunaos_media_writer.__file__)))
    env = dict(os.environ, PYTHONPATH=root)
    return subprocess.Popen([sys.executable, "-m", "tunaos_media_writer", *args], env=env)


def capture(window: Gtk.Window, path: str) -> None:
    # A frame can be mid-layout (e.g. right after a dialog is presented) and
    # snapshot to nothing; let the main loop run until it draws.
    context = GLib.MainContext.default()
    deadline = time.monotonic() + 5
    while True:
        width, height = window.get_width(), window.get_height()
        snapshot = Gtk.Snapshot()
        Gtk.WidgetPaintable.new(window).snapshot(snapshot, width, height)
        node = snapshot.to_node()
        if node is not None or time.monotonic() > deadline:
            break
        context.iteration(False)
        time.sleep(0.02)
    assert node is not None, f"window drew nothing for {path}"
    texture = window.get_native().get_renderer().render_texture(node, Graphene.Rect().init(0, 0, width, height))
    texture.save_to_png(path)
    print(f"screenshot {path} ({width}x{height})", flush=True)


def scenario(app: Application, out: str):
    win = app.window
    flow = win.flow
    shot = lambda name: capture(win, os.path.join(out, name + ".png"))  # noqa: E731
    toasts = []
    shown = []
    add_toast = win.toasts.add_toast
    win.toasts.add_toast = lambda toast: (toasts.append(toast.get_title()), shown.append(toast), add_toast(toast))

    # Started with --target: the linked system is picked; step 2 waits for the user.
    yield lambda: flow.step is Step.DESTINATION
    assert flow.source.target_id == LAUNCH_TARGET and flow.destination is None, flow.source
    shot("0-link-destination")
    flow.back()

    yield lambda: flow.step is Step.CHOOSE
    assert win.selected_desktop() == "gnome", win.selected_desktop()
    shot("1-choose")
    assert win.lookup_action("open-request") is not None  # "Open a File From projectbluefin.io…" in the menu
    # The catalog default's base is preselected; a different desktop keeps the
    # chosen base when that base offers it. Bases differ per architecture
    # (no AlmaLinux Kitten on arm64), so the expectations come from the catalog.
    catalog = flow.catalog
    selected_base = lambda: win._base_ids[win.base_row.get_selected()]  # noqa: E731
    default_base = catalog.default_base_for("gnome", win.platform)
    assert selected_base() == default_base, (selected_base(), default_base)
    kde_bases = {b.id for b in catalog.bases_for("kde", win.platform)}
    other = next((b.id for b in catalog.bases_for("gnome", win.platform) if b.id in kde_bases and b.id != default_base), None)
    if other is not None:
        win.base_row.set_selected(win._base_ids.index(other))
        win.select_desktop("kde")
        assert selected_base() == other, selected_base()
        win.select_desktop("gnome")
    win.base_row.set_selected(win._base_ids.index(default_base))
    win.continue_button.emit("clicked")

    yield lambda: flow.step is Step.DESTINATION and win.controller.drives
    subtitle = win.destination_title.get_subtitle()
    assert subtitle == f"Bluefin GNOME · based on {catalog.base(default_base).label}", subtitle
    shot("2-destination")
    win.confirm_erase(win.controller.drives[0])
    yield None
    shot("2-confirm-erase")
    dialog = win.confirm_dialog
    dialog.emit("response", "erase")
    dialog.force_close()

    yield lambda: flow.stage is Stage.DOWNLOADING and (flow.fraction or 0) > 0.3
    shot("3-progress-downloading")

    yield lambda: flow.stage is Stage.BUILDING and (flow.fraction or 0) > 0.3
    shot("3-progress-building")
    win.close()  # asks first while working
    yield None
    shot("3-quit-confirm")
    win.quit_dialog.emit("response", "keep")
    win.quit_dialog.force_close()
    assert flow.step is Step.PROGRESS
    yield lambda: flow.stage is Stage.WRITING and (flow.fraction or 0) > 0.3
    shot("3-progress-writing")
    yield lambda: flow.step is Step.DONE
    assert flow.result.verified
    shot("4-done-usb")

    # Error paths. Not enough space: the page names both amounts.
    os.environ["FAKE_HELPER_FAIL"] = "build:storage"
    flow.start_over()
    win.select_desktop("kde")
    win.continue_button.emit("clicked")
    yield lambda: flow.step is Step.DESTINATION
    iso = os.path.join(tempfile.mkdtemp(prefix="mw-smoke-out-"), "tunaos.iso")
    win.save_to(iso)
    yield lambda: flow.step is Step.ERROR
    assert flow.error.kind == "storage" and flow.error.required_bytes > 0, flow.error
    shot("5-error-storage")
    flow.retry()
    yield lambda: flow.step is Step.DESTINATION

    # The published image does not fit yet: choosing a different system
    # is the main way on.
    os.environ["FAKE_HELPER_FAIL"] = "build:image-mismatch"
    win.save_to(iso)
    yield lambda: flow.step is Step.ERROR
    assert win.choose_another_button.get_visible()
    shot("5-error-image-mismatch")
    win.choose_another_button.emit("clicked")
    yield lambda: flow.step is Step.CHOOSE

    # The build fails with a network error.
    os.environ["FAKE_HELPER_FAIL"] = "build:network"
    win.continue_button.emit("clicked")
    yield lambda: flow.step is Step.DESTINATION
    win.save_to(iso)
    yield lambda: flow.step is Step.ERROR
    assert not win.choose_another_button.get_visible()
    shot("5-error")
    win.show_details()
    yield None
    shot("5-error-details")
    win.details_dialog.force_close()

    # "Try again" then save the ISO file only.
    del os.environ["FAKE_HELPER_FAIL"]
    flow.retry()
    yield lambda: flow.step is Step.DESTINATION
    win.save_to(iso)
    yield lambda: flow.step is Step.DONE
    assert os.path.getsize(iso) == 8 * 1024 * 1024
    shot("4-done-file")

    # A second launch with a link forwards it to this instance (GApplication
    # uniqueness) and exits; this window shows the linked system on step 2.
    second = launch_again(f"bluefin-media-writer://build?target={quote(LINK_TARGET, safe='')}")
    yield lambda: second.poll() is not None and flow.step is Step.DESTINATION
    assert second.returncode == 0, second.returncode
    assert flow.source.target_id == LINK_TARGET and flow.destination is None, flow.source
    if win.platform == "linux/amd64":  # step 1 offers it, so it is selected there too
        assert win.selected_desktop() == "kde", win.selected_desktop()
    shot("6-link-forwarded")

    # Unknown target and a malformed link: a visible notice, nothing selected.
    second = launch_again("--target", "yellowfin:no-such-desktop:linux/amd64")
    yield lambda: second.poll() is not None and strings.LINK_UNKNOWN_TARGET in toasts
    third = launch_again("https://projectbluefin.io/?image=yellowfin")
    yield lambda: third.poll() is not None and strings.LINK_INVALID in toasts
    assert flow.step is Step.DESTINATION and flow.source.target_id == LINK_TARGET
    shot("6-link-rejected")
    for toast in shown:  # keep them off the next pages' screenshots
        toast.dismiss()

    # Move this computer to Bluefin, on the fake host. Not a bootc system:
    # the way out is the USB installer.
    migrate = win.migrate
    migrate.controller.host = Host(flatpak_info=FAKE_HOST_INFO)
    os.environ["FAKE_HOST_BOOTC"] = "missing"
    win.modes.set(Mode.START)
    yield None
    shot("7-start")
    win.mode_rows[Mode.MIGRATE].emit("activated")
    yield lambda: migrate.flow.step is MigrateStep.UNAVAILABLE
    assert migrate.flow.unavailable_message == strings.MIGRATE_NOT_BOOTC
    shot("7-migrate-unavailable")
    migrate.write_instead_button.emit("clicked")
    yield lambda: win.mode_stack.get_visible_child_name() == Mode.WRITE.value

    # A bootc host (Bluefin): Bluefin itself is not offered.
    del os.environ["FAKE_HOST_BOOTC"]
    win.modes.set(Mode.MIGRATE)
    migrate.controller.probe()
    yield lambda: migrate.flow.step is MigrateStep.CHOOSE
    images = [o.image_ref for o in migrate.flow.visible_offers]
    assert fake_host.DEFAULT_BOOTED not in images and images, images
    # Desktop first for Bluefin images, the product name for any other.
    titles = [row.get_title() for row in migrate.offer_rows]
    assert titles == [GLib.markup_escape_text(o.title) for o in migrate.flow.visible_offers], titles
    assert any(title.startswith("Bluefin GNOME") for title in titles) and "Dakota" in titles, titles
    shot("7-migrate-choose")
    # After a package host switched: go back, or remove the old system.
    assert not migrate.go_back_group.get_visible()
    migrate.flow.way_back_to = WayBack("Ubuntu 24.04 LTS")
    migrate.flow._changed()  # re-render the choose page
    assert migrate.go_back_group.get_visible()
    assert migrate.go_back_row.get_title() == GLib.markup_escape_text(migrate.flow.go_back_title)
    assert migrate.remove_row.get_title() == GLib.markup_escape_text(migrate.flow.remove_title)
    shot("7-migrate-way-back")
    migrate.flow.way_back_to = None
    migrate.flow._changed()
    dakota = [o.id for o in migrate.flow.visible_offers].index("dakota")

    os.environ["FAKE_HOST_SCAN"] = "no"
    migrate.offer_rows[dakota].emit("activated")
    yield lambda: migrate.flow.step is MigrateStep.REVIEW
    assert not migrate.review_continue.get_sensitive()
    shot("7-migrate-incompatible")
    migrate.nav.pop()
    yield lambda: migrate.flow.step is MigrateStep.CHOOSE
    del os.environ["FAKE_HOST_SCAN"]

    def to_confirm():
        migrate.offer_rows[dakota].emit("activated")
        yield lambda: migrate.flow.step is MigrateStep.REVIEW
        assert migrate.review_continue.get_sensitive()
        migrate.review_continue.emit("clicked")
        yield lambda: migrate.flow.step is MigrateStep.CONFIRM
        assert not migrate.start_button.get_sensitive()
        migrate.confirm_entry.set_text("Dakota")
        assert migrate.start_button.get_sensitive()

    migrate.offer_rows[dakota].emit("activated")
    yield lambda: migrate.flow.step is MigrateStep.REVIEW
    shot("7-migrate-review")
    migrate.technical.set_expanded(True)
    yield None
    shot("7-migrate-review-details")
    migrate.nav.pop()
    yield lambda: migrate.flow.step is MigrateStep.CHOOSE
    yield from to_confirm()
    shot("7-migrate-confirm")

    os.environ["FAKE_HOST_REBASE"] = "fail"
    migrate.start_button.emit("clicked")
    yield lambda: migrate.flow.step is MigrateStep.FAILED
    assert migrate.flow.error == "No space left on device (os error 28)"
    assert migrate.failed_retry.get_visible()
    shot("7-migrate-failed")
    del os.environ["FAKE_HOST_REBASE"]
    migrate.controller.back()
    yield lambda: migrate.flow.step is MigrateStep.CHOOSE

    yield from to_confirm()
    os.environ["FAKE_HOST_DELAY"] = "0.5"
    migrate.start_button.emit("clicked")
    yield lambda: len(migrate.flow.log) >= 3
    shot("7-migrate-running")
    migrate.log_expander.set_expanded(True)
    yield None
    shot("7-migrate-running-details")
    win.close()  # asks first while migrating
    yield None
    shot("7-migrate-quit-confirm")
    win.quit_dialog.emit("response", "keep")
    win.quit_dialog.force_close()
    yield lambda: migrate.flow.step is MigrateStep.DONE
    del os.environ["FAKE_HOST_DELAY"]
    assert migrate.restart_later_button.get_visible()
    shot("7-migrate-done")
    app.quit()


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--out", required=True)
    args = parser.parse_args()
    out = os.path.abspath(args.out)
    os.makedirs(out, exist_ok=True)
    print(f"testing {tunaos_media_writer.__file__}", flush=True)

    app = Application()
    state = {"steps": None, "wait": None, "since": 0.0, "deadline": 0.0, "failed": None}

    def tick() -> bool:
        if app.window is None:
            return GLib.SOURCE_CONTINUE
        if state["steps"] is None:
            Gtk.Settings.get_default().set_property("gtk-enable-animations", False)
            state["steps"] = scenario(app, out)
            state["deadline"] = time.monotonic() + TIMEOUT
        now = time.monotonic()
        try:
            wait = state["wait"]
            if wait is not None and not wait():
                if now > state["deadline"]:
                    raise AssertionError(f"timed out on step {app.window.flow.step} stage {app.window.flow.stage}")
                return GLib.SOURCE_CONTINUE
            # Let a frame or two render before the next screenshot.
            if now - state["since"] < 0.4:
                return GLib.SOURCE_CONTINUE
            state["wait"] = next(state["steps"]) or (lambda: True)
            state["since"] = time.monotonic()
            state["deadline"] = state["since"] + TIMEOUT
        except StopIteration:
            return GLib.SOURCE_REMOVE
        except Exception as exc:  # noqa: BLE001 - report and exit non-zero
            import traceback

            traceback.print_exc()
            state["failed"] = exc
            app.quit()
            return GLib.SOURCE_REMOVE
        return GLib.SOURCE_CONTINUE

    GLib.timeout_add(50, tick)
    helper = os.path.join(HERE, "fake_helper.py")
    status = app.run([sys.argv[0], "--fake-helper", helper, "--target", LAUNCH_TARGET])
    if state["failed"] is not None:
        return 1
    expected = {"0-link-destination", "1-choose", "2-destination", "2-confirm-erase", "3-progress-downloading",
                "3-progress-building", "3-quit-confirm", "3-progress-writing",
                "4-done-usb", "5-error-storage", "5-error-image-mismatch", "5-error", "5-error-details",
                "4-done-file", "6-link-forwarded", "6-link-rejected",
                "7-start", "7-migrate-unavailable", "7-migrate-choose", "7-migrate-incompatible",
                "7-migrate-review", "7-migrate-review-details", "7-migrate-confirm", "7-migrate-failed",
                "7-migrate-running", "7-migrate-running-details", "7-migrate-quit-confirm", "7-migrate-done"}
    missing = expected - {os.path.splitext(f)[0] for f in os.listdir(out)}
    if missing:
        print(f"missing screenshots: {sorted(missing)}", file=sys.stderr)
        return 1
    return status


if __name__ == "__main__":
    sys.exit(main())
