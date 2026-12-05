#!/usr/bin/env python3
"""Read-only inventory of non-Steam Windows games (stage 1 of issue #79).

    wootc_games.py <windows-profile> [linux-user]

Reads launcher files on the Windows volume and writes one record:
~/.config/wootc/bridge-games.json. Nothing is installed, copied or
downloaded, and nothing on the Windows volume is written. Registry hives
are not read: this repository has no hive reader, so each launcher is
found from the files it leaves on the disk.
"""
import errno
import gzip
import importlib.util
import json
import os
from pathlib import Path, PureWindowsPath
import pwd
import re
import sqlite3
import stat
import struct
import sys
import xml.etree.ElementTree as ElementTree

_spec = importlib.util.spec_from_file_location(
    'wootc_import_safety', Path(__file__).resolve().parent / 'wootc_import_safety.py')
safety = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(safety)
Refusal = safety.Refusal

RECORD = '.config/wootc/bridge-games.json'
SYSTEM_DRIVE = 'C'
SMALL = 4 * 1024 * 1024
DATABASE = 256 * 1024 * 1024

# How each launcher reaches Linux, per issue #79. `signIn`: adoption needs
# the store account (and network). Stage 1 only reports this.
TARGETS = {
    'epic': ('heroic-epic', True),
    'gog': ('heroic-gog', True),
    'amazon': ('heroic-amazon', True),
    'ea': ('lutris-ea-app', True),
    'ubisoft': ('lutris-ubisoft-connect', True),
    'battlenet': ('lutris-battlenet', True),
    'rockstar': ('lutris-rockstar', True),
    'itch': ('heroic-sideload', False),
    'standalone': ('heroic-sideload', False),
    'riot': (None, True),
    'xbox': (None, True),
}

# Kernel-level anti-cheat that has no Linux support: never adoptable.
BLOCKED_TITLES = {
    ('riot', 'valorant'): 'Riot Vanguard',
    ('riot', 'league of legends'): 'Riot Vanguard',
    ('epic', 'fortnite'): 'EasyAntiCheat without Linux support',
}
BATTLENET_PRODUCTS = {
    'wow': 'World of Warcraft', 'wow_classic': 'World of Warcraft Classic',
    'wow_classic_era': 'World of Warcraft Classic Era', 'pro': 'Overwatch 2',
    'fenris': 'Diablo IV', 'd3': 'Diablo III', 'osi': 'Diablo II: Resurrected',
    'anbs': 'Diablo Immortal', 's1': 'StarCraft', 's2': 'StarCraft II',
    'hs_beta': 'Hearthstone', 'hero': 'Heroes of the Storm', 'w3': 'Warcraft III: Reforged',
    'odin': 'Call of Duty: Modern Warfare', 'viper': 'Call of Duty: Black Ops 4',
    'zeus': 'Call of Duty: Black Ops Cold War', 'fore': 'Call of Duty: Vanguard',
    'auks': 'Call of Duty', 'lazr': 'Call of Duty: Modern Warfare II',
}
CALL_OF_DUTY = {'odin', 'viper', 'zeus', 'fore', 'auks', 'lazr'}
# Lower-case name prefix -> (anti-cheat, Linux status).
ANTI_CHEAT = (
    ('easyanticheat', 'EasyAntiCheat', 'check'),
    ('battleye', 'BattlEye', 'check'),
    ('beservice', 'BattlEye', 'check'),
    ('eaanticheat', 'EA Javelin', 'blocked'),
    ('gameguard', 'nProtect GameGuard', 'blocked'),
    ('xigncode', 'XIGNCODE3', 'blocked'),
)
# Files that mark a folder as a game, for shortcuts outside a launcher.
ENGINE_FILES = {'unityplayer.dll', 'gameassembly.dll', 'steam_api.dll', 'steam_api64.dll'}
ENGINE_DIRS = {'engine', 'renpy'}
# Launcher programs and stores whose shortcuts are not games themselves.
LAUNCHER_DIRS = {'steam', 'epic games', 'gog galaxy', 'ea', 'ea desktop', 'origin',
                 'ubisoft', 'ubisoft game launcher', 'battle.net', 'rockstar games',
                 'riot games', 'riot client', 'amazon games', 'itch', 'xboxgames',
                 'windowsapps', 'common files'}
