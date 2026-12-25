//go:build windows

package main

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	wmAppTray     = wmApp + 1
	wmAppUI       = wmApp + 2
	trayIconID    = 1
	hwndBroadcast = 0xFFFF
)

// Window class names and the fixed per-session single-instance mutex.  The
// main window class is deliberately distinct from the hidden tray host class
// so a second launch can FindWindowW() the real main window (visible or
// hidden in the tray) and never accidentally show the tray host.
const (
	mainWindowClass     = "PengpaiDesktopMainWindow"
	mainWindowTitle     = "澎湃备份"
	trayWindowClass     = "PengpaiDesktopTrayHost"
	trayWindowTitle     = "PengpaiDesktopTrayHost"
	singleInstanceMutex = `Local\PengpaiDesktopSingleton`
	showWindowMessage   = "PengpaiDesktopShowWindow"
)

const (
	menuShow     = 1001
	menuOpenWeb  = 1002
	menuCopyWeb  = 1003
	menuRestart  = 1004
	menuFirewall = 1006
	menuQuit     = 1005
)

// App is the whole desktop shell UI.  Except for uiQueue (which the supervisor
// goroutine appends to), every field is touched only on the UI thread.
type App struct {
	opts        options
	dataDir     string
	backendPath string
	exeDir      string
	logger      *log.Logger
	logFile     *os.File

	wndProcCb uintptr
	trayHwnd  windows.HWND
	mainHwnd  windows.HWND

	trayEnabled bool
	trayAdded   bool
	hIconBig    windows.Handle
	hIconSmall  windows.Handle
	showMsg     uint32
	taskbarMsg  uint32

	web            *WebView
	webErr         error
	webPrompted    bool
	wantBrowser    bool
	webUserDataDir string

	shownURL string
	fallback string
	status   BackendStatus

	quitting      bool
	hideHintShown bool
	minW, minH    int

	sup *Supervisor

	firewallPlan        firewallPlan
	firewallPrompted    bool
	firewallDialogShown bool
	firewallBusy        bool
	firewallVerified    bool

	uiMu    sync.Mutex
	uiQueue []func()
	uiHwnd  atomic.Uintptr
}

var gApp *App

// ---------------------------------------------------------------------------
// Startup / shutdown

func (a *App) run() int {
	gApp = a
	a.firewallPlan = buildFirewallPlan(a.exeDir, a.dataDir)
	if err := a.createWindows(); err != nil {
		a.logf("create windows: %v", err)
		showNativeError("无法创建程序窗口：\n"+err.Error(), "澎湃备份")
		return 1
	}

	a.sup = NewSupervisor(SupervisorConfig{
		DataDir:     a.dataDir,
		BackendPath: a.backendPath,
		Logger:      a.logger,
		Emit: func(st BackendStatus) {
			a.postUI(func() { a.handleBackendEvent(st) })
		},
	})
	a.sup.Start()

	if a.trayEnabled {
		a.trayAdd()
	}

	// Show the parent window BEFORE creating the WebView2 controller. When the
	// controller is created under a hidden Win32 parent, its Chrome_WidgetWin_0
	// child is created without WS_VISIBLE and can stay a permanently blank
	// white surface even though navigation and JavaScript run normally.
	// Showing the parent and then calling PutIsVisible(true) guarantees the
	// browser child becomes visible (and survives hide/restore to tray).
	a.showMain()
	a.initWebView()
	if a.web != nil {
		a.web.Show()
		a.web.Resize()
		a.web.Focus()
	}

	a.messageLoop()
	a.cleanup()
	return 0
}

