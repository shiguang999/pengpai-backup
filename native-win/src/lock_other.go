//go:build !windows

package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
)

var ErrAlreadyRunning = errors.New("another guicang-win instance is already using this data directory")

// instanceLock is a best-effort fallback for non-Windows development builds.
// The production target is Windows, where lock_windows.go uses an exclusive
// kernel file handle that is released automatically on process exit.
type instanceLock struct {
	path string
}

func acquireInstanceLock(path string) (*instanceLock, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if os.IsExist(err) {
			return nil, fmt.Errorf("%w (lock file: %s)", ErrAlreadyRunning, path)
		}
		return nil, err
	}
	_, _ = f.WriteString(strconv.Itoa(os.Getpid()) + "\n")
	_ = f.Close()
	return &instanceLock{path: path}, nil
}

func (l *instanceLock) Release() {
	if l != nil && l.path != "" {
		_ = os.Remove(l.path)
	}
}
