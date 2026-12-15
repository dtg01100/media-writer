#!/usr/bin/env python3
"""Hold "Replace Windows" stage 3 (media-writer#35) to its claims.

usage: linux-graduation-check.py graduated <record.json> <room.json>
       linux-graduation-check.py native <observation.txt> <record.json> <room.json>

"graduated": the record that the Phase 2 initramfs wrote (wootc-graduate)
says "graduated", names the two partitions of linux-room.json, and gives each
copy a UUID of its own. A composefs system (Bluefin Dakota) moves root only:
its record has an empty /boot pair, and the /boot partition stays empty.
"native": what the native boot printed about itself (key=value lines:
cmdline, root_source, root_partuuid, root_uuid) shows a root that is the
root partition of the room, by PARTUUID and by the UUID the record names,
with no loop= and no root.disk attached.
Exit 0 passes; exit 3 prints each violated claim; exit 2 is a usage error.
"""
import json
import re
import sys

UUID = re.compile(r'^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$')


def _load(path):
    try:
        with open(path, encoding='utf-8-sig') as stream:
            value = json.load(stream)
    except (OSError, ValueError):
        return None
    return value if isinstance(value, dict) else None


def check_graduated(record, room):
    if record is None:
        return ['the graduation record is missing or unreadable']
    if room is None:
        return ['linux-room.json is missing or unreadable']
    problems = []
    if record.get('state') != 'graduated':
        problems.append('the record says %r, not graduated (reason: %s)' % (record.get('state'), record.get('reason', '')))
    for key in ('bootPartitionGuid', 'rootPartitionGuid'):
        if str(record.get(key, '')).lower() != str(room.get(key, '')).lower():
            problems.append('the record names another %s than linux-room.json' % key)
    pairs = [('nativeBootUuid', 'sourceBootUuid'), ('nativeRootUuid', 'sourceRootUuid')]
    if not record.get('sourceBootUuid') and not record.get('nativeBootUuid') and not record.get('bootFilesystem'):
        pairs = pairs[1:]  # composefs: root only
    for native, source in pairs:
        if not UUID.match(str(record.get(native, ''))):
            problems.append('the record has no valid %s' % native)
        elif record.get(native) == record.get(source):
            problems.append('the copy kept the UUID of root.disk (%s)' % native)
    return problems


def parse_observation(text):
    values = {}
    for line in text.splitlines():
        key, sep, value = line.partition('=')
        if sep and key and key not in values:
            values[key.strip()] = value.strip()
    return values


def check_native(observation, record, room):
    problems = check_graduated(record, room)
    if problems:
        return problems
    cmdline = observation.get('cmdline', '').split()
    source = observation.get('root_source', '')
    if not cmdline:
        problems.append('the native boot reported no kernel command line')
    if any(arg.startswith('loop=') for arg in cmdline):
        problems.append('the native boot has loop= on its command line')
    if any(arg.startswith('wootc.graduate=') for arg in cmdline):
        problems.append('the native boot ran the move again')
    if 'root=UUID=' + record['nativeRootUuid'] not in cmdline:
        problems.append('the native boot does not ask for root=UUID=%s' % record['nativeRootUuid'])
    if not source or source.startswith('/dev/loop'):
        problems.append('the root is %r, not a partition of the disk' % source)
    if observation.get('root_partuuid', '').lower() != str(room.get('rootPartitionGuid', '')).lower():
        problems.append('the root partition is %r, not the root partition of linux-room.json' % observation.get('root_partuuid'))
    if observation.get('root_uuid', '').lower() != record['nativeRootUuid']:
        problems.append('the root filesystem is %r, not the copy the record names' % observation.get('root_uuid'))
    if observation.get('loop_devices', '0') not in ('', '0'):
        problems.append('a loop device is attached on the native boot')
    return problems


def main(argv):
    if len(argv) == 4 and argv[1] == 'graduated':
        problems = check_graduated(_load(argv[2]), _load(argv[3]))
    elif len(argv) == 5 and argv[1] == 'native':
        try:
            with open(argv[2], encoding='utf-8', errors='replace') as stream:
                observation = parse_observation(stream.read())
        except OSError:
            observation = {}
        problems = check_native(observation, _load(argv[3]), _load(argv[4]))
    else:
        print(__doc__, file=sys.stderr)
        return 2
    for problem in problems:
        print(problem)
    return 3 if problems else 0


if __name__ == '__main__':
    sys.exit(main(sys.argv))
