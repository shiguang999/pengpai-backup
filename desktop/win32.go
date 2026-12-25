//go:build windows

package main

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// Win32 bindings used by the native shell.  Everything here is pure Go: no
// cgo, no MinGW and no windres are involved.  The shell only uses a small
// stable subset of user32/shell32/kernel32 so that it keeps working on every
// supported Windows 10/11 build.

var (
	modUser32   = windows.NewLazySystemDLL("user32.dll")
	modGdi32    = windows.NewLazySystemDLL("gdi32.dll")
	modShell32  = windows.NewLazySystemDLL("shell32.dll")
	modKernel32 = windows.NewLazySystemDLL("kernel32.dll")
	modShcore   = windows.NewLazySystemDLL("shcore.dll")
)

var (
	procRegisterClassExW              = modUser32.NewProc("RegisterClassExW")
	procFindWindowW                   = modUser32.NewProc("FindWindowW")
	procCreateWindowExW               = modUser32.NewProc("CreateWindowExW")
	procDefWindowProcW                = modUser32.NewProc("DefWindowProcW")
	procDestroyWindow                 = modUser32.NewProc("DestroyWindow")
	procShowWindow                    = modUser32.NewProc("ShowWindow")
	procUpdateWindow                  = modUser32.NewProc("UpdateWindow")
	procSetForegroundWindow           = modUser32.NewProc("SetForegroundWindow")
	procGetForegroundWindow           = modUser32.NewProc("GetForegroundWindow")
	procGetMessageW                   = modUser32.NewProc("GetMessageW")
	procTranslateMessage              = modUser32.NewProc("TranslateMessage")
	procDispatchMessageW              = modUser32.NewProc("DispatchMessageW")
	procPostQuitMessage               = modUser32.NewProc("PostQuitMessage")
	procPostMessageW                  = modUser32.NewProc("PostMessageW")
	procGetClientRect                 = modUser32.NewProc("GetClientRect")
	procGetWindowRect                 = modUser32.NewProc("GetWindowRect")
	procSystemParametersInfoW         = modUser32.NewProc("SystemParametersInfoW")
	procGetSystemMetrics              = modUser32.NewProc("GetSystemMetrics")
	procLoadImageW                    = modUser32.NewProc("LoadImageW")
	procLoadIconW                     = modUser32.NewProc("LoadIconW")
	procLoadCursorW                   = modUser32.NewProc("LoadCursorW")
	procRegisterWindowMessageW        = modUser32.NewProc("RegisterWindowMessageW")
	procCreatePopupMenu               = modUser32.NewProc("CreatePopupMenu")
	procAppendMenuW                   = modUser32.NewProc("AppendMenuW")
	procSetMenuDefaultItem            = modUser32.NewProc("SetMenuDefaultItem")
	procTrackPopupMenu                = modUser32.NewProc("TrackPopupMenu")
	procDestroyMenu                   = modUser32.NewProc("DestroyMenu")
	procGetCursorPos                  = modUser32.NewProc("GetCursorPos")
	procMessageBoxW                   = modUser32.NewProc("MessageBoxW")
	procIsWindowVisible               = modUser32.NewProc("IsWindowVisible")
	procIsIconic                      = modUser32.NewProc("IsIconic")
	procSetWindowTextW                = modUser32.NewProc("SetWindowTextW")
	procSetFocus                      = modUser32.NewProc("SetFocus")
	procSetProcessDPIAware            = modUser32.NewProc("SetProcessDPIAware")
	procSetProcessDpiAwarenessContext = modUser32.NewProc("SetProcessDpiAwarenessContext")
	procBeginPaint                    = modUser32.NewProc("BeginPaint")
	procEndPaint                      = modUser32.NewProc("EndPaint")
	procDrawTextW                     = modUser32.NewProc("DrawTextW")
	procGetStockObject                = modGdi32.NewProc("GetStockObject")
	procSelectObject                  = modGdi32.NewProc("SelectObject")
	procSetBkMode                     = modGdi32.NewProc("SetBkMode")
	procSetTextColor                  = modGdi32.NewProc("SetTextColor")
	procInvalidateRect                = modUser32.NewProc("InvalidateRect")
	procOpenClipboard                 = modUser32.NewProc("OpenClipboard")
	procEmptyClipboard                = modUser32.NewProc("EmptyClipboard")
	procSetClipboardData              = modUser32.NewProc("SetClipboardData")
	procCloseClipboard                = modUser32.NewProc("CloseClipboard")

	procSetProcessDpiAwareness = modShcore.NewProc("SetProcessDpiAwareness")

	procShellNotifyIconW = modShell32.NewProc("Shell_NotifyIconW")
	procShellExecuteW    = modShell32.NewProc("ShellExecuteW")

	procGlobalAlloc  = modKernel32.NewProc("GlobalAlloc")
	procGlobalLock   = modKernel32.NewProc("GlobalLock")
	procGlobalUnlock = modKernel32.NewProc("GlobalUnlock")
	procGlobalFree   = modKernel32.NewProc("GlobalFree")

	procCreateJobObjectW         = modKernel32.NewProc("CreateJobObjectW")
	procSetInformationJobObject  = modKernel32.NewProc("SetInformationJobObject")
	procAssignProcessToJobObject = modKernel32.NewProc("AssignProcessToJobObject")
	procCloseHandle              = modKernel32.NewProc("CloseHandle")
	procCreateMutexW             = modKernel32.NewProc("CreateMutexW")
	procGetModuleHandleW         = modKernel32.NewProc("GetModuleHandleW")
	procGetCurrentThreadId       = modKernel32.NewProc("GetCurrentThreadId")
)

