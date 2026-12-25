//go:build windows

package main

import (
	"os"
	"syscall"
)

// isLinkOrReparse reports whether a directory entry is a symlink, junction,
// mount point or any other Windows reparse point. Browsing, scanning and
// deletion never follow these.
func isLinkOrReparse(info os.FileInfo) bool {
	if info == nil {
		return false
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return true
	}
	if data, ok := info.Sys().(*syscall.Win32FileAttributeData); ok && data != nil {
		return data.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0
	}
	return false
}
