package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
)

// The graduation record. The initramfs writes it beside linux-room.json on
// the Windows volume (<storage>\wootc\install\linux-graduation.json):
//
//   - "copying": written before the first byte goes to the partitions. The
//     partitions may hold a partial copy. Windows may still give the space
//     back.
//   - "failed": the copy did not finish or did not verify. The partitions
//     were made unrecognisable again. Windows may still give the space back.
//   - "graduated": both copies are verified and carry their own UUIDs. The
//     Windows app refuses to delete the partitions unless the person chooses
//     to remove Linux (app/linux_graduation.go reads the same fields).
//
// The record names the partitions and the UUIDs, so a later boot can finish
// or undo an interrupted run without guessing.
const (
	graduationRecordName = "linux-graduation.json"
	graduationLogName    = "linux-graduation.log"
	roomReceiptName      = "linux-room.json"
	linuxPartitionType   = "0fc63daf-8483-4772-8e79-3d69d8477de4"

	stateCopying   = "copying"
	stateFailed    = "failed"
	stateGraduated = "graduated"
	// stateRefused: a checked request that wrote nothing to the partitions.
	stateRefused = "refused"
)

type graduationRecord struct {
	SchemaVersion     int    `json:"schemaVersion"`
	State             string `json:"state"`
	BootPartitionGUID string `json:"bootPartitionGuid"`
	RootPartitionGUID string `json:"rootPartitionGuid"`
	Filesystem        string `json:"filesystem"`
	BootFilesystem    string `json:"bootFilesystem,omitempty"`
	SourceBootUUID    string `json:"sourceBootUuid"`
	SourceRootUUID    string `json:"sourceRootUuid"`
	NativeBootUUID    string `json:"nativeBootUuid"`
	NativeRootUUID    string `json:"nativeRootUuid"`
	Reason            string `json:"reason,omitempty"`
}

// roomReceipt is the subset of app/linux_room.go LinuxRoomReceipt that the
// graduation checks. Unknown fields are allowed: the Windows app owns the
// schema, and it validated the receipt when it wrote it.
type roomReceipt struct {
	SchemaVersion        int    `json:"schemaVersion"`
	DiskGUID             string `json:"diskGuid"`
	SourceCPartitionGUID string `json:"sourceCPartitionGuid"`
	BootPartitionGUID    string `json:"bootPartitionGuid"`
	BootSizeBytes        uint64 `json:"bootSizeBytes"`
	RootPartitionGUID    string `json:"rootPartitionGuid"`
	RootSizeBytes        uint64 `json:"rootSizeBytes"`
	PartitionType        string `json:"partitionType"`
}

var guidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func validGUID(s string) bool {
	return guidPattern.MatchString(s) && s != "00000000-0000-0000-0000-000000000000"
}

func readBounded(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s is too large", filepath.Base(path))
	}
	return data, nil
}

func readRoomReceipt(path string) (roomReceipt, error) {
	var r roomReceipt
	data, err := readBounded(path, 4096)
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")), &r); err != nil {
		return r, fmt.Errorf("linux-room.json is not valid JSON: %w", err)
	}
	if r.SchemaVersion != 1 {
		return r, errors.New("linux-room.json has an unknown schema")
	}
	for _, g := range []string{r.DiskGUID, r.SourceCPartitionGUID, r.BootPartitionGUID, r.RootPartitionGUID} {
		if !validGUID(g) {
			return r, errors.New("linux-room.json has an invalid GPT identity")
		}
	}
	if r.BootPartitionGUID == r.RootPartitionGUID || r.PartitionType != linuxPartitionType {
		return r, errors.New("linux-room.json does not name two Linux partitions")
	}
	if r.BootSizeBytes == 0 || r.RootSizeBytes == 0 {
		return r, errors.New("linux-room.json has no partition sizes")
	}
	return r, nil
}

func readRecord(path string) (*graduationRecord, error) {
	data, err := readBounded(path, 4096)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var r graduationRecord
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return nil, fmt.Errorf("%s is not a valid record: %w", graduationRecordName, err)
	}
	if r.SchemaVersion != 1 || !validGUID(r.BootPartitionGUID) || !validGUID(r.RootPartitionGUID) {
		return nil, fmt.Errorf("%s has an invalid identity", graduationRecordName)
	}
	switch r.State {
	case stateCopying, stateFailed, stateGraduated, stateRefused:
	default:
		return nil, fmt.Errorf("%s has an unknown state %q", graduationRecordName, r.State)
	}
	return &r, nil
}

// writeRecord replaces the record atomically and durably through write
// (protectedWrite on the Windows volume).
func writeRecord(write func(string, []byte) error, path string, r graduationRecord) error {
	r.SchemaVersion = 1
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return write(path, data)
}

// plainWrite is the atomic write without a Windows descriptor: a temporary
// file in the same directory, fsync, rename, then fsync of the directory.
// The tests use it; on the Windows volume protectedWrite is used instead.
func plainWrite(path string, data []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	if d, err := os.Open(filepath.Dir(path)); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}

func newUUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return uuidText(b[:]), nil
}
