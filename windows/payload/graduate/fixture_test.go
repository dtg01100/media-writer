package main

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"hash/crc32"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The fixture is a machine on files: a Windows disk with C: and the two
// Linux partitions, root.disk attached as loop0 with ESP, /boot and root, a
// sysfs tree, the udev symlinks, and the Windows volume with linux-room.json.

const (
	diskGUID   = "11111111-2222-3333-4444-555555555555"
	cGUID      = "aaaaaaaa-0000-0000-0000-000000000001"
	bootGUID   = "bbbbbbbb-0000-0000-0000-000000000002"
	rootGUID   = "cccccccc-0000-0000-0000-000000000003"
	msDataType = "ebd0a0a2-b9e5-4433-87c0-68b6b72699c7"
	espType    = "c12a7328-f81f-11d2-ba4b-00a0c93ec93b"
	srcBootFS  = "0b0b0b0b-1111-4111-8111-111111111111"
	srcRootFS  = "0f0f0f0f-2222-4222-8222-222222222222"
	espVolID   = "ABCD-1234"
	mib        = 1 << 20
)

type part struct {
	typ, guid   string
	first, size uint64 // in 512-byte sectors
}

func guidBytes(t *testing.T, s string) []byte {
	h, err := hex.DecodeString(strings.ReplaceAll(s, "-", ""))
	if err != nil || len(h) != 16 {
		t.Fatalf("bad guid %s", s)
	}
	b := make([]byte, 16)
	binary.LittleEndian.PutUint32(b[0:], binary.BigEndian.Uint32(h[0:]))
	binary.LittleEndian.PutUint16(b[4:], binary.BigEndian.Uint16(h[4:]))
	binary.LittleEndian.PutUint16(b[6:], binary.BigEndian.Uint16(h[6:]))
	copy(b[8:], h[8:])
	return b
}

func uuidBytes(t *testing.T, s string) []byte {
	h, err := hex.DecodeString(strings.ReplaceAll(s, "-", ""))
	if err != nil || len(h) != 16 {
		t.Fatalf("bad uuid %s", s)
	}
	return h
}

// writeGPT writes a protective-MBR-less primary GPT (enough for readGPT).
func writeGPT(t *testing.T, path, disk string, parts []part, sectors uint64) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(int64(sectors * 512)); err != nil {
		t.Fatal(err)
	}
	entries := make([]byte, 128*128)
	for i, p := range parts {
		e := entries[i*128:]
		copy(e[0:], guidBytes(t, p.typ))
		copy(e[16:], guidBytes(t, p.guid))
		binary.LittleEndian.PutUint64(e[32:], p.first)
		binary.LittleEndian.PutUint64(e[40:], p.first+p.size-1)
	}
	h := make([]byte, 92)
	copy(h, "EFI PART")
	binary.LittleEndian.PutUint32(h[8:], 0x00010000)
	binary.LittleEndian.PutUint32(h[12:], 92)
	binary.LittleEndian.PutUint64(h[24:], 1)
	copy(h[56:], guidBytes(t, disk))
	binary.LittleEndian.PutUint64(h[72:], 2)
	binary.LittleEndian.PutUint32(h[80:], 128)
	binary.LittleEndian.PutUint32(h[84:], 128)
	binary.LittleEndian.PutUint32(h[88:], crc32.ChecksumIEEE(entries))
	binary.LittleEndian.PutUint32(h[16:], crc32.ChecksumIEEE(h))
	f.WriteAt(h, 512)
	f.WriteAt(entries, 1024)
}

func xfsImage(t *testing.T, uuid string, size int, fill byte) []byte {
	b := bytes.Repeat([]byte{fill}, size)
	copy(b, make([]byte, 4096))
	copy(b[0:], "XFSB")
	copy(b[32:], uuidBytes(t, uuid))
	return b
}

// ext4Image is an ext4 superblock with a UUID, the rest filled.
func ext4Image(t *testing.T, uuid string, size int, fill byte) []byte {
	b := bytes.Repeat([]byte{fill}, size)
	copy(b, make([]byte, 4096))
	b[1024+56], b[1024+57] = 0x53, 0xef
	copy(b[1024+104:], uuidBytes(t, uuid))
	return b
}

func vfatImage(size int) []byte {
	b := make([]byte, size)
	copy(b[82:], "FAT32   ")
	binary.LittleEndian.PutUint16(b[67:], 0x1234)
	binary.LittleEndian.PutUint16(b[69:], 0xabcd)
	b[510], b[511] = 0x55, 0xaa
	return b
}

