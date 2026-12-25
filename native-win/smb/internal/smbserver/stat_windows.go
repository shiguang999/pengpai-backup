//go:build windows

package smbserver

import (
	"os"
	"syscall"
	"unsafe"
)

// PENGPAI PATCH (see UPSTREAM.md): upstream's stat_other.go reports no
// capacity on Windows and info.go then substitutes a fixed 1 TiB figure. The
// phone shows the storage capacity it reads from the share and the protocol
// advertises the real capacity from the local filesystem; report the real
// volume figures here so both agree. File identity still falls back to paths
// on Windows, exactly as it does upstream for non-Linux/Darwin builds.

func sysStat(os.FileInfo) (sysInfo, bool) { return sysInfo{}, false }

var (
	kernel32                = syscall.NewLazyDLL("kernel32.dll")
	procGetDiskFreeSpaceExW = kernel32.NewProc("GetDiskFreeSpaceExW")
)

// diskSpace reports the capacity of the volume holding dir the way the Linux
// implementation does: as counts of 4 KiB units, not as bytes. GetDiskFree-
// SpaceExW returns bytes, so divide by the unit before returning. totalBytes
// is the volume size, totalFreeBytes is free space on the volume and
// freeBytesAvailable is what the calling user may use (quotas included).
func diskSpace(dir string) (total, free, avail uint64, unit uint32, err error) {
	const block = 4096
	p, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	var freeToCaller, totalBytes, totalFree uint64
	r1, _, e1 := procGetDiskFreeSpaceExW.Call(
		uintptr(unsafe.Pointer(p)),
		uintptr(unsafe.Pointer(&freeToCaller)),
		uintptr(unsafe.Pointer(&totalBytes)),
		uintptr(unsafe.Pointer(&totalFree)),
	)
	if r1 == 0 {
		if e1 != syscall.Errno(0) {
			return 0, 0, 0, 0, e1
		}
		return 0, 0, 0, 0, syscall.EINVAL
	}
	return totalBytes / block, totalFree / block, freeToCaller / block, block, nil
}
