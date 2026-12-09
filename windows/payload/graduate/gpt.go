package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
)

// gptEntry is one used entry of a GUID partition table. Number is the
// partition number the kernel gives it (entry index + 1).
type gptEntry struct {
	Number   int
	Type     string
	Unique   string
	FirstLBA uint64
	LastLBA  uint64
}

type gptTable struct {
	DiskGUID   string
	SectorSize uint64
	Entries    []gptEntry
}

// guidText formats a GUID stored in the GPT mixed-endian layout.
func guidText(b []byte) string {
	return fmt.Sprintf("%08x-%04x-%04x-%x-%x",
		binary.LittleEndian.Uint32(b[0:4]), binary.LittleEndian.Uint16(b[4:6]),
		binary.LittleEndian.Uint16(b[6:8]), b[8:10], b[10:16])
}

// readGPT reads the primary GPT of a disk and checks both of its CRCs. A
// table that does not check out is an error, never an empty table.
func readGPT(disk io.ReaderAt, sectorSize uint64) (gptTable, error) {
	if sectorSize < 512 || sectorSize > 4096 || sectorSize&(sectorSize-1) != 0 {
		return gptTable{}, fmt.Errorf("invalid logical sector size %d", sectorSize)
	}
	header := make([]byte, sectorSize)
	if _, err := disk.ReadAt(header, int64(sectorSize)); err != nil {
		return gptTable{}, fmt.Errorf("read GPT header: %w", err)
	}
	if !bytes.Equal(header[0:8], []byte("EFI PART")) {
		return gptTable{}, errors.New("no GPT header")
	}
	size := binary.LittleEndian.Uint32(header[12:16])
	if size < 92 || uint64(size) > sectorSize {
		return gptTable{}, errors.New("invalid GPT header size")
	}
	check := append([]byte(nil), header[:size]...)
	copy(check[16:20], []byte{0, 0, 0, 0})
	if crc32.ChecksumIEEE(check) != binary.LittleEndian.Uint32(header[16:20]) {
		return gptTable{}, errors.New("GPT header CRC mismatch")
	}
	entriesLBA := binary.LittleEndian.Uint64(header[72:80])
	count := binary.LittleEndian.Uint32(header[80:84])
	entrySize := binary.LittleEndian.Uint32(header[84:88])
	if entrySize < 128 || entrySize > 1024 || count == 0 || count > 1024 {
		return gptTable{}, errors.New("invalid GPT entry array")
	}
	raw := make([]byte, uint64(count)*uint64(entrySize))
	if _, err := disk.ReadAt(raw, int64(entriesLBA*sectorSize)); err != nil {
		return gptTable{}, fmt.Errorf("read GPT entries: %w", err)
	}
	if crc32.ChecksumIEEE(raw) != binary.LittleEndian.Uint32(header[88:92]) {
		return gptTable{}, errors.New("GPT entry array CRC mismatch")
	}
	table := gptTable{DiskGUID: guidText(header[56:72]), SectorSize: sectorSize}
	zero := make([]byte, 16)
	for i := uint32(0); i < count; i++ {
		e := raw[uint64(i)*uint64(entrySize):]
		if bytes.Equal(e[0:16], zero) {
			continue
		}
		table.Entries = append(table.Entries, gptEntry{
			Number:   int(i) + 1,
			Type:     guidText(e[0:16]),
			Unique:   guidText(e[16:32]),
			FirstLBA: binary.LittleEndian.Uint64(e[32:40]),
			LastLBA:  binary.LittleEndian.Uint64(e[40:48]),
		})
	}
	return table, nil
}

func (t gptTable) find(unique string) (gptEntry, bool) {
	for _, e := range t.Entries {
		if e.Unique == unique {
			return e, true
		}
	}
	return gptEntry{}, false
}

func (e gptEntry) bytes(sectorSize uint64) uint64 {
	return (e.LastLBA - e.FirstLBA + 1) * sectorSize
}