type fakeTools struct {
	t        *testing.T
	trees    map[string]map[string]string // device -> files written into the mount
	mounted  map[string]string            // dir -> device
	files    map[string]map[string]string // device -> files after the last unmount
	failUUID string
	sigType  string            // what SignatureType reports for every device
	sigTypes map[string]string // per-device SignatureType override
	missing  map[string]bool   // filesystem types without a UUID tool
	calls    []string
}

func (f *fakeTools) CanSetUUID(fsType string) error {
	if f.missing[fsType] {
		return os.ErrNotExist
	}
	return nil
}

func (f *fakeTools) SetUUID(fsType, dev, uuid string) error {
	f.calls = append(f.calls, "uuid "+filepath.Base(dev)+" "+uuid)
	if dev == f.failUUID {
		return os.ErrPermission
	}
	h, err := os.OpenFile(dev, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer h.Close()
	off := int64(32) // xfs
	switch fsType {
	case "ext4":
		off = 1024 + 104
	case "btrfs":
		off = 65536 + 32
	}
	_, err = h.WriteAt(uuidBytes(f.t, uuid), off)
	return err
}

func (f *fakeTools) Mount(dev, fsType, dir string) error {
	f.calls = append(f.calls, "mount "+filepath.Base(dev))
	os.RemoveAll(dir)
	os.MkdirAll(dir, 0o755)
	for rel, body := range f.trees[dev] {
		p := filepath.Join(dir, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			return err
		}
	}
	f.mounted[dir] = dev
	return nil
}

func (f *fakeTools) Unmount(dir string) error {
	dev := f.mounted[dir]
	f.calls = append(f.calls, "umount "+filepath.Base(dev))
	out := map[string]string{}
	filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err == nil && info.Mode().IsRegular() {
			b, _ := os.ReadFile(p)
			rel, _ := filepath.Rel(dir, p)
			out[rel] = string(b)
		}
		return nil
	})
	f.files[dev] = out
	delete(f.mounted, dir)
	return nil
}

func (f *fakeTools) Settle()          {}
func (f *fakeTools) Retrigger(string) {}
func (f *fakeTools) SignatureType(dev string) string {
	if v, ok := f.sigTypes[dev]; ok {
		return v
	}
	return f.sigType
}

type fixture struct {
	t     *testing.T
	root  string
	env   *env
	tools *fakeTools
	logs  []string
	dir   string // <host>/wootc/install
}

func (fx *fixture) dev(name string) string { return filepath.Join(fx.root, "dev", name) }

