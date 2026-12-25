//go:build windows

package main

import (
	"fmt"

	"github.com/jchv/go-webview2/pkg/edge"
	"github.com/jchv/go-webview2/webviewloader"
	"golang.org/x/sys/windows"
)

// WebView is the embedded Chromium control (Microsoft Edge WebView2) hosted
// in the shell's own main window.  It uses the vendored, pure-Go
// github.com/jchv/go-webview2 bindings (no CGO); the WebView2Loader DLL is
// embedded in the binary and loaded from memory, so nothing needs to sit next
// to the EXE.
type WebView struct {
	c    *edge.Chromium
	hwnd windows.HWND
}

// webViewRuntimeVersion returns the installed WebView2 Runtime version for
// diagnostics.  It is best-effort and never fatal.
func webViewRuntimeVersion() string {
	v, err := webviewloader.GetInstalledVersion()
	if err != nil || v == "" {
		if err != nil {
			return "unknown (" + err.Error() + ")"
		}
		return "unknown (not installed?)"
	}
	return v
}

// newWebView creates the WebView2 controller inside hwnd.  userDataDir should
// be under %LOCALAPPDATA%\Pengpai\desktop-webview, never the install dir.
//
// A failure is returned as an error (the vendored edge package was patched to
// report HRESULT failures instead of calling log.Fatalf) so the shell can show
// a native diagnostic message and fall back to the system browser.
func newWebView(hwnd windows.HWND, userDataDir string, debug bool) (*WebView, error) {
	if err := ensureDir(userDataDir); err != nil {
		return nil, fmt.Errorf("无法创建 WebView2 用户数据目录 %s: %w", userDataDir, err)
	}
	c := edge.NewChromium()
	c.DataPath = userDataDir
	// The management UI uses the clipboard for copy buttons.
	c.SetPermission(edge.CoreWebView2PermissionKindClipboardRead, edge.CoreWebView2PermissionStateAllow)

	// Apply the memory-saving browser switches through the documented WebView2
	// environment variable only while the environment is being created.
	restoreArgs := applyWebViewBrowserArguments()
	defer restoreArgs()
	if err := c.EmbedErr(uintptr(hwnd)); err != nil {
		return nil, err
	}

	if settings, err := c.GetSettings(); err == nil && settings != nil {
		// DevTools and the default browser context menu stay disabled in
		// production; --debug re-enables both for troubleshooting.
		_ = settings.PutAreDevToolsEnabled(debug)
		_ = settings.PutAreDefaultContextMenusEnabled(debug)
		_ = settings.PutIsStatusBarEnabled(false)
		// The management UI is a single-page app with its own sidebar
		// navigation. Disable Chromium's touchpad/touch swipe back/forward
		// overlay (the large circular arrows at the window edges) and browser
		// accelerator navigation so a horizontal swipe can never leave the app.
		_ = settings.PutIsSwipeNavigationEnabled(false)
		_ = settings.PutAreBrowserAcceleratorKeysEnabled(false)
	}
	return &WebView{c: c, hwnd: hwnd}, nil
}

func (w *WebView) Resize() {
	if w == nil || w.c == nil {
		return
	}
	w.c.Resize()
}

func (w *WebView) Navigate(url string) {
	if w == nil || w.c == nil {
		return
	}
	w.c.Navigate(url)
}

func (w *WebView) NavigateToString(html string) {
	if w == nil || w.c == nil {
		return
	}
	w.c.NavigateToString(html)
}

func (w *WebView) Focus() {
	if w == nil || w.c == nil {
		return
	}
	w.c.Focus()
}

func (w *WebView) NotifyMoved() {
	if w == nil || w.c == nil {
		return
	}
	_ = w.c.NotifyParentWindowPositionChanged()
}

func (w *WebView) Hide() {
	if w == nil || w.c == nil {
		return
	}
	if ctrl := w.c.GetController(); ctrl != nil {
		_ = ctrl.PutIsVisible(false)
	}
}

func (w *WebView) Show() {
	if w == nil || w.c == nil {
		return
	}
	if ctrl := w.c.GetController(); ctrl != nil {
		_ = ctrl.PutIsVisible(true)
	}
}
