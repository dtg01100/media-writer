#!/usr/bin/env python3
"""Game report (issue #79, stage 2): inventory record -> groups with reasons.

Run with: python3 tests/unit/test_games_report.py
The record is a fixture file in the shape that wootc-games-bridge writes.
The wrapper runs as a subprocess against a read-only record.
"""
import importlib.util
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[2]
MIGRATION = ROOT / 'payload/migration'
spec = importlib.util.spec_from_file_location('wootc_games_report', MIGRATION / 'lib/wootc_games_report.py')
report = importlib.util.module_from_spec(spec)
spec.loader.exec_module(report)


def entry(launcher, title, state='found', sign_in=True, size=None, anti=(), evidence='manifest'):
    return {'launcher': launcher, 'title': title, 'state': state, 'needsSignIn': sign_in,
            'sizeBytes': size, 'antiCheat': [{'name': n, 'linux': l} for n, l in anti],
            'evidence': evidence, 'windowsPath': 'C:\\Games\\' + title}


RECORD = {
    'stage': 'inventory', 'status': 'success', 'launchers': {}, 'saveFolders': [{'path': 'a'}], 'unreadable': [],
    'games': [
        entry('epic', 'Hades', size=10 * 10**9),
        entry('ea', 'Unravel', size=5 * 10**9),
        entry('itch', 'Celeste', sign_in=False, size=2 * 10**9),
        entry('standalone', 'Mystery', sign_in=False, evidence='shortcut+games-folder'),
        entry('epic', 'Some Shooter', anti=[('EasyAntiCheat', 'check')]),
        entry('riot', 'VALORANT', state='blocked', anti=[('Riot Vanguard', 'blocked')]),
        entry('xbox', 'Forza', state='not-movable'),
        entry('gog', 'Elsewhere', state='other-drive'),
    ],
}


class ReportTest(unittest.TestCase):
    def groups(self, record=RECORD):
        built = report.build_report(record, 50 * 10**9)
        return {name: [g['title'] for g in items] for name, items in built['groups'].items()}

    def test_each_game_lands_in_one_group(self):
        self.assertEqual(self.groups(), {
            'ready': ['Celeste'], 'sign-in': ['Hades'], 'guided': ['Unravel'],
            'check': ['Some Shooter'], 'confirm': ['Mystery'], 'blocked': ['VALORANT'],
            'not-movable': ['Forza'], 'other': ['Elsewhere']})

    def test_blocked_by_anti_cheat_even_when_state_says_found(self):
        record = {'games': [entry('ea', 'Battlefield', anti=[('EA Javelin', 'blocked')])]}
        self.assertEqual(self.groups(record), {'blocked': ['Battlefield']})

    def test_every_listed_game_has_a_reason_and_none_is_lost(self):
        built = report.build_report(RECORD, None)
        listed = [g for items in built['groups'].values() for g in items]
        self.assertEqual(len(listed), built['total'])
        self.assertEqual(built['total'], len(RECORD['games']))
        self.assertTrue(all(g['reason'] for g in listed))

    def test_copy_size_counts_movable_games_only_and_flags_unknown_sizes(self):
        built = report.build_report(RECORD, None)
        self.assertEqual(built['copySizeBytes'], 17 * 10**9)  # blocked, Xbox and other drive excluded
        self.assertFalse(built['copySizeKnown'])  # two movable games have no size

    def test_empty_inventory(self):
        built = report.build_report({'games': []}, 1)
        self.assertEqual(built['total'], 0)
        self.assertEqual(built['groups'], {})
        text = report.render(built)
        self.assertEqual(len(text.splitlines()), 1)
        self.assertNotIn('Space', text)
        self.assertNotIn('Saves', text)

    def test_text_names_free_space_and_separate_saves(self):
        text = report.render(report.build_report(RECORD, 50 * 10**9))
        self.assertIn('50.0 GB', text)
        self.assertIn('Hades', text)
        self.assertIn('separate saves', text)

    def test_malformed_records_do_not_crash(self):
        built = report.build_report({'games': [None, 3, {'antiCheat': None}]}, None)
        self.assertEqual(built['total'], 1)


class CommandTest(unittest.TestCase):
    def run_cli(self, record, *extra):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / 'bridge-games.json'
            path.write_text(json.dumps(record))
            path.chmod(0o444)
            before = sorted(os.listdir(tmp))
            done = subprocess.run([str(MIGRATION / 'wootc-games-report'), '--record', str(path), *extra],
                                  capture_output=True, text=True)
            self.assertEqual(sorted(os.listdir(tmp)), before)  # nothing written
            return done

    def test_json_output(self):
        done = self.run_cli(RECORD, '--json', '--free-bytes', '7')
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(json.loads(done.stdout)['freeBytes'], 7)

    def test_unfinished_inventory_is_an_error_not_an_empty_list(self):
        done = self.run_cli({'stage': 'inventory', 'status': 'failed', 'games': []})
        self.assertEqual(done.returncode, 1)
        self.assertEqual(done.stdout, '')

    def test_inventory_placeholder_is_an_error_not_an_empty_list(self):
        # What wootc-games-bridge writes before the scan finishes.
        done = self.run_cli({'stage': 'inventory', 'status': 'partial',
                             'note': 'Inventory started; no completed result yet.'})
        self.assertEqual(done.returncode, 1)
        self.assertEqual(done.stdout, '')

    def test_missing_record(self):
        done = subprocess.run([str(MIGRATION / 'wootc-games-report'), '--record', '/nonexistent/x.json'],
                              capture_output=True, text=True)
        self.assertEqual(done.returncode, 1)


if __name__ == '__main__':
    unittest.main()
