#!/usr/bin/env python3
"""Game inventory (issue #79, stage 1): Windows launcher files -> bridge-games.json.

Run with: python3 tests/unit/test_games_inventory.py
Each launcher is seeded with the file it writes on Windows (fake manifests,
SQLite databases, receipts and .lnk shortcuts). The production library, the
wrapper and the wootc-mount-user-dirs gate run against real temporary trees.
The Windows tree is made read-only before the run, so any write fails.
Only account lookup and mountpoint are fixtures. No Windows VM is involved.
"""
import gzip
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import sqlite3
import struct
import subprocess
import sys
import tempfile
from types import SimpleNamespace
import unittest

ROOT = Path(__file__).resolve().parents[2]
MIGRATION = ROOT / 'payload/migration'
spec = importlib.util.spec_from_file_location('wootc_games', MIGRATION / 'lib/wootc_games.py')
games = importlib.util.module_from_spec(spec)
spec.loader.exec_module(games)
safety = games.safety


def shell_link(target, unicode=False):
    """A minimal MS-SHLLINK file whose LinkInfo names a local target."""
    flags = 0x2 | 0x80  # HasLinkInfo | IsUnicode
    header = struct.pack('<I16sII', 0x4C, b'\x01\x14\x02\x00' + b'\0' * 4 + b'\xc0' + b'\0' * 6 + b'\x46',
                         flags, 0x20) + b'\0' * 24 + struct.pack('<IiIHHII', 0, 0, 1, 0, 0, 0, 0)
    assert len(header) == 0x4C
    volume = struct.pack('<IIII', 0x11, 3, 0, 0x10) + b'\0'
    head = 0x24 if unicode else 0x1C
    ansi = target.encode('cp1252') + b'\0' if not unicode else b'\0'
    volume_at = head
    local_at = volume_at + len(volume)
    suffix_at = local_at + len(ansi)
    body = volume + ansi + b'\0'
    extra = b''
    if unicode:
        wide_local = head + len(body)
        wide = target.encode('utf-16-le') + b'\0\0'
        extra = struct.pack('<II', wide_local, wide_local + len(wide))
        body += wide + b'\0\0'
    info = struct.pack('<7I', head + len(body), head, 1, volume_at, local_at, 0, suffix_at) + extra + body
    return header + info