func (a *App) createWindows() error {
	a.trayEnabled = !a.opts.noTray
	a.hIconBig, a.hIconSmall = a.loadIcons()

	hinst := getModuleHandle()
	a.wndProcCb = windows.NewCallback(wndProc)

	mainClass := u16(mainWindowClass)
	mainTitle := u16(mainWindowTitle)
	trayClass := u16(trayWindowClass)
	trayTitle := u16(trayWindowTitle)
	wc := WNDCLASSEXW{
		CbSize:        uint32(unsafe.Sizeof(WNDCLASSEXW{})),
		Style:         0x0002 | 0x0001, // CS_HREDRAW | CS_VREDRAW
		LpfnWndProc:   a.wndProcCb,
		HInstance:     hinst,
		HIcon:         a.hIconBig,
		HCursor:       loadSystemCursor(idcArrow),
		HbrBackground: windows.Handle(6), // COLOR_WINDOW + 1
		LpszClassName: mainClass,
		HIconSm:       a.hIconSmall,
	}
	if atom, _, err := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); atom == 0 {
		return fmt.Errorf("RegisterClassExW(main) 失败: %v", err)
	}
	trayWC := WNDCLASSEXW{
		CbSize:        uint32(unsafe.Sizeof(WNDCLASSEXW{})),
		LpfnWndProc:   a.wndProcCb,
		HInstance:     hinst,
		LpszClassName: trayClass,
	}
	if atom, _, err := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&trayWC))); atom == 0 {
		return fmt.Errorf("RegisterClassExW(tray) 失败: %v", err)
	}

	a.taskbarMsg = registerWindowMessage("TaskbarCreated")
	a.showMsg = registerWindowMessage(showWindowMessage)

	// Hidden top-level window that only receives tray callback messages.
	trayHwnd, _, terr := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(trayClass)),
		uintptr(unsafe.Pointer(trayTitle)),
		wsOverlapped,
		0x80000000, 0x80000000, 0x80000000, 0x80000000, // CW_USEDEFAULT
		0, 0, uintptr(hinst), 0,
	)
	if trayHwnd == 0 {
		return fmt.Errorf("创建托盘消息窗口失败: %v", terr)
	}
	a.trayHwnd = windows.HWND(trayHwnd)
	a.uiHwnd.Store(trayHwnd)

	// Main window: ~1280x840, centered in the primary monitor work area.
	var wa RECT
	if r, _, _ := procSystemParametersInfoW.Call(spiGetWorkArea, 0, uintptr(unsafe.Pointer(&wa)), 0); r == 0 {
		wa = RECT{Left: 0, Top: 0, Right: 1920, Bottom: 1040}
	}
	workW := int(wa.Right - wa.Left)
	workH := int(wa.Bottom - wa.Top)
	if workW <= 0 || workH <= 0 {
		workW, workH = 1920, 1040
	}
	width, height := 1280, 840
	if width > workW-32 {
		width = workW - 32
	}
	if height > workH-32 {
		height = workH - 32
	}
	a.minW, a.minH = 980, 680
	if a.minW > workW-32 {
		a.minW = maxInt(640, workW-32)
	}
	if a.minH > workH-32 {
		a.minH = maxInt(560, workH-32)
	}
	if width < a.minW {
		width = a.minW
	}
	if height < a.minH {
		height = a.minH
	}
	x := int(wa.Left) + (workW-width)/2
	y := int(wa.Top) + (workH-height)/2

	mainHwnd, _, merr := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(mainClass)),
		uintptr(unsafe.Pointer(mainTitle)),
		wsOverlappedWindow|wsClipChildren,
		uintptr(x), uintptr(y), uintptr(width), uintptr(height),
		0, 0, uintptr(hinst), 0,
	)
	if mainHwnd == 0 {
		return fmt.Errorf("创建主窗口失败: %v", merr)
	}
	a.mainHwnd = windows.HWND(mainHwnd)
	a.logf("windows created main=%dx%d at (%d,%d) min=%dx%d", width, height, x, y, a.minW, a.minH)
	return nil
}

func (a *App) loadIcons() (windows.Handle, windows.Handle) {
	var big, small windows.Handle
	ico := filepath.Join(a.exeDir, "pengpai.ico")
	if st, err := os.Stat(ico); err == nil && !st.IsDir() {
		cx, cy := systemMetrics(smCXIcon), systemMetrics(smCYIcon)
		if cx <= 0 {
			cx = 32
		}
		if cy <= 0 {
			cy = 32
		}
		big = loadImageFromFile(ico, cx, cy)
		scx, scy := systemMetrics(smCXSmIcon), systemMetrics(smCYSmIcon)
		if scx <= 0 {
			scx = 16
		}
		if scy <= 0 {
			scy = 16
		}
		small = loadImageFromFile(ico, scx, scy)
		if big == 0 || small == 0 {
			a.logf("warning: LoadImageW(%s) failed (big=%d small=%d); falling back to default icon", ico, big, small)
		}
	} else {
		a.logf("pengpai.ico not found next to exe; using default application icon")
	}
	if big == 0 {
		big = loadDefaultAppIcon()
	}
	if small == 0 {
		small = big
	}
	return big, small
}

