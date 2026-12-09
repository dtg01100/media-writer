""""Move this computer to Bluefin": parsers, MigrateFlow, and the
MigrateController against a fake host (tests/fake_host.py) on a real GLib
main loop. The controller runs its real command lines; only the host
programs are fake."""

import json
import os

import pytest
from gi.repository import GLib

from conftest import HERE
from tunaos_media_writer import migrate, strings
from tunaos_media_writer.host import Host
from tunaos_media_writer.migrate import (
    RUN_STAGE_COUNT,
    Failure,
    HostKind,
    InvalidTransition,
    MigrateFlow,
    MigrateStep,
    Offer,
    Status,
    Unavailable,
    WayBack,
    booted_image,
    classify_failure,
    entry_status,
    load_offers,
    package_source,
    parse_package_readiness,
    parse_scan,
    parse_way_back,
    plan_implemented,
    run_stage,
)
from tunaos_media_writer.migrate_controller import MigrateController

import fake_host

REPO = os.path.dirname(os.path.dirname(HERE))
ROOT_CATALOG = os.path.join(REPO, "catalog", "catalog.json")
CHECKOUT_COPY = os.path.join(os.path.dirname(HERE), "tunaos_media_writer", "data", "catalog.json")
BOOTC_MIGRATE_SOURCES = os.path.join(REPO, "bootc-migrate", "catalog", "sources.json")
BLUEFIN = "ghcr.io/projectbluefin/bluefin:stable"
DAKOTA = "ghcr.io/projectbluefin/dakota:stable"


# -- the embedded catalog ----------------------------------------------
@pytest.mark.parametrize("copy", [CHECKOUT_COPY, migrate.CATALOG_PATH], ids=["checkout", "imported"])
def test_embedded_catalog_is_the_repository_catalog(copy):
    """The app offers exactly what catalog/catalog.json says: the copy it
    reads must be byte-for-byte the shared catalog."""
    with open(ROOT_CATALOG, "rb") as root, open(copy, "rb") as embedded:
        assert embedded.read() == root.read(), f"{copy} differs from catalog/catalog.json; copy it again"


def test_catalog_backends_agree_with_bootc_migrate_sources():
    """bootc-migrate/catalog/sources.json is the second hand-edited list of
    the same images, and its `backend` picks the route the bootc-migrate TUI
    takes. Here `backend` decides what a package host is offered. The two
    files must not disagree about an image both of them list."""
    with open(ROOT_CATALOG, encoding="utf-8") as fh:
        ours = {e["platforms"]["linux"]["imageRef"]: e["backend"]
                for e in json.load(fh)["entries"] if "linux" in e["platforms"]}
    with open(BOOTC_MIGRATE_SOURCES, encoding="utf-8") as fh:
        theirs = {i["image"]: i["backend"] for i in json.load(fh)["images"]}
    shared = sorted(set(ours) & set(theirs))
    assert shared, "the two catalogs no longer share an image; is this test still needed?"
    disagree = {ref: (ours[ref], theirs[ref]) for ref in shared if ours[ref] != theirs[ref]}
    assert not disagree, f"backend differs (catalog/catalog.json, bootc-migrate/catalog/sources.json): {disagree}"


def test_offers_are_the_entries_with_a_linux_block():
    with open(ROOT_CATALOG, encoding="utf-8") as fh:
        entries = json.load(fh)["entries"]
    expected = [(e["id"], e["platforms"]["linux"]["imageRef"]) for e in entries if "linux" in e["platforms"]]
    offers = load_offers()
    assert [(o.id, o.image_ref) for o in offers] == expected
    assert expected and len(expected) < len(entries)
    # Every row of the list can be told apart (Bluefin GNOME on Fedora vs on AlmaLinux).
    assert all(o.name for o in offers) and len({(o.title, o.subtitle) for o in offers}) == len(offers)


