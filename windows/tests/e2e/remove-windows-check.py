#!/usr/bin/env python3
"""Hold "Remove Windows" (stage 4 of media-writer#35) to its claims.

usage: remove-windows-check.py <observed.txt> <remove-windows.json> <linux-room.json> <run-id>

observed.txt is what lib/remove-windows.sh rw_observe printed in the Linux
guest (key=value lines; efi= lines are `efibootmgr -v`; gpt= is `sfdisk -J`).
The claims:
  - the C: of the room receipt, every MSR and every WinRE are gone from the
    disk; no Windows Boot Manager firmware entry and no EFI\\Microsoft remain;
    the first entry of BootOrder starts a shim;
  - /var is the partition stage 4 made (its PARTUUID and filesystem UUID),
    /var/home lives on it, and it holds about the space C: had;
  - the file seeded in Windows Documents is in the Linux home folder;
  - this boot is native: no loop=, no wootc.host_uuid=, nothing from Windows.
Exit 0 passes; exit 3 prints each violated claim; exit 2 is a usage error.
"""
import json
import sys

GIB = 1 << 30
MSR = 'e3c9e316-0b5c-4db8-817d-f92df00215ae'
WINRE = 'de94bba4-06d1-4d40-a16a-bfd50179d6ac'


def parse(text):
    values, efi = {}, []
    for line in text.splitlines():
        key, sep, value = line.partition('=')
        if not sep:
            continue
        if key == 'efi':
            efi.append(value)
        elif key not in values:
            values[key] = value.strip()
    return values, efi


def check(observed_text, state, room, run_id):
    values, efi = parse(observed_text)
    problems = []
    try:
        parts = json.loads(values.get('gpt') or '{}').get('partitiontable', {}).get('partitions', [])
    except ValueError:
        parts = None
    if not parts:
        problems.append('the GPT of the Linux disk could not be read')
        parts = []
    c_guid = str(room.get('sourceCPartitionGuid', '')).lower()
    for p in parts:
        uuid, ptype = str(p.get('uuid', '')).lower(), str(p.get('type', '')).lower()
        if uuid == c_guid:
            problems.append('the Windows partition C: is still on the disk')
        if ptype in (MSR, WINRE):
            problems.append('a Windows partition of type %s is still on the disk (%s)' % (ptype, p.get('node')))
    order = next((e.split(':', 1)[1].strip().split(',') for e in efi if e.startswith('BootOrder:')), [])
    entries = {e[4:8]: e for e in efi if e.startswith('Boot') and len(e) > 8 and e[4:8].isalnum()}
    if any('\\efi\\microsoft\\boot\\bootmgfw.efi' in e.lower() for e in efi):
        problems.append('a Windows Boot Manager firmware entry remains')
    if not order or 'shim' not in entries.get(order[0], '').lower():
        problems.append('the first firmware boot entry does not start the Linux shim')
    if values.get('esp_microsoft') != 'absent':
        problems.append('EFI\\Microsoft remains on the ESP')
    if values.get('var_partuuid', '').lower() != str(state.get('varPartUuid', '')).lower():
        problems.append('/var is not the partition stage 4 made')
    if values.get('var_fsuuid', '').lower() != str(state.get('varFsUuid', '')).lower():
        problems.append('/var does not carry the filesystem stage 4 made')
    if not values.get('home_source') or values.get('home_source') != values.get('var_source'):
        problems.append('/var/home is not on the new /var partition')
    freed = room.get('sourceCSizeBeforeBytes', 0) - room.get('bootSizeBytes', 0) - room.get('rootSizeBytes', 0)
    try:
        home = int(values.get('home_size', '0'))
    except ValueError:
        home = 0
    if freed <= 0 or home < (freed - 4 * GIB) * 0.9:
        problems.append('/var/home has %d bytes, not about the %d bytes of C:' % (home, freed))
    if run_id not in values.get('userdata', ''):
        problems.append('the Windows Documents file is not in the Linux home folder')
    cmdline = values.get('cmdline', '').split()
    if any(a.startswith(('loop=', 'wootc.host_uuid=')) for a in cmdline) or not cmdline:
        problems.append('this boot still names root.disk or the Windows volume')
    if values.get('loop_devices') not in ('0', '') or values.get('host_mount'):
        problems.append('root.disk or the Windows volume is still attached')
    if state.get('stage') != 'done':
        problems.append('the stage record says %r, not done' % state.get('stage'))
    return problems


def main(argv):
    if len(argv) != 5:
        print(__doc__, file=sys.stderr)
        return 2
    try:
        observed = open(argv[1], encoding='utf-8', errors='replace').read()
        state = json.load(open(argv[2], encoding='utf-8'))
        room = json.load(open(argv[3], encoding='utf-8-sig'))
    except (OSError, ValueError) as error:
        print('cannot read the evidence: %s' % error)
        return 3
    problems = check(observed, state, room, argv[4])
    for p in problems:
        print(p)
    return 3 if problems else 0


if __name__ == '__main__':
    sys.exit(main(sys.argv))
