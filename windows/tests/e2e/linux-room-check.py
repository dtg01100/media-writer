#!/usr/bin/env python3
"""Hold "Replace Windows" stage 1 (media-writer#35) to its claims.

usage: linux-room-check.py made <c-size-before> <observation.json> <disk-gb>
       linux-room-check.py returned <c-size-before> <made-observation.json> <observation.json>

The observation is what LINUX_ROOM_OBSERVE (run-e2e.sh) prints in the guest:
the size and GUID of C:, every partition on its disk, the receipt in
ProgramData and the copy for Linux under \\wootc\\install. The checker never
trusts the receipt alone: each GUID it names must be a real partition of the
Linux type, of the right size, with no drive letter, after C:.

"made": C: shrank by the room (1 GiB /boot + disk-gb GiB root, plus at most
the 16 MiB alignment slack), the receipt and its copy are identical, and the
receipt records the size C: had before.
"returned": after uninstall with -remove-partition, neither GUID of the made
observation exists, the receipt is gone, and C: has its size from before.
Exit 0 passes; exit 3 prints each violated claim; exit 2 is a usage error.
"""
import json
import sys

GIB = 1 << 30
MIB = 1 << 20
LINUX_TYPE = '0fc63daf-8483-4772-8e79-3d69d8477de4'
BOOT_BYTES = GIB
SLACK_BYTES = 16 * MIB


def _guid(value):
    return str(value or '').strip().strip('{}').lower()


def _receipt(text):
    if not text:
        return None
    try:
        value = json.loads(text)
    except ValueError:
        return None
    return value if isinstance(value, dict) else None


def check_made(before, observation, disk_gb):
    problems = []
    receipt = _receipt(observation.get('receipt'))
    copy = _receipt(observation.get('copy'))
    if receipt is None:
        return ['the ProgramData receipt linux-room.json is missing or unreadable']
    if copy is None:
        problems.append('the copy for Linux (\\wootc\\install\\linux-room.json) is missing or unreadable')
    elif copy != receipt:
        problems.append('the copy for Linux differs from the ProgramData receipt')
    if receipt.get('sourceCSizeBeforeBytes') != before:
        problems.append('the receipt does not record the size C: had before the install')
    if _guid(receipt.get('sourceCPartitionGuid')) != _guid(observation.get('cGuid')):
        problems.append('the receipt names another Windows partition')
    if _guid(receipt.get('partitionType')) != LINUX_TYPE:
        problems.append('the receipt names another partition type')
    root_bytes = disk_gb * GIB
    room = BOOT_BYTES + root_bytes
    after = observation.get('cSize')
    if not isinstance(after, int) or not room <= before - after < room + SLACK_BYTES + MIB:
        problems.append(f'C: did not shrink by the room: before {before}, after {after}, room {room}')
    partitions = observation.get('partitions') or []
    c_offset = observation.get('cOffset', 0)
    for name, size in (('boot', BOOT_BYTES), ('root', root_bytes)):
        guid = _guid(receipt.get(f'{name}PartitionGuid'))
        hits = [p for p in partitions if _guid(p.get('guid')) == guid]
        if len(hits) != 1:
            problems.append(f'the {name} partition of the receipt is not exactly one partition on the disk')
            continue
        part = hits[0]
        if _guid(part.get('type')) != LINUX_TYPE:
            problems.append(f'the {name} partition is not of the Linux filesystem type')
        if part.get('size') != size or receipt.get(f'{name}SizeBytes') != size:
            problems.append(f'the {name} partition has size {part.get("size")}, not {size}')
        if part.get('letter'):
            problems.append(f'the {name} partition has a drive letter')
        if not isinstance(part.get('offset'), int) or part['offset'] <= c_offset:
            problems.append(f'the {name} partition is not after C:')
    return problems


def check_returned(before, made, observation):
    problems = []
    receipt = _receipt(made.get('receipt')) or {}
    guids = {_guid(receipt.get('bootPartitionGuid')), _guid(receipt.get('rootPartitionGuid'))} - {''}
    if len(guids) != 2:
        return ['the made observation names no two Linux partitions to look for']
    present = {_guid(p.get('guid')) for p in observation.get('partitions') or []}
    for guid in sorted(guids & present):
        problems.append(f'partition {guid} still exists after the uninstall')
    if observation.get('receipt'):
        problems.append('the ProgramData receipt linux-room.json survived the uninstall')
    if observation.get('cSize') != before:
        problems.append(f'C: has size {observation.get("cSize")}, not its earlier {before}')
    if _guid(observation.get('cGuid')) != _guid(made.get('cGuid')):
        problems.append('C: is another partition than before')
    return problems


def _load(path):
    with open(path, encoding='utf-8-sig') as stream:
        value = json.load(stream)
    if not isinstance(value, dict):
        raise ValueError('observation is not an object')
    return value


def main(argv):
    try:
        if len(argv) != 5 or argv[1] not in ('made', 'returned'):
            raise ValueError('usage: linux-room-check.py made|returned <c-size-before> <json> <disk-gb|json>')
        before = int(argv[2])
        if argv[1] == 'made':
            problems = check_made(before, _load(argv[3]), int(argv[4]))
        else:
            problems = check_returned(before, _load(argv[3]), _load(argv[4]))
    except (ValueError, OSError) as error:
        print(error, file=sys.stderr)
        return 2
    for problem in problems:
        print(problem)
    return 3 if problems else 0


if __name__ == '__main__':
    sys.exit(main(sys.argv))