def test_offers_name_the_desktop_first_for_tunaos_and_the_product_otherwise():
    """The display rule in catalog/README.md."""
    by_id = {o.id: o for o in load_offers()}
    bonito, bluefin, ohio = by_id["bonito-gnome"], by_id["bluefin"], by_id["ohio"]
    assert (bonito.title, bonito.subtitle) == ("Bluefin GNOME (Fedora base)", "Based on Fedora 44")
    assert (bluefin.title, bluefin.subtitle) == ("Bluefin", "GNOME, based on Universal Blue (Fedora)")
    assert ohio.title == "Bluefin Tuna Desktop"
    # The code name is small print only: never in the title or the subtitle.
    assert "Bonito" in bonito.code_name and bluefin.code_name == ""
    for offer in by_id.values():
        if offer.tunaos:
            assert offer.name not in offer.title + offer.subtitle, offer.id
    tuna = Offer("x", "Marlin", "", "", "ghcr.io/tuna-os/marlin:niri", desktop_name="Niri", base="Arch Linux")
    assert (tuna.title, tuna.subtitle) == ("Bluefin Niri", "Based on Arch Linux")
    bare = Offer("x", "Marlin", "", "", "ghcr.io/tuna-os/marlin:niri")
    assert (bare.title, bare.subtitle, bare.code_name) == ("Bluefin Marlin", "", "")
    other = Offer("x", "Dakota", "", "", DAKOTA, desktop_name="GNOME")
    assert (other.title, other.subtitle) == ("Dakota", "GNOME")
    assert Offer("x", "Dakota", "", "", DAKOTA, base="Fedora").subtitle == "Based on Fedora"


def test_offer_titles_are_unique():
    """One title per system: a shared desktop carries the short base."""
    titles = [o.title for o in load_offers()]
    assert len(titles) == len(set(titles)), titles


# -- parsers -------------------------------------------------------------
def test_booted_image():
    status = {"status": {"booted": {"image": {"image": {"image": BLUEFIN, "transport": "registry"}}}}}
    assert booted_image(json.dumps(status)) == BLUEFIN
    assert booted_image(json.dumps({"status": {"booted": {"image": None}}})) == ""
    assert booted_image(json.dumps({"status": {"booted": None}})) is None
    assert booted_image(json.dumps({"apiVersion": "org.containers.bootc/v1"})) is None
    assert booted_image("not json") is None
    assert booted_image("[]") is None


def test_parse_scan_reads_the_verdict_and_its_reasons():
    out = "\n".join([
        "=== Target image capabilities ===",
        "Kernel:                6.12",
        "Compatible:            NO",
        "  - no usr/lib/ostree/prepare-root.conf found — not an ostree/bootc image",
        "  - second reason",
        "",
        "=== Hardware ===",
        "  - not a reason",
    ])
    result = parse_scan(out)
    assert result.compatible is False
    assert result.reasons == ("no usr/lib/ostree/prepare-root.conf found — not an ostree/bootc image",
                              "second reason")
    assert parse_scan("Compatible:            YES\n").compatible is True
    assert parse_scan("Scanning target image x...\n").compatible is None


def test_plan_implemented():
    assert plan_implemented("Route: ostree -> composefs via CoreMigration (implemented)\nPhases: a")
    assert not plan_implemented("Route: composefs -> ostree via X (planned, not yet implemented)")
    assert not plan_implemented("")


# -- the flow ------------------------------------------------------------
OFFERS = [Offer("bluefin", "Bluefin", "", "", BLUEFIN), Offer("dakota", "Dakota", "", "", DAKOTA)]


def test_flow_hides_the_booted_image():
    flow = MigrateFlow()
    flow.probed(BLUEFIN, OFFERS)
    assert flow.step is MigrateStep.CHOOSE
    assert [o.id for o in flow.visible_offers] == ["dakota"]


def test_entry_status_ranks_by_the_best_proof_on_any_platform():
    green = {"platforms": {"windows-x86_64": {"status": "green"}, "linux": {}}}
    verified = {"platforms": {"windows-x86_64": {"status": "experimental"}, "macos-arm64": {"verified": True}}}
    experimental = {"platforms": {"windows-x86_64": {"status": "experimental"}, "linux": {}}}
    assert [entry_status(e) for e in (green, verified, experimental, {})] == [
        Status.GREEN, Status.VERIFIED, Status.EXPERIMENTAL, Status.EXPERIMENTAL]


def test_offers_list_proven_systems_first_and_experimental_ones_last():
    offers = [Offer("dakota", "Dakota", "", "", DAKOTA, status=Status.EXPERIMENTAL),
              Offer("bluefin", "Bluefin", "", "", BLUEFIN, status=Status.GREEN),
              Offer("grouper", "Grouper", "", "", "g", status=Status.VERIFIED),
              Offer("bonito", "Bonito", "", "", "b", status=Status.GREEN)]
    flow = MigrateFlow()
    flow.probed("", offers)
    assert [o.id for o in flow.visible_offers] == ["bluefin", "bonito", "grouper", "dakota"]
    assert [o.experimental for o in flow.visible_offers] == [False, False, False, True]