func (a *App) initWebView() {
	localAppData := os.Getenv("LOCALAPPDATA")
	if localAppData == "" {
		localAppData = filepath.Join(os.Getenv("USERPROFILE"), "AppData", "Local")
	}
	a.webUserDataDir = filepath.Join(localAppData, "Pengpai", "desktop-webview")
	a.logf("webview2 runtime: %s", webViewRuntimeVersion())
	a.logf("webview2 user data dir: %s", a.webUserDataDir)
	a.logf("webview2 additional browser arguments: %q", webviewBrowserArguments())

	w, err := newWebView(a.mainHwnd, a.webUserDataDir, a.opts.debug)
	if err != nil {
		// %LOCALAPPDATA% is normally writable; if it is not (locked-down
		// profile, policy or sandbox), fall back to a per-user temp folder so
		// the embedded browser still works.  The documented default remains
		// %LOCALAPPDATA%\Pengpai\desktop-webview.
		a.logf("webview2 init with %s failed: %v; trying temp fallback", a.webUserDataDir, err)
		fallback := filepath.Join(os.TempDir(), "Pengpai", "desktop-webview")
		if fallback != a.webUserDataDir {
			w2, err2 := newWebView(a.mainHwnd, fallback, a.opts.debug)
			if err2 == nil {
				w, err = w2, nil
				a.webUserDataDir = fallback
				a.logf("webview2 initialized with fallback user data dir %s", fallback)
			} else {
				a.logf("webview2 fallback user data dir also failed: %v", err2)
				err = fmt.Errorf("%v; 备用目录也失败: %v", err, err2)
			}
		}
	}
	if err != nil {
		a.webErr = err
		a.logf("webview2 init failed: %v", err)
		// If the supervisor already reached a terminal/ready state while the
		// WebView2 call was pumping messages, offer the fallback now.
		if a.status.Phase == PhaseRunning || a.status.Phase == PhaseCrashed {
			a.updateFallbackText()
			a.maybeWebFallbackPrompt()
		}
		return
	}
	a.web = w
	a.web.Resize()
	a.logf("webview2 initialized")
	if settings, serr := w.c.GetSettings(); serr == nil && settings != nil {
		swipe, _ := settings.GetIsSwipeNavigationEnabled()
		keys, _ := settings.GetAreBrowserAcceleratorKeysEnabled()
		a.logf("webview2 navigation guards: swipeNavigationEnabled=%v browserAcceleratorKeysEnabled=%v", swipe, keys)
	}

	switch a.status.Phase {
	case PhaseRunning:
		if a.status.HasRuntime {
			a.navigate(a.status.Runtime.URL)
		}
	case PhaseCrashed:
		a.showErrorPage(a.status)
	default:
		a.showLoading("正在启动后台服务…", a.status.Message)
	}
}

func (a *App) messageLoop() {
	var msg MSG
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
	}
}

func (a *App) cleanup() {
	if a.trayAdded {
		a.trayRemove()
	}
	if a.web != nil {
		a.web.Hide()
	}
	a.logf("desktop shell message loop ended; exiting")
	if a.logFile != nil {
		_ = a.logFile.Close()
		a.logFile = nil
	}
}

