package main

import (
	"os"
	"path/filepath"
	"strings"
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

// isMountpoint reports whether dir is on another device than its parent.
func isMountpoint(dir string) bool {
	var a, b syscall.Stat_t
	if syscall.Stat(dir, &a) != nil || syscall.Stat(filepath.Dir(dir), &b) != nil {
		return false
	}
	return a.Dev != b.Dev
}

// linkXattrs copies extended attributes without following symbolic links
// (llistxattr, lgetxattr, lsetxattr), so SELinux labels of links survive.
type linkXattrs struct{}

func xattrCall(trap uintptr, path, name string, buf []byte, flags uintptr) (int, error) {
	p, err := syscall.BytePtrFromString(path)
	if err != nil {
		return 0, err
	}
	var np *byte
	if name != "" {
		if np, err = syscall.BytePtrFromString(name); err != nil {
			return 0, err
		}
	}
	var bp unsafe.Pointer
	if len(buf) > 0 {
		bp = unsafe.Pointer(&buf[0])
	}
	var r uintptr
	var errno syscall.Errno
	if trap == syscall.SYS_LLISTXATTR {
		r, _, errno = syscall.Syscall(trap, uintptr(unsafe.Pointer(p)), uintptr(bp), uintptr(len(buf)))
	} else {
		r, _, errno = syscall.Syscall6(trap, uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(np)), uintptr(bp), uintptr(len(buf)), flags, 0)
	}
	if errno != 0 {
		return 0, errno
	}
	return int(r), nil
}

func (linkXattrs) List(path string) ([]string, error) {
	n, err := xattrCall(syscall.SYS_LLISTXATTR, path, "", nil, 0)
	if err != nil || n == 0 {
		return nil, err
	}
	buf := make([]byte, n)
	if n, err = xattrCall(syscall.SYS_LLISTXATTR, path, "", buf, 0); err != nil {
		return nil, err
	}
	var names []string
	for _, s := range strings.Split(string(buf[:n]), "\x00") {
		if s != "" {
			names = append(names, s)
		}
	}
	return names, nil
}

func (linkXattrs) Get(path, name string) ([]byte, error) {
	n, err := xattrCall(syscall.SYS_LGETXATTR, path, name, nil, 0)
	if err != nil {
		return nil, err
	}
	buf := make([]byte, n)
	if n > 0 {
		if n, err = xattrCall(syscall.SYS_LGETXATTR, path, name, buf, 0); err != nil {
			return nil, err
		}
	}
	return buf[:n], nil
}

func (linkXattrs) Set(path, name string, value []byte) error {
	_, err := xattrCall(syscall.SYS_LSETXATTR, path, name, value, 0)
	return err
}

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