UNINSTALLER = re.compile(r'^(unins\d*|uninstall.*|uninst.*|setup|install.*|vc_?redist.*|dxsetup)\.exe$', re.I)
LOCALLOW_SKIP = {'microsoft', 'intel', 'nvidia', 'amd', 'sun', 'oracle', 'temp', 'adobe',
                 'mozilla', 'google', 'apple computer', 'packages'}


# ── Read-only source access ────────────────────────────────────────────────

def _open_dir(path):
    """fd of a directory reached with no symlink in any component."""
    fd = os.open('/', os.O_RDONLY | os.O_DIRECTORY)
    try:
        for name in Path(path).absolute().parts[1:]:
            try:
                child = os.open(name, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=fd)
            except OSError as error:
                if error.errno in (errno.ELOOP, errno.ENOTDIR):  # a link, a junction or a file
                    raise Refusal('not a real directory (link or junction refused): ' + str(path))
                raise
            os.close(fd)
            fd = child
    except BaseException:
        os.close(fd)
        raise
    return fd


def entries(path):
    """{name: 'dir'|'file'|'link'|'other'} of a source directory; {} if absent."""
    with safety.source_authority():
        try:
            fd = _open_dir(path)
        except FileNotFoundError:
            return {}
        try:
            found = {}
            with os.scandir(fd) as scan:
                for entry in scan:
                    mode = entry.stat(follow_symlinks=False).st_mode
                    found[entry.name] = ('link' if stat.S_ISLNK(mode) else 'dir' if stat.S_ISDIR(mode)
                                         else 'file' if stat.S_ISREG(mode) else 'other')
            return found
        finally:
            os.close(fd)


def child(path, name, kind=None):
    """Exact name, else the one case-insensitive match (NTFS ignores case)."""
    listing = entries(path)
    if name in listing:
        found = name
    else:
        matches = [n for n in listing if n.casefold() == name.casefold()]
        if len(matches) != 1:
            return None
        found = matches[0]
    if listing[found] == 'link':
        raise Refusal('link or junction refused: ' + str(Path(path) / found))
    if kind and listing[found] != kind:
        return None
    return Path(path) / found


def resolve(base, *names, kind=None):
    path = Path(base)
    for index, name in enumerate(names):
        if name in ('', '.', '..') or '/' in name:
            raise Refusal('unsafe path component: ' + repr(name))
        path = child(path, name, kind if index == len(names) - 1 else 'dir')
        if path is None:
            return None
    return path


def read(path, limit=SMALL):
    with safety.source_file(path) as stream:
        data = stream.read(limit + 1)
    if len(data) > limit:
        raise Refusal('source file is larger than expected: ' + str(path))
    return data


def read_json(path):
    value = json.loads(read(path).decode('utf-8-sig'))
    if not isinstance(value, dict):
        raise Refusal('expected a JSON object: ' + str(path))
    return value


def read_xml(path):
    raw = read(path, 1024 * 1024)
    if b'<!DOCTYPE' in raw or b'<!ENTITY' in raw:
        raise Refusal('XML with a DTD is refused: ' + str(path))
    return ElementTree.fromstring(raw)


def sqlite_rows(path, query):
    """Query a copy in memory: the source database is never opened by path."""
    raw = read(path, DATABASE)
    connection = sqlite3.connect(':memory:')
    try:
        if not hasattr(connection, 'deserialize'):
            raise Refusal('this Python cannot read SQLite from memory (needs 3.11)')
        connection.deserialize(raw)
        connection.execute('PRAGMA query_only = ON')
        return connection.execute(query).fetchall()
    finally:
        connection.close()


