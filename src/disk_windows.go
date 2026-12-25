//go:build windows

package main

import (
	"fmt"
	"syscall"
	"unsafe"
)

var procGetDiskFreeSpaceExW = syscall.NewLazyDLL("kernel32.dll").NewProc("GetDiskFreeSpaceExW")

// diskUsage queries Windows for total and available bytes on the volume that
// contains path (GetDiskFreeSpaceExW, no admin rights required).
func diskUsage(path string) DiskUsage {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return DiskUsage{Path: path, Error: err.Error()}
	}
	var freeAvail, total, totalFree uint64
	r1, _, e1 := procGetDiskFreeSpaceExW.Call(
		uintptr(unsafe.Pointer(p)),
		uintptr(unsafe.Pointer(&freeAvail)),
		uintptr(unsafe.Pointer(&total)),
		uintptr(unsafe.Pointer(&totalFree)),
	)
	if r1 == 0 {
		msg := "GetDiskFreeSpaceExW failed"
		if e1 != nil {
			msg = fmt.Sprintf("GetDiskFreeSpaceExW: %v", e1)
		}
		return DiskUsage{Path: path, Error: msg}
	}
	return makeDiskUsage(path, total, freeAvail)
}
