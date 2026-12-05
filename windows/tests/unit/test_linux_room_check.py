#!/usr/bin/env python3
"""The E2E checker for "Replace Windows" stage 1 (tests/e2e/linux-room-check.py)."""
import copy
import importlib.util
import json
from pathlib import Path
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[2]
CHECKER = ROOT / 'tests/e2e/linux-room-check.py'
spec = importlib.util.spec_from_file_location('linux_room_check', CHECKER)
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)

GIB = 1 << 30
MIB = 1 << 20
BEFORE = 159 * GIB + 512 * MIB
DISK_GB = 30
LINUX = '{0fc63daf-8483-4772-8e79-3d69d8477de4}'
C_GUID = '{33333333-3333-3333-3333-333333333333}'
BOOT = '44444444-4444-4444-4444-444444444444'
ROOT_GUID = '55555555-5555-5555-5555-555555555555'


def made_observation():
    room = GIB + DISK_GB * GIB + 16 * MIB
    after = (BEFORE - room) // MIB * MIB
    c_offset = 300 * MIB
    receipt = json.dumps({
        'schemaVersion': 1, 'diskGuid': '22222222-2222-2222-2222-222222222222',
        'sourceCPartitionGuid': C_GUID.strip('{}'), 'sourceCSizeBeforeBytes': BEFORE,
        'bootPartitionGuid': BOOT, 'bootSizeBytes': GIB,
        'rootPartitionGuid': ROOT_GUID, 'rootSizeBytes': DISK_GB * GIB,
        'partitionType': LINUX.strip('{}'), 'createdAt': '2026-12-04T00:00:00Z'})
    return {
        'cSize': after, 'cGuid': C_GUID, 'cOffset': c_offset,
        'partitions': [
            {'guid': C_GUID, 'type': '{ebd0a0a2-b9e5-4433-87c0-68b6b72699c7}', 'size': after, 'offset': c_offset, 'letter': 'C'},
            {'guid': '{' + BOOT + '}', 'type': LINUX, 'size': GIB, 'offset': c_offset + after, 'letter': ''},
            {'guid': '{' + ROOT_GUID + '}', 'type': LINUX, 'size': DISK_GB * GIB, 'offset': c_offset + after + GIB, 'letter': ''},
        ],
        'receipt': receipt, 'copy': receipt,
    }


def returned_observation():
    return {'cSize': BEFORE, 'cGuid': C_GUID, 'cOffset': 300 * MIB, 'receipt': '', 'copy': '',
            'partitions': [{'guid': C_GUID, 'type': '{ebd0a0a2-b9e5-4433-87c0-68b6b72699c7}', 'size': BEFORE, 'offset': 300 * MIB, 'letter': 'C'}]}


class MadeTests(unittest.TestCase):
    def test_a_room_that_matches_its_receipt_passes(self):
        self.assertEqual(module.check_made(BEFORE, made_observation(), DISK_GB), [])

    def test_each_broken_claim_fails(self):
        def partition(obs, index):
            return obs['partitions'][index]
        mutations = {
            'no receipt': lambda o: o.update(receipt=''),
            'copy differs': lambda o: o.update(copy=o['receipt'].replace('2026-12-04', '2026-12-05')),
            'copy missing': lambda o: o.update(copy=''),
            'C: not shrunk': lambda o: o.update(cSize=BEFORE),
            'C: shrunk too far': lambda o: o.update(cSize=o['cSize'] - 64 * MIB),
            'basic data type': lambda o: partition(o, 1).update(type='{ebd0a0a2-b9e5-4433-87c0-68b6b72699c7}'),
            'drive letter': lambda o: partition(o, 2).update(letter='E'),
            'root size': lambda o: partition(o, 2).update(size=29 * GIB),
            'boot before C:': lambda o: partition(o, 1).update(offset=MIB),
            'boot missing': lambda o: o['partitions'].pop(1),
            'root twice': lambda o: o['partitions'].append(copy.deepcopy(partition(o, 2))),
            'other Windows': lambda o: o.update(cGuid='{aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa}'),
        }
        for name, mutate in mutations.items():
            with self.subTest(name):
                observation = made_observation()
                mutate(observation)
                self.assertNotEqual(module.check_made(BEFORE, observation, DISK_GB), [])
        self.assertNotEqual(module.check_made(BEFORE + GIB, made_observation(), DISK_GB), [])
        self.assertNotEqual(module.check_made(BEFORE, made_observation(), DISK_GB + 1), [])


class ReturnedTests(unittest.TestCase):
    def test_space_given_back_passes(self):
        self.assertEqual(module.check_returned(BEFORE, made_observation(), returned_observation()), [])

    def test_each_broken_claim_fails(self):
        mutations = {
            'boot survives': lambda o: o['partitions'].append(made_observation()['partitions'][1]),
            'receipt survives': lambda o: o.update(receipt=made_observation()['receipt']),
            'C: not extended': lambda o: o.update(cSize=made_observation()['cSize']),
            'other Windows': lambda o: o.update(cGuid='{aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa}'),
        }
        for name, mutate in mutations.items():
            with self.subTest(name):
                observation = returned_observation()
                mutate(observation)
                self.assertNotEqual(module.check_returned(BEFORE, made_observation(), observation), [])
        self.assertNotEqual(module.check_returned(BEFORE, {'receipt': ''}, returned_observation()), [])


class CommandTests(unittest.TestCase):
    def run_checker(self, *args):
        return subprocess.run(['python3', str(CHECKER), *args], text=True, capture_output=True)

    def test_exit_codes(self):
        with tempfile.TemporaryDirectory() as directory:
            made = Path(directory, 'made.json')
            made.write_text(json.dumps(made_observation()))
            returned = Path(directory, 'returned.json')
            returned.write_text(json.dumps(returned_observation()))
            self.assertEqual(self.run_checker('made', str(BEFORE), str(made), str(DISK_GB)).returncode, 0)
            self.assertEqual(self.run_checker('returned', str(BEFORE), str(made), str(returned)).returncode, 0)
            self.assertEqual(self.run_checker('made', str(BEFORE), str(returned), str(DISK_GB)).returncode, 3)
            self.assertEqual(self.run_checker('made', 'x', str(made), str(DISK_GB)).returncode, 2)
            self.assertEqual(self.run_checker('made', str(BEFORE), str(Path(directory, 'absent.json')), '30').returncode, 2)


if __name__ == '__main__':
    unittest.main()