def test_shipped_catalog_offers_dakota_as_experimental_after_the_rest():
    flow = MigrateFlow()
    flow.probed(BLUEFIN, load_offers())
    ids = [o.id for o in flow.visible_offers]
    statuses = [o.status for o in flow.visible_offers]
    assert statuses == sorted(statuses)
    assert next(o for o in flow.visible_offers if o.id == "dakota").experimental
    assert ids.index("dakota") > ids.index("yellowfin-gnome")


def test_classify_failure():
    assert classify_failure("No space left on device (os error 28)") is Failure.NO_SPACE
    assert classify_failure("Error: failed to fetch manifest: dns error") is Failure.NETWORK
    assert classify_failure("Error: deploy failed") is Failure.OTHER
    assert classify_failure("") is Failure.OTHER


def test_run_stage_follows_both_routes_markers():
    assert [run_stage(line) for line in (
        "Route: ostree -> composefs via CoreMigration (implemented)",
        "Pulling target image: ghcr.io/x...",
        "[phase2] GET blob",
        "[deploy] bootc install to-existing-root",
        "[phase4] pruned 2 dangling /etc symlink(s)",
        "[phase5] Rebuilding composefs initrd with x support...",
        "Bootloader: systemd-boot",
        "[boot-txn] none",
        "something else",
    )] == [0, 1, 1, 2, 2, 3, 3, None, None]
    assert RUN_STAGE_COUNT == len(strings.MIGRATE_STAGES)


def test_flow_confirmation_must_match():
    flow = MigrateFlow()
    flow.probed(BLUEFIN, OFFERS)
    flow.select(OFFERS[1])
    flow.scanned(migrate.ScanResult(True))
    flow.planned(migrate.PlanResult("Route: x (implemented)", True))
    flow.proceed()
    assert not flow.confirmation_matches("")
    assert not flow.confirmation_matches("Bluefin")
    assert flow.confirmation_matches(" dakota ") and flow.confirmation_matches("MIGRATE")
    with pytest.raises(InvalidTransition):
        flow.start("yes")
    assert flow.step is MigrateStep.CONFIRM


# -- the controller against a fake host ----------------------------------
@pytest.fixture
def host(tmp_path, monkeypatch):
    info = fake_host.install(str(tmp_path / "host"))
    monkeypatch.setenv("PATH", f"{tmp_path / 'host' / 'bin'}{os.pathsep}{os.environ['PATH']}")
    monkeypatch.setenv("FAKE_HOST_LOG", str(tmp_path / "host.log"))
    for name in ("BOOTC", "BOOTED", "PKEXEC", "SCAN", "REBASE", "REBOOT", "DELAY", "ROOT", "WAY_BACK", "UNDO", "COMMIT"):
        monkeypatch.delenv(f"FAKE_HOST_{name}", raising=False)
    host = Host(flatpak_info=info)
    host.calls = lambda: [json.loads(line)["argv"] for line in (tmp_path / "host.log").read_text().splitlines()]
    return host


def probed(host, run_until):
    flow = MigrateFlow()
    ctl = MigrateController(flow, host)
    ctl.enter()
    run_until(lambda: flow.step is not MigrateStep.PROBING)
    return flow, ctl


def reviewed(host, run_until, image=DAKOTA):
    flow, ctl = probed(host, run_until)
    assert flow.step is MigrateStep.CHOOSE, ctl.details
    ctl.select(next(o for o in flow.visible_offers if o.image_ref == image))
    run_until(lambda: flow.step is not MigrateStep.CHECKING)
    assert flow.step is MigrateStep.REVIEW
    return flow, ctl


def test_host_paths_inside_flatpak(host, tmp_path):
    assert host.in_flatpak and host.app_path == str(tmp_path / "host" / "app")
    assert host.rebase_binary() == str(tmp_path / "host" / "app" / "libexec" / "bootc-rebase")
    assert host.argv(["bootc", "status"], privileged=True) == ["flatpak-spawn", "--host", "pkexec", "bootc", "status"]