def windows_path(host, raw):
    """(host path or None, state) for a Windows path written by a launcher."""
    if not isinstance(raw, str):
        return None, 'missing'
    match = re.match(r'^([A-Za-z]):[\\/]*(.*)$', raw.strip())
    if not match:
        return None, 'missing'
    if match.group(1).upper() != SYSTEM_DRIVE:
        return None, 'other-drive'
    names = [n for n in re.split(r'[\\/]+', match.group(2)) if n]
    if any(n in ('.', '..') for n in names):
        raise Refusal('unsafe Windows path: ' + raw)
    path = resolve(host, *names, kind='dir') if names else None
    return (path, 'found') if path else (None, 'missing')


def as_windows(host, path):
    return str(PureWindowsPath(SYSTEM_DRIVE + ':\\', *Path(path).relative_to(host).parts))


def lnk_target(raw):
    """Local target path of a Shell Link (.lnk, MS-SHLLINK 2.1-2.3), or None."""
    if len(raw) < 0x4C or struct.unpack_from('<I', raw, 0)[0] != 0x4C:
        return None
    flags = struct.unpack_from('<I', raw, 0x14)[0]
    offset = 0x4C
    if flags & 0x1:  # HasLinkTargetIDList
        offset += 2 + struct.unpack_from('<H', raw, offset)[0]
    if not flags & 0x2 or offset + 0x1C > len(raw):  # HasLinkInfo
        return None
    size, header, info_flags, _volume, local, _network, suffix = struct.unpack_from('<7I', raw, offset)
    if not info_flags & 0x1 or offset + size > len(raw):  # VolumeIDAndLocalBasePath
        return None
    block = raw[offset:offset + size]
    def ansi(at):
        return block[at:block.index(b'\0', at)].decode('cp1252', 'replace') if 0 < at < len(block) else ''

    def wide(at):
        end = at
        while end + 1 < len(block) and block[end:end + 2] != b'\0\0':
            end += 2
        return block[at:end].decode('utf-16-le', 'replace') if 0 < at < len(block) else ''
    base, tail = ansi(local), ansi(suffix)
    if header >= 0x24 and len(block) >= 0x24:
        wide_local, wide_suffix = struct.unpack_from('<2I', block, 0x1C)
        if wide_local:
            base, tail = wide(wide_local), wide(wide_suffix)
    if tail and not base.endswith('\\'):
        base += '\\'
    return base + tail or None


# ── Per-game facts ─────────────────────────────────────────────────────────

def anti_cheat(path, budget=4000):
    """Anti-cheat markers within two levels of a game folder."""
    found, queue = {}, [(path, 0)]
    while queue and budget > 0:
        folder, depth = queue.pop(0)
        try:
            listing = entries(folder)
        except (OSError, ValueError):
            continue
        for name, kind in sorted(listing.items()):
            budget -= 1
            lowered = name.casefold()
            for prefix, label, linux in ANTI_CHEAT:
                if lowered.startswith(prefix):
                    found[label] = linux
            if kind == 'dir' and depth < 1:
                queue.append((folder / name, depth + 1))
    return [{'name': name, 'linux': linux} for name, linux in sorted(found.items())]


def has_exe(path, depth=2):
    try:
        listing = entries(path)
    except (OSError, ValueError):
        return False
    if any(kind == 'file' and name.casefold().endswith('.exe') for name, kind in listing.items()):
        return True
    return depth > 0 and any(has_exe(path / name, depth - 1)
                             for name, kind in listing.items() if kind == 'dir')


