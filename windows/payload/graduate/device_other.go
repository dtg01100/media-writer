//go:build !linux

package main

import "os"

func deviceSize(f *os.File) (uint64, error) {
	st, err := f.Stat()
	if err != nil {
		return 0, err
	}
	return uint64(st.Size()), nil
}

func flushBuffers(*os.File) {}

func openExclusive(path string, flag int) (*os.File, error) { return os.OpenFile(path, flag, 0) }

func mountFS(dev, fsType, dir string) error { return os.ErrInvalid }

func unmountFS(dir string) error { return os.ErrInvalid }

func isMountpoint(string) bool { return false }

type linkXattrs struct{}

func (linkXattrs) List(string) ([]string, error)      { return nil, os.ErrInvalid }
func (linkXattrs) Get(string, string) ([]byte, error) { return nil, os.ErrInvalid }
func (linkXattrs) Set(string, string, []byte) error   { return os.ErrInvalid }

func varMoveMain() {}

type sysXattrs struct{}

func (sysXattrs) Get(string, string) ([]byte, error) { return nil, os.ErrInvalid }
func (sysXattrs) Set(string, string, []byte) error   { return os.ErrInvalid }

func treeNeed(string) (uint64, error) { return 0, os.ErrInvalid }