def test_host_paths_outside_flatpak(tmp_path, monkeypatch):
    monkeypatch.setenv("TUNAOS_BOOTC_REBASE", "/opt/bootc-rebase")
    host = Host(flatpak_info=str(tmp_path / "absent"))
    assert host.argv(["bootc", "status"], privileged=True) == ["pkexec", "bootc", "status"]
    assert host.rebase_binary() == "/opt/bootc-rebase"


@pytest.mark.parametrize("mode", ["missing", "package"])
def test_not_a_bootc_host_cannot_migrate(host, run_until, monkeypatch, mode):
    monkeypatch.setenv("FAKE_HOST_BOOTC", mode)
    flow, ctl = probed(host, run_until)
    assert flow.step is MigrateStep.UNAVAILABLE
    assert flow.unavailable is Unavailable.NOT_BOOTC
    assert flow.unavailable_message == strings.MIGRATE_NOT_BOOTC
    assert flow.visible_offers == []
    if mode == "package":
        # bootc answers without root here: no password prompt for a "no".
        assert ["pkexec", "bootc", "status", "--json"] not in host.calls()


def test_bootc_host_probes_with_root_and_hides_the_booted_image(host, run_until):
    flow, ctl = probed(host, run_until)
    assert flow.step is MigrateStep.CHOOSE, ctl.details
    assert host.calls()[:4] == [
        ["flatpak-spawn", "--host", "bootc", "status", "--json"],
        ["bootc", "status", "--json"],
        ["flatpak-spawn", "--host", "pkexec", "bootc", "status", "--json"],
        ["pkexec", "bootc", "status", "--json"],
    ]
    images = [o.image_ref for o in flow.visible_offers]
    assert BLUEFIN not in images and DAKOTA in images
    assert len(images) == len(load_offers()) - 1


def test_dismissed_password_prompt_can_be_retried(host, run_until, monkeypatch):
    monkeypatch.setenv("FAKE_HOST_PKEXEC", "dismiss")
    flow, ctl = probed(host, run_until)
    assert (flow.step, flow.unavailable) == (MigrateStep.UNAVAILABLE, Unavailable.PERMISSION)
    assert flow.unavailable_message == strings.MIGRATE_PROBE_PERMISSION
    monkeypatch.delenv("FAKE_HOST_PKEXEC")
    ctl.probe()
    run_until(lambda: flow.step is not MigrateStep.PROBING)
    assert flow.step is MigrateStep.CHOOSE


def test_incompatible_image_disables_continue(host, run_until, monkeypatch):
    monkeypatch.setenv("FAKE_HOST_SCAN", "no")
    flow, _ctl = reviewed(host, run_until)
    assert flow.scan.compatible is False
    assert flow.scan.reasons == ("no usr/lib/ostree/prepare-root.conf found — not an ostree/bootc image",)
    assert flow.plan.ok
    assert not flow.can_continue
    with pytest.raises(InvalidTransition):
        flow.proceed()


def test_failed_scan_shows_why_and_disables_continue(host, run_until, monkeypatch):
    monkeypatch.setenv("FAKE_HOST_SCAN", "fail")
    flow, _ctl = reviewed(host, run_until)
    assert flow.scan.compatible is None
    assert flow.scan.error == "Error: failed to fetch manifest: 404 Not Found"
    assert not flow.can_continue


def test_review_shows_scan_and_plan(host, run_until, tmp_path):
    flow, _ctl = reviewed(host, run_until)
    assert flow.scan.compatible is True and flow.can_continue
    assert flow.plan.text.splitlines()[0] == "Route: ostree -> composefs via CoreMigration (implemented)"
    binary = str(tmp_path / "host" / "app" / "libexec" / "bootc-rebase")
    calls = host.calls()
    assert ["flatpak-spawn", "--host", binary, "scan", DAKOTA] in calls
    assert ["flatpak-spawn", "--host", binary, "rebase", "--target-image", DAKOTA, "--plan"] in calls


def test_going_back_while_checking_drops_the_results(host, run_until, monkeypatch):
    flow, ctl = probed(host, run_until)
    monkeypatch.setenv("FAKE_HOST_DELAY", "0.3")
    ctl.select(flow.visible_offers[0])
    procs = list(ctl._checks)
    ctl.back()
    assert flow.step is MigrateStep.CHOOSE
    run_until(lambda: all(p.exit_code is not None for p in procs), timeout=10)
    settled = []
    GLib.timeout_add(200, lambda: settled.append(True))
    run_until(lambda: settled)
    assert flow.step is MigrateStep.CHOOSE and flow.scan is None and flow.plan is None