// quit performs the full graceful shutdown.  It is safe to call from the UI
// thread (tray menu, WM_CLOSE in --no-tray mode, WM_ENDSESSION).
func (a *App) quit() {
	if a.quitting {
		return
	}
	a.quitting = true
	a.logf("quit requested; stopping backend")
	if a.mainHwnd != 0 {
		procShowWindow.Call(uintptr(a.mainHwnd), swHide)
	}
	if a.sup != nil {
		if err := a.sup.Shutdown(); err != nil {
			a.logf("backend shutdown: %v", err)
		} else {
			a.logf("backend stopped gracefully")
		}
	}
	if a.trayAdded {
		a.trayRemove()
	}
	if a.mainHwnd != 0 {
		procDestroyWindow.Call(uintptr(a.mainHwnd))
		a.mainHwnd = 0
	}
	if a.trayHwnd != 0 {
		procDestroyWindow.Call(uintptr(a.trayHwnd))
		a.trayHwnd = 0
	}
	a.uiHwnd.Store(0)
	procPostQuitMessage.Call(0)
}

func (a *App) logf(format string, args ...any) {
	if a.logger != nil {
		a.logger.Printf(format, args...)
	}
}

// ---------------------------------------------------------------------------
// UI-thread queue

func (a *App) postUI(fn func()) {
	a.uiMu.Lock()
	a.uiQueue = append(a.uiQueue, fn)
	a.uiMu.Unlock()
	if hwnd := a.uiHwnd.Load(); hwnd != 0 {
		procPostMessageW.Call(hwnd, wmAppUI, 0, 0)
	}
}

func (a *App) drainUI() {
	for {
		a.uiMu.Lock()
		if len(a.uiQueue) == 0 {
			a.uiMu.Unlock()
			return
		}
		fn := a.uiQueue[0]
		a.uiQueue = a.uiQueue[1:]
		a.uiMu.Unlock()
		fn()
	}
}

// ---------------------------------------------------------------------------
// Window actions

func (a *App) showMain() {
	if a.quitting || a.mainHwnd == 0 {
		return
	}
	if a.webErr != nil {
		a.updateFallbackText()
	}
	if isIconic(a.mainHwnd) {
		procShowWindow.Call(uintptr(a.mainHwnd), swRestore)
	} else {
		procShowWindow.Call(uintptr(a.mainHwnd), swShow)
	}
	procUpdateWindow.Call(uintptr(a.mainHwnd))
	procSetForegroundWindow.Call(uintptr(a.mainHwnd))
	if a.web != nil {
		// WebView2 can stay invisible if it was created while the parent was
		// hidden. Restore both the controller visibility and its bounds each
		// time the window comes back from the tray.
		a.web.Show()
		a.web.Resize()
		a.web.Focus()
	}
}

func (a *App) hideMain(showHint bool) {
	if a.mainHwnd != 0 {
		procShowWindow.Call(uintptr(a.mainHwnd), swHide)
	}
	if a.web != nil {
		a.web.Hide()
	}
	if showHint && a.trayEnabled && !a.hideHintShown {
		a.hideHintShown = true
		a.notify("澎湃备份仍在后台运行", "已隐藏到系统托盘。双击托盘图标可重新打开主界面，右键单击可退出。", niifInfo)
	}
}

func (a *App) onMainClose() {
	if !a.trayEnabled || a.quitting {
		a.quit()
		return
	}
	a.hideMain(true)
	a.logf("main window closed by user; hidden to tray")
}

func (a *App) onTaskbarCreated() {
	if a.trayEnabled && a.trayHwnd != 0 {
		a.logf("TaskbarCreated received; re-adding tray icon")
		a.trayAdded = false
		a.trayAdd()
	}
}

// paintFallback draws the WebView2-unavailable diagnostic page natively.
func (a *App) paintFallback(hwnd windows.HWND) {
	var ps PAINTSTRUCT
	hdc, _, _ := procBeginPaint.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&ps)))
	if hdc == 0 {
		return
	}
	defer procEndPaint.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&ps)))

	font, _, _ := procGetStockObject.Call(defaultGUIFont)
	old, _, _ := procSelectObject.Call(hdc, font)
	defer procSelectObject.Call(hdc, old)
	procSetBkMode.Call(hdc, transparent)
	procSetTextColor.Call(hdc, 0x00202020)

	var rc RECT
	procGetClientRect.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&rc)))
	rc.Left += 48
	rc.Top += 48
	rc.Right -= 48
	rc.Bottom -= 48
	text := utf16Slice(a.fallback)
	if len(text) == 0 {
		return
	}
	procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(&text[0])), ^uintptr(0), uintptr(unsafe.Pointer(&rc)),
		dtCenter|dtVCenter|dtWordBreak|dtNoPrefix)
}

