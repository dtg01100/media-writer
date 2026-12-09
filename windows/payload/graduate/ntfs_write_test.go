package main

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The descriptor wootc-ntfs-state-write accepts (SYSTEM and Administrators
// own and may change the file; nobody else may).
const protectedSD = "0100048c48000000580000000000000014000000020034000200000000101400ff011f0001010000000000051200000000101800ff011f000102000000000005200000002002000001020000000000052000000020020000010100000000000512000000"

type fakeXattrs struct {
	values  map[string][]byte // path + "\x00" + name
	failSet bool
}

func (f *fakeXattrs) Get(path, name string) ([]byte, error) {
	v, ok := f.values[path+"\x00"+name]
	if !ok {
		return nil, errors.New("ENODATA")
	}
	return v, nil
}

func (f *fakeXattrs) Set(path, name string, value []byte) error {
	if f.failSet {
		return errors.New("EOPNOTSUPP")
	}
	f.values[path+"\x00"+name] = append([]byte(nil), value...)
	return nil
}

func sd(t *testing.T) []byte {
	b, err := hex.DecodeString(protectedSD)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Run 47502546559: a log that Linux created on NTFS let Everyone change it,
// and the Windows app then refused its whole install folder, uninstall
// included. A written file must carry the template's trusted descriptor.
func TestProtectedWriteCopiesTheWindowsDescriptorFirst(t *testing.T) {
	dir := t.TempDir()
	template := filepath.Join(dir, "state.json")
	os.WriteFile(template, []byte("{}"), 0o600)
	x := &fakeXattrs{values: map[string][]byte{template + "\x00system.ntfs_security": sd(t)}}
	target := filepath.Join(dir, "install", "linux-graduation.log")
	os.MkdirAll(filepath.Dir(target), 0o700)
	if err := protectedWriter(x, template)(target, []byte("line\n")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(target); string(b) != "line\n" {
		t.Fatalf("content %q", b)
	}
	// The descriptor went onto the temporary file before its rename.
	found := false
	for k, v := range x.values {
		if strings.Contains(k, ".wootc-graduate-") && strings.HasSuffix(k, "\x00system.ntfs_security") && bytes.Equal(v, sd(t)) {
			found = true
		}
	}
	if !found {
		t.Fatal("no descriptor was set on the written file")
	}
}

func TestProtectedWriteRefusesWithoutATrustedDescriptor(t *testing.T) {
	dir := t.TempDir()
	template := filepath.Join(dir, "state.json")
	os.WriteFile(template, []byte("{}"), 0o600)
	untrusted := sd(t)
	untrusted[47] = 1 // a write grant to another SID
	cases := map[string]*fakeXattrs{
		"no descriptor":        {values: map[string][]byte{}},
		"untrusted descriptor": {values: map[string][]byte{template + "\x00system.ntfs_acl": untrusted}},
		"descriptor not set":   {values: map[string][]byte{template + "\x00system.ntfs_acl": sd(t)}, failSet: true},
	}
	for name, x := range cases {
		t.Run(name, func(t *testing.T) {
			target := filepath.Join(dir, name+".json")
			if err := protectedWriter(x, template)(target, []byte("x")); err == nil {
				t.Fatal("written without a trusted descriptor")
			}
			if _, err := os.Stat(target); !os.IsNotExist(err) {
				t.Fatal("a file was left behind")
			}
			left, _ := filepath.Glob(filepath.Join(dir, ".wootc-graduate-*"))
			if len(left) != 0 {
				t.Fatalf("temporary files left: %v", left)
			}
		})
	}
}

// The log goes quiet on the Windows volume rather than leave a file there
// that Windows would reject.
func TestLoggerStopsWritingTheFileWhenProtectionFails(t *testing.T) {
	calls := 0
	l := &logger{file: "/nonexistent/linux-graduation.log", write: func(string, []byte) error { calls++; return errors.New("no descriptor") }}
	l.write1("one")
	l.write1("two")
	if calls != 1 {
		t.Fatalf("%d writes after the first failure", calls)
	}
}

func TestLoggerKeepsPriorBootLinesAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	template := filepath.Join(dir, "state.json")
	if err := os.WriteFile(template, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	x := &fakeXattrs{values: map[string][]byte{template + "\x00system.ntfs_security": sd(t)}}
	write := protectedWriter(x, template)
	logFile := filepath.Join(dir, "install", graduationLogName)
	if err := os.MkdirAll(filepath.Dir(logFile), 0o700); err != nil {
		t.Fatal(err)
	}

	first := &logger{file: logFile, write: write}
	first.write1("copying /boot")
	first.write1("FAILED: power lost")

	second := &logger{file: logFile, write: write, lines: loadPriorLogLines(logFile)}
	second.write1("an earlier graduation was interrupted")

	got, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		"wootc: graduate: copying /boot",
		"wootc: graduate: FAILED: power lost",
		"wootc: graduate: an earlier graduation was interrupted",
	}, "\n") + "\n"
	if string(got) != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	// History is bounded to the most recent 200 lines.
	var many []string
	for i := 0; i < 250; i++ {
		many = append(many, fmt.Sprintf("wootc: graduate: line-%03d-%s", i, strings.Repeat("x", 300)))
	}
	if err := write(logFile, []byte(strings.Join(many, "\n")+"\n")); err != nil {
		t.Fatal(err)
	}
	capped := loadPriorLogLines(logFile)
	if len(capped) != 200 || capped[0] != many[50] || capped[199] != many[249] {
		t.Fatalf("got %d lines (%q .. %q)", len(capped), capped[0], capped[len(capped)-1])
	}

	// A symlink is ignored rather than followed.
	link := filepath.Join(dir, "link.log")
	if err := os.Symlink(logFile, link); err != nil {
		t.Fatal(err)
	}
	if lines := loadPriorLogLines(link); lines != nil {
		t.Fatalf("followed symlink: %v", lines)
	}
}

func TestDescriptorCheckMatchesStateWriter(t *testing.T) {
	ours, err := os.ReadFile("ntfs_security.go")
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := os.ReadFile("../ntfs-state-write/security.go")
	if err != nil {
		t.Fatal(err)
	}
	_, body, _ := strings.Cut(string(ours), "\n")
	if body != string(theirs) {
		t.Fatal("ntfs_security.go differs from payload/ntfs-state-write/security.go")
	}
}
