//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"syscall"
	"unsafe"
)

// ErrAlreadyRunning is returned when another guicang-win process holds the
// per-data-directory lock.
var ErrAlreadyRunning = errors.New("another guicang-win instance is already using this data directory")

var procCreateFileW = syscall.NewLazyDLL("kernel32.dll").NewProc("CreateFileW")

// instanceLock holds an exclusive (share mode 0) handle on <data-dir>\pengpai-win.lock.
// The kernel releases it automatically if the process dies, so stale locks do
// not require manual cleanup.
type instanceLock struct {
	file *os.File
	path string
}

func acquireInstanceLock(path string) (*instanceLock, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	// GENERIC_READ|GENERIC_WRITE, no sharing, OPEN_ALWAYS, FILE_ATTRIBUTE_NORMAL.
	r1, _, e1 := procCreateFileW.Call(
		uintptr(unsafe.Pointer(p)),
		uintptr(syscall.GENERIC_READ|syscall.GENERIC_WRITE),
		0,
		0,
		uintptr(syscall.OPEN_ALWAYS),
		uintptr(syscall.FILE_ATTRIBUTE_NORMAL),
		0,
	)
	if r1 == uintptr(syscall.InvalidHandle) {
		// ERROR_SHARING_VIOLATION (32) / ERROR_LOCK_VIOLATION (33).
		if errno, ok := e1.(syscall.Errno); ok && (errno == 32 || errno == 33) {
			return nil, fmt.Errorf("%w (lock file: %s)", ErrAlreadyRunning, path)
		}
		return nil, fmt.Errorf("acquire instance lock %s: %w", path, e1)
	}
	f := os.NewFile(r1, path)
	_ = f.Truncate(0)
	_, _ = f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
	_ = f.Sync()
	return &instanceLock{file: f, path: path}, nil
}

func (l *instanceLock) Release() {
	if l == nil || l.file == nil {
		return
	}
	_ = l.file.Close()
	l.file = nil
}
