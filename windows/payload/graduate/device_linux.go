package main

import (
	"os"
	"syscall"
	"unsafe"
)

const (
	ioctlBLKGETSIZE64 = 0x80081272
	ioctlBLKFLSBUF    = 0x1261
)

// deviceSize is BLKGETSIZE64 for a block device, the file size otherwise.
func deviceSize(f *os.File) (uint64, error) {
	var size uint64
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), ioctlBLKGETSIZE64, uintptr(unsafe.Pointer(&size))); errno == 0 {
		return size, nil
	}
	st, err := f.Stat()
	if err != nil {
		return 0, err
	}
	return uint64(st.Size()), nil
}

// flushBuffers drops the device from the buffer cache (BLKFLSBUF), so the
// verification reads what the device holds. A regular file ignores it.
func flushBuffers(f *os.File) {
	syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), ioctlBLKFLSBUF, 0) //nolint:errcheck
}

// openExclusive opens a block device with O_EXCL: the kernel refuses it while
// the device is mounted or held, which proves nothing uses the filesystem.
func openExclusive(path string, flag int) (*os.File, error) {
	return os.OpenFile(path, flag|syscall.O_EXCL, 0)
}

func mountFS(dev, fsType, dir string) error { return syscall.Mount(dev, dir, fsType, 0, "") }

func unmountFS(dir string) error { return syscall.Unmount(dir, 0) }

type sysXattrs struct{}

func (sysXattrs) Get(path, name string) ([]byte, error) {
	n, err := syscall.Getxattr(path, name, nil)
	if err != nil {
		return nil, err
	}
	if n <= 0 || n > 65536 {
		return nil, syscall.ERANGE
	}
	b := make([]byte, n)
	n, err = syscall.Getxattr(path, name, b)
	if err != nil {
		return nil, err
	}
	return b[:n], nil
}

func (sysXattrs) Set(path, name string, value []byte) error {
	return syscall.Setxattr(path, name, value, 0)
}
