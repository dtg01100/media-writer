#!/usr/bin/env python3
"""Unit tests for native return observation QGA channel-loss handling (#237)."""
from pathlib import Path
import subprocess
import tempfile
import textwrap
import unittest

ROOT = Path(__file__).resolve().parents[2]
NATIVE_PROOF_SH = ROOT / 'tests/e2e/lib/native-proof.sh'
OEM_SUMMARY_SH = ROOT / 'tests/e2e/lib/oem-native-summary.sh'
GUI_NATIVE_SH = ROOT / 'tests/e2e/lib/gui-native.sh'
BUILD_SSH_SH = ROOT / 'tests/e2e/build-ssh-image.sh'
NIGHTLY_YML = ROOT.parent / '.github/workflows/windows-e2e-nightly.yml'


def run_bash(script: str, env_dir: Path) -> subprocess.CompletedProcess:
    full = textwrap.dedent(f"""\
        set -Eeuo pipefail
        STATE_DIR={str(env_dir)!r}
        NATIVE_PROOF_DIR="$STATE_DIR/proof"
        mkdir -p "$NATIVE_PROOF_DIR"
        NATIVE_PROOF_GUEST='C:\\ProgramData\\wootc-native-summary-test'
        NATIVE_PROOF_TASK='wootc-native-summary-test'
        WOOTC_QGA_TRANSPORT_EXIT=42
        source {str(NATIVE_PROOF_SH)!r}
        warn() {{ printf '[WARN] %s\\n' "$*" >&2; }}
        fail() {{ printf '[FAIL] %s\\n' "$*" >&2; printf 'fail\\n' >> "$STATE_DIR/events"; }}
        infra_fail() {{ printf '[INFRA] %s\\n' "$*" >&2; printf 'infra_fail\\n' >> "$STATE_DIR/events"; }}
        pass() {{ printf '[PASS] %s\\n' "$*"; printf 'pass\\n' >> "$STATE_DIR/events"; }}
        deadline_in() {{ echo 10; }}
        past_deadline() {{ return 1; }}
        sleep() {{ :; }}
        native_proof_schedule() {{ printf 'scheduled:%s\\n' "$1" >> "$STATE_DIR/events"; }}
        qga_probe() {{ return "${{PROBE_RC:-0}}"; }}
        qga_reconnect_cycle() {{
            printf 'reconnect\\n' >> "$STATE_DIR/events"
            return "${{RECONNECT_RC:-1}}"
        }}
        qga_channel_lost() {{
            printf 'channel_lost:%s\\n' "$1" >> "$STATE_DIR/events"
            infra_fail "CLASSIFICATION: qga-channel-lost ($1)"
        }}
        qga_call_retry() {{
            printf 'read:%s\\n' "$2" >> "$STATE_DIR/events"
            printf 'stub-content'
        }}
    """) + "\n" + textwrap.dedent(script)
    return subprocess.run(['bash', '-c', full], text=True, capture_output=True)