func (a *App) updateFallbackText() {
	if a.webErr == nil {
		return
	}
	a.fallback = fallbackText(a.webErr, a.status)
	if a.mainHwnd != 0 && isWindowVisible(a.mainHwnd) {
		invalidateRect(a.mainHwnd)
	}
}

// ---------------------------------------------------------------------------
// Backend events -> UI

func (a *App) handleBackendEvent(st BackendStatus) {
	prev := a.status
	a.status = st
	a.logf("backend state: phase=%s pid=%d runtime=%v msg=%q exit=%d", st.Phase, st.PID, st.HasRuntime, st.Message, st.ExitCode)

	switch st.Phase {
	case PhaseStarting:
		if a.web != nil {
			a.showLoading("正在启动后台服务…", st.Message)
		}
		if prev.Phase == PhaseRunning {
			a.notify("后台服务", st.Message, niifWarning)
		}
		a.updateFallbackText()

	case PhaseRestarting:
		if a.web != nil {
			a.showLoading("正在重启后台服务…", st.Message)
		}
		a.updateFallbackText()

	case PhaseRunning:
		if a.web != nil {
			if isLoopbackURL(st.Runtime.URL) && a.shownURL != st.Runtime.URL {
				a.navigate(st.Runtime.URL)
			}
		} else if a.webErr != nil {
			a.updateFallbackText()
			if !a.webPrompted {
				a.maybeWebFallbackPrompt()
			}
			if a.wantBrowser && isLoopbackURL(st.Runtime.URL) {
				a.wantBrowser = false
				a.openInBrowser(st.Runtime.URL)
			}
		}
		a.maybePromptFirewall()

	case PhaseCrashed:
		if a.web != nil {
			a.showErrorPage(st)
		}
		a.notify("后台服务已停止", st.Message, niifWarning)
		a.updateFallbackText()
		if a.webErr != nil && !a.webPrompted {
			a.maybeWebFallbackPrompt()
		}

	case PhaseStopped:
		// Shutdown in progress; nothing to draw.
	}
}

func (a *App) showLoading(title, detail string) {
	if a.web == nil {
		return
	}
	a.web.NavigateToString(loadingPageHTML(title, detail))
	a.shownURL = ""
}

func (a *App) showErrorPage(st BackendStatus) {
	if a.web == nil {
		return
	}
	url := ""
	if st.HasRuntime {
		url = st.Runtime.URL
	}
	a.web.NavigateToString(errorPageHTML(st.Message, url, a.dataDir))
	a.shownURL = ""
}

func (a *App) navigate(url string) {
	if a.web == nil {
		return
	}
	if !isLoopbackURL(url) {
		a.logf("refusing to navigate to non-loopback url %q", url)
		return
	}
	a.web.Show()
	a.web.Resize()
	a.web.Navigate(url)
	a.web.Focus()
	a.shownURL = url
	a.logf("navigate %s", url)
}

func (a *App) maybeWebFallbackPrompt() {
	if a.webErr == nil || a.webPrompted || a.quitting {
		return
	}
	a.webPrompted = true
	url := ""
	if a.status.HasRuntime {
		url = a.status.Runtime.URL
	}
	text := "内置浏览器 (WebView2) 初始化失败，无法显示管理界面。\n\n诊断信息：\n" + a.webErr.Error() + "\n\n"
	if url != "" {
		text += "后台服务管理地址：\n" + url + "\n\n"
	} else {
		text += "后台服务尚未就绪，请稍后通过托盘菜单“复制 Web 管理地址”获取地址。\n\n"
	}
	text += "是否改用系统默认浏览器打开管理界面？"
	a.logf("showing WebView2 fallback prompt")
	r := messageBox(a.mainHwnd, text, "澎湃备份", mbYesNo|mbIconError|mbSetForeground|mbTopMost)
	if r == idYes {
		if url != "" {
			a.openInBrowser(url)
		} else {
			a.wantBrowser = true
		}
	}
	if a.opts.noTray {
		// Without a tray icon the native diagnostic window is the only way
		// left to see status and close the app.
		a.showMain()
	}
}