const (
	wmNull            = 0x0000
	wmDestroy         = 0x0002
	wmPaint           = 0x000F
	wmClose           = 0x0010
	wmQueryEndSession = 0x0011
	wmEndSession      = 0x0016
	wmSize            = 0x0005
	wmSetIcon         = 0x0080
	wmGetMinMaxInfo   = 0x0024
	wmSysCommand      = 0x0112
	wmApp             = 0x8000

	scMinimize = 0xF020

	wsOverlappedWindow = 0x00CF0000
	wsClipChildren     = 0x02000000
	wsVisible          = 0x10000000
	wsOverlapped       = 0x00000000

	swHide      = 0
	swShow      = 5
	swRestore   = 9
	swShowFirst = 10

	swpNoZOrder   = 0x0004
	swpNoActivate = 0x0010
	swpShowWindow = 0x0040

	smCXIcon   = 11
	smCYIcon   = 12
	smCXSmIcon = 49
	smCYSmIcon = 50

	imageIcon      = 1
	lrLoadFromFile = 0x00000010
	lrShared       = 0x00008000
	idiApplication = 32512
	idcArrow       = 32512

	spiGetWorkArea = 0x0030

	mfString    = 0x00000000
	mfSeparator = 0x00000800
	mfGrayed    = 0x00000001
	mfByCommand = 0x00000000

	tpmRightButton = 0x0002
	tpmReturnCmd   = 0x0100
	tpmNonNotify   = 0x0080

	mbOK              = 0x00000000
	mbYesNo           = 0x00000004
	mbIconError       = 0x00000010
	mbIconWarning     = 0x00000030
	mbIconInformation = 0x00000040
	mbSetForeground   = 0x00010000
	mbTopMost         = 0x00040000
	idYes             = 6

	nimAdd    = 0
	nimModify = 1
	nimDelete = 2

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004
	nifInfo    = 0x00000010

	niifInfo    = 0x00000001
	niifWarning = 0x00000002
	niifError   = 0x00000003

	cfUnicodeText = 13
	gmemMoveable  = 0x0002

	iconSmall = 0
	iconBig   = 1

	dtCenter    = 0x00000001
	dtVCenter   = 0x00000004
	dtWordBreak = 0x00000010
	dtNoPrefix  = 0x00000800

	transparent    = 1
	defaultGUIFont = 17
)

// POINT / RECT / MSG / PAINTSTRUCT / NOTIFYICONDATAW mirror the 64-bit Win32
// layouts.  Go's natural alignment matches the C structs on amd64/arm64.

type POINT struct {
	X int32
	Y int32
}

type RECT struct {
	Left   int32
	Top    int32
	Right  int32
	Bottom int32
}

type MSG struct {
	Hwnd     windows.HWND
	Message  uint32
	WParam   uintptr
	LParam   uintptr
	Time     uint32
	Pt       POINT
	LPrivate uint32
}

type MINMAXINFO struct {
	PtReserved     POINT
	PtMaxSize      POINT
	PtMaxPosition  POINT
	PtMinTrackSize POINT
	PtMaxTrackSize POINT
}

type PAINTSTRUCT struct {
	Hdc         uintptr
	FErase      int32
	RcPaint     RECT
	FRestore    int32
	FIncUpdate  int32
	RgbReserved [32]byte
}

type WNDCLASSEXW struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     windows.Handle
	HIcon         windows.Handle
	HCursor       windows.Handle
	HbrBackground windows.Handle
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       windows.Handle
}

type NOTIFYICONDATAW struct {
	CbSize           uint32
	HWnd             windows.HWND
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	HIcon            windows.Handle
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	UVersion         uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         windows.GUID
	HBalloonIcon     windows.Handle
}

// Job object structures.  Only the fields up to LimitFlags are used, but the
// full extended-limit struct must be passed so the kernel copies the right
// size.
type jobObjectBasicLimitInformation struct {
	PerProcessUserTimeLimit int64
	PerJobUserTimeLimit     int64
	LimitFlags              uint32
	MinimumWorkingSetSize   uintptr
	MaximumWorkingSetSize   uintptr
	ActiveProcessLimit      uint32
	Affinity                uintptr
	PriorityClass           uint32
	SchedulingClass         uint32
}

type ioCounters struct {
	ReadOperationCount  uint64
	WriteOperationCount uint64
	OtherOperationCount uint64
	ReadTransferCount   uint64
	WriteTransferCount  uint64
	OtherTransferCount  uint64
}

