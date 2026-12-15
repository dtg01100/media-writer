#!/usr/bin/env python3
"""The stage 3 E2E checker (tests/e2e/linux-graduation-check.py) goes red on
each claim it exists for."""
import importlib.util
import json
from pathlib import Path
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[2]
spec = importlib.util.spec_from_file_location('check', ROOT / 'tests/e2e/linux-graduation-check.py')
check = importlib.util.module_from_spec(spec)
spec.loader.exec_module(check)

BOOT = 'bbbbbbbb-0000-0000-0000-000000000002'
ROOTP = 'cccccccc-0000-0000-0000-000000000003'
NATIVE = '0f0f0f0f-9999-4999-8999-999999999999'


def record(**changes):
    value = {'schemaVersion': 1, 'state': 'graduated', 'bootPartitionGuid': BOOT, 'rootPartitionGuid': ROOTP,
             'filesystem': 'xfs', 'sourceBootUuid': '0b0b0b0b-1111-4111-8111-111111111111',
             'sourceRootUuid': '0f0f0f0f-2222-4222-8222-222222222222',
             'nativeBootUuid': '0b0b0b0b-9999-4999-8999-999999999999', 'nativeRootUuid': NATIVE}
    value.update(changes)
    return value


ROOM = {'bootPartitionGuid': BOOT, 'rootPartitionGuid': ROOTP}
GOOD = {'cmdline': 'BOOT_IMAGE=/x root=UUID=%s rw wootc.host_uuid=1234' % NATIVE, 'root_source': '/dev/vda4',
        'root_partuuid': ROOTP, 'root_uuid': NATIVE, 'loop_devices': '0'}


