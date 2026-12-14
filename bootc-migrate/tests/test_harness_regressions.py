"""Exercise the harness inputs that failed E2E run 39227338849."""

import configparser
import os
import re
import shlex
import subprocess
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
BASE = (ROOT / "tests/package-base.sh").read_text()
HARNESS = (ROOT / "tests/run-e2e.sh").read_text()


class HarnessRegressions(unittest.TestCase):
    def test_cloud_init_package_names_match_the_base(self):
        # Execute the real distro selection and real cloud-config heredoc,
        # without downloading or modifying a disk.
        selection = BASE[BASE.index('case "$PACKAGE_BASE" in') : BASE.index("\nesac") + 6]
        seed = BASE[
            BASE.index('cat > "$USER_DATA" <<EOF') : BASE.index(
                "\nEOF", BASE.index('cat > "$USER_DATA" <<EOF')
            )
            + 4
        ]
        for base, expected in [
            ("ubuntu-cloud", "network-manager"),
            ("fedora-cloud", "NetworkManager"),
            ("fedora-workstation", "NetworkManager"),
        ]:
            with self.subTest(base=base), tempfile.TemporaryDirectory() as directory:
                output = Path(directory) / "cloud-config"
                env = {
                    **os.environ,
                    "PACKAGE_BASE": base,
                    "USER_DATA": str(output),
                    "SSH_PUBLIC_KEY": "ssh-ed25519 TEST",
                    "FEDORA_CLOUD_URL": "https://example/fedora",
                    "UBUNTU_CLOUD_URL": "https://example/ubuntu",
                    "FEDORA_CLOUD_SHA256": "0",
                    "UBUNTU_CLOUD_SHA256": "0",
                }
                subprocess.run(["bash", "-euc", selection + "\n" + seed], env=env, check=True)
                packages = output.read_text().split("packages:\n", 1)[1].split("runcmd:", 1)[0]
                self.assertEqual(
                    [line.removeprefix("  - ") for line in packages.splitlines()],
                    ["openssh-server", "podman", expected],
                )

    def test_migrations_ask_for_boot_diagnostics_explicitly(self):
        # himachal (2026-12-04): CI=true copied from here to a laptop turned
        # off its boot splash. The tool reads only --debug-boot or
        # BOOTC_MIGRATE_DEBUG_BOOT now, so the harness must pass one of them.
        commands = [
            line.strip()
            for line in HARNESS.splitlines()
            if line.strip().startswith('MIGRATE_CMD="')
            and ("bootc-migrate" in line or "bootc-rebase" in line)
        ]
        self.assertEqual(len(commands), 3, commands)
        for command in commands:
            with self.subTest(command=command):
                self.assertNotIn("CI=true", command)
                self.assertTrue(
                    "--debug-boot" in command
                    or "BOOTC_MIGRATE_DEBUG_BOOT=1" in command
                )

    def test_esp_check_judges_entries_by_what_they_boot(self):
        # Dakota's os-release ID is bluefin-dakota, so bootc names the migrated
        # system's own entry bootc_bluefin_dakota-*.conf. The post-commit check
        # must pass that entry and still report an OSTree one (tuna-os#174).
        # Newer bootc writes composefs.digest= instead of composefs=.
        karg = re.search(r"^CFS_KARG_RE='([^']*)'$", HARNESS, re.M).group(1)
        line = next(
            line.strip()
            for line in HARNESS.splitlines()
            if "for f in /boot/efi/loader/entries/" in line
        )
        command = line.split('"', 1)[1].rsplit('"', 1)[0]
        command = command.replace("\\$", "$").replace('\\"', '"')
        composefs = "title Bluefin Dakota\noptions root=UUID=fixture composefs=0123456789abcdef\n"
        digest = (
            "title Bluefin Dakota\n"
            "options root=UUID=fixture rw composefs.digest=v1-sha512-12:0123456789abcdef\n"
        )
        ostree = "title Bluefin\noptions ostree=/ostree/deploy/bluefin/deploy/fixture\n"
        dracut = "title Bluefin\noptions root=UUID=fixture rd.composefs=1\n"
        cases = {
            "own entry named bluefin": (
                {"bootc_bluefin_dakota-20261210-1.conf": composefs},
                [],
            ),
            "newer bootc digest argument": (
                {"bootc_bluefin_dakota-20261210-1.conf": digest},
                [],
            ),
            "no entries": ({}, []),
            "ostree entry left behind": (
                {
                    "bootc_bluefin_dakota-20261210-1.conf": digest,
                    "ostree-0-1.conf": ostree,
                },
                ["ostree-0-1.conf"],
            ),
            "dracut flag is not a booted image": (
                {"bootc_bluefin_dakota-20261210-1.conf": dracut},
                ["bootc_bluefin_dakota-20261210-1.conf"],
            ),
        }
        for name, (files, expected) in cases.items():
            with self.subTest(case=name), tempfile.TemporaryDirectory() as directory:
                entries = Path(directory) / "entries"
                entries.mkdir()
                for filename, body in files.items():
                    (entries / filename).write_text(body)
                result = subprocess.run(
                    ["bash", "-c", command.replace("/boot/efi/loader/entries", str(entries))],
                    capture_output=True,
                    text=True,
                    check=True,
                    env={**os.environ, "CFS_KARG_RE": karg},
                )
                self.assertEqual(
                    sorted(Path(found).name for found in result.stdout.split()), expected
                )

    def test_package_manager_fixture_is_valid_ini_and_keeps_marker(self):
        # Evaluate the exact echo payload written immediately before dnf runs.
        line = next(
            line.strip()
            for line in HARNESS.splitlines()
            if "e2e-package-manager-edit" in line and ">> /etc/dnf/dnf.conf" in line
        )
        command = line.split(" >> ", 1)[0]
        marker = subprocess.check_output(["bash", "-ec", command], text=True)
        config = configparser.ConfigParser()
        config.read_string("[main]\ngpgcheck=1\n" + marker)
        self.assertEqual(dict(config["main"]), {"gpgcheck": "1"})
        self.assertIn("e2e-package-manager-edit", marker)
        self.assertIn("package-manager sidecar does not contain the source edit", HARNESS)

    def test_package_install_asserts_status_and_commit_reminder(self):
        block = HARNESS.split("assert_package_install() {", 1)[1].split("assert_system_healthy", 1)[1]
        self.assertIn('assert_l2_present "package-install" "/var/tmp/bootc-rebase" "package -> ostree via PackageInstall"', block)
        self.assertIn("Migrated from:", block)
        self.assertIn("Rollback entry:", block)
        self.assertIn("Software report:", block)
        self.assertIn("run \\`bootc-rebase commit\\` when ready", block)
        self.assertIn("carried-etc.txt", block)
        self.assertIn("package-host migration follow-up pending", block)

    def test_bootloader_trial_uses_writable_staging_through_undo(self):
        block = HARNESS.split('if [ "$E2E_MODE" = "bootloader-trial" ]; then', 1)[1]
        block = block.split('step "===', 1)[0]
        self.assertNotIn("/usr/local/bin", block)
        self.assertIn("umask 077; mktemp -d /var/tmp/bootc-trial.XXXXXXXX", block)
        for operation in ["--to systemd-boot", "--promote", "--undo"]:
            calls = [
                line for line in HARNESS.splitlines() if "migrate-bootloader " + operation in line
            ]
            self.assertEqual(len(calls), 1)
            self.assertIn("$TRIAL_BIN_DIR/bootc-rebase", calls[0])

    def test_discovery_diagnostics_preserve_stage_failure(self):
        start = HARNESS.index(
            "    if ! ssh $SSH_OPTS root@localhost",
            HARNESS.index('step "=== bootloader-trial: staging'),
        )
        end = HARNESS.index("    TRIAL_ID=", start)
        block = HARNESS[start:end]
        for stage_status, diagnostic_status in [(1, 0), (1, 23), (0, 0)]:
            with self.subTest(stage=stage_status, diagnostic=diagnostic_status):
                with tempfile.TemporaryDirectory() as directory:
                    script = block.replace(
                        "/tmp/bootloader-trial-stage.log", str(Path(directory) / "stage.log")
                    )
                    stubs = """
ssh() {
    case "$*" in
        *migrate-bootloader*) echo stage-output; return "$STAGE_STATUS" ;;
        *) cat >/dev/null; echo diagnostic-output; return "$DIAGNOSTIC_STATUS" ;;
    esac
}
"""
                    result = subprocess.run(
                        ["bash", "-euc", stubs + script],
                        env={
                            **os.environ,
                            "SSH_OPTS": "",
                            "TRIAL_BIN_DIR": "/fixture",
                            "VM_TARGET_IMAGE": "example.invalid/test",
                            "STAGE_STATUS": str(stage_status),
                            "DIAGNOSTIC_STATUS": str(diagnostic_status),
                        },
                        capture_output=True,
                        text=True,
                        check=False,
                    )
                    self.assertEqual(result.returncode, stage_status)
                    self.assertIn("[bootloader-stage] stage-output", result.stdout)
                    self.assertEqual("diagnostic-output" in result.stdout, stage_status != 0)
                    self.assertEqual(
                        "WARN: could not collect" in result.stdout, diagnostic_status != 0
                    )

    def test_remote_diagnostics_retain_early_failures_and_continue(self):
        body = HARNESS.split("<<'TRIAL_DISCOVERY_DIAGNOSTICS'\n", 1)[1].split(
            "\nTRIAL_DISCOVERY_DIAGNOSTICS", 1
        )[0]
        with tempfile.TemporaryDirectory() as directory:
            fixture = Path(directory)
            (fixture / "cmdline").write_text("ostree=/fixture/deployment\n")
            bls = fixture / "boot/loader/entries"
            bls.mkdir(parents=True)
            (bls / "fixture.conf").write_text("title test fixture\n")
            body = body.replace("/proc/cmdline", str(fixture / "cmdline"))
            for path in ["/sysroot", "/usr/lib/modules", "/boot"]:
                body = body.replace(path, str(fixture / path.lstrip("/")))
            stubs = """
ostree() { echo ostree-attempt; return "$OSTREE_STATUS"; }
readlink() { echo readlink-attempt; return "$READLINK_STATUS"; }
find() { echo find-attempt; return "$FIND_STATUS"; }
uname() { echo fixture-kernel; }
"""
            for failures in [(0, 0, 0), (7, 0, 0), (0, 7, 0), (0, 0, 7)]:
                with self.subTest(failures=failures):
                    result = subprocess.run(
                        ["bash", "-uc", stubs + body],
                        env={
                            **os.environ,
                            **dict(
                                zip(
                                    ["OSTREE_STATUS", "READLINK_STATUS", "FIND_STATUS"],
                                    map(str, failures),
                                    strict=True,
                                )
                            ),
                        },
                        capture_output=True,
                        text=True,
                        check=False,
                    )
                    self.assertEqual(result.returncode, int(any(failures)))
                    self.assertIn("ostree-attempt", result.stdout)
                    self.assertIn("readlink-attempt", result.stdout)
                    self.assertIn("fixture-kernel", result.stdout)
                    self.assertIn("title test fixture", result.stdout)

    def test_remote_setup_propagates_failed_executable_staging(self):
        setup = HARNESS.split("<<'TRIAL_BIN_SETUP'\n", 1)[1].split("\nTRIAL_BIN_SETUP", 1)[0]
        with tempfile.TemporaryDirectory() as directory:
            for name in ["bootc-rebase", "bootc-migrate"]:
                (Path(directory) / name).touch()
            # Inject only stat's root ownership result; no host permission changes.
            stubs = "stat() { if [[ $2 == '%u:%a' ]]; then echo 0:700; else echo 0; fi; }; "
            result = subprocess.run(
                ["bash", "-c", stubs + "chmod() { return 17; }; " + setup, "bash", directory],
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(result.returncode, 17)
            # Replacing a staged binary with a symlink must fail before chmod.
            binary = Path(directory) / "bootc-rebase"
            binary.unlink()
            binary.symlink_to("bootc-migrate")
            result = subprocess.run(
                ["bash", "-c", stubs + "chmod() { echo REACHED; }; " + setup, "bash", directory],
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertNotEqual(result.returncode, 0)
            self.assertNotIn("REACHED", result.stdout)


GEOCLUE_TIMEOUT_LOG = """\
\x1b[1;34m[e2e 21:16:01] === post-migration: system health ===\x1b[0m
[health]   system state: degraded
[health]   boot completed degraded; failed units are checked below
[health] FAIL: unit failed: geoclue.service
[health]     \u00d7 geoclue.service - Location Lookup Service
[health]          Loaded: loaded (/usr/lib/systemd/system/geoclue.service; static)
[health]          Active: failed (Result: timeout) since Fri 2026-11-13 21:16:58 UTC; 3min ago
[health]         Process: 3726 ExecStart=/usr/libexec/geoclue (code=killed, signal=TERM)
[health]   ok: system D-Bus is active
FAIL: the migrated system is not healthy (see the [health] lines above)
"""


class KnownFlakeSignature(unittest.TestCase):
    """tests/e2e-known-flake.sh decides the one e2e retry (#368)."""

    def matches(self, log):
        with tempfile.NamedTemporaryFile("w", suffix=".log", delete=False) as handle:
            handle.write(log)
        try:
            result = subprocess.run(
                [str(ROOT / "tests/e2e-known-flake.sh"), handle.name], check=False
            )
        finally:
            os.unlink(handle.name)
        return result.returncode == 0

    def test_geoclue_timeout_alone_matches(self):
        self.assertTrue(self.matches(GEOCLUE_TIMEOUT_LOG))
        # A baseline health report of the same unit does not change that.
        baseline = "[health] FAIL: unit failed: geoclue.service\n"
        baseline += "NOTE: baseline health findings above are reported, not asserted\n"
        self.assertTrue(self.matches(baseline + GEOCLUE_TIMEOUT_LOG))

    def test_every_other_failure_does_not_match(self):
        verdict = "FAIL: the migrated system is not healthy (see the [health] lines above)\n"
        cases = {
            "empty log": "",
            "passing run": "OK: migration complete\n",
            "a second failed unit": GEOCLUE_TIMEOUT_LOG.replace(
                verdict,
                "[health] FAIL: unit failed: power-profiles-daemon.service\n"
                "[health]          Active: failed (Result: timeout)\n" + verdict,
            ),
            "another unit times out": GEOCLUE_TIMEOUT_LOG.replace(
                "geoclue.service", "gdm.service"
            ),
            "geoclue crashed, not timed out": GEOCLUE_TIMEOUT_LOG.replace(
                "Result: timeout", "Result: core-dump"
            ),
            "another assertion failed": GEOCLUE_TIMEOUT_LOG
            + "FAIL: /home did not survive\n",
            "an earlier assertion failed": "FAIL: the ESP was not restored\n"
            + GEOCLUE_TIMEOUT_LOG,
            "an error elsewhere": "ERROR: bootc install failed\n" + GEOCLUE_TIMEOUT_LOG,
            "a panic elsewhere": "thread 'main' panicked at src/main.rs\n"
            + GEOCLUE_TIMEOUT_LOG,
            "no health verdict": GEOCLUE_TIMEOUT_LOG.replace(verdict, ""),
            "health failed for another check": GEOCLUE_TIMEOUT_LOG.replace(
                verdict, "[health] FAIL: logind does not answer\n" + verdict
            ),
        }
        for name, log in cases.items():
            with self.subTest(name):
                self.assertFalse(self.matches(log))

    def count_luks_prompts(self, capture):
        start = HARNESS.index("count_luks_prompts() {")
        function = HARNESS[start : HARNESS.index("\n}\n", start) + 3]
        with tempfile.TemporaryDirectory() as directory:
            log = Path(directory) / "qemu.log"
            log.write_bytes(capture)
            result = subprocess.run(
                ["bash", "-euc", function + 'count_luks_prompts "$1"', "-", str(log)],
                check=True, capture_output=True, text=True,
            )
        return int(result.stdout)

    def test_luks_prompt_split_by_a_kernel_line_still_counts(self):
        # Serial capture from run 47380286120 attempt 1, fourth boot: a kernel
        # line landed inside the prompt and the passphrase was never sent.
        split = (
            b"[    3.554280] systemd-tty-ask-password-agent[486]: Starting password query on /dev/ttyS0.\n"
            b"\x1b[0;1;39mPlease enter passphrase for disk[    4.152465] fbcon: bochs-drmdrmfb (fb0) is primary device\n"
            b" root: (press TAB for no echo) \x1b[0m[    4.183428] Console: switching to colour frame buffer device 160x50\n"
            b"systemd-vconsole-setup.service: Deactivated successfully.\n"
        )
        whole = b"\x1b[0;1;39mPlease enter passphrase for disk root: (press TAB for no echo) \x1b[0m\r\n"
        self.assertEqual(self.count_luks_prompts(split), 1)
        self.assertEqual(self.count_luks_prompts(whole + b"booted\n" + split), 2)
        # The prompt has no trailing newline when the boot waits on it.
        self.assertEqual(self.count_luks_prompts(whole + whole.rstrip()), 2)
        self.assertEqual(self.count_luks_prompts(b"[    1.0] no prompt yet\n"), 0)
        self.assertEqual(self.count_luks_prompts(b""), 0)

    def e2e_step(self):
        workflow = (
            ROOT.parent / ".github/workflows/bootc-migrate-e2e-tests.yml"
        ).read_text()
        step = workflow[workflow.index("- name: Run E2E test suite") :]
        return step[: step.index("\n      - name:", 1)]

    def run_step(self, outcomes, flake, budget_minutes=None):
        """Run the step's script with stand-ins; return (rc, attempts, retries)."""
        step = self.e2e_step()
        script = step[step.index("run: |\n") + len("run: |\n") :]
        script = "\n".join(line[10:] for line in script.splitlines()) + "\n"
        with tempfile.TemporaryDirectory() as directory:
            work = Path(directory)
            (work / "tests").mkdir()
            (work / "bin").mkdir()
            (work / "bin/sudo").write_text(
                '#!/bin/bash\nwhile [ "$1" = -E ] || [[ "$1" == PATH=* ]]; do shift; done\nexec "$@"\n'
            )
            (work / "tests/run-e2e.sh").write_text(
                "#!/bin/bash\n"
                "echo run >> attempts\n"
                'if [ -e disk.raw.pre-migration ]; then echo restored >> restored; fi\n'
                "touch disk.raw.pre-migration\n"
                'n=$(wc -l < attempts)\n'
                'codes=(%s)\n'
                'echo "attempt $n"\n'
                'exit "${codes[$((n - 1))]:-0}"\n' % " ".join(map(str, outcomes))
            )
            (work / "tests/e2e-known-flake.sh").write_text(
                "#!/bin/bash\nexit %d\n" % (0 if flake else 1)
            )
            for path in (work / "bin/sudo", work / "tests/run-e2e.sh",
                         work / "tests/e2e-known-flake.sh"):
                path.chmod(0o755)
            env = dict(os.environ, PATH=f"{work / 'bin'}:{os.environ['PATH']}",
                       GITHUB_STEP_SUMMARY=str(work / "summary"))
            if budget_minutes is not None:
                env["E2E_RETRY_START_BUDGET_MIN"] = str(budget_minutes)
            result = subprocess.run(
                ["bash", "-ec", script], cwd=work, env=env,
                capture_output=True, text=True, check=False,
            )
            attempts = (work / "attempts").read_text().count("run")
            logs = sorted(p.name for p in work.glob("e2e-run.attempt-*.log"))
            restored = (work / "restored").exists()
            return result.returncode, attempts, logs, restored, result.stdout

    def test_matching_failure_is_retried_twice(self):
        rc, attempts, logs, restored, out = self.run_step([1, 1, 1], flake=True)
        self.assertEqual(attempts, 3)
        self.assertNotEqual(rc, 0)
        self.assertEqual(out.count("=== RETRY "), 2)
        self.assertEqual(
            logs,
            ["e2e-run.attempt-1.log", "e2e-run.attempt-2.log", "e2e-run.attempt-3.log"],
        )
        # A retry must not restore an earlier attempt's checkpoint.
        self.assertFalse(restored)

    def test_matching_failure_that_recovers_passes(self):
        rc, attempts, logs, _, _ = self.run_step([1, 1, 0], flake=True)
        self.assertEqual((rc, attempts, len(logs)), (0, 3, 3))

    def test_non_matching_failure_gets_one_attempt(self):
        rc, attempts, logs, _, out = self.run_step([1, 0], flake=False)
        self.assertEqual((rc, attempts), (1, 1))
        self.assertEqual(logs, ["e2e-run.attempt-1.log"])
        self.assertNotIn("RETRY", out)

    def test_exhausted_budget_stops_retrying(self):
        rc, attempts, _, _, out = self.run_step([1, 1, 1], flake=True, budget_minutes=0)
        self.assertEqual((rc, attempts), (1, 1))
        self.assertNotIn("=== RETRY", out)

    def test_workflow_bounds_cover_three_attempts(self):
        workflow = (
            ROOT.parent / ".github/workflows/bootc-migrate-e2e-tests.yml"
        ).read_text()
        self.assertIn("matrix.scenario.timeout_minutes || 120", workflow)
        self.assertIn("bootc-migrate/e2e-run.attempt-*.log", workflow)
        step = self.e2e_step()
        self.assertIn("./tests/e2e-known-flake.sh e2e-run.log", step)
        self.assertIn("#368", step)
        checkpoint = (
            HARNESS.split('CHECKPOINT="$WORKSPACE_DIR/', 1)[1].split('"', 1)[0]
        )
        self.assertIn(f"rm -f {checkpoint}", step)


class FailedUnitAllowances(unittest.TestCase):
    """The health check reports a known image-side failure without counting it."""

    HEALTH = (ROOT / "tests/e2e-health.sh").read_text()

    def test_the_exception_is_narrow(self):
        block = self.HEALTH[self.HEALTH.index("target_id=$(") : self.HEALTH.index("permitted=0")]
        # Only geoclue, only a timeout, only a Dakota image, and it says so.
        self.assertIn('[ "$unit" = geoclue.service ]', block)
        self.assertIn("systemctl show -p Result --value geoclue.service", block)
        self.assertIn("= timeout ]", block)
        self.assertIn("*dakota*)", block)
        self.assertIn("WARNING:", block)
        self.assertIn("#368", block)
        self.assertNotIn('DEFAULT_ALLOWED_FAILED_UNITS="geoclue', self.HEALTH)

    def test_the_podman_probe_exception_is_narrow(self):
        block = self.HEALTH[
            self.HEALTH.index("# podman-clean-transient.service can fail") :
            self.HEALTH.index("permitted=0")
        ]
        # Only that unit, only an exit-code failure, and only when the
        # journal shows podman's own busy check mount.
        self.assertIn('[ "$unit" = podman-clean-transient.service ]', block)
        self.assertIn("systemctl show -p Result --value podman-clean-transient.service", block)
        self.assertIn("= exit-code ]", block)
        self.assertIn("Error: unlinkat", block)
        self.assertIn("metacopy-check", block)
        self.assertIn("device or resource busy", block)
        self.assertIn("WARNING:", block)
        self.assertIn("#529", block)

    def run_failed_units_check(self, os_release_text, unit_results, unit_journals=None):
        """Run the real failed-units check block from e2e-health.sh with stubs."""
        start = self.HEALTH.index('allowed="$DEFAULT_ALLOWED_FAILED_UNITS')
        end = self.HEALTH.index('[ "$unexpected" = 0 ] && ok "no unexpected failed units"')
        end = self.HEALTH.index("\n", end) + 1
        loop = self.HEALTH[start:end]
        with tempfile.TemporaryDirectory() as directory:
            os_release = Path(directory) / "os-release"
            if os_release_text is not None:
                os_release.write_text(os_release_text)
            script = loop.replace("/etc/os-release", str(os_release))
            journal_dir = Path(directory) / "journals"
            journal_dir.mkdir()
            for unit, text in (unit_journals or {}).items():
                (journal_dir / unit).write_text(text)
            list_lines = "\n".join(
                f"{unit} loaded failed failed" for unit in unit_results
            )
            result_cases = "\n".join(
                f'            {unit}) echo "{res}" ;;'
                for unit, res in unit_results.items()
            )
            preamble = f"""set -u
fail=0
bad() {{ echo "FAIL: $*"; fail=1; }}
ok() {{ echo "OK: $*"; }}
describe_failed_unit() {{ :; }}
DEFAULT_ALLOWED_FAILED_UNITS=""
E2E_ALLOWED_FAILED_UNITS=""
systemctl() {{
    case "$1" in
        list-units)
            cat <<'UNITS'
{list_lines}
UNITS
            ;;
        show)
            case "$5" in
{result_cases}
            esac
            ;;
        status) : ;;
    esac
}}
journalctl() {{
    unit=
    while [ $# -gt 0 ]; do
        if [ "$1" = -u ]; then shift; unit=$1; fi
        shift
    done
    [ -n "$unit" ] && cat "{journal_dir}/$unit" 2>/dev/null
    return 0
}}
"""
            proc = subprocess.run(
                ["bash", "-c", preamble + script + 'exit "$fail"\n'],
                capture_output=True,
                text=True,
                check=False,
            )
            return proc.returncode, proc.stdout

    def test_failed_units_behavior_across_images_units_and_results(self):
        metacopy_busy = (
            'Dec 13 04:10:10 bluefin podman[698]: level=warning msg="Failed to '
            "unmount check directory /var/lib/containers/storage/overlay/"
            'metacopy-check1119490977/merged: device or resource busy"\n'
            "Dec 13 04:10:21 bluefin podman[698]: Error: unlinkat "
            "/var/lib/containers/storage/overlay/"
            "metacopy-check1119490977/merged: device or resource busy\n"
        )
        cases = [
            # label, os-release, {unit: Result}, {unit: journal}, expected_rc,
            # expect_warning, expected_fail_units
            (
                "dakota geoclue timeout is warned and not counted",
                'ID="bluefin-dakota"\n',
                {"geoclue.service": "timeout"},
                {},
                0,
                True,
                [],
            ),
            (
                "dakota geoclue core-dump still fails",
                'ID="bluefin-dakota"\n',
                {"geoclue.service": "core-dump"},
                {},
                1,
                False,
                ["geoclue.service"],
            ),
            (
                "dakota geoclue exit-code still fails",
                'ID="bluefin-dakota"\n',
                {"geoclue.service": "exit-code"},
                {},
                1,
                False,
                ["geoclue.service"],
            ),
            (
                "non-dakota bluefin geoclue timeout still fails",
                'ID=bluefin\n',
                {"geoclue.service": "timeout"},
                {},
                1,
                False,
                ["geoclue.service"],
            ),
            (
                "fedora geoclue timeout still fails",
                'ID=fedora\n',
                {"geoclue.service": "timeout"},
                {},
                1,
                False,
                ["geoclue.service"],
            ),
            (
                "missing os-release geoclue timeout still fails",
                None,
                {"geoclue.service": "timeout"},
                {},
                1,
                False,
                ["geoclue.service"],
            ),
            (
                "dakota other unit timeout still fails",
                'ID="bluefin-dakota"\n',
                {"power-profiles-daemon.service": "timeout"},
                {},
                1,
                False,
                ["power-profiles-daemon.service"],
            ),
            (
                "dakota geoclue timeout alongside another failed unit warns and still fails",
                'ID="bluefin-dakota"\n',
                {"geoclue.service": "timeout", "gdm.service": "exit-code"},
                {},
                1,
                True,
                ["gdm.service"],
            ),
            (
                "podman busy metacopy probe is warned and not counted",
                'ID="bluefin-dakota"\n',
                {"podman-clean-transient.service": "exit-code"},
                {"podman-clean-transient.service": metacopy_busy},
                0,
                True,
                [],
            ),
            (
                "podman busy metacopy probe is warned on any image",
                'ID=bluefin\n',
                {"podman-clean-transient.service": "exit-code"},
                {"podman-clean-transient.service": metacopy_busy},
                0,
                True,
                [],
            ),
            (
                "another podman-clean-transient failure still fails",
                'ID="bluefin-dakota"\n',
                {"podman-clean-transient.service": "exit-code"},
                {"podman-clean-transient.service": "Error: reading storage failed\n"},
                1,
                False,
                ["podman-clean-transient.service"],
            ),
            (
                "the probe text with a timeout result still fails",
                'ID="bluefin-dakota"\n',
                {"podman-clean-transient.service": "timeout"},
                {"podman-clean-transient.service": metacopy_busy},
                1,
                False,
                ["podman-clean-transient.service"],
            ),
            (
                "another unit with the probe text still fails",
                'ID="bluefin-dakota"\n',
                {"systemd-journald.service": "exit-code"},
                {"systemd-journald.service": metacopy_busy},
                1,
                False,
                ["systemd-journald.service"],
            ),
        ]
        for (
            label,
            os_release,
            unit_results,
            unit_journals,
            expected_rc,
            expect_warning,
            fail_units,
        ) in cases:
            with self.subTest(label):
                rc, out = self.run_failed_units_check(
                    os_release, unit_results, unit_journals
                )
                self.assertEqual(rc, expected_rc, out)
                self.assertEqual("WARNING:" in out, expect_warning, out)
                for unit in fail_units:
                    self.assertIn(f"FAIL: unit failed: {unit}", out)
                if not fail_units:
                    self.assertNotIn("FAIL:", out)


class BootCompletion(unittest.TestCase):
    """tests/e2e-health.sh: a slow target first-boot install is not a failed boot."""

    HEALTH = (ROOT / "tests/e2e-health.sh").read_text()

    def verdict(self, state, jobs):
        """Run the real boot-completion check from e2e-health.sh with stubs."""
        start = self.HEALTH.index("only_target_first_boot_is_still_running() {")
        function = self.HEALTH[start : self.HEALTH.index("\n}\n", start) + 3]
        check = self.HEALTH[
            self.HEALTH.index('case "$state" in') :
            self.HEALTH.index("# ---- 2. Failed units")
        ]
        preamble = f"""set -u
fail=0
bad() {{ echo "FAIL: $*"; fail=1; }}
ok() {{ echo "OK: $*"; }}
TARGET_FIRST_BOOT_UNIT=flatpak-preinstall.service
state={shlex.quote(state)}
systemctl() {{
    if [ "$1" = list-jobs ]; then
        cat <<'JOBS'
{jobs}
JOBS
    fi
    return 0
}}
"""
        proc = subprocess.run(
            ["bash", "-c", preamble + function + check + 'exit "$fail"\n'],
            capture_output=True,
            text=True,
            check=False,
        )
        return proc.returncode, proc.stdout + proc.stderr

    def test_a_slow_first_boot_flatpak_install_is_reported_not_failed(self):
        for state in ["", "starting"]:
            with self.subTest(state=state):
                rc, out = self.verdict(
                    state, "448 flatpak-preinstall.service start running"
                )
                self.assertEqual(rc, 0, out)
                self.assertNotIn("FAIL:", out)

    def test_a_boot_waiting_on_anything_else_still_fails(self):
        cases = {
            "nothing queued": "",
            "a second job": (
                "448 flatpak-preinstall.service start running\n"
                "449 gdm.service start running"
            ),
            "another unit alone": "449 gdm.service start running",
            "the install is waiting for a restart": (
                "448 flatpak-preinstall.service start waiting"
            ),
            "the install is stopping": "448 flatpak-preinstall.service stop running",
        }
        for name, jobs in cases.items():
            with self.subTest(name):
                rc, out = self.verdict("", jobs)
                self.assertNotEqual(rc, 0, out)
                self.assertIn("FAIL:", out)

    def test_a_completed_boot_is_not_affected(self):
        for state in ["running", "degraded"]:
            with self.subTest(state=state):
                rc, out = self.verdict(state, "")
                self.assertEqual(rc, 0, out)
                self.assertNotIn("FAIL:", out)


if __name__ == "__main__":
    unittest.main()
