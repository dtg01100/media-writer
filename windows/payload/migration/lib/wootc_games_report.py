#!/usr/bin/env python3
"""Readable report of the game inventory (stage 2 of issue #79).

    wootc_games_report.py [--json] [--record PATH] [--free-bytes N]

Reads ~/.config/wootc/bridge-games.json (written by wootc-games-bridge) and
sorts each game into a group with a plain reason. It shows each game's size and
the free space on Linux. It reads one file and writes nothing: no install, no
copy, no network, and no write to the Windows drive or to the home.
"""
import json
import os
from pathlib import Path
import shutil
import sys

RECORD = '.config/wootc/bridge-games.json'

LAUNCHER_NAMES = {
    'epic': 'Epic Games Store', 'gog': 'GOG', 'amazon': 'Amazon Games',
    'ea': 'EA app', 'ubisoft': 'Ubisoft Connect', 'battlenet': 'Battle.net',
    'rockstar': 'Rockstar Games Launcher', 'riot': 'Riot Client', 'itch': 'itch.io',
    'xbox': 'Xbox app', 'standalone': 'Standalone',
}
# Order shown to the person: what can move comes first.
GROUPS = ('ready', 'sign-in', 'guided', 'check', 'confirm', 'blocked', 'not-movable', 'other')
GROUP_TITLES = {
    'ready': 'Can move now',
    'sign-in': 'Can move after you sign in',
    'guided': 'Can move with a guided setup',
    'check': 'Might not run: check first',
    'confirm': 'Found by a guess: confirm each game',
    'blocked': 'Cannot move',
    'not-movable': 'Cannot move: Xbox app and Microsoft Store',
    'other': 'Not on the Windows drive that was read',
}
# Launchers that Heroic imports with their own command; the others need a guided list.
IMPORTABLE = {'epic', 'gog', 'amazon'}
STATE_REASONS = {
    'other-drive': 'The game is on another drive. Only the Windows drive is read.',
    'missing': 'The launcher lists this game, but its folder is not on the drive.',
}


def anti_cheat_text(game):
    names = ', '.join(sorted({a.get('name', '?') for a in game.get('antiCheat') or []}))
    return names


def classify(game):
    """Return (group, reason) for one inventory record."""
    state = game.get('state')
    launcher = game.get('launcher')
    marks = game.get('antiCheat') or []
    blocked = [a for a in marks if a.get('linux') == 'blocked']
    if state == 'not-movable':
        return 'not-movable', ('This game needs Gaming Services and a Windows licence. '
                               'Its files are not moved. Look for the same game on Steam or GOG.')
    if state in STATE_REASONS:
        return 'other', STATE_REASONS[state]
    if state == 'blocked' or blocked:
        why = anti_cheat_text({'antiCheat': blocked}) or 'this launcher'
        return 'blocked', 'Its protection (' + why + ') does not run on Linux.'
    if marks:
        return 'check', ('Uses ' + anti_cheat_text(game) + '. It runs on Linux only if the '
                         'developer turned Linux support on.')
    if game.get('evidence') == 'guess' or launcher == 'standalone':
        return 'confirm', 'Found from a shortcut or from engine files. Say if this is a game.'
    if game.get('needsSignIn') and launcher in IMPORTABLE:
        return 'sign-in', 'Sign in to ' + LAUNCHER_NAMES.get(launcher, launcher) + ' on Linux, then import it.'
    if game.get('needsSignIn'):
        return 'guided', ('The launcher is set up in a Linux prefix and then finds the folder. '
                          'Sign-in is needed.')
    return 'ready', 'Needs no store sign-in. It can be added from its existing folder.'


def human_size(n):
    if not isinstance(n, int) or n <= 0:
        return 'size unknown'
    value = float(n)
    for unit in ('B', 'KB', 'MB', 'GB', 'TB'):
        if value < 1000 or unit == 'TB':
            return ('%d %s' % (value, unit)) if unit == 'B' else ('%.1f %s' % (value, unit))
        value /= 1000