def start_migration(host, run_until):
    flow, ctl = reviewed(host, run_until)
    flow.proceed()
    lines = []
    flow.connect_log(lines.append)
    ctl.start("migrate")
    assert flow.step is MigrateStep.RUNNING
    run_until(lambda: flow.step is not MigrateStep.RUNNING)
    return flow, ctl, lines


def test_successful_migration_offers_reboot(host, run_until, tmp_path):
    flow, ctl, lines = start_migration(host, run_until)
    assert flow.step is MigrateStep.DONE, ctl.details
    binary = str(tmp_path / "host" / "app" / "libexec" / "bootc-rebase")
    assert ["flatpak-spawn", "--host", "pkexec", binary, "rebase", "--target-image", DAKOTA] in host.calls()
    # stdout and stderr both stream into the log view (two pipes: no
    # order between them).
    assert {"phase 1/4: import", "Migration staged. Reboot to finish."} <= set(lines)
    assert flow.run_stage == RUN_STAGE_COUNT - 1  # the stages followed the output
    ctl.reboot()
    run_until(lambda: ["systemctl", "reboot"] in host.calls())
    assert ["flatpak-spawn", "--host", "systemctl", "reboot"] in host.calls()


def test_failed_reboot_says_so(host, run_until, monkeypatch):
    flow, ctl, _lines = start_migration(host, run_until)
    monkeypatch.setenv("FAKE_HOST_REBOOT", "1")
    ctl.reboot()
    notices = []
    flow.connect(lambda f: notices.append(f.take_notice()))
    run_until(lambda: notices)
    assert notices == [strings.MIGRATE_REBOOT_FAILED] and flow.step is MigrateStep.DONE


def test_failed_migration_says_what_to_do_and_can_retry(host, run_until, monkeypatch):
    monkeypatch.setenv("FAKE_HOST_REBASE", "fail")
    flow, ctl, lines = start_migration(host, run_until)
    assert flow.step is MigrateStep.FAILED
    assert flow.error == "No space left on device (os error 28)"
    name = flow.selected.title
    assert flow.failure_text == (strings.MIGRATE_NO_SPACE_TITLE, strings.MIGRATE_NO_SPACE.format(name=name))
    assert flow.failure is Failure.NO_SPACE and flow.can_retry
    assert "Error: deploy failed" in lines
    ctl.retry()  # checks the same system again
    assert flow.step is MigrateStep.CHECKING and flow.selected.image_ref == DAKOTA
    run_until(lambda: flow.step is not MigrateStep.CHECKING)
    assert flow.step is MigrateStep.REVIEW
    ctl.back()
    assert flow.step is MigrateStep.CHOOSE


def test_dismissed_password_for_migration(host, run_until, monkeypatch):
    flow, ctl = reviewed(host, run_until)
    flow.proceed()
    monkeypatch.setenv("FAKE_HOST_PKEXEC", "dismiss")
    ctl.start("Dakota")
    run_until(lambda: flow.step is not MigrateStep.RUNNING)
    assert (flow.step, flow.failure) == (MigrateStep.FAILED, Failure.PERMISSION)
    assert flow.failure_text[1] == strings.MIGRATE_PERMISSION


# -- a package host: the direct switch ("Switch now, keep") -------------
def test_package_source_reads_the_json_after_the_source_line():
    out = 'Source: package-managed host (dpkg database), not a bootc deployment\n{"from": "package", "to": "ostree"}'
    assert package_source(out)
    assert not package_source('{"from": "ostree", "to": "composefs"}')
    assert not package_source("Error: not a bootc deployment")


def test_parse_package_readiness():
    ready = parse_package_readiness(
        "=== Package host readiness ===\n  [ok] Boot mode: UEFI\n  [WARNING] SELinux: disabled\n"
        "Package host decision: ready, with warnings\n")
    assert ready.compatible is True and ready.reasons == ("SELinux: disabled",)
    refused = parse_package_readiness(
        "  [WARNING] SELinux: disabled\n  [REFUSED] Root filesystem: LVM root\n"
        "Package host decision: refused (see the REFUSED lines above)\n")
    assert refused.compatible is False and refused.reasons == ("Root filesystem: LVM root",)
    assert parse_package_readiness("Error: could not read the image").compatible is None