func (a *App) openInBrowser(url string) {
	if !isLoopbackURL(url) {
		a.logf("refusing to open non-loopback url %q", url)
		return
	}
	verb := u16("open")
	target := u16(url)
	r, _, err := procShellExecuteW.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(target)), 0, 0, swShow)
	if r <= 32 {
		a.logf("ShellExecuteW(%s) failed: code=%d err=%v", url, r, err)
		a.notify("无法打开浏览器", "系统未能启动默认浏览器，请手动复制地址后访问。", niifWarning)
		return
	}
	a.logf("opened in default browser: %s", url)
}

// ---------------------------------------------------------------------------
// Tray icon and menu

func (a *App) trayNID(flags uint32) NOTIFYICONDATAW {
	nid := NOTIFYICONDATAW{
		CbSize:           uint32(unsafe.Sizeof(NOTIFYICONDATAW{})),
		HWnd:             a.trayHwnd,
		UID:              trayIconID,
		UFlags:           flags,
		UCallbackMessage: wmAppTray,
		HIcon:            a.hIconSmall,
	}
	copyUTF16(nid.SzTip[:], "澎湃备份")
	return nid
}

func (a *App) trayAdd() {
	if a.trayHwnd == 0 {
		return
	}
	nid := a.trayNID(nifMessage | nifIcon | nifTip)
	r, _, err := procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
	if r == 0 {
		a.logf("Shell_NotifyIconW(NIM_ADD) failed: %v", err)
		return
	}
	a.trayAdded = true
	a.logf("tray icon added")
}

func (a *App) trayRemove() {
	if a.trayHwnd == 0 {
		return
	}
	nid := a.trayNID(0)
	procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
	a.trayAdded = false
}

func (a *App) notify(title, text string, flags uint32) {
	if !a.trayEnabled || !a.trayAdded || a.trayHwnd == 0 {
		return
	}
	nid := a.trayNID(nifInfo)
	nid.UFlags = nifInfo
	copyUTF16(nid.SzInfoTitle[:], title)
	copyUTF16(nid.SzInfo[:], text)
	nid.DwInfoFlags = flags
	nid.UVersion = 5000
	procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
}

func (a *App) statusLine() string {
	st := a.status
	switch st.Phase {
	case PhaseRunning:
		if st.HasRuntime && st.Runtime.Port > 0 {
			return fmt.Sprintf("后台服务：运行中 · 端口 %d", st.Runtime.Port)
		}
		return "后台服务：运行中"
	case PhaseRestarting:
		return "后台服务：正在重启…"
	case PhaseCrashed:
		return "后台服务：已停止"
	case PhaseStopped:
		return "后台服务：已退出"
	default:
		return "后台服务：正在启动…"
	}
}

func (a *App) onTray(lParam uintptr) {
	event := uint32(lParam) & 0xFFFF
	switch event {
	case 0x0203: // WM_LBUTTONDBLCLK
		a.showMain()
	case 0x0205: // WM_RBUTTONUP
		a.showTrayMenu()
	case 0x007B: // WM_CONTEXTMENU
		a.showTrayMenu()
	}
}

