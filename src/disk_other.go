//go:build !windows

package main

import (
	"syscall"
)

func diskUsage(path string) DiskUsage {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return DiskUsage{Path: path, Error: err.Error()}
	}
	bsize := uint64(st.Bsize)
	return makeDiskUsage(path, st.Blocks*bsize, st.Bavail*bsize)
}