def test_run_stage_follows_the_package_route():
    assert run_stage("=== Step 1/8 · Scan target image ===") == 0
    assert run_stage("=== Step 2/8 · Pull: ghcr.io/x/y:z ===") == 1
    assert run_stage("=== Step 6/8 · /var: carrying the live tree into the stateroot ===") == 2
    assert run_stage("=== Step 8/8 · Bootloader: selecting the target entry ===") == 3


@pytest.fixture
def package_host(host, monkeypatch):
    monkeypatch.setenv("FAKE_HOST_BOOTC", "missing")
    monkeypatch.setenv("FAKE_HOST_SOURCE", "package")
    return host


def test_package_host_is_offered_ostree_images_only(package_host, run_until):
    flow, ctl = probed(package_host, run_until)
    assert flow.step is MigrateStep.CHOOSE, ctl.details
    assert flow.host_kind is HostKind.PACKAGE and flow.booted == ""
    offers = flow.visible_offers
    assert offers and all(offer.backend == "ostree" for offer in offers)
    assert DAKOTA not in [offer.image_ref for offer in offers]  # composefs
    # The route check is unprivileged.
    assert any(call[-1] == "--plan-json" for call in package_host.calls())
    assert not any(call[:1] == ["pkexec"] and "--plan-json" in call for call in package_host.calls())
    assert flow.summary == strings.MIGRATE_SUMMARY_PACKAGE


def test_package_host_review_uses_the_readiness_report(package_host, run_until):
    flow, ctl = reviewed(package_host, run_until, image=BLUEFIN)
    assert flow.scan.compatible is True and flow.plan.ok, ctl.details
    assert flow.can_continue
    assert any("--dry-run" in call and "--accept-cross-base" in call for call in package_host.calls())
    assert not any(call[:2] == ["bootc-rebase", "scan"] for call in package_host.calls())


def test_refused_package_host_cannot_continue(package_host, run_until, monkeypatch):
    monkeypatch.setenv("FAKE_HOST_READY", "refused")
    flow, _ctl = reviewed(package_host, run_until, image=BLUEFIN)
    assert flow.scan.compatible is False and not flow.can_continue
    assert flow.scan.reasons == ("Root filesystem: LVM root is not supported",)


def test_package_host_switches_directly_and_keeps_the_previous_system(package_host, run_until, tmp_path):
    flow, ctl = reviewed(package_host, run_until, image=BLUEFIN)
    flow.proceed()
    ctl.start("migrate")
    run_until(lambda: flow.step is not MigrateStep.RUNNING)
    assert flow.step is MigrateStep.DONE, ctl.details
    binary = str(tmp_path / "host" / "app" / "libexec" / "bootc-rebase")
    assert ["flatpak-spawn", "--host", "pkexec", binary, "rebase", "--target-image", BLUEFIN,
            "--accept-cross-base"] in package_host.calls()
    assert flow.run_stage == RUN_STAGE_COUNT - 1
    assert flow.way_back == strings.MIGRATE_WAY_BACK_PACKAGE


# -- the way back after a package host switched --------------------------
def test_parse_way_back():
    assert parse_way_back("Migration status\n  Route: no migration has been staged here\n") is None
    status = "  Migrated from: Fedora Linux 43 (Cloud Edition)\n  Rollback entry: Previous system\n"
    assert parse_way_back(status) == WayBack("Fedora Linux 43 (Cloud Edition)")
    assert parse_way_back("  Rollback entry: Previous system\n") == WayBack("")


def test_no_way_back_without_a_rollback_entry(host, run_until):
    flow, ctl = probed(host, run_until)
    assert flow.step is MigrateStep.CHOOSE and flow.way_back_to is None
    assert flow.go_back_title == ""
    binary = ctl.host.rebase_binary()
    # Asked without a password prompt.
    assert ["flatpak-spawn", "--host", binary, "status"] in host.calls()


@pytest.mark.parametrize("mode, title", [
    ("named", strings.MIGRATE_GO_BACK.format(name="Ubuntu 24.04 LTS")),
    ("unnamed", strings.MIGRATE_GO_BACK_UNNAMED),
])
def test_switched_system_offers_the_way_back(host, run_until, monkeypatch, mode, title):
    monkeypatch.setenv("FAKE_HOST_WAY_BACK", mode)
    flow, _ctl = probed(host, run_until)
    assert flow.step is MigrateStep.CHOOSE and flow.way_back_to is not None
    assert flow.go_back_title == title
    assert flow.visible_offers  # the other systems are still offered