func (fx *fixture) sysfs(dir, name string, files map[string]string) {
	real := filepath.Join(fx.root, "sys/devices", dir, name)
	os.MkdirAll(real, 0o755)
	for k, v := range files {
		os.MkdirAll(filepath.Dir(filepath.Join(real, k)), 0o755)
		os.WriteFile(filepath.Join(real, k), []byte(v), 0o644)
	}
	os.MkdirAll(filepath.Join(fx.root, "sys/class/block"), 0o755)
	os.Symlink(real, filepath.Join(fx.root, "sys/class/block", name))
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// Windows disk (sectors): C: 2048+16384 (8 MiB), /boot 20480+4096 (2 MiB),
// root 26624+8192 (4 MiB). root.disk: ESP 2048+2048, /boot 4096+2048, root
// 6144+6144 (3 MiB), so the source root fits its 4 MiB target.
func newFixture(t *testing.T) *fixture {
	fx := &fixture{t: t, root: t.TempDir()}
	fx.dir = filepath.Join(fx.root, "host/wootc/install")
	os.MkdirAll(fx.dir, 0o755)
	os.MkdirAll(fx.dev("disk/by-partuuid"), 0o755)
	os.MkdirAll(fx.dev("disk/by-uuid"), 0o755)

	writeGPT(t, fx.dev("vda"), diskGUID, []part{
		{msDataType, cGUID, 2048, 16384},
		{linuxPartitionType, bootGUID, 20480, 4096},
		{linuxPartitionType, rootGUID, 26624, 8192},
	}, 36864)
	fx.sysfs("pci/vda", "vda", map[string]string{"queue/logical_block_size": "512"})
	for i, p := range []struct {
		guid  string
		first uint64
		size  int
	}{{cGUID, 2048, 8 * mib}, {bootGUID, 20480, 2 * mib}, {rootGUID, 26624, 4 * mib}} {
		name := "vda" + strconv.Itoa(i+1)
		fx.sysfs("pci/vda", name, map[string]string{"partition": strconv.Itoa(i + 1), "start": strconv.FormatUint(p.first, 10)})
		writeFile(t, fx.dev(name), bytes.Repeat([]byte{0x5a}, p.size)) // old Windows bytes, no signature
		os.Symlink("../../"+name, fx.dev("disk/by-partuuid/"+p.guid))
	}
	writeFile(t, fx.dev("vda1"), append([]byte("\xeb\x52\x90NTFS    "), make([]byte, 8*mib-11)...))

	writeGPT(t, fx.dev("loop0"), "99999999-0000-0000-0000-000000000000", []part{
		{espType, "dddddddd-0000-0000-0000-000000000001", 2048, 2048},
		{"bc13c2ff-59e6-4262-a352-b275fd6f7172", "dddddddd-0000-0000-0000-000000000002", 4096, 2048},
		{"4f68bce3-e8cd-4db1-96e7-fbcaf984b709", "dddddddd-0000-0000-0000-000000000003", 6144, 6144},
	}, 12288+2048)
	fx.sysfs("virtual", "loop0", map[string]string{"queue/logical_block_size": "512"})
	for i := 1; i <= 3; i++ {
		name := "loop0p" + strconv.Itoa(i)
		fx.sysfs("virtual/loop0", name, map[string]string{"partition": strconv.Itoa(i)})
	}
	writeFile(t, fx.dev("loop0p1"), vfatImage(mib))
	writeFile(t, fx.dev("loop0p2"), xfsImage(t, srcBootFS, mib, 0xb0))
	writeFile(t, fx.dev("loop0p3"), xfsImage(t, srcRootFS, 3*mib, 0xc0))
	os.Symlink("../../loop0p3", fx.dev("disk/by-uuid/"+srcRootFS))

	room, _ := json.Marshal(map[string]any{
		"schemaVersion": 1, "diskGuid": diskGUID, "sourceCPartitionGuid": cGUID,
		"sourceCSizeBeforeBytes": 64 * mib, "bootPartitionGuid": bootGUID, "bootSizeBytes": 2 * mib,
		"rootPartitionGuid": rootGUID, "rootSizeBytes": 4 * mib,
		"partitionType": linuxPartitionType, "createdAt": "2026-12-05T00:00:00Z",
	})
	writeFile(t, filepath.Join(fx.dir, roomReceiptName), room)

	fx.tools = &fakeTools{t: t, mounted: map[string]string{}, files: map[string]map[string]string{},
		trees: map[string]map[string]string{
			fx.dev("vda3"): {
				"ostree/deploy/default/deploy/abc.0/etc/fstab": "# comment UUID=" + srcBootFS + "\n" +
					"UUID=" + srcBootFS + " /boot xfs defaults 1 2\n" +
					"UUID=" + strings.ToLower(espVolID) + " /boot/efi vfat umask=0077 0 2\n" +
					"tmpfs /tmp tmpfs defaults 0 0\n",
			},
			fx.dev("vda2"): {
				"loader.1/entries/ostree-1.conf": "title Test\nlinux /ostree/x/vmlinuz\noptions root=UUID=" + srcRootFS + " rw ostree=/ostree/boot.1/default/abc/0 boot=UUID=" + srcBootFS + "\n",
			},
		}}
	fx.env = &env{
		Cmdline:    "BOOT_IMAGE=/x root=UUID=" + srcRootFS + " rw loop=/wootc/disks/root.disk wootc.host_uuid=0123 wootc.graduate=" + bootGUID + "," + rootGUID,
		HostDir:    filepath.Join(fx.root, "host"),
		LoopDevice: fx.dev("loop0"),
		SysBlock:   filepath.Join(fx.root, "sys/class/block"),
		DevDir:     filepath.Join(fx.root, "dev"),
		ByPartUUID: fx.dev("disk/by-partuuid"),
		ByUUID:     fx.dev("disk/by-uuid"),
		WorkDir:    filepath.Join(fx.root, "work"),
		Tools:      fx.tools,
		Log:        func(s string) { fx.logs = append(fx.logs, s) },
		Write:      plainWrite,
	}
	return fx
}

func (fx *fixture) read(name string) []byte {
	b, err := os.ReadFile(fx.dev(name))
	if err != nil {
		fx.t.Fatal(err)
	}
	return b
}

func (fx *fixture) record() *graduationRecord {
	r, err := readRecord(filepath.Join(fx.dir, graduationRecordName))
	if err != nil {
		fx.t.Fatal(err)
	}
	return r
}