func (a *App) showTrayMenu() {
	if a.quitting || a.trayHwnd == 0 {
		return
	}
	hmenu, _, _ := procCreatePopupMenu.Call()
	if hmenu == 0 {
		return
	}
	appendItem := func(flags uintptr, id uintptr, text string) {
		procAppendMenuW.Call(hmenu, flags, id, uintptr(unsafe.Pointer(u16(text))))
	}
	appendItem(mfString|mfGrayed, 0, a.statusLine())
	appendItem(mfString|mfGrayed, 0, a.firewallStatusLine())
	appendItem(mfSeparator, 0, "")
	appendItem(mfString, menuShow, "显示主界面")
	webReady := a.status.webAvailable()
	if webReady {
		appendItem(mfString, menuOpenWeb, "打开 Web 管理")
	} else {
		appendItem(mfString|mfGrayed, menuOpenWeb, "打开 Web 管理")
	}
	if webReady {
		appendItem(mfString, menuCopyWeb, "复制 Web 管理地址")
	} else {
		appendItem(mfString|mfGrayed, menuCopyWeb, "复制 Web 管理地址")
	}
	appendItem(mfSeparator, 0, "")
	appendItem(mfString, menuRestart, "重启后台服务")
	appendItem(mfString, menuFirewall, "允许手机连接（防火墙）…")
	appendItem(mfSeparator, 0, "")
	appendItem(mfString, menuQuit, "退出")
	if webReady {
		procSetMenuDefaultItem.Call(hmenu, menuOpenWeb, mfByCommand)
	}

	var pt POINT
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))

	owner := a.trayHwnd
	if a.mainHwnd != 0 && isWindowVisible(a.mainHwnd) {
		owner = a.mainHwnd
	}
	procSetForegroundWindow.Call(uintptr(owner))
	cmd, _, _ := procTrackPopupMenu.Call(hmenu, tpmRightButton|tpmReturnCmd|tpmNonNotify, uintptr(pt.X), uintptr(pt.Y), 0, uintptr(owner), 0)
	procPostMessageW.Call(uintptr(owner), wmNull, 0, 0)
	procDestroyMenu.Call(hmenu)

	switch int(cmd) {
	case menuShow:
		a.showMain()
	case menuOpenWeb:
		a.openWebAdmin()
	case menuCopyWeb:
		a.copyWebAdmin()
	case menuRestart:
		a.restartBackend()
	case menuFirewall:
		a.onFirewallMenu()
	case menuQuit:
		a.quit()
	}
}

func (a *App) openWebAdmin() {
	if !a.status.webAvailable() {
		a.notify("Web 管理未开启", "请先在主界面开启 Web 管理服务。", niifInfo)
		return
	}
	a.openInBrowser(a.status.Runtime.WebURL)
}

func (a *App) copyWebAdmin() {
	if !a.status.webAvailable() {
		return
	}
	if err := clipboardSetText(a.status.Runtime.WebURL); err != nil {
		a.logf("clipboard: %v", err)
		a.notify("复制失败", "无法写入系统剪贴板。", niifWarning)
		return
	}
	a.logf("copied web admin url to clipboard")
	a.notify("已复制 Web 管理地址", a.status.Runtime.WebURL, niifInfo)
}

func (a *App) restartBackend() {
	if a.quitting || a.sup == nil {
		return
	}
	a.logf("restart backend requested from tray")
	a.notify("正在重启后台服务", "请稍候，管理界面会自动重新加载。", niifInfo)
	a.sup.Restart()
}

// ---------------------------------------------------------------------------
// Window procedure

func defWindowProc(hwnd windows.HWND, msg uint32, wp, lp uintptr) uintptr {
	r, _, _ := procDefWindowProcW.Call(uintptr(hwnd), uintptr(msg), wp, lp)
	return r
}

func wndProc(hwnd windows.HWND, msg uint32, wp, lp uintptr) uintptr {
	a := gApp
	if a == nil {
		return defWindowProc(hwnd, msg, wp, lp)
	}
	switch msg {
	case wmClose:
		if hwnd == a.mainHwnd {
			a.onMainClose()
			return 0
		}
		if hwnd == a.trayHwnd {
			return 0
		}
	case wmDestroy:
		if hwnd == a.trayHwnd {
			a.trayHwnd = 0
			procPostQuitMessage.Call(0)
			return 0
		}
	case wmSize:
		if hwnd == a.mainHwnd && a.web != nil {
			a.web.Resize()
			return 0
		}
	case wmGetMinMaxInfo:
		if hwnd == a.mainHwnd && lp != 0 {
			mmi := (*MINMAXINFO)(ptrFromUintptr(lp))
			mmi.PtMinTrackSize = POINT{X: int32(a.minW), Y: int32(a.minH)}
			return 0
		}
	case wmPaint:
		if hwnd == a.mainHwnd && a.web == nil && a.webErr != nil {
			a.paintFallback(hwnd)
			return 0
		}
	case wmSysCommand:
		if hwnd == a.mainHwnd && (wp&0xFFF0) == scMinimize && a.trayEnabled && !a.quitting {
			a.hideMain(true)
			a.logf("main window minimized to tray")
			return 0
		}
	case wmQueryEndSession:
		return 1
	case wmEndSession:
		if wp != 0 {
			a.quit()
		}
		return 0
	case wmAppTray:
		a.onTray(lp)
		return 0
	case wmAppUI:
		a.drainUI()
		return 0
	default:
		if a.showMsg != 0 && msg == a.showMsg {
			a.showMain()
			return 0
		}
		if a.taskbarMsg != 0 && msg == a.taskbarMsg {
			a.onTaskbarCreated()
			return 0
		}
	}
	return defWindowProc(hwnd, msg, wp, lp)
}