def test_going_back_undoes_and_restarts(host, run_until, monkeypatch):
    monkeypatch.setenv("FAKE_HOST_WAY_BACK", "named")
    flow, ctl = probed(host, run_until)
    ctl.go_back()
    assert flow.busy
    binary = ctl.host.rebase_binary()
    run_until(lambda: ["bootc-rebase", "undo", "--reboot"] in host.calls())
    assert ["flatpak-spawn", "--host", "pkexec", binary, "undo", "--reboot"] in host.calls()
    assert flow.step is MigrateStep.CHOOSE


@pytest.mark.parametrize("env, notice", [
    ({"FAKE_HOST_UNDO": "fail"}, strings.MIGRATE_GO_BACK_FAILED),
    ({"FAKE_HOST_PKEXEC": "dismiss"}, strings.MIGRATE_GO_BACK_PERMISSION),
])
def test_failed_go_back_says_what_to_do(host, run_until, monkeypatch, env, notice):
    monkeypatch.setenv("FAKE_HOST_WAY_BACK", "named")
    flow, ctl = probed(host, run_until)
    for key, value in env.items():
        monkeypatch.setenv(key, value)
    notices = []
    flow.connect(lambda f: notices.append(f.take_notice()))
    ctl.go_back()
    run_until(lambda: not flow.going_back)
    assert notice in notices and not flow.busy


def test_package_host_has_no_way_back_to_offer():
    flow = MigrateFlow()
    flow.probed(None, [], package_host=True, way_back=WayBack("Ubuntu"))
    assert flow.way_back_to is None
    with pytest.raises(InvalidTransition):
        flow.go_back_started()


@pytest.mark.parametrize("mode, title", [
    ("named", strings.MIGRATE_REMOVE_PREVIOUS.format(name="Ubuntu 24.04 LTS")),
    ("unnamed", strings.MIGRATE_REMOVE_PREVIOUS_UNNAMED),
])
def test_switched_system_offers_to_remove_the_previous_one(host, run_until, monkeypatch, mode, title):
    monkeypatch.setenv("FAKE_HOST_WAY_BACK", mode)
    flow, _ctl = probed(host, run_until)
    assert flow.remove_title == title


def test_removing_the_previous_system_commits_and_drops_the_way_back(host, run_until, monkeypatch):
    monkeypatch.setenv("FAKE_HOST_WAY_BACK", "named")
    flow, ctl = probed(host, run_until)
    notices = []
    flow.connect(lambda f: notices.append(f.take_notice()))
    ctl.remove_previous()
    assert flow.busy
    run_until(lambda: not flow.removing)
    binary = ctl.host.rebase_binary()
    assert ["flatpak-spawn", "--host", "pkexec", binary, "commit", "--apply", "--yes"] in host.calls()
    assert strings.MIGRATE_REMOVE_DONE in notices
    assert flow.way_back_to is None and flow.go_back_title == "" and not flow.busy
    with pytest.raises(InvalidTransition):
        flow.go_back_started()


@pytest.mark.parametrize("env, notice", [
    ({"FAKE_HOST_COMMIT": "fail"}, strings.MIGRATE_REMOVE_FAILED),
    ({"FAKE_HOST_PKEXEC": "dismiss"}, strings.MIGRATE_REMOVE_PERMISSION),
])
def test_failed_remove_keeps_the_way_back(host, run_until, monkeypatch, env, notice):
    monkeypatch.setenv("FAKE_HOST_WAY_BACK", "named")
    flow, ctl = probed(host, run_until)
    for key, value in env.items():
        monkeypatch.setenv(key, value)
    notices = []
    flow.connect(lambda f: notices.append(f.take_notice()))
    ctl.remove_previous()
    run_until(lambda: not flow.removing)
    assert notice in notices and flow.way_back_to is not None


def test_go_back_and_remove_exclude_each_other():
    flow = MigrateFlow()
    flow.probed("ghcr.io/x:1", [], way_back=WayBack("Ubuntu"))
    flow.go_back_started()
    with pytest.raises(InvalidTransition):
        flow.remove_started()