def game(host, launcher, title, path, state='found', windows=None, launcher_id=None,
         executable=None, size=None, evidence='manifest'):
    target, sign_in = TARGETS[launcher]
    record = {
        'launcher': launcher, 'title': str(title or '').strip() or '(unknown)',
        'launcherId': None if launcher_id is None else str(launcher_id),
        'windowsPath': windows or (as_windows(host, path) if path else None),
        'path': str(path) if path else None, 'executable': executable,
        'sizeBytes': size if isinstance(size, int) and size > 0 else None,
        'linuxTarget': target, 'needsSignIn': sign_in, 'evidence': evidence,
        'antiCheat': anti_cheat(path) if path else [], 'state': state,
    }
    blocked = BLOCKED_TITLES.get((launcher, record['title'].casefold()))
    if blocked:
        record['antiCheat'].append({'name': blocked, 'linux': 'blocked'})
    if launcher == 'xbox' and state == 'found':
        record['state'] = 'not-movable'
    elif state == 'found' and (target is None or any(a['linux'] == 'blocked' for a in record['antiCheat'])):
        record['state'] = 'blocked'
    return record


# ── Launchers ──────────────────────────────────────────────────────────────

def epic(host, profile, note):
    manifests = resolve(host, 'ProgramData', 'Epic', 'EpicGamesLauncher', 'Data', 'Manifests', kind='dir')
    games = []
    for name, kind in sorted(entries(manifests).items()) if manifests else ():
        if kind != 'file' or not name.casefold().endswith('.item'):
            continue
        try:
            item = read_json(manifests / name)
            categories = item.get('AppCategories') or []
            main = item.get('MainGameAppName')
            if item.get('bIsIncompleteInstall') or (categories and 'games' not in categories) \
                    or (main and main != item.get('AppName')):
                continue  # partial download, DLC, engine or tool
            path, state = windows_path(host, item.get('InstallLocation'))
            games.append(game(host, 'epic', item.get('DisplayName') or item.get('AppName'), path, state,
                              windows=item.get('InstallLocation'), launcher_id=item.get('AppName'),
                              executable=item.get('LaunchExecutable'), size=item.get('InstallSize')))
        except (OSError, ValueError) as error:
            note(manifests / name, error)
    return games


def gog_info(folder):
    """The base game's goggame-<id>.info in a folder, never a DLC's."""
    for name, kind in sorted(entries(folder).items()):
        if kind == 'file' and re.match(r'^goggame-\d+\.info$', name, re.I):
            info = read_json(folder / name)
            if str(info.get('rootGameId', info.get('gameId'))) == str(info.get('gameId')):
                return info
    return None


def gog(host, profile, note):
    folders = set()
    for root in (('Program Files (x86)', 'GOG Galaxy', 'Games'), ('Program Files', 'GOG Galaxy', 'Games'),
                 ('GOG Games',), ('Program Files (x86)', 'GOG Games'), ('Program Files', 'GOG Games')):
        base = resolve(host, *root, kind='dir')
        for name, kind in sorted(entries(base).items()) if base else ():
            if kind == 'dir':
                folders.add(base / name)
    database = resolve(host, 'ProgramData', 'GOG.com', 'Galaxy', 'storage', 'galaxy-2.0.db', kind='file')
    if database:
        try:
            for (location,) in sqlite_rows(database, 'SELECT installationPath FROM InstalledBaseProducts'):
                path, _state = windows_path(host, location)
                if path:
                    folders.add(path)
        except (OSError, ValueError, sqlite3.Error) as error:
            note(database, error)
    games = []
    for folder in sorted(folders):
        try:
            info = gog_info(folder)
        except (OSError, ValueError) as error:
            note(folder, error)
            continue
        if not info:
            continue
        tasks = info.get('playTasks') or []
        primary = next((t for t in tasks if isinstance(t, dict) and t.get('isPrimary')), None)
        games.append(game(host, 'gog', info.get('name') or folder.name, folder,
                          launcher_id=info.get('gameId'), executable=(primary or {}).get('path')))
    return games


def amazon(host, profile, note):
    database = resolve(profile, 'AppData', 'Local', 'Amazon Games', 'Data', 'Games', 'Sql',
                       'GameInstallInfo.sqlite', kind='file') if profile else None
    if not database:
        return []
    games = []
    try:
        rows = sqlite_rows(database, 'SELECT Id, ProductTitle, InstallDirectory FROM DbSet WHERE Installed = 1')
    except (OSError, ValueError, sqlite3.Error) as error:
        note(database, error)
        return []
    for launcher_id, title, location in rows:
        path, state = windows_path(host, location)
        games.append(game(host, 'amazon', title, path, state, windows=location, launcher_id=launcher_id))
    return games


