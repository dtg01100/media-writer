#!/usr/bin/env python3
"""Actual shell consumer ordering; cryptographic policy has separate controls."""
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
ROOT=Path(__file__).resolve().parents[2]

class ConsumerTests(unittest.TestCase):
    def setUp(self):
        self.tmp=tempfile.TemporaryDirectory();self.addCleanup(self.tmp.cleanup)
        self.root=Path(self.tmp.name);self.esp=self.root/'esp';self.boot=self.root/'boot'
        (self.esp/'EFI/wootc').mkdir(parents=True);(self.esp/'EFI/fedora').mkdir()
        (self.esp/'EFI/fedora/grub.cfg').write_text('original config')
        (self.boot/'loader/entries').mkdir(parents=True)
        (self.boot/'vmlinuz-new').write_bytes(b'kernel')
        (self.boot/'initrd-new').write_bytes(b'initrd')
        (self.boot/'loader/entries/test.conf').write_text('linux /vmlinuz-new\ninitrd /initrd-new\noptions ro\n')
        self.cmd=self.root/'cmdline';self.cmd.write_text('loop=/wootc/disks/root.disk wootc.host_uuid=0123456789ABCDEF\n')
        self.calls=self.root/'calls';self.control=self.root/'control.py'
        self.control.write_text('''import json,os,sys
from pathlib import Path
args=sys.argv[1:]
with open(os.environ['CALLS'],'a') as stream:stream.write(json.dumps(args)+'\\n')
if args[0]=='prepare':
 if os.environ.get('REFUSE'):sys.exit(1)
 print(os.environ.get('PREPARED',json.dumps({'cfgs':['EFI/fedora/grub.cfg'],'chainChanged':False})))
else:
 destination=args[args.index('--destination')+1]
 source=args[args.index('--source')+1]
 esp=args[args.index('--esp')+1]
 (Path(esp)/destination).write_bytes(Path(source).read_bytes())
''')
        # Execute through a real shell/Python wrapper on an executable filesystem.
        self.wrapper=self.root/'control'
        self.wrapper.write_text('#!/bin/sh\nexec python3 "'+str(self.control)+'" "$@"\n');self.wrapper.chmod(0o755)
        probe=subprocess.run([str(self.wrapper),'prepare'],env=dict(os.environ,CALLS=str(self.calls)),capture_output=True)
        self.assertEqual(probe.returncode,0,'fixture filesystem must execute scripts')
        self.calls.unlink()
        self.env=dict(os.environ,WOOTC_ESP_DIR=str(self.esp),WOOTC_BOOT_DIR=str(self.boot),
                      WOOTC_CMDLINE=str(self.cmd),WOOTC_ESP_UUID='fixture',
                      WOOTC_ESP_CONTROL=str(self.wrapper),CALLS=str(self.calls))
    def run_sync(self):return subprocess.run(['bash',str(ROOT/'payload/migration/wootc-esp-sync')],env=self.env,capture_output=True,text=True)
    def snapshot(self):return {str(p.relative_to(self.esp)):p.read_bytes() for p in self.esp.rglob('*') if p.is_file()}
    def test_refused_preflight_writes_nothing(self):
        before=self.snapshot();self.env['REFUSE']='1'
        self.assertNotEqual(self.run_sync().returncode,0);self.assertEqual(self.snapshot(),before)
        self.assertEqual(len(self.calls.read_text().splitlines()),1)
    def test_malformed_controller_response_writes_nothing(self):
        before=self.snapshot();self.env['PREPARED']='{"cfgs":["../foreign/grub.cfg"]}'
        self.assertNotEqual(self.run_sync().returncode,0);self.assertEqual(self.snapshot(),before)
    def test_prepare_precedes_each_delegated_artifact_write(self):
        result=self.run_sync();self.assertEqual(result.returncode,0,result.stderr)
        calls=[json.loads(line) for line in self.calls.read_text().splitlines()]
        self.assertEqual(calls[0][0],'prepare');self.assertTrue(all(call[0]=='write' for call in calls[1:]))
        self.assertEqual((self.esp/'EFI/wootc/phase2-vmlinuz').read_bytes(),b'kernel')
        self.assertIn('Windows',(self.esp/'EFI/fedora/grub.cfg').read_text())
    def test_neighboring_systemd_binary_does_not_change_observed_shim_route(self):
        folder=self.esp/'EFI/systemd';folder.mkdir()
        neighbor=folder/'systemd-bootx64.efi';neighbor.write_bytes(b'foreign neighboring bootloader')
        result=self.run_sync();self.assertEqual(result.returncode,0,result.stderr)
        self.assertEqual(neighbor.read_bytes(),b'foreign neighboring bootloader')
        self.assertFalse((self.esp/'loader').exists())
        self.assertIn('Windows',(self.esp/'EFI/fedora/grub.cfg').read_text())
        calls=[json.loads(line) for line in self.calls.read_text().splitlines()]
        destinations=[call[call.index('--destination')+1] for call in calls if call[0]=='write']
        self.assertIn('EFI/fedora/grub.cfg',destinations)
        self.assertTrue(all(not path.startswith('loader/') for path in destinations))

    def test_chain_prepare_runs_without_kernel_pair(self):
        (self.boot/'initrd-new').unlink()
        result=self.run_sync();self.assertEqual(result.returncode,0,result.stderr)
        calls=[json.loads(line) for line in self.calls.read_text().splitlines()]
        self.assertEqual(len(calls),1);self.assertEqual(calls[0][0],'prepare')
        self.assertNotIn('--kernel',calls[0])

    def test_systemd_record_refreshes_kernel_and_loader_entry_without_trio(self):
        # The deployer's BOOTLOADER=systemd record (composefs-native images):
        # no shim/GRUB/MokManager trio exists, so the controller is never asked.
        self.env['BOOTLOADER']='systemd'
        result=self.run_sync();self.assertEqual(result.returncode,0,result.stderr)
        self.assertFalse(self.calls.exists())
        self.assertEqual((self.esp/'EFI/wootc/phase2-vmlinuz').read_bytes(),b'kernel')
        self.assertEqual((self.esp/'EFI/wootc/phase2-initramfs.img').read_bytes(),b'initrd')
        entry=(self.esp/'loader/entries/wootc.conf').read_text()
        self.assertIn('linux /EFI/wootc/phase2-vmlinuz\n',entry)
        self.assertIn('loop=/wootc/disks/root.disk',entry)
        self.assertIn('wootc.host_uuid=0123456789ABCDEF',entry)
        self.assertEqual((self.esp/'EFI/fedora/grub.cfg').read_text(),'original config')
        again=self.run_sync();self.assertEqual(again.returncode,0,again.stderr)
        self.assertIn('ESP already current',again.stdout)

    def test_missing_controller_refreshes_marked_grub_config_only(self):
        (self.esp/'EFI/fedora/grub.cfg').write_text('# wootc Phase 2 - old\n')
        (self.esp/'EFI/fedora/shimx64.efi').write_bytes(b'installed shim')
        self.env['WOOTC_ESP_CONTROL']=str(self.root/'absent-control')
        result=self.run_sync();self.assertEqual(result.returncode,0,result.stderr)
        self.assertEqual((self.esp/'EFI/wootc/phase2-vmlinuz').read_bytes(),b'kernel')
        config=(self.esp/'EFI/fedora/grub.cfg').read_text()
        self.assertIn('loop=/wootc/disks/root.disk',config);self.assertIn('Windows',config)
        self.assertEqual((self.esp/'EFI/fedora/shimx64.efi').read_bytes(),b'installed shim')
        self.assertFalse((self.esp/'loader').exists())

    def test_missing_controller_never_rewrites_unmarked_config(self):
        before=self.snapshot();self.env['WOOTC_ESP_CONTROL']=str(self.root/'absent-control')
        result=self.run_sync();self.assertEqual(result.returncode,0,result.stderr)
        self.assertEqual(self.snapshot(),before)

    # "Replace Windows", stage 3 (media-writer#35): the menu after the move.
    SOURCE='0f0f0f0f-2222-4222-8222-222222222222'
    NATIVE='0f0f0f0f-9999-4999-8999-999999999999'
    def graduate(self,state='graduated'):
        install=self.root/'host/wootc/install';install.mkdir(parents=True)
        (install/'linux-graduation.json').write_text(json.dumps({'schemaVersion':1,'state':state,
            'bootPartitionGuid':'bbbbbbbb-0000-0000-0000-000000000002','rootPartitionGuid':'cccccccc-0000-0000-0000-000000000003',
            'filesystem':'xfs','sourceBootUuid':'0b0b0b0b-1111-4111-8111-111111111111','sourceRootUuid':self.SOURCE,
            'nativeBootUuid':'0b0b0b0b-9999-4999-8999-999999999999','nativeRootUuid':self.NATIVE}))
        self.env['WOOTC_HOST_DIR']=str(self.root/'host')
        (self.boot/'loader/entries/test.conf').write_text('linux /vmlinuz-new\ninitrd /initrd-new\noptions root=UUID='+self.SOURCE+' rw boot=UUID=0b0b0b0b-1111-4111-8111-111111111111 ostree=/ostree/boot.1/x\n')
    def entries(self,config):
        blocks=config.split('\nmenuentry ')[1:]
        return ['menuentry '+b.split('\n}')[0]+'\n}' for b in blocks]
    def test_menu_carries_the_one_time_move_hook_before_graduation(self):
        self.graduate(state='copying')
        result=self.run_sync();self.assertEqual(result.returncode,0,result.stderr)
        config=(self.esp/'EFI/fedora/grub.cfg').read_text()
        self.assertIn('load_env -f /EFI/wootc/grubenv wootc_graduate',config)
        self.assertIn('save_env -f /EFI/wootc/grubenv wootc_graduate',config)
        self.assertIn('set default=0\n',config)
        first=self.entries(config)[0]
        self.assertIn('/EFI/wootc/phase2-vmlinuz',first);self.assertIn('${wootc_graduate_args}',first)
        self.assertNotIn('native-vmlinuz',config);self.assertFalse((self.esp/'EFI/wootc/native-vmlinuz').exists())
    def test_phase2_boot_after_graduation_adds_native_default(self):
        self.graduate()
        result=self.run_sync();self.assertEqual(result.returncode,0,result.stderr)
        config=(self.esp/'EFI/fedora/grub.cfg').read_text()
        self.assertIn('set default=wootc-native\n',config)
        phase2,native,windows=self.entries(config)
        self.assertIn('/EFI/wootc/phase2-vmlinuz',phase2);self.assertIn('root=UUID='+self.SOURCE,phase2)
        self.assertIn('loop=/wootc/disks/root.disk',phase2)
        self.assertIn('--id wootc-native',native);self.assertIn('/EFI/wootc/native-vmlinuz',native)
        self.assertIn('root=UUID='+self.NATIVE,native);self.assertIn('wootc.host_uuid=',native)
        self.assertNotIn('loop=',native);self.assertNotIn(self.SOURCE,native)
        # /boot by its copy too (run 47532598187 kept the boot=UUID= of root.disk).
        self.assertIn('boot=UUID=0b0b0b0b-9999-4999-8999-999999999999',native)
        self.assertNotIn('0b0b0b0b-1111-4111-8111-111111111111',native)
        self.assertIn('Windows',windows)
        self.assertEqual((self.esp/'EFI/wootc/native-vmlinuz').read_bytes(),b'kernel')
        self.assertEqual((self.esp/'EFI/wootc/native-initramfs.img').read_bytes(),b'initrd')
    def test_native_boot_refreshes_native_pair_and_keeps_the_way_back(self):
        self.graduate()
        self.assertEqual(self.run_sync().returncode,0)
        phase2_before=self.entries((self.esp/'EFI/fedora/grub.cfg').read_text())[0]
        # The native system updated: a new kernel, its own root=UUID=.
        (self.boot/'vmlinuz-new').write_bytes(b'native kernel 2')
        (self.boot/'loader/entries/test.conf').write_text('linux /vmlinuz-new\ninitrd /initrd-new\noptions root=UUID='+self.NATIVE+' rw ostree=/ostree/boot.0/y\n')
        self.cmd.write_text('root=UUID='+self.NATIVE+' wootc.host_uuid=0123456789ABCDEF\n')
        self.calls.unlink()
        result=self.run_sync();self.assertEqual(result.returncode,0,result.stderr)
        self.assertFalse(self.calls.exists(),'the loop-measuring controller ran on a native boot')
        self.assertEqual((self.esp/'EFI/wootc/native-vmlinuz').read_bytes(),b'native kernel 2')
        self.assertEqual((self.esp/'EFI/wootc/phase2-vmlinuz').read_bytes(),b'kernel')
        config=(self.esp/'EFI/fedora/grub.cfg').read_text()
        phase2,native,_=self.entries(config)
        self.assertEqual(phase2,phase2_before)
        self.assertIn('ostree=/ostree/boot.0/y',native);self.assertIn('root=UUID='+self.NATIVE,native)
        self.assertIn('set default=wootc-native\n',config)
    def test_native_boot_without_a_phase2_entry_writes_nothing(self):
        self.graduate()
        (self.esp/'EFI/fedora/grub.cfg').write_text('# wootc Phase 2 - old\nmenuentry "Windows" {\n}\n')
        self.cmd.write_text('root=UUID='+self.NATIVE+' wootc.host_uuid=0123456789ABCDEF\n')
        before=self.snapshot()
        result=self.run_sync();self.assertEqual(result.returncode,0,result.stderr)
        self.assertEqual(self.snapshot(),before)
    def test_a_request_that_grub_could_not_clear_is_cleared_after_boot(self):
        env=self.esp/'EFI/wootc/grubenv'
        body=b'# GRUB Environment Block\nwootc_graduate=bbbbbbbb-0000-0000-0000-000000000002,cccccccc-0000-0000-0000-000000000003\n'
        env.write_bytes(body+b'#'*(1024-len(body)))
        result=self.run_sync();self.assertEqual(result.returncode,0,result.stderr)
        data=env.read_bytes()
        self.assertEqual(len(data),1024)
        self.assertTrue(data.startswith(b'# GRUB Environment Block\nwootc_graduate=\n#'))
        self.assertEqual(data.rstrip(b'#'),b'# GRUB Environment Block\nwootc_graduate=\n')

    # Stage 4 ("Remove Windows"): the stage record on the Linux root drives
    # the native entry and the menu.
    def remove_windows_stage(self,stage):
        rw=self.root/'rw';rw.mkdir(exist_ok=True)
        (rw/'remove-windows.json').write_text(json.dumps({'schemaVersion':1,'stage':stage}))
        self.env['WOOTC_RW_DIR']=str(rw)
    def native_boot(self):
        self.graduate()
        self.assertEqual(self.run_sync().returncode,0)
        self.cmd.write_text('root=UUID='+self.NATIVE+' wootc.host_uuid=0123456789ABCDEF\n')
        (self.boot/'loader/entries/test.conf').write_text('linux /vmlinuz-new\ninitrd /initrd-new\noptions root=UUID='+self.NATIVE+' rw wootc.host_uuid=0123456789ABCDEF ostree=/ostree/boot.0/y\n')
    def test_detached_native_entry_no_longer_mounts_windows(self):
        self.native_boot();self.remove_windows_stage('detach-armed')
        result=self.run_sync();self.assertEqual(result.returncode,0,result.stderr)
        config=(self.esp/'EFI/fedora/grub.cfg').read_text()
        native=[e for e in self.entries(config) if '--id wootc-native' in e][0]
        self.assertNotIn('wootc.host_uuid=',native);self.assertIn('root=UUID='+self.NATIVE,native)
        self.assertIn('${wootc_native_args}',native)
        self.assertIn('/EFI/wootc/phase2-vmlinuz',config);self.assertIn('menuentry "Windows"',config)
    def test_after_windows_is_deleted_the_menu_has_only_linux(self):
        self.native_boot();self.remove_windows_stage('done')
        (self.root/'host/wootc/install/linux-graduation.json').rename(self.root/'rw/linux-graduation.json')
        result=self.run_sync();self.assertEqual(result.returncode,0,result.stderr)
        config=(self.esp/'EFI/fedora/grub.cfg').read_text()
        entries=self.entries(config)
        self.assertEqual(len(entries),1,config);self.assertIn('/EFI/wootc/native-vmlinuz',entries[0])
        self.assertNotIn('Windows',config);self.assertNotIn('phase2-vmlinuz',config)
        self.assertIn('set default=wootc-native\n',config)
        self.assertIn('load_env -f /EFI/wootc/grubenv wootc_graduate wootc_varmove',config)
    def test_clearing_a_stuck_graduation_keeps_the_var_move(self):
        env=self.esp/'EFI/wootc/grubenv'
        body=b'# GRUB Environment Block\nwootc_graduate=a,b\nwootc_varmove=cccccccc-0000-0000-0000-000000000007\n'
        env.write_bytes(body+b'#'*(1024-len(body)))
        self.assertEqual(self.run_sync().returncode,0)
        data=env.read_bytes()
        self.assertEqual(len(data),1024);self.assertIn(b'\nwootc_varmove=cccccccc-0000-0000-0000-000000000007\n',data)
        self.assertIn(b'\nwootc_graduate=\n',data)

if __name__=='__main__':unittest.main()