type jobObjectExtendedLimitInformation struct {
	BasicLimitInformation jobObjectBasicLimitInformation
	IoInfo                ioCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

const (
	jobObjectExtendedLimitInformationClass = 9
	jobObjectLimitKillOnJobClose           = 0x00002000
)

// Small helpers around the raw syscalls.

func u16(s string) *uint16 {
	p, err := windows.UTF16PtrFromString(s)
	if err != nil {
		return nil
	}
	return p
}

func utf16Slice(s string) []uint16 {
	p, err := windows.UTF16FromString(s)
	if err != nil || len(p) == 0 {
		return []uint16{0}
	}
	return p
}

// copyUTF16 copies s into the fixed-size Win32 buffer dst, always leaving a
// terminating NUL.
func copyUTF16(dst []uint16, s string) {
	for i := range dst {
		dst[i] = 0
	}
	if len(dst) == 0 {
		return
	}
	src := utf16Slice(s)
	n := copy(dst[:len(dst)-1], src)
	_ = n
	dst[len(dst)-1] = 0
}

func getModuleHandle() windows.Handle {
	h, _, _ := procGetModuleHandleW.Call(0)
	return windows.Handle(h)
}

// ptrFromUintptr reinterprets a pointer-sized value received from Win32 (an
// LPARAM or a GlobalLock result) as an unsafe.Pointer.  The indirection keeps
// go vet's unsafeptr heuristic quiet; the value is a real pointer supplied by
// the OS and is only used while it remains valid.
func ptrFromUintptr(v uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&v))
}

func registerWindowMessage(name string) uint32 {
	r, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(u16(name))))
	return uint32(r)
}

func messageBox(hwnd windows.HWND, text, caption string, flags uint32) int {
	r, _, _ := procMessageBoxW.Call(uintptr(hwnd), uintptr(unsafe.Pointer(u16(text))), uintptr(unsafe.Pointer(u16(caption))), uintptr(flags))
	return int(r)
}

func loadSystemCursor(id uintptr) windows.Handle {
	r, _, _ := procLoadCursorW.Call(0, id)
	return windows.Handle(r)
}

func loadImageFromFile(path string, cx, cy int32) windows.Handle {
	r, _, _ := procLoadImageW.Call(0, uintptr(unsafe.Pointer(u16(path))), imageIcon, uintptr(cx), uintptr(cy), lrLoadFromFile)
	return windows.Handle(r)
}

func loadDefaultAppIcon() windows.Handle {
	r, _, _ := procLoadIconW.Call(0, idiApplication)
	return windows.Handle(r)
}

func systemMetrics(index int) int32 {
	r, _, _ := procGetSystemMetrics.Call(uintptr(index))
	return int32(r)
}

func isWindowVisible(hwnd windows.HWND) bool {
	r, _, _ := procIsWindowVisible.Call(uintptr(hwnd))
	return r != 0
}

func isIconic(hwnd windows.HWND) bool {
	r, _, _ := procIsIconic.Call(uintptr(hwnd))
	return r != 0
}

func setWindowText(hwnd windows.HWND, text string) {
	_, _, _ = procSetWindowTextW.Call(uintptr(hwnd), uintptr(unsafe.Pointer(u16(text))))
}

func invalidateRect(hwnd windows.HWND) {
	_, _, _ = procInvalidateRect.Call(uintptr(hwnd), 0, 0)
}

// enableDPIAwareness opts the process into per-monitor DPI awareness when the
// OS supports it.  Failing to set it is harmless.
func enableDPIAwareness() {
	// DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 == (HANDLE)-4
	if procSetProcessDpiAwarenessContext.Find() == nil {
		r, _, _ := procSetProcessDpiAwarenessContext.Call(^uintptr(3)) // -4 as HANDLE
		if r != 0 {
			return
		}
	}
	if procSetProcessDPIAware.Find() == nil {
		_, _, _ = procSetProcessDPIAware.Call()
	}
}

// showNativeError displays a modal message box, bringing it to the foreground.
func showNativeError(text, caption string) {
	messageBox(0, text, caption, mbOK|mbIconError|mbSetForeground|mbTopMost)
}

// clipboardSetText puts s on the clipboard as CF_UNICODETEXT.
func clipboardSetText(s string) error {
	r, _, e := procOpenClipboard.Call(0)
	if r == 0 {
		return e
	}
	defer procCloseClipboard.Call()
	if r, _, _ = procEmptyClipboard.Call(); r == 0 {
		return e
	}
	src := utf16Slice(s)
	size := uintptr(len(src)) * 2
	h, _, _ := procGlobalAlloc.Call(gmemMoveable, size)
	if h == 0 {
		return e
	}
	p, _, _ := procGlobalLock.Call(h)
	if p == 0 {
		procGlobalFree.Call(h)
		return e
	}
	copy(unsafe.Slice((*uint16)(ptrFromUintptr(p)), len(src)), src)
	procGlobalUnlock.Call(h)
	r, _, e = procSetClipboardData.Call(cfUnicodeText, h)
	if r == 0 {
		procGlobalFree.Call(h)
		return e
	}
	// Ownership of the global memory moved to the clipboard on success.
	return nil
}