def ea_title(folder, data):
    document = read_xml(data)
    titles = [(e.get('locale') or '', (e.text or '').strip()) for e in document.iter()
              if e.tag.split('}')[-1] in ('gameTitle', 'title') and (e.text or '').strip()]
    preferred = [t for locale, t in titles if locale.casefold() == 'en_us']
    return (preferred or [t for _locale, t in titles] or [folder.name])[0]


def ea(host, profile, note):
    games = []
    for root in (('Program Files', 'EA Games'), ('Program Files (x86)', 'EA Games'),
                 ('Program Files (x86)', 'Origin Games'), ('Program Files', 'Origin Games')):
        base = resolve(host, *root, kind='dir')
        for name, kind in sorted(entries(base).items()) if base else ():
            folder = base / name
            data = resolve(folder, '__Installer', 'installerdata.xml', kind='file') if kind == 'dir' else None
            if not data:
                continue
            try:
                title = ea_title(folder, data)
            except (OSError, ValueError, ElementTree.ParseError) as error:
                note(folder, error)
                title = name
            games.append(game(host, 'ea', title, folder))
    return games


def ubisoft(host, profile, note):
    roots = []
    default = resolve(host, 'Program Files (x86)', 'Ubisoft', 'Ubisoft Game Launcher', 'games', kind='dir')
    if default:
        roots.append(default)
    settings = resolve(profile, 'AppData', 'Local', 'Ubisoft Game Launcher', 'settings.yml',
                       kind='file') if profile else None
    if settings:
        try:
            for line in read(settings).decode('utf-8-sig', 'replace').splitlines():
                match = re.match(r'^\s*game_installation_path:\s*["\']?(.+?)["\']?\s*$', line)
                if match:
                    path, _state = windows_path(host, match.group(1))
                    if path and path not in roots:
                        roots.append(path)
        except (OSError, ValueError) as error:
            note(settings, error)
    games = []
    for base in roots:
        for name, kind in sorted(entries(base).items()):
            if kind == 'dir' and has_exe(base / name):
                games.append(game(host, 'ubisoft', name, base / name, evidence='folder'))
    return games


def build_info_product(path):
    lines = [line for line in read(path).decode('utf-8', 'replace').splitlines() if line.strip()]
    if len(lines) < 2:
        return None
    columns = [c.split('!')[0].strip().casefold() for c in lines[0].split('|')]
    if 'product' not in columns:
        return None
    rows = [line.split('|') for line in lines[1:]]
    active = columns.index('active') if 'active' in columns else None
    for row in rows:
        if len(row) == len(columns) and (active is None or row[active].strip() == '1'):
            return row[columns.index('product')].strip() or None
    return None


def battlenet(host, profile, note):
    games = []
    for root in ('Program Files (x86)', 'Program Files'):
        base = resolve(host, root, kind='dir')
        for name, kind in sorted(entries(base).items()) if base else ():
            folder = base / name
            if kind != 'dir' or name.casefold() == 'battle.net':
                continue
            info = resolve(folder, '.build.info', kind='file')
            if not info:
                continue
            product = None
            try:
                product = build_info_product(info)
            except (OSError, ValueError) as error:
                note(info, error)
            record = game(host, 'battlenet', BATTLENET_PRODUCTS.get(product, name), folder,
                          launcher_id=product, evidence='folder')
            if product in CALL_OF_DUTY:
                record['antiCheat'].append({'name': 'Ricochet', 'linux': 'blocked'})
                record['state'] = 'blocked'
            games.append(record)
    return games


