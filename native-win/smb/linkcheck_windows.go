//go:build windows

package main

import (
	"syscall"
	"unsafe"
)

// A junction (mount point) and a directory symbolic link are both reparse
// points. Go's filepath.EvalSymlinks follows symbolic links, but relying on it
// alone missed a junction at the root in testing, so the share root and every
// existing ancestor are checked for FILE_ATTRIBUTE_REPARSE_POINT directly.
// This matches the protocol's POSIX rule that localRoot.resolve() == localRoot.
const fileAttributeReparsePoint = 0x400

var procGetFileAttributesW = syscall.NewLazyDLL("kernel32.dll").NewProc("GetFileAttributesW")

func isReparsePoint(path string) (bool, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return false, err
	}
	r1, _, e1 := procGetFileAttributesW.Call(uintptr(unsafe.Pointer(p)))
	if uint32(r1) == 0xFFFFFFFF {
		if e1 != syscall.Errno(0) {
			return false, e1
		}
		return false, syscall.EINVAL
	}
	return r1&fileAttributeReparsePoint != 0, nil
}
