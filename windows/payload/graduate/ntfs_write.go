package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// The Windows app refuses its whole install folder when one file in it lets
// Everyone change it (state_trust_windows.go), and a file that Linux creates
// on NTFS gets such a descriptor. So every file this program writes under
// \wootc\install takes the Windows security descriptor of a file that Windows
// staged (state.json), set before any byte is written, exactly as
// wootc-ntfs-state-write does for the first-boot evidence. Without a usable
// descriptor nothing is written there.

type xattrs interface {
	Get(path, name string) ([]byte, error)
	Set(path, name string, value []byte) error
}

var errNoDescriptor = errors.New("no Windows security descriptor")

func readDescriptor(x xattrs, template string) (string, []byte, error) {
	for _, name := range []string{"system.ntfs_acl", "system.ntfs_security"} {
		sd, err := x.Get(template, name)
		if err == nil && len(sd) > 0 {
			if err := validateDescriptor(sd); err != nil {
				return "", nil, fmt.Errorf("the descriptor of %s is not trusted: %w", filepath.Base(template), err)
			}
			return name, sd, nil
		}
	}
	return "", nil, fmt.Errorf("%w on %s", errNoDescriptor, template)
}

// protectedWriter writes atomically with the descriptor of template.
func protectedWriter(x xattrs, template string) func(string, []byte) error {
	return func(path string, data []byte) error {
		if st, err := os.Lstat(template); err != nil || !st.Mode().IsRegular() {
			return fmt.Errorf("%w: template %s is not a regular file", errNoDescriptor, template)
		}
		name, sd, err := readDescriptor(x, template)
		if err != nil {
			return err
		}
		f, err := os.CreateTemp(filepath.Dir(path), ".wootc-graduate-*")
		if err != nil {
			return err
		}
		tmp := f.Name()
		defer os.Remove(tmp)
		defer f.Close()
		if err := x.Set(tmp, name, sd); err != nil {
			return fmt.Errorf("protect %s: %w", filepath.Base(path), err)
		}
		if got, err := x.Get(tmp, name); err != nil || !bytes.Equal(got, sd) {
			return fmt.Errorf("the Windows descriptor of %s did not round-trip", filepath.Base(path))
		}
		if _, err := f.Write(data); err != nil {
			return err
		}
		if err := f.Sync(); err != nil {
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
}