def folder_games(host, launcher, root, skip):
    base = resolve(host, *root, kind='dir')
    return [game(host, launcher, name, base / name, evidence='folder')
            for name, kind in (sorted(entries(base).items()) if base else ())
            if kind == 'dir' and name.casefold() not in skip and has_exe(base / name)]


def rockstar(host, profile, note):
    return folder_games(host, 'rockstar', ('Program Files', 'Rockstar Games'), {'launcher', 'social club'})


def riot(host, profile, note):
    return folder_games(host, 'riot', ('Riot Games',), {'riot client'})


def itch(host, profile, note):
    apps = resolve(profile, 'AppData', 'Roaming', 'itch', 'apps', kind='dir') if profile else None
    games = []
    for name, kind in sorted(entries(apps).items()) if apps else ():
        receipt = resolve(apps / name, '.itch', 'receipt.json.gz', kind='file') if kind == 'dir' else None
        if not receipt:
            continue
        try:
            raw = gzip.decompress(read(receipt))
            if len(raw) > SMALL:
                raise Refusal('itch receipt is larger than expected')
            value = json.loads(raw.decode('utf-8'))
            info = value.get('game') if isinstance(value, dict) else None
            info = info if isinstance(info, dict) else {}
        except (OSError, ValueError, EOFError) as error:
            note(receipt, error)
            info = {}
        games.append(game(host, 'itch', info.get('title') or name, apps / name, launcher_id=info.get('id')))
    return games


def xbox(host, profile, note):
    base = resolve(host, 'XboxGames', kind='dir')
    games = []
    for name, kind in sorted(entries(base).items()) if base else ():
        if kind != 'dir':
            continue
        title = name
        config = resolve(base / name, 'Content', 'MicrosoftGame.config', kind='file')
        if config:
            try:
                for element in read_xml(config).iter():
                    if element.tag.split('}')[-1] == 'ShellVisuals' and element.get('DefaultDisplayName'):
                        title = element.get('DefaultDisplayName')
                        break
            except (OSError, ValueError, ElementTree.ParseError) as error:
                note(config, error)
        games.append(game(host, 'xbox', title, base / name, evidence='folder'))
    return games


def shortcuts(folder, depth=3):
    """(.lnk path, Start-menu folder names) below a shortcut folder."""
    found = []
    for name, kind in sorted(entries(folder).items()):
        if kind == 'file' and name.casefold().endswith('.lnk'):
            found.append(folder / name)
        elif kind == 'dir' and depth > 0:
            found.extend(shortcuts(folder / name, depth - 1))
    return found


def engine_marker(folder):
    try:
        listing = entries(folder)
    except (OSError, ValueError):
        return None
    for name, kind in listing.items():
        if kind == 'file' and name.casefold() in ENGINE_FILES:
            return name
        if kind == 'dir' and name.casefold() in ENGINE_DIRS:
            return name + '/'
    return None


def standalone(host, profile, note, known):
    """Shortcuts to an .exe that looks like a game and that no launcher owns."""
    places = [('ProgramData', 'Microsoft', 'Windows', 'Start Menu', 'Programs'), ('Users', 'Public', 'Desktop')]
    roots = [resolve(host, *place, kind='dir') for place in places]
    if profile:
        roots += [resolve(profile, 'AppData', 'Roaming', 'Microsoft', 'Windows', 'Start Menu', 'Programs',
                          kind='dir'), resolve(profile, 'Desktop', kind='dir')]
    games, seen = [], set()
    for root in filter(None, roots):
        try:
            links = shortcuts(root)
        except (OSError, ValueError) as error:
            note(root, error)
            continue
        for link in links:
            try:
                target = lnk_target(read(link, 1024 * 1024))
                if not target or not target.casefold().endswith('.exe'):
                    continue
                windows = PureWindowsPath(target)
                if UNINSTALLER.match(windows.name):
                    continue
                folder, state = windows_path(host, str(windows.parent))
                if state != 'found' or folder in seen:
                    continue
                if any(folder == k or k in folder.parents for k in known):
                    continue
                parts = [p.casefold() for p in windows.parts[1:-1]]
                if any(p in LAUNCHER_DIRS for p in parts):
                    continue
                in_games = any('games' in p.split() or p == 'games' for p in parts) or \
                    any(p.casefold() == 'games' for p in link.relative_to(root).parts[:-1])
                marker = engine_marker(folder)
                if not (in_games or marker):
                    continue
                seen.add(folder)
                games.append(game(host, 'standalone', link.stem, folder, executable=windows.name,
                                  evidence='shortcut+engine:' + marker if marker else 'shortcut+games-folder'))
            except (OSError, ValueError, struct.error) as error:
                note(link, error)
    return games