def build_report(record, free_bytes=None):
    """Group the games of one inventory record. Pure: the same input gives the same output."""
    games = [g for g in (record.get('games') or []) if isinstance(g, dict)]
    groups = {name: [] for name in GROUPS}
    for item in games:
        group, reason = classify(item)
        groups[group].append({
            'title': item.get('title') or '(unknown)',
            'launcher': item.get('launcher'),
            'launcherName': LAUNCHER_NAMES.get(item.get('launcher'), str(item.get('launcher'))),
            'sizeBytes': item.get('sizeBytes'),
            'windowsPath': item.get('windowsPath'),
            'reason': reason,
        })
    for items in groups.values():
        items.sort(key=lambda g: (g['launcherName'], g['title'].casefold()))
    movable = [g for name in ('ready', 'sign-in', 'guided', 'check', 'confirm') for g in groups[name]]
    known = [g['sizeBytes'] for g in movable if isinstance(g['sizeBytes'], int)]
    return {
        'status': record.get('status'),
        'total': len(games),
        'groups': {name: items for name, items in groups.items() if items},
        'copySizeBytes': sum(known),
        'copySizeKnown': len(known) == len(movable),
        'freeBytes': free_bytes,
        'saveFolders': len(record.get('saveFolders') or []),
        'unreadable': len(record.get('unreadable') or []),
    }


def render(report):
    lines = []
    if report['total'] == 0:
        return 'No games were found outside Steam.\n'
    lines.append('%d game%s found outside Steam.' % (report['total'], '' if report['total'] == 1 else 's'))
    for name in GROUPS:
        items = report['groups'].get(name)
        if not items:
            continue
        lines += ['', '%s (%d)' % (GROUP_TITLES[name], len(items))]
        for g in items:
            lines.append('  %s [%s, %s]' % (g['title'], g['launcherName'], human_size(g['sizeBytes'])))
            lines.append('      ' + g['reason'])
    lines += ['', 'Space']
    if report['freeBytes'] is not None:
        lines.append('  Free on Linux: ' + human_size(report['freeBytes']))
    lines.append('  A full copy of the games that can move needs %s%s. The default keeps only '
                 'the files that a game changes.' % (
                     human_size(report['copySizeBytes']),
                     '' if report['copySizeKnown'] else ' or more (some sizes are unknown)'))
    lines += ['', 'Saves',
              '  Windows and Linux keep separate saves. A game played on both has two save sets.'
              ' Cloud saves of a store keep them in sync where the store has them.']
    if report['unreadable']:
        lines += ['', '%d place%s on the drive could not be read, so the list may be incomplete.' % (
            report['unreadable'], '' if report['unreadable'] == 1 else 's')]
    return '\n'.join(lines) + '\n'


def load(path):
    with open(path, encoding='utf-8') as handle:
        data = json.load(handle)
    if not isinstance(data, dict):
        raise ValueError('not a game inventory')
    return data


def main(argv):
    as_json = False
    record = Path(os.environ.get('HOME', '/')) / RECORD
    free = None
    args = list(argv)
    while args:
        arg = args.pop(0)
        if arg == '--json':
            as_json = True
        elif arg == '--record' and args:
            record = Path(args.pop(0))
        elif arg == '--free-bytes' and args:
            free = int(args.pop(0))
        else:
            print('usage: wootc-games-report [--json] [--record PATH] [--free-bytes N]', file=sys.stderr)
            return 2
    try:
        data = load(record)
    except (OSError, ValueError) as error:
        print('wootc-games-report: cannot read %s: %s' % (record, error), file=sys.stderr)
        return 1
    # The bridge first writes a placeholder (status partial, a note, no `launchers`) and
    # replaces it only when the scan finishes. A finished record always has `launchers`.
    if (data.get('status') == 'failed' or data.get('stage') != 'inventory'
            or not isinstance(data.get('launchers'), dict)):
        print('wootc-games-report: the game inventory did not finish', file=sys.stderr)
        return 1
    if free is None:
        try:
            free = shutil.disk_usage(record.parent).free
        except OSError:
            free = None
    report = build_report(data, free)
    sys.stdout.write(json.dumps(report, indent=2) + '\n' if as_json else render(report))
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