// ---------------------------------------------------------------------------
// Single instance and small helpers

// acquireSingleInstance creates the fixed per-session named mutex
// "Local\PengpaiDesktopSingleton".  The second return value is true when
// another shell already owns it.
//
// NOTE: x/sys/windows.CreateMutex only returns an error when the handle is 0,
// so it silently drops ERROR_ALREADY_EXISTS.  We call CreateMutexW directly and
// inspect GetLastError (the third syscall return) to detect the existing
// instance reliably.
func acquireSingleInstance() (windows.Handle, bool, error) {
	h, _, e := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(u16(singleInstanceMutex))))
	if h == 0 {
		return 0, false, fmt.Errorf("CreateMutexW(%s): %v", singleInstanceMutex, e)
	}
	if errors.Is(e, windows.ERROR_ALREADY_EXISTS) {
		return windows.Handle(h), true, nil
	}
	return windows.Handle(h), false, nil
}

// findExistingMainWindow locates the first instance's main window by class
// name and title.  FindWindowW finds hidden top-level windows too, so it works
// while the first instance is hidden in the tray (or minimized).
func findExistingMainWindow() windows.HWND {
	h, _, _ := procFindWindowW.Call(
		uintptr(unsafe.Pointer(u16(mainWindowClass))),
		uintptr(unsafe.Pointer(u16(mainWindowTitle))),
	)
	return windows.HWND(h)
}

// signalExistingInstance asks the already-running shell to show its main
// window and brings it to the foreground.  It posts the registered show
// message (handled on the first instance's UI thread by showMain, which
// restores the window, calls SetForegroundWindow and focuses WebView2) and
// also calls ShowWindow/SetForegroundWindow directly as a fallback.
//
// The lookup is retried briefly (up to ~1s) in case the first instance has
// acquired the mutex but not finished creating its window yet.  If no window
// can be found, it broadcasts the registered message to all top-level windows.
func signalExistingInstance() bool {
	msg := registerWindowMessage(showWindowMessage)
	for i := 0; i < 10; i++ {
		hwnd := findExistingMainWindow()
		if hwnd != 0 {
			if msg != 0 {
				procPostMessageW.Call(uintptr(hwnd), uintptr(msg), 0, 0)
			}
			show := uintptr(swShow)
			if isIconic(hwnd) {
				show = swRestore
			}
			procShowWindow.Call(uintptr(hwnd), show)
			procSetForegroundWindow.Call(uintptr(hwnd))
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	if msg != 0 {
		for i := 0; i < 5; i++ {
			procPostMessageW.Call(hwndBroadcast, uintptr(msg), 0, 0)
			time.Sleep(80 * time.Millisecond)
		}
	}
	return false
}

func ensureDir(dir string) error {
	if dir == "" {
		return errors.New("empty directory path")
	}
	return os.MkdirAll(dir, 0o755)
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func openShellLog(dataDir string) (*log.Logger, *os.File, error) {
	path := filepath.Join(dataDir, "desktop-shell.log")
	if st, err := os.Stat(path); err == nil && st.Size() > 2<<20 {
		_ = os.Rename(path, path+".old")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, nil, err
	}
	return log.New(f, "", log.LstdFlags|log.Lmicroseconds), f, nil
}