def save_folders(host, profile):
    """Common save locations of the profile; matched to games in a later stage."""
    found = []
    if not profile:
        return found
    for place, skip in ((('Saved Games',), set()), (('Documents', 'My Games'), set()),
                        (('AppData', 'LocalLow'), LOCALLOW_SKIP)):
        base = resolve(profile, *place, kind='dir')
        for name, kind in sorted(entries(base).items()) if base else ():
            if kind == 'dir' and name.casefold() not in skip:
                found.append({'path': str(base / name), 'windowsPath': as_windows(host, base / name)})
    return found


LAUNCHERS = (epic, gog, amazon, ea, ubisoft, battlenet, rockstar, riot, itch, xbox)


def inventory(home, host, winuser):
    result = safety.outcome()
    result.update(stage='inventory',
                  games=[], saveFolders=[], unreadable=[], launchers={})

    def note(path, error):
        result['unreadable'].append({'path': str(path), 'error': str(error)})

    profile = resolve(host, 'Users', winuser, kind='dir')
    if profile is None:
        raise Refusal('Windows profile not found: ' + winuser)
    for detect in LAUNCHERS:
        try:
            result['games'].extend(detect(host, profile, note))
        except (OSError, ValueError) as error:
            note(detect.__name__, error)
    known = [Path(g['path']) for g in result['games'] if g['path']]
    try:
        result['games'].extend(standalone(host, profile, note, known))
    except (OSError, ValueError) as error:
        note('standalone', error)
    try:
        result['saveFolders'] = save_folders(host, profile)
    except (OSError, ValueError) as error:
        note('saveFolders', error)
    for record in result['games']:
        result['launchers'][record['launcher']] = result['launchers'].get(record['launcher'], 0) + 1
    # success = the inventory finished. Nothing moved, so `migrated` stays empty.
    result['status'] = 'partial' if result['unreadable'] else 'success'
    home.record(RECORD, result)
    return result


def main(argv):
    if not argv or argv[0] in ('', '.', '..') or '/' in argv[0] or len(argv) > 2:
        raise Refusal('usage: wootc-games-bridge <windows-profile> [linux-user]')
    winuser = argv[0]
    account = pwd.getpwnam(argv[1] if len(argv) > 1 else winuser)
    host = Path(os.environ.get('WOOTC_HOST', '/run/wootc/host'))
    with safety.target_home(account) as home:
        with home.lock('.games-inventory.lock'):
            home.record(RECORD, {**safety.outcome(), 'status': 'partial', 'stage': 'inventory',
                                 'note': 'Inventory started; no completed result yet.'})
            try:
                if not safety.source_mounted(host):
                    raise Refusal('Windows source is not mounted')
                result = inventory(home, host, winuser)
            except (OSError, ValueError) as error:
                result = {**safety.outcome(), 'status': 'failed', 'stage': 'inventory', 'games': [],
                          'failed': [{'error': str(error)}]}
                home.record(RECORD, result)
    print(json.dumps(result))
    return 1 if result['status'] == 'failed' else 0


if __name__ == '__main__':
    try:
        sys.exit(main(sys.argv[1:]))
    except (OSError, ValueError, KeyError) as error:
        print(json.dumps({**safety.outcome(), 'status': 'failed', 'failed': [{'error': str(error)}]}))
        sys.exit(1)
