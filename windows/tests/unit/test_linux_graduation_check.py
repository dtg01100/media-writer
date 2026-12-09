#!/usr/bin/env python3
"""The stage 3 E2E checker (tests/e2e/linux-graduation-check.py) goes red on
each claim it exists for."""
import importlib.util
import json
from pathlib import Path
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


if __name__ == '__main__':
    unittest.main()
