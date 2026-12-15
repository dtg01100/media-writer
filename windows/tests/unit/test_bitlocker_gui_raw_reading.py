#!/usr/bin/env python3
"""The GUI BitLocker wait must print a raw C: reading whenever the fixture
readiness script gives none. Run 49416426220 waited 30 minutes with no
reading; the raw probe used to be an `elif` on the readiness call's exit
status, so a QGA call that returned 0 with no output skipped it."""
import os
import pathlib
import subprocess
import tempfile
import unittest

ROOT = pathlib.Path(__file__).resolve().parents[2]
FUNCTION = (ROOT / 'tests/e2e/lib/fixture-bitlocker.sh').read_text()
READY = 'bitlocker-fixture status=FullyEncrypted percentage=100 protection=On ready=True'
READING = 'bitlocker-fixture status=EncryptionInProgress percentage=42 protection=Off ready=False'


class GuiRawReading(unittest.TestCase):
    def run_wait(self, readiness_rc, readiness_out):
        with tempfile.TemporaryDirectory() as directory:
            script = r'''
set -Eeuo pipefail
now=100
date() { echo "$now"; }
deadline_in() { echo $((now+$1)); }
past_deadline() { [ "$now" -ge "$1" ]; }
sleep() { now=$((now+$1)); }
info() { printf 'INFO %s\n' "$*"; }
pass() { :; }
step() { :; }
fail() { :; }
infra_fail() { printf 'INFRA %s\n' "$*"; }
SCRIPT_DIR=.
WOOTC_E2E_BITLOCKER=on
export WOOTC_E2E_BITLOCKER
''' + FUNCTION + r'''
qga_powershell() {
    case "$1" in
      *KeyProtector*)
        printf '%s\n' 'recovery-protector=present'
        ;;
      *Get-WootcFixtureBitLockerReadiness*)
        local n=0
        [ ! -e "$TMP/reads" ] || n=$(<"$TMP/reads")
        n=$((n+1))
        printf '%s\n' "$n" > "$TMP/reads"
        if [ "$n" -ge 3 ]; then
          printf '%s\n' "$READY"
          return 0
        fi
        printf '%s\n' "$READINESS_OUT"
        return "$READINESS_RC"
        ;;
      *Get-BitLockerVolume*)
        printf 'raw\n' >> "$TMP/rawcalls"
        printf '%s\n' 'status=EncryptionInProgress percentage=42 protection=Off'
        ;;
    esac
}
gui_storage_query_probe() { :; }
gui_bitlocker_prepare_storage
'''
            env = dict(os.environ, TMP=directory, READY=READY,
                       READINESS_OUT=readiness_out,
                       READINESS_RC=str(readiness_rc))
            result = subprocess.run(['/bin/bash', '-c', script],
                                    capture_output=True, text=True, env=env)
            raw = pathlib.Path(directory, 'rawcalls')
            return result, raw.read_text() if raw.exists() else ''

    def test_zero_exit_with_no_output_still_prints_a_raw_reading(self):
        result, raw = self.run_wait(0, '')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(len(raw.splitlines()), 1)
        self.assertIn('C: raw reading: status=EncryptionInProgress percentage=42 protection=Off',
                      result.stdout)

    def test_zero_exit_with_malformed_output_still_prints_a_raw_reading(self):
        result, raw = self.run_wait(0, 'guest-ping alive')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(len(raw.splitlines()), 1)
        self.assertIn('C: raw reading: status=EncryptionInProgress percentage=42 protection=Off',
                      result.stdout)

    def test_non_zero_exit_still_prints_a_raw_reading(self):
        result, raw = self.run_wait(1, '')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(len(raw.splitlines()), 1)
        self.assertIn('C: raw reading: status=EncryptionInProgress percentage=42 protection=Off',
                      result.stdout)

    def test_a_well_formed_reading_needs_no_raw_probe(self):
        result, raw = self.run_wait(0, READING)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(raw, '')


if __name__ == '__main__':
    unittest.main()