class GamesInventory(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.addCleanup(self.writable)
        self.base = Path(self.temporary.name)
        self.home_path = self.base / 'home'
        self.home_path.mkdir()
        self.host = self.base / 'host'
        self.profile = self.host / 'Users/Alice'
        self.profile.mkdir(parents=True)
        self.account = SimpleNamespace(pw_dir=str(self.home_path), pw_uid=os.geteuid(),
                                       pw_gid=os.getegid(), pw_name='fixture')
        self.home = safety.Home(self.account)
        self.addCleanup(self.home.close)

    def writable(self):
        for root, directories, _names in os.walk(self.base):
            for name in directories:
                path = Path(root) / name
                if not path.is_symlink():
                    path.chmod(0o755)

    def put(self, relative, content=b'x'):
        path = self.host / relative
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(content if isinstance(content, bytes) else content.encode())
        return path

    def database(self, relative, statements):
        path = self.host / relative
        path.parent.mkdir(parents=True, exist_ok=True)
        connection = sqlite3.connect(path)
        for statement, rows in statements:
            if rows:
                connection.executemany(statement, rows)
            else:
                connection.execute(statement)
        connection.commit()
        connection.close()

    def epic(self, name, **fields):
        item = {'FormatVersion': 0, 'bIsIncompleteInstall': False, 'AppCategories': ['public', 'games', 'applications'],
                'InstallSize': 1234, 'LaunchExecutable': 'Game.exe', **fields}
        self.put('ProgramData/Epic/EpicGamesLauncher/Data/Manifests/' + name + '.item', json.dumps(item, indent='\t'))

    def seed(self):
        self.epic('A1', DisplayName='Hades', AppName='Min', MainGameAppName='Min',
                  InstallLocation='C:\\Program Files\\Epic Games\\Hades')
        self.put('Program Files/Epic Games/Hades/Game.exe')
        self.put('Program Files/Epic Games/Hades/EasyAntiCheat/EasyAntiCheat_EOS_Setup.exe')
        self.epic('A2', DisplayName='Hades DLC', AppName='MinDLC', MainGameAppName='Min',
                  AppCategories=['addons'], InstallLocation='C:\\Program Files\\Epic Games\\Hades')
        self.epic('A3', DisplayName='Half', AppName='Half', MainGameAppName='Half', bIsIncompleteInstall=True,
                  InstallLocation='C:\\Program Files\\Epic Games\\Half')
        self.epic('A4', DisplayName='Fortnite', AppName='Fortnite', MainGameAppName='Fortnite',
                  InstallLocation='C:/Program Files/Epic Games/Fortnite')
        self.put('Program Files/Epic Games/Fortnite/FortniteGame/Binaries/Win64/FortniteClient.exe')
        self.epic('A5', DisplayName='Elsewhere', AppName='Else', MainGameAppName='Else',
                  InstallLocation='D:\\Games\\Elsewhere')
        # GOG: base game and its DLC in one folder; one more folder named only in Galaxy's database.
        self.put('Program Files (x86)/GOG Galaxy/Games/Witcher 3/goggame-1207664643.info',
                 json.dumps({'gameId': '1207664643', 'rootGameId': '1207664643', 'name': 'The Witcher 3',
                             'playTasks': [{'isPrimary': True, 'path': 'bin\\x64\\witcher3.exe'}]}))
        self.put('Program Files (x86)/GOG Galaxy/Games/Witcher 3/goggame-1640424747.info',
                 json.dumps({'gameId': '1640424747', 'rootGameId': '1207664643', 'name': 'Blood and Wine'}))
        self.put('Program Files (x86)/GOG Galaxy/Games/Empty/readme.txt')
        self.put('D-Games/Disco/goggame-1771589310.info', json.dumps({'gameId': '1771589310', 'name': 'Disco Elysium'}))
        self.database('ProgramData/GOG.com/Galaxy/storage/galaxy-2.0.db', [
            ('CREATE TABLE InstalledBaseProducts (productId INTEGER, installationPath TEXT)', None),
            ('INSERT INTO InstalledBaseProducts VALUES (?, ?)', [(1771589310, 'C:\\D-Games\\Disco')])])
        self.database('Users/Alice/AppData/Local/Amazon Games/Data/Games/Sql/GameInstallInfo.sqlite', [
            ('CREATE TABLE DbSet (Id TEXT, ProductTitle TEXT, InstallDirectory TEXT, Installed INTEGER)', None),
            ('INSERT INTO DbSet VALUES (?, ?, ?, ?)', [
                ('amzn1.adg.product.1', 'Tomb Raider', 'C:\\Amazon Games\\Library\\Tomb Raider', 1),
                ('amzn1.adg.product.2', 'Removed', 'C:\\Amazon Games\\Library\\Removed', 0)])])
        self.put('Amazon Games/Library/Tomb Raider/TombRaider.exe')
        self.put('Program Files/EA Games/Battlefield 2042/__Installer/installerdata.xml',
                 '<?xml version="1.0"?><DiPManifest><gameTitles><gameTitle locale="de_DE">Schlachtfeld</gameTitle>'
                 '<gameTitle locale="en_US">Battlefield 2042</gameTitle></gameTitles></DiPManifest>')
        self.put('Program Files/EA Games/Battlefield 2042/EAAntiCheat.Installer.exe')
        self.put('Program Files (x86)/Ubisoft/Ubisoft Game Launcher/games/Far Cry 5/bin/FarCry5.exe')
        self.put('Program Files (x86)/Ubisoft/Ubisoft Game Launcher/games/cache/data.bin')
        self.put('Program Files (x86)/World of Warcraft/.build.info',
                 'Branch!STRING:0|Active!DEC:1|Build Key!HEX:16|Product!STRING:0\neu|1|abc|wow\n')
        self.put('Program Files (x86)/World of Warcraft/_retail_/Wow.exe')
        self.put('Program Files (x86)/Call of Duty/.build.info',
                 'Branch!STRING:0|Active!DEC:1|Product!STRING:0\neu|1|odin\n')
        self.put('Program Files/Rockstar Games/Grand Theft Auto V/GTA5.exe')
        self.put('Program Files/Rockstar Games/Launcher/Launcher.exe')
        self.put('Riot Games/VALORANT/live/VALORANT.exe')
        self.put('Riot Games/Riot Client/RiotClientServices.exe')
        self.put('Users/Alice/AppData/Roaming/itch/apps/celeste/.itch/receipt.json.gz',
                 gzip.compress(json.dumps({'game': {'id': 2, 'title': 'Celeste'}}).encode()))
        self.put('Users/Alice/AppData/Roaming/itch/apps/celeste/Celeste.exe')
        self.put('XboxGames/Halo Infinite/Content/MicrosoftGame.config',
                 '<?xml version="1.0"?><Game configVersion="1"><ShellVisuals DefaultDisplayName="Halo Infinite"/></Game>')
        # Standalone: a game in C:\Games, a Unity game elsewhere, an app, an uninstaller and a launcher game.
        programs = 'ProgramData/Microsoft/Windows/Start Menu/Programs/'
        self.put('Games/Indie/indie.exe')
        self.put(programs + 'Indie Game.lnk', shell_link('C:\\Games\\Indie\\indie.exe'))
        self.put('Program Files/Studio/Unity Thing/UnityPlayer.dll')
        self.put('Program Files/Studio/Unity Thing/Thing.exe')
        self.put('Users/Alice/Desktop/Thing.lnk', shell_link('C:\\Program Files\\Studio\\Unity Thing\\Thing.exe',
                                                             unicode=True))
        self.put('Program Files/Notepad++/notepad++.exe')
        self.put(programs + 'Notepad++.lnk', shell_link('C:\\Program Files\\Notepad++\\notepad++.exe'))
        self.put(programs + 'Indie/Uninstall.lnk', shell_link('C:\\Games\\Indie\\unins000.exe'))
        self.put(programs + 'Hades.lnk', shell_link('C:\\Program Files\\Epic Games\\Hades\\Game.exe'))
        self.put(programs + 'Broken.lnk', b'not a shell link')
        # Save locations.
        self.put('Users/Alice/Saved Games/Hades/Profile1.sav')
        self.put('Users/Alice/Documents/My Games/Skyrim/Saves/a.ess')
        self.put('Users/Alice/AppData/LocalLow/Microsoft/x')
        self.put('Users/Alice/AppData/LocalLow/Studio/Thing/save.dat')

    def snapshot(self):
        state = {}
        for root, directories, names in os.walk(self.host):
            for name in directories + names:
                path = Path(root) / name
                info = path.lstat()
                digest = hashlib.sha256(path.read_bytes()).hexdigest() if path.is_file() else ''
                state[str(path)] = (info.st_mode, info.st_mtime_ns, digest)
        return state

    def lock_host(self):
        for root, directories, _names in os.walk(self.host):
            for name in directories:
                (Path(root) / name).chmod(0o555)
        self.host.chmod(0o555)

    def run_inventory(self):
        self.lock_host()
        before = self.snapshot()
        result = games.inventory(self.home, self.host, 'Alice')
        self.assertEqual(self.snapshot(), before, 'the Windows tree changed')
        record = json.loads((self.home_path / '.config/wootc/bridge-games.json').read_text())
        self.assertEqual(record, json.loads(json.dumps(result)))
        return record

    def by_title(self, record):
        return {g['title']: g for g in record['games']}

    def test_every_launcher_is_found_from_its_own_files(self):
        self.seed()
        record = self.run_inventory()
        found = self.by_title(record)
        expected = {
            'Hades': 'epic', 'Fortnite': 'epic', 'Elsewhere': 'epic',
            'The Witcher 3': 'gog', 'Disco Elysium': 'gog', 'Tomb Raider': 'amazon',
            'Battlefield 2042': 'ea', 'Far Cry 5': 'ubisoft', 'World of Warcraft': 'battlenet',
            'Call of Duty: Modern Warfare': 'battlenet', 'Grand Theft Auto V': 'rockstar',
            'VALORANT': 'riot', 'Celeste': 'itch', 'Halo Infinite': 'xbox',
            'Indie Game': 'standalone', 'Thing': 'standalone',
        }
        self.assertEqual({title: g['launcher'] for title, g in found.items()}, expected)
        self.assertEqual(record['launchers']['epic'], 3)
        self.assertEqual(record['migrated'], [])

    def test_dlc_partial_installs_tools_and_uninstalled_entries_are_not_games(self):
        self.seed()
        titles = set(self.by_title(self.run_inventory()))
        for absent in ('Hades DLC', 'Half', 'Blood and Wine', 'Removed', 'Empty', 'cache', 'Launcher',
                       'Riot Client', 'Notepad++', 'Uninstall', 'Hades.lnk'):
            self.assertNotIn(absent, titles)

    def test_paths_ids_and_targets_are_recorded_for_later_adoption(self):
        self.seed()
        found = self.by_title(self.run_inventory())
        hades = found['Hades']
        self.assertEqual(hades['path'], str(self.host / 'Program Files/Epic Games/Hades'))
        self.assertEqual(hades['windowsPath'], 'C:\\Program Files\\Epic Games\\Hades')
        self.assertEqual((hades['launcherId'], hades['sizeBytes'], hades['executable']), ('Min', 1234, 'Game.exe'))
        self.assertEqual((hades['linuxTarget'], hades['needsSignIn']), ('heroic-epic', True))
        self.assertEqual(found['The Witcher 3']['launcherId'], '1207664643')
        self.assertEqual(found['The Witcher 3']['executable'], 'bin\\x64\\witcher3.exe')
        self.assertEqual(found['Disco Elysium']['path'], str(self.host / 'D-Games/Disco'))
        self.assertEqual(found['Tomb Raider']['launcherId'], 'amzn1.adg.product.1')
        self.assertEqual(found['World of Warcraft']['launcherId'], 'wow')
        self.assertEqual(found['Celeste']['launcherId'], '2')
        for title in ('Celeste', 'Indie Game', 'Thing'):
            self.assertEqual((found[title]['linuxTarget'], found[title]['needsSignIn']), ('heroic-sideload', False))
        self.assertEqual(found['Thing']['path'], str(self.host / 'Program Files/Studio/Unity Thing'))
        self.assertEqual(found['Elsewhere']['state'], 'other-drive')
        self.assertIsNone(found['Elsewhere']['path'])

    def test_anti_cheat_and_store_games_are_reported_not_adoptable(self):
        self.seed()
        found = self.by_title(self.run_inventory())
        states = {title: g['state'] for title, g in found.items()}
        for title in ('Fortnite', 'Battlefield 2042', 'Call of Duty: Modern Warfare', 'VALORANT'):
            self.assertEqual(states[title], 'blocked', title)
        self.assertEqual(states['Halo Infinite'], 'not-movable')
        self.assertIsNone(found['Halo Infinite']['linuxTarget'])
        self.assertEqual(found['Hades']['antiCheat'], [{'name': 'EasyAntiCheat', 'linux': 'check'}])
        for title in ('Hades', 'The Witcher 3', 'Tomb Raider', 'Celeste', 'World of Warcraft', 'Grand Theft Auto V'):
            self.assertEqual(states[title], 'found', title)

    def test_save_locations_are_listed(self):
        self.seed()
        record = self.run_inventory()
        paths = {Path(s['path']).relative_to(self.profile).as_posix() for s in record['saveFolders']}
        self.assertEqual(paths, {'Saved Games/Hades', 'Documents/My Games/Skyrim', 'AppData/LocalLow/Studio'})

    def test_unreadable_source_is_reported_and_the_rest_still_listed(self):
        self.seed()
        self.put('ProgramData/Epic/EpicGamesLauncher/Data/Manifests/Bad.item', '{not json')
        record = self.run_inventory()
        self.assertEqual(record['status'], 'partial')
        unreadable = [Path(u['path']).name for u in record['unreadable']]
        self.assertIn('Bad.item', unreadable)
        self.assertIn('Hades', self.by_title(record))

    def test_clean_inventory_is_success_without_claiming_a_migration(self):
        self.put('Games/Indie/indie.exe')
        self.put('ProgramData/Microsoft/Windows/Start Menu/Programs/Indie.lnk', shell_link('C:\\Games\\Indie\\indie.exe'))
        record = self.run_inventory()
        self.assertEqual(record['status'], 'success')
        self.assertEqual([g['title'] for g in record['games']], ['Indie'])
        self.assertEqual((record['migrated'], record['failed']), ([], []))

    def test_names_match_without_case_like_ntfs(self):
        self.epic('A1', DisplayName='Hades', AppName='Min', InstallLocation='c:\\PROGRAM FILES\\epic games\\HADES')
        self.put('Program Files/Epic Games/Hades/Game.exe')
        found = self.by_title(self.run_inventory())
        self.assertEqual(found['Hades']['path'], str(self.host / 'Program Files/Epic Games/Hades'))

    def test_links_and_junctions_on_the_windows_drive_are_not_followed(self):
        outside = self.base / 'outside'
        (outside / 'Manifests').mkdir(parents=True)
        (outside / 'Manifests/A.item').write_text(json.dumps({'DisplayName': 'Planted', 'AppName': 'P',
                                                               'InstallLocation': 'C:\\Games\\P'}))
        (self.host / 'ProgramData/Epic/EpicGamesLauncher/Data').mkdir(parents=True)
        (self.host / 'ProgramData/Epic/EpicGamesLauncher/Data/Manifests').symlink_to(outside / 'Manifests')
        self.put('Games/P/p.exe')
        (self.host / 'Games/Linked').symlink_to(outside)
        record = self.run_inventory()
        self.assertNotIn('Planted', self.by_title(record))
        self.assertEqual(record['games'], [])
        self.assertEqual(record['status'], 'partial')
        self.assertTrue(record['unreadable'])

    def test_unsafe_windows_paths_are_refused(self):
        with self.assertRaises(games.Refusal):
            games.windows_path(self.host, 'C:\\Games\\..\\..\\etc')
        self.assertEqual(games.windows_path(self.host, '\\\\server\\share\\game'), (None, 'missing'))

    def test_shell_link_parser_reads_ansi_and_unicode_targets(self):
        self.assertEqual(games.lnk_target(shell_link('C:\\Games\\A\\a.exe')), 'C:\\Games\\A\\a.exe')
        self.assertEqual(games.lnk_target(shell_link('C:\\Spiele\\Größe\\b.exe', unicode=True)),
                         'C:\\Spiele\\Größe\\b.exe')
        self.assertIsNone(games.lnk_target(b'\0' * 100))

    # ── Wrapper and boot gate ──────────────────────────────────────────────

    def environment(self):
        bins = self.base / 'bin'
        bins.mkdir()
        (bins / 'python3').write_text('#!' + sys.executable + '\n'
            'import os,pwd,runpy,sys,types\n'
            'original=pwd.getpwnam\n'
            'def fixture(name):\n'
            '    if name == "fixture": return types.SimpleNamespace(pw_dir=os.environ["FIXTURE_HOME"],pw_uid=os.geteuid(),pw_gid=os.getegid(),pw_name=name)\n'
            '    return original(name)\n'
            'pwd.getpwnam=fixture\n'
            'sys.argv=sys.argv[1:]\n'
            'runpy.run_path(sys.argv[0],run_name="__main__")\n')
        (bins / 'mountpoint').write_text('#!/bin/sh\nexit "${MOUNTED_RC:-0}"\n')
        for path in bins.iterdir():
            path.chmod(0o755)
        for name in ('wootc-games-bridge', 'wootc-selection'):
            (bins / name).symlink_to(MIGRATION / name)
        return {**os.environ, 'PATH': str(bins) + ':/usr/bin:/bin', 'WOOTC_HOST': str(self.host),
                'FIXTURE_HOME': str(self.home_path), 'WOOTC_SELECTION': str(self.base / 'selection.json')}

    def boot(self, env):
        """Run the per-user call exactly as wootc-mount-user-dirs defines it."""
        script = MIGRATION / 'wootc-mount-user-dirs'
        return subprocess.run(['bash', '-c',
            'log() { echo "[wootc-passthrough] $*"; }\n'
            'eval "$(sed -n \'/^sel_on()/,/^}/p\' "$1")"\n'
            'eval "$(sed -n \'/^games_bridge()/,/^}/p\' "$1")"\n'
            'games_bridge Alice fixture', 'bash', str(script)],
            capture_output=True, text=True, env=env)

    def test_boot_gate_runs_inventory_only_when_games_are_chosen(self):
        self.seed()
        self.lock_host()
        env = self.environment()
        record = self.home_path / '.config/wootc/bridge-games.json'
        selection = Path(env['WOOTC_SELECTION'])
        selection.write_text(json.dumps({'version': 1, 'selection': {'Alice': {'games': {'on': False}}}}))
        off = self.boot(env)
        self.assertEqual(off.returncode, 0, off.stderr)
        self.assertFalse(record.exists())

        selection.write_text(json.dumps({'version': 1, 'selection': {'Alice': {'games': {'on': True}}}}))
        on = self.boot(env)
        self.assertEqual(on.returncode, 0, on.stderr)
        self.assertEqual(json.loads(on.stdout.splitlines()[-1])['status'], 'success')
        self.assertIn('Hades', self.by_title(json.loads(record.read_text())))

    def test_wrapper_fails_truthfully_without_mount_or_profile(self):
        env = self.environment()
        wrapper = str(MIGRATION / 'wootc-games-bridge')
        unmounted = subprocess.run([wrapper, 'Alice', 'fixture'], capture_output=True, text=True,
                                   env={**env, 'MOUNTED_RC': '1'})
        self.assertEqual(unmounted.returncode, 1)
        self.assertEqual(json.loads((self.home_path / '.config/wootc/bridge-games.json').read_text())['status'],
                         'failed')
        missing = subprocess.run([wrapper, 'Nobody', 'fixture'], capture_output=True, text=True, env=env)
        self.assertEqual(missing.returncode, 1)
        self.assertEqual(json.loads(missing.stdout)['status'], 'failed')
        refused = subprocess.run([wrapper, '../Alice', 'fixture'], capture_output=True, text=True, env=env)
        self.assertEqual(refused.returncode, 1)


if __name__ == '__main__':
    unittest.main()