class NativeReturnObserverTests(unittest.TestCase):
    def test_guest_return_error_fails_without_channel_loss(self):
        with tempfile.TemporaryDirectory() as tmp:
            d = Path(tmp)
            res = run_bash("""
                qga_powershell() {
                    printf 'error:UIA journey timed out: installed-boot-summary\\r\\n'
                    return 0
                }
                native_proof_observe_return installed-boot-summary windows-return
            """, d)
            self.assertEqual(res.returncode, 1, res.stderr)
            self.assertIn('UIA journey timed out: installed-boot-summary', res.stderr)
            events = (d / 'events').read_text().splitlines()
            self.assertIn('fail', events)
            self.assertNotIn('reconnect', events)
            self.assertFalse(any(e.startswith('channel_lost:') for e in events), events)

    def test_observed_succeeds_even_when_poll_emits_stderr_noise(self):
        with tempfile.TemporaryDirectory() as tmp:
            d = Path(tmp)
            res = run_bash("""
                past_deadline() {
                    local n=0
                    [ -f "$STATE_DIR/ticks" ] && n=$(cat "$STATE_DIR/ticks")
                    n=$((n + 1))
                    echo "$n" > "$STATE_DIR/ticks"
                    [ "$n" -gt 2 ]
                }
                qga_powershell() {
                    printf 'WARNING: PowerShell profile noise\\r\\n' >&2
                    printf 'observed\\r\\n'
                    return 0
                }
                native_proof_observe_return installed-boot-summary windows-return
            """, d)
            self.assertEqual(res.returncode, 0, res.stderr)
            self.assertEqual((d / 'ticks').read_text().strip(), '1')
            self.assertTrue((d / 'proof/installed-boot-summary.uia.json').is_file())
            self.assertTrue((d / 'proof/windows-current-observation.json').is_file())
            events = (d / 'events').read_text().splitlines()
            self.assertNotIn('fail', events)
            self.assertFalse(any(e.startswith('channel_lost:') for e in events), events)

    def test_guest_return_error_detected_even_with_stderr_noise(self):
        with tempfile.TemporaryDirectory() as tmp:
            d = Path(tmp)
            res = run_bash("""
                past_deadline() {
                    local n=0
                    [ -f "$STATE_DIR/ticks" ] && n=$(cat "$STATE_DIR/ticks")
                    n=$((n + 1))
                    echo "$n" > "$STATE_DIR/ticks"
                    [ "$n" -gt 2 ]
                }
                qga_powershell() {
                    printf 'WARNING: container runtime stderr\\n' >&2
                    printf 'error:observer crashed\\r\\n'
                    return 0
                }
                native_proof_observe_return installed-boot-summary windows-return
            """, d)
            self.assertEqual(res.returncode, 1, res.stderr)
            self.assertEqual((d / 'ticks').read_text().strip(), '1')
            self.assertIn('observer crashed', res.stderr)
            events = (d / 'events').read_text().splitlines()
            self.assertIn('fail', events)
            self.assertNotIn('reconnect', events)

    def test_qga_transport_loss_runs_reconnect_and_classifies_channel_lost(self):
        """Nightly 47755423090: QEMU exited mid-poll; QGA failed with exit 42."""
        with tempfile.TemporaryDirectory() as tmp:
            d = Path(tmp)
            res = run_bash("""
                PROBE_RC=1
                RECONNECT_RC=1
                qga_powershell() {
                    printf 'qga: socket connection refused\\n' >&2
                    return 42
                }
                native_proof_observe_return installed-boot-summary windows-return
            """, d)
            self.assertEqual(res.returncode, 42, res.stderr)
            self.assertIn('exit 42', res.stderr)
            self.assertIn('socket connection refused', res.stderr)
            self.assertIn('qga-channel-lost', res.stderr)
            events = (d / 'events').read_text().splitlines()
            self.assertEqual(events.count('reconnect'), 1)
            self.assertTrue(any(e.startswith('channel_lost:') for e in events), events)
            self.assertNotIn('fail', events)

    def test_transient_qga_loss_recovers_after_one_reconnect(self):
        with tempfile.TemporaryDirectory() as tmp:
            d = Path(tmp)
            res = run_bash("""
                RECONNECT_RC=0
                qga_powershell() {
                    local n=0
                    [ -f "$STATE_DIR/calls" ] && n=$(cat "$STATE_DIR/calls")
                    n=$((n + 1))
                    echo "$n" > "$STATE_DIR/calls"
                    if [ "$n" -eq 1 ]; then
                        printf 'qga: transient EOF\\n' >&2
                        return 42
                    fi
                    printf 'observed\\r\\n'
                    return 0
                }
                native_proof_observe_return installed-boot-summary windows-return
            """, d)
            self.assertEqual(res.returncode, 0, res.stderr)
            events = (d / 'events').read_text().splitlines()
            self.assertEqual(events.count('reconnect'), 1)
            self.assertFalse(any(e.startswith('channel_lost:') for e in events), events)
            self.assertTrue((d / 'proof/installed-boot-summary.uia.json').is_file())
            self.assertTrue((d / 'proof/windows-current-observation.json').is_file())

    def test_live_channel_powershell_error_surfaces_exit_and_output(self):
        with tempfile.TemporaryDirectory() as tmp:
            d = Path(tmp)
            res = run_bash("""
                PROBE_RC=0
                qga_powershell() {
                    printf 'Access is denied\\n' >&2
                    return 1
                }
                native_proof_observe_return installed-boot-summary windows-return
            """, d)
            self.assertEqual(res.returncode, 1, res.stderr)
            self.assertIn('exit 1', res.stderr)
            self.assertIn('Access is denied', res.stderr)
            events = (d / 'events').read_text().splitlines()
            self.assertIn('fail', events)
            self.assertNotIn('reconnect', events)
            self.assertFalse(any(e.startswith('channel_lost:') for e in events), events)

    def test_timeout_with_dead_channel_classifies_channel_lost(self):
        with tempfile.TemporaryDirectory() as tmp:
            d = Path(tmp)
            res = run_bash("""
                PROBE_RC=1
                RECONNECT_RC=1
                past_deadline() { return 0; }
                native_proof_observe_return installed-boot-summary windows-return
            """, d)
            self.assertEqual(res.returncode, 42, res.stderr)
            events = (d / 'events').read_text().splitlines()
            self.assertEqual(events.count('reconnect'), 1)
            self.assertTrue(any(e.startswith('channel_lost:') for e in events), events)
            self.assertNotIn('fail', events)

    def test_timeout_with_live_channel_fails_without_channel_loss(self):
        with tempfile.TemporaryDirectory() as tmp:
            d = Path(tmp)
            res = run_bash("""
                PROBE_RC=0
                past_deadline() { return 0; }
                native_proof_observe_return installed-boot-summary windows-return
            """, d)
            self.assertEqual(res.returncode, 1, res.stderr)
            events = (d / 'events').read_text().splitlines()
            self.assertIn('fail', events)
            self.assertNotIn('reconnect', events)
            self.assertFalse(any(e.startswith('channel_lost:') for e in events), events)

    def test_artifact_read_failure_on_dead_channel_classifies_channel_lost(self):
        with tempfile.TemporaryDirectory() as tmp:
            d = Path(tmp)
            res = run_bash("""
                PROBE_RC=1
                RECONNECT_RC=1
                qga_powershell() { printf 'observed\\r\\n'; return 0; }
                qga_call_retry() { return 42; }
                native_proof_observe_return installed-boot-summary
            """, d)
            self.assertEqual(res.returncode, 42, res.stderr)
            events = (d / 'events').read_text().splitlines()
            self.assertEqual(events.count('reconnect'), 1)
            self.assertTrue(any(e.startswith('channel_lost:') for e in events), events)
            self.assertNotIn('fail', events)

    def test_oem_summary_gate_propagates_channel_loss_without_product_fail(self):
        with tempfile.TemporaryDirectory() as tmp:
            d = Path(tmp)
            record = d / 'observed.json'
            record.write_text(
                '{"current":{"kernel":"6.12","bootId":"b",'
                '"image":{"sourceRef":"ghcr.io/x/y:z"},'
                '"bridge":{"boundFolders":1,"matchedUsers":1}}}'
            )
            script = textwrap.dedent(f"""\
                set -Eeuo pipefail
                STATE_DIR={str(d)!r}
                source {str(GUI_NATIVE_SH)!r}
                source {str(OEM_SUMMARY_SH)!r}
                SCRIPT_DIR={str(ROOT / 'tests/e2e')!r}
                FIRSTBOOT_RECORD_FILE={str(record)!r}
                NATIVE_SETUP_ASSET=wootc-Installer-Setup.exe
                NATIVE_SETUP_BRAND=wootc
                NATIVE_BRAND=wootc
                NATIVE_BUNDLE_PARENT="wootc Native"
                GUI_ACCOUNT_RESTART=false
                WOOTC_QGA_TRANSPORT_EXIT=42
                fail() {{ printf '[FAIL] %s\\n' "$*" >&2; printf 'fail\\n' >> "$STATE_DIR/events"; }}
                infra_fail() {{ printf '[INFRA] %s\\n' "$*" >&2; printf 'infra_fail\\n' >> "$STATE_DIR/events"; }}
                pass() {{ printf '[PASS] %s\\n' "$*"; printf 'pass\\n' >> "$STATE_DIR/events"; }}
                qga_windows_probe() {{ return 0; }}
                gui_prepare_account() {{ return 0; }}
                native_summary_capture() {{ return 42; }}
                verify_oem_native_summary
            """)
            res = subprocess.run(['bash', '-c', script], text=True, capture_output=True)
            self.assertEqual(res.returncode, 1, res.stderr)
            events = (d / 'events').read_text().splitlines()
            self.assertEqual(events, ['infra_fail'])

    def test_entrypoint_wrapper_logs_exit_status_and_utc_timestamp(self):
        text = BUILD_SSH_SH.read_text()
        self.assertIn('/run/entry.sh || rc=$?', text)
        self.assertIn('rc=$rc', text)
        self.assertIn('date -u', text)

    def test_nightly_workflow_wires_single_shot_flake_retry(self):
        text = NIGHTLY_YML.read_text()
        self.assertIn('flake_retry:', text)
        self.assertIn("needs.e2e.result == 'failure'", text)
        self.assertIn("needs.e2e.outputs.flake_verdict != ''", text)
        self.assertIn("inputs.flake_retry == ''", text)
        self.assertIn('-f flake_retry=1', text)
        try:
            import yaml  # type: ignore
        except ImportError:
            return
        parsed = yaml.safe_load(text)
        self.assertIn('flake-retry', parsed['jobs'])
        self.assertEqual(parsed['jobs']['flake-retry']['permissions'], {'actions': 'write'})


if __name__ == '__main__':
    unittest.main()
