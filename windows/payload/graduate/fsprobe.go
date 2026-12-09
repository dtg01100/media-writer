package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
)

// fsSignature is what probeFS found at the start of a block device.
type fsSignature struct {
	Type string // "" when no known signature is present
	UUID string // the filesystem UUID, lower case; "" when the type has none
}

func uuidText(b []byte) string {
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func readAtMost(r io.ReaderAt, off int64, n int) []byte {
	b := make([]byte, n)
	got, _ := r.ReadAt(b, off)
	return b[:got]
}

// probeFS recognises the filesystems the graduation copies (xfs, ext2/3/4,
// btrfs) with their UUIDs, and the common signatures that make a partition
// "not empty" (vfat, NTFS, LUKS, swap). It reads only; it never decides.
func probeFS(r io.ReaderAt) fsSignature {
	head := readAtMost(r, 0, 4096)
	if len(head) >= 48 && bytes.Equal(head[0:4], []byte("XFSB")) {
		return fsSignature{Type: "xfs", UUID: uuidText(head[32:48])}
	}
	if len(head) >= 6 && bytes.Equal(head[0:6], []byte("LUKS\xba\xbe")) {
		return fsSignature{Type: "crypto_LUKS"}
	}
	if len(head) >= 1024+120 && binary.LittleEndian.Uint16(head[1024+56:1024+58]) == 0xef53 {
		return fsSignature{Type: "ext4", UUID: uuidText(head[1024+104 : 1024+120])}
	}
	if sb := readAtMost(r, 65536, 128); len(sb) == 128 && bytes.Equal(sb[64:72], []byte("_BHRfS_M")) {
		return fsSignature{Type: "btrfs", UUID: uuidText(sb[32:48])}
	}
	if len(head) >= 512 && bytes.Equal(head[3:11], []byte("NTFS    ")) {
		return fsSignature{Type: "ntfs"}
	}
	if len(head) >= 512 && head[510] == 0x55 && head[511] == 0xaa {
		switch {
		case bytes.Equal(head[82:87], []byte("FAT32")):
			return fsSignature{Type: "vfat", UUID: fmt.Sprintf("%04X-%04X", binary.LittleEndian.Uint16(head[69:71]), binary.LittleEndian.Uint16(head[67:69]))}
		case bytes.Equal(head[54:57], []byte("FAT")):
			return fsSignature{Type: "vfat", UUID: fmt.Sprintf("%04X-%04X", binary.LittleEndian.Uint16(head[41:43]), binary.LittleEndian.Uint16(head[39:41]))}
		}
	}
	if len(head) == 4096 && bytes.Equal(head[4086:4096], []byte("SWAPSPACE2")) {
		return fsSignature{Type: "swap"}
	}
	return fsSignature{}
}

// copyable reports whether the graduation can copy and re-identify this
// filesystem type.
func copyable(fsType string) bool {
	switch fsType {
	case "xfs", "ext4", "btrfs":
		return true
	}
	return false
}
