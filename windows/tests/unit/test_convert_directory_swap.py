#!/usr/bin/env python3
"""Actual conversion script/rsync/move with private files and mount/identity mocks."""
import os
from pathlib import Path
import shlex
import shutil
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[2]
SCRIPT = ROOT / 'payload/migration/wootc-convert-dir'


class ConversionSwap(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        if not shutil.which('rsync'):
            raise RuntimeError('rsync required for actual conversion behavior tests')

    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix='wootc convert swap ')
        self.addCleanup(self.temp.cleanup)
        self.base = Path(self.temp.name)
        self.home = self.base / 'home'
        self.dst = self.home / 'Documents'
        self.dst.mkdir(parents=True)
        self.src = self.base / 'Windows Documents'
        self.src.mkdir()
        (self.src / 'work.txt').write_bytes(b'Windows original\n')
        self.bin = self.base / 'bin'
        self.bin.mkdir()
        self.command('getent', f"printf '%s\\n' {shlex.quote(f'audit-convert:x:{os.getuid()}:{os.getgid()}::{self.home}:/bin/sh')}")
        self.command('mountpoint', 'exit 0')
        self.command('findmnt', f"printf '%s\\n' {shlex.quote(str(self.src))}")
        self.command('umount', 'exit 0')
        self.command('chown', 'exit 0')
        self.marker = self.home / '.config/wootc/converted-Documents'
        self.staging = self.home / '.wootc-convert-Documents.partial'

    def command(self, name, body):
        path = self.bin / name
        path.write_text('#!/bin/sh\n' + body + '\n')
        path.chmod(0o755)

    def run_script(self, script=SCRIPT, path=None, extra_env=None):
        env = os.environ.copy()
        env['PATH'] = str(self.bin) + os.pathsep + (path or env['PATH'])
        env.update(extra_env or {})
        result = subprocess.run(['bash', str(script), 'audit-convert', 'Documents'],
                                env=env, capture_output=True, text=True, timeout=20)
        self.assertEqual((self.src / 'work.txt').read_bytes(), b'Windows original\n')
        return result

    def assert_refused(self, result):
        self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertFalse(self.marker.exists(), 'refused swap published conversion')

    def test_native_work_refused_before_copy(self):
        self.command('mountpoint', 'exit 1')
        (self.dst / 'linux.txt').write_bytes(b'Linux edits\n')
        self.assert_refused(self.run_script())
        self.assertEqual((self.dst / 'linux.txt').read_bytes(), b'Linux edits\n')
        self.assertFalse(self.staging.exists())

    def test_hidden_native_work_after_unmount_refuses_marker(self):
        path = shlex.quote(str(self.dst / 'hidden.txt'))
        self.command('umount', f"printf '%s\\n' 'Hidden native work' > {path}")
        self.assert_refused(self.run_script())
        self.assertEqual((self.dst / 'hidden.txt').read_text(), 'Hidden native work\n')
        self.assertEqual((self.staging / 'work.txt').read_bytes(), b'Windows original\n')
        self.assertFalse((self.dst / self.staging.name).exists())

    def race_at_move(self):
        dst = shlex.quote(str(self.dst))
        path = shlex.quote(str(self.dst / 'racing.txt'))
        mv = shlex.quote(shutil.which('mv'))
        self.command('mv', f'mkdir -p {dst}\nprintf "Racing work\\n" > {path}\nexec {mv} "$@"')

    def test_directory_appearing_at_move_cannot_nest_staging(self):
        self.race_at_move()
        self.assert_refused(self.run_script())
        self.assertEqual((self.dst / 'racing.txt').read_text(), 'Racing work\n')
        self.assertTrue((self.staging / 'work.txt').exists())
        self.assertFalse((self.dst / self.staging.name).exists())

    def test_success_publishes_actual_folder_then_preserves_edits_on_retry(self):
        result = self.run_script()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertTrue(self.marker.is_file())
        self.assertFalse(self.staging.exists())
        self.assertEqual((self.dst / 'work.txt').read_bytes(), b'Windows original\n')
        (self.dst / 'work.txt').write_bytes(b'New Linux edits\n')
        marker = self.marker.read_bytes()
        self.command('mountpoint', 'exit 1')
        self.assertNotEqual(self.run_script().returncode, 0)
        self.assertEqual((self.dst / 'work.txt').read_bytes(), b'New Linux edits\n')
        self.assertEqual(self.marker.read_bytes(), marker)

    def path_without_rsync(self):
        # Every command on PATH except rsync, as on an image that lacks it.
        tools = self.base / 'tools'
        tools.mkdir()
        for directory in os.environ['PATH'].split(os.pathsep):
            if not os.path.isdir(directory):
                continue
            for name in os.listdir(directory):
                link = tools / name
                if name != 'rsync' and not os.path.lexists(link):
                    link.symlink_to(os.path.join(directory, name))
        return str(tools)

    def seed_profile_cruft(self):
        (self.src / 'desktop.ini').write_text('[.ShellClassInfo]\n')
        (self.src / 'album').mkdir()
        (self.src / 'album' / 'song.flac').write_bytes(b'music\n')
        (self.src / 'album' / 'Thumbs.db').write_bytes(b'cache')
        (self.src / 'song.flac:Zone.Identifier').write_text('[ZoneTransfer]\n')
        (self.src / 'System Volume Information').mkdir()
        (self.src / 'My Music').symlink_to('../Music')
        (self.src / 'Absolute').symlink_to('/etc')
        (self.src / 'album' / 'latest').symlink_to('song.flac')

    def tree(self, root):
        return sorted(str(p.relative_to(root)) + ('@' + os.readlink(p) if p.is_symlink() else '')
                      for p in root.rglob('*'))

    def test_conversion_without_rsync_matches_rsync(self):
        # Hosted run 47711380368: the Fedora image has no rsync, the copy
        # failed with rc=127 and ~/Music stayed a mount.
        self.seed_profile_cruft()
        result = self.run_script(path=self.path_without_rsync())
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertTrue(self.marker.is_file())
        self.assertEqual(self.tree(self.dst), ['album', 'album/latest@song.flac', 'album/song.flac', 'work.txt'])
        self.assertEqual((self.dst / 'album' / 'song.flac').read_bytes(), b'music\n')
        expected = self.base / 'with-rsync'
        subprocess.run(['rsync', '-a', '--safe-links', '--exclude', 'desktop.ini', '--exclude', 'Thumbs.db',
                        '--exclude', 'ehthumbs.db', '--exclude', '$RECYCLE.BIN',
                        '--exclude', 'System Volume Information', '--exclude', '*:Zone.Identifier',
                        '--quiet', f'{self.src}/', f'{expected}/'], check=True)
        self.assertEqual(self.tree(self.dst), self.tree(expected))

    def test_conversion_without_rsync_ignores_planted_staging_symlinks(self):
        # The script runs as root; staging sits in the user's home. cp -a
        # writes through an existing destination symlink, so a planted
        # staging/work.txt -> victim must not be followed.
        victim = self.base / 'victim'
        victim.write_bytes(b'root-owned file\n')
        victim_dir = self.base / 'victim-dir'
        victim_dir.mkdir()
        (self.src / 'album').mkdir()
        (self.src / 'album' / 'song.flac').write_bytes(b'music\n')
        self.staging.mkdir()
        (self.staging / 'work.txt').symlink_to(victim)
        (self.staging / 'album').symlink_to(victim_dir)
        result = self.run_script(path=self.path_without_rsync())
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(victim.read_bytes(), b'root-owned file\n')
        self.assertEqual(list(victim_dir.iterdir()), [])
        self.assertEqual(self.tree(self.dst), ['album', 'album/song.flac', 'work.txt'])
        self.assertEqual((self.dst / 'work.txt').read_bytes(), b'Windows original\n')

    # A music player with a song open keeps the bind mount busy: umount fails
    # with "target is busy" (util-linux exit 32). The fake umount fails the
    # first $fails calls and counts every call.
    def busy_umount(self, fails, message='target is busy.'):
        calls = self.base / 'umount-calls'
        self.command('umount', f'echo x >> {shlex.quote(str(calls))}\n'
                               f'[ "$(wc -l < {shlex.quote(str(calls))})" -gt {fails} ] && exit 0\n'
                               f'echo "umount: $1: {message}" >&2; exit 32')
        return calls

    def fake_proc(self, holders):
        # holders: {pid: (comm, fd target)}; pid 1 holds something elsewhere.
        proc = self.base / 'proc'
        for pid, (comm, target) in {1: ('systemd', '/etc/hostname'), **holders}.items():
            (proc / str(pid) / 'fd').mkdir(parents=True)
            (proc / str(pid) / 'comm').write_text(comm + '\n')
            (proc / str(pid) / 'cwd').symlink_to('/')
            (proc / str(pid) / 'fd' / '3').symlink_to(target)
        return str(proc)

    def busy_env(self, proc, tries=3):
        return {'WOOTC_UMOUNT_TRIES': str(tries), 'WOOTC_UMOUNT_WAIT': '0', 'WOOTC_PROC': proc}

    def test_busy_folder_names_the_apps_and_keeps_everything(self):
        calls = self.busy_umount(fails=99)
        real = os.path.realpath(self.dst)
        proc = self.fake_proc({4242: ('rhythmbox', f'{real}/song.flac'),
                               4243: ('nautilus', real), 4244: ('rhythmbox', f'{real}/other.flac')})
        result = self.run_script(extra_env=self.busy_env(proc))
        self.assertEqual(result.returncode, 75, result.stdout + result.stderr)
        self.assertEqual(len(calls.read_text().split()), 3, 'umount was not retried')
        busy = [l for l in result.stdout.splitlines() if 'BUSY: ' in l]
        self.assertEqual(len(busy), 1, result.stdout)
        self.assertIn('nautilus, rhythmbox', busy[0])
        self.assertNotIn('systemd', busy[0])
        self.assertFalse(self.marker.exists())
        self.assertEqual((self.staging / 'work.txt').read_bytes(), b'Windows original\n')

    def test_busy_folder_without_rsync_omits_resume_claim(self):
        calls = self.busy_umount(fails=99)
        real = os.path.realpath(self.dst)
        proc = self.fake_proc({4242: ('rhythmbox', f'{real}/song.flac')})
        result = self.run_script(path=self.path_without_rsync(),
                                 extra_env=self.busy_env(proc))
        self.assertEqual(result.returncode, 75, result.stdout + result.stderr)
        self.assertEqual(len(calls.read_text().split()), 3, 'umount was not retried')
        busy = [l for l in result.stdout.splitlines() if 'BUSY: ' in l]
        self.assertEqual(len(busy), 1, result.stdout)
        self.assertIn('rhythmbox', busy[0])
        self.assertNotIn('continues', busy[0].lower())
        self.assertFalse(self.marker.exists())

    def test_busy_folder_detects_cwd_and_memory_mapped_holders(self):
        self.busy_umount(fails=99)
        real = os.path.realpath(self.dst)
        proc = Path(self.fake_proc({}))
        # Terminal sitting inside the folder via cwd.
        (proc / '5001' / 'fd').mkdir(parents=True)
        (proc / '5001' / 'comm').write_text('ptyxis\n')
        (proc / '5001' / 'cwd').symlink_to(real)
        # Indexer holding a memory-mapped file inside the folder (whose path contains spaces).
        (proc / '5002' / 'fd').mkdir(parents=True)
        (proc / '5002' / 'comm').write_text('tracker-miner\n')
        (proc / '5002' / 'cwd').symlink_to('/')
        (proc / '5002' / 'maps').write_text(
            '7f0000000000-7f0000001000 rw-p 00000000 00:00 0\n'
            f'7f0000001000-7f0000002000 r--s 00000000 08:03 99 {real}/index.db\n'
        )
        # Unrelated process with only outside mappings.
        (proc / '5003' / 'fd').mkdir(parents=True)
        (proc / '5003' / 'comm').write_text('unrelated\n')
        (proc / '5003' / 'cwd').symlink_to('/')
        (proc / '5003' / 'maps').write_text(
            '7f0000001000-7f0000002000 r--p 00000000 08:03 12 /usr/lib/libc.so.6\n'
        )
        result = self.run_script(extra_env=self.busy_env(str(proc)))
        self.assertEqual(result.returncode, 75, result.stdout + result.stderr)
        busy = [l for l in result.stdout.splitlines() if 'BUSY: ' in l]
        self.assertEqual(len(busy), 1, result.stdout)
        self.assertIn('ptyxis, tracker-miner', busy[0])
        self.assertNotIn('unrelated', busy[0])
        self.assertFalse(self.marker.exists())

    def test_busy_folder_without_known_holder_gives_a_plain_message(self):
        self.busy_umount(fails=99)
        result = self.run_script(extra_env=self.busy_env(self.fake_proc({})))
        self.assertEqual(result.returncode, 75, result.stdout + result.stderr)
        busy = [l for l in result.stdout.splitlines() if 'BUSY: ' in l]
        self.assertEqual(len(busy), 1, result.stdout)
        self.assertIn('Documents', busy[0])
        self.assertFalse(self.marker.exists())
        self.assertTrue(self.staging.is_dir())

    def test_busy_folder_that_lets_go_converts_on_a_retry(self):
        calls = self.busy_umount(fails=2)
        result = self.run_script(extra_env=self.busy_env(self.fake_proc({}), tries=5))
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(len(calls.read_text().split()), 3)
        self.assertTrue(self.marker.is_file())
        self.assertEqual((self.dst / 'work.txt').read_bytes(), b'Windows original\n')

    def test_other_umount_failure_is_not_retried(self):
        calls = self.busy_umount(fails=99, message='permission denied.')
        result = self.run_script(extra_env=self.busy_env(self.fake_proc({})))
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertEqual(len(calls.read_text().split()), 1)
        self.assertNotIn('BUSY', result.stdout)
        self.assertFalse(self.marker.exists())

    def test_move_guard_mutant_reproduces_false_conversion(self):
        self.race_at_move()
        mutant = self.base / 'unsafe-convert'
        source = SCRIPT.read_text()
        self.assertIn('mv -T -- "$staging" "$dst"', source)
        mutant.write_text(source.replace('mv -T -- "$staging" "$dst"',
                                         'mv -- "$staging" "$dst"'))
        result = self.run_script(mutant)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertTrue(self.marker.exists())
        self.assertFalse((self.dst / 'work.txt').exists())
        self.assertTrue((self.dst / self.staging.name / 'work.txt').exists())


if __name__ == '__main__':
    unittest.main()
