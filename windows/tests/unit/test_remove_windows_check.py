#!/usr/bin/env python3
"""The stage 4 E2E checker (tests/e2e/remove-windows-check.py) goes red on
each claim it exists for."""
import importlib.util
import json
from pathlib import Path
import unittest

ROOT = Path(__file__).resolve().parents[2]
spec = importlib.util.spec_from_file_location('check', ROOT / 'tests/e2e/remove-windows-check.py')
check = importlib.util.module_from_spec(spec)
spec.loader.exec_module(check)

GIB = 1 << 30
C = 'aaaaaaaa-0000-0000-0000-000000000001'
ROOM = {'sourceCPartitionGuid': C, 'sourceCSizeBeforeBytes': 120 * GIB, 'bootSizeBytes': 2 * GIB, 'rootSizeBytes': 30 * GIB}
STATE = {'stage': 'done', 'varPartUuid': 'dddddddd-0000-0000-0000-000000000007', 'varFsUuid': '0a0a0a0a-9999-4999-8999-999999999999'}
GPT = {'partitiontable': {'partitions': [
    {'node': '/dev/sda1', 'uuid': 'E1', 'type': 'C12A7328-F81F-11D2-BA4B-00A0C93EC93B'},
    {'node': '/dev/sda4', 'uuid': 'B', 'type': '0FC63DAF-8483-4772-8E79-3D69D8477DE4'},
    {'node': '/dev/sda5', 'uuid': 'R', 'type': '0FC63DAF-8483-4772-8E79-3D69D8477DE4'},
    {'node': '/dev/sda7', 'uuid': STATE['varPartUuid'].upper(), 'type': '0FC63DAF-8483-4772-8E79-3D69D8477DE4'}]}}


def observed(**changes):
    v = {'cmdline': 'BOOT_IMAGE=/EFI/wootc/native-vmlinuz root=UUID=r rw', 'gpt': json.dumps(GPT),
         'var_source': '/dev/sda7', 'var_partuuid': STATE['varPartUuid'], 'var_fsuuid': STATE['varFsUuid'],
         'home_source': '/dev/sda7', 'home_size': str(87 * GIB), 'loop_devices': '0', 'host_mount': '',
         'esp_microsoft': 'absent', 'userdata': 'seeded RUN-1'}
    v.update(changes)
    efi = changes.pop('efi', None) if 'efi' in changes else None
    lines = ['%s=%s' % kv for kv in v.items() if kv[0] != 'efi']
    lines += ['efi=' + e for e in (efi or ['BootOrder: 0003,0004', 'Boot0003* wootc\tHD(1,GPT)/File(\\EFI\\fedora\\shimx64.efi)',
                                           'Boot0004* UEFI disk\tPciRoot(0x0)'])]
    return '\n'.join(lines) + '\n'


class RemoveWindowsCheckTests(unittest.TestCase):
    def test_a_removed_windows_passes(self):
        self.assertEqual(check.check(observed(), STATE, ROOM, 'RUN-1'), [])

    def test_each_claim(self):
        bad_gpt = json.loads(json.dumps(GPT))
        bad_gpt['partitiontable']['partitions'].append({'node': '/dev/sda3', 'uuid': C.upper(), 'type': 'EBD0A0A2-B9E5-4433-87C0-68B6B72699C7'})
        winre = json.loads(json.dumps(GPT))
        winre['partitiontable']['partitions'].append({'node': '/dev/sda6', 'uuid': 'W', 'type': 'DE94BBA4-06D1-4D40-A16A-BFD50179D6AC'})
        cases = {
            'C: remains': observed(gpt=json.dumps(bad_gpt)),
            'WinRE remains': observed(gpt=json.dumps(winre)),
            'no GPT': observed(gpt=''),
            'Windows entry': observed(efi=['BootOrder: 0003', 'Boot0003* wootc\tFile(\\EFI\\fedora\\shimx64.efi)',
                                           'Boot0001* Windows Boot Manager\tFile(\\EFI\\Microsoft\\Boot\\bootmgfw.efi)']),
            'Windows first': observed(efi=['BootOrder: 0004,0003', 'Boot0003* wootc\tFile(\\EFI\\fedora\\shimx64.efi)', 'Boot0004* disk\tPciRoot(0x0)']),
            'EFI Microsoft': observed(esp_microsoft='present'),
            'other /var': observed(var_partuuid='x'),
            'other /var filesystem': observed(var_fsuuid='x'),
            'home not on /var': observed(home_source='/dev/sda5'),
            'small /var': observed(home_size=str(10 * GIB)),
            'no file': observed(userdata=''),
            'loop boot': observed(cmdline='root=UUID=r loop=/wootc/disks/root.disk'),
            'Windows mounted': observed(host_mount='/dev/sda3'),
        }
        for name, text in cases.items():
            self.assertTrue(check.check(text, STATE, ROOM, 'RUN-1'), name)
        self.assertTrue(check.check(observed(), dict(STATE, stage='var-armed'), ROOM, 'RUN-1'))

    def test_usage(self):
        self.assertEqual(check.main(['x']), 2)


if __name__ == '__main__':
    unittest.main()