class GraduationCheckTests(unittest.TestCase):
    def test_graduated_record_passes(self):
        self.assertEqual(check.check_graduated(record(), ROOM), [])

    def test_graduated_record_claims(self):
        for bad in (record(state='failed', reason='x'), record(rootPartitionGuid=BOOT),
                    record(nativeRootUuid=record()['sourceRootUuid']), record(nativeBootUuid='')):
            self.assertTrue(check.check_graduated(bad, ROOM), bad)
        self.assertTrue(check.check_graduated(None, ROOM))

    def test_composefs_record_moves_root_only(self):
        composefs = record(filesystem='ext4', sourceBootUuid='', nativeBootUuid='')
        self.assertEqual(check.check_graduated(composefs, ROOM), [])
        self.assertEqual(check.check_native(dict(GOOD), composefs, ROOM), [])
        # Root still needs a UUID of its own.
        self.assertTrue(check.check_graduated(dict(composefs, nativeRootUuid=composefs['sourceRootUuid']), ROOM))
        self.assertTrue(check.check_graduated(dict(composefs, nativeRootUuid=''), ROOM))

    def test_native_boot_passes(self):
        self.assertEqual(check.check_native(dict(GOOD), record(), ROOM), [])

    def test_native_boot_claims(self):
        for key, value in (('cmdline', GOOD['cmdline'] + ' loop=/wootc/disks/root.disk'),
                           ('cmdline', GOOD['cmdline'].replace(NATIVE, '0f0f0f0f-2222-4222-8222-222222222222')),
                           ('root_source', '/dev/loop0p3'), ('root_partuuid', BOOT),
                           ('root_uuid', '0f0f0f0f-2222-4222-8222-222222222222'), ('loop_devices', '1')):
            observation = dict(GOOD, **{key: value})
            self.assertTrue(check.check_native(observation, record(), ROOM), (key, value))

    def test_command_line_interface(self):
        with tempfile.TemporaryDirectory() as tmp:
            r, room, obs = Path(tmp, 'r.json'), Path(tmp, 'room.json'), Path(tmp, 'obs.txt')
            r.write_text(json.dumps(record()))
            room.write_text(json.dumps(ROOM))
            obs.write_text(''.join('%s=%s\n' % kv for kv in GOOD.items()))
            self.assertEqual(check.main(['x', 'graduated', str(r), str(room)]), 0)
            self.assertEqual(check.main(['x', 'native', str(obs), str(r), str(room)]), 0)
            obs.write_text('cmdline=loop=/x\n')
            self.assertEqual(check.main(['x', 'native', str(obs), str(r), str(room)]), 3)
            self.assertEqual(check.main(['x']), 2)

    def _run_plain_uninstall_step(self, guid, uninstall_exit, entry_present, native_present, remove_linux_exit=3,
                                  remove_partition_exit=3):
        obs_lines = ''.join('%s=%s\n' % kv for kv in GOOD.items())
        room_json = json.dumps(ROOM)
        kept_json = json.dumps({'receipt': True, 'partitions': [{'guid': BOOT}, {'guid': ROOTP}]})
        rec_json = json.dumps(record())
        bootseq_guid = guid or '{00000000-0000-0000-0000-000000000000}'
        entry_val = 'True' if entry_present else 'False'
        native_val = 'True' if native_present else 'False'
        with tempfile.TemporaryDirectory() as tmp:
            script = f'''set -Eeuo pipefail
ARTIFACT_DIR="{tmp}"
SCRIPT_DIR="{ROOT}/tests/e2e"
cat > "$ARTIFACT_DIR/room.json" <<'JSON'
{room_json}
JSON
cat > "$ARTIFACT_DIR/kept.json" <<'JSON'
{kept_json}
JSON
step() {{ :; }}
pass() {{ echo "PASS:$1"; }}
info() {{ :; }}
product_pass() {{ echo "PRODUCT_PASS:$1"; }}
product_fail() {{ echo "PRODUCT_FAIL:$1"; }}
infra_fail() {{ echo "INFRA_FAIL:$1"; }}
deadline_in() {{ echo 9999999999; }}
past_deadline() {{ return 1; }}
qga_wait_down() {{ return 0; }}
qga_linux_probe() {{ return 0; }}
qga_windows_probe() {{ return 1; }}
qga_wait_windows() {{ return 0; }}
p2_reboot_observe() {{ echo down; }}
linux_room_observe() {{ cp "$ARTIFACT_DIR/kept.json" "$1"; }}
qga_call() {{
    case "$*" in
        *linux-graduation.json*) cat <<'JSON'
{rec_json}
JSON
            ;;
        *linux-room.json*) cat "$ARTIFACT_DIR/room.json" ;;
        *cmdline=*) cat <<'OBS'
{obs_lines}OBS
            ;;
        *findmnt*) echo /dev/loop0p3 ;;
        *ActiveState*) echo inactive ;;
        *) ;;
    esac
}}
qga_powershell() {{
    case "$1" in
        *"wootc.exe graduate"*) echo "graduation armed" ;;
        *"enum {{fwbootmgr}}"*) echo "bootsequence {bootseq_guid}" ;;
        *"uninstall -remove-partition"*) echo "uninstall: refused"; echo "EXIT={remove_partition_exit}" ;;
        *"wootc.exe uninstall -remove-linux 2>&1"*) echo "uninstall: refused"; echo "EXIT={remove_linux_exit}" ;;
        *"wootc.exe uninstall 2>&1"*) echo "uninstall: refused"; echo "EXIT={uninstall_exit}" ;;
        *"native-vmlinuz"*)
            case "$1" in
                *'$guid -and ($fw -match [regex]::Escape($guid))'*)
                    if [ -z "{guid}" ]; then
                        echo "ENTRY=False"
                    else
                        echo "ENTRY={entry_val}"
                    fi
                    ;;
                *)
                    if [ -z "{guid}" ]; then
                        echo "ENTRY=True"
                    else
                        echo "ENTRY={entry_val}"
                    fi
                    ;;
            esac
            echo "NATIVE={native_val}"
            ;;
        *) ;;
    esac
}}
source "{ROOT}/tests/e2e/lib/linux-graduation.sh"
linux_graduation_check "{guid}" "C:" ":"
'''
            res = subprocess.run(['bash', '-c', script], capture_output=True, text=True, check=True)
            return res.stdout

    def test_plain_uninstall_step_passes_and_catches_counterexamples(self):
        good_guid = '{11111111-2222-3333-4444-555555555555}'
        out = self._run_plain_uninstall_step(good_guid, 3, True, True)
        self.assertIn('PRODUCT_PASS:linux-room-kept', out)
        self.assertIn('PRODUCT_PASS:linux-uninstall-kept', out)
        self.assertNotIn('PRODUCT_FAIL:', out)

        for bad_args in (
            (good_guid, 0, True, True),
            (good_guid, 1, True, True),
            (good_guid, 3, True, True, 0),
            (good_guid, 3, True, True, 1),
            (good_guid, 3, True, True, 3, 0),
            (good_guid, 3, True, True, 3, 1),
            ('', 3, True, True),
            (good_guid, 3, False, True),
            (good_guid, 3, True, False),
        ):
            out = self._run_plain_uninstall_step(*bad_args)
            self.assertNotIn('PRODUCT_PASS:linux-uninstall-kept', out, bad_args)
            self.assertIn('PRODUCT_FAIL:', out, bad_args)



if __name__ == '__main__':
    unittest.main()
