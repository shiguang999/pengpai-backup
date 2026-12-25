//go:build windows

package main

import (
	"os"
	"strings"
)

// Browser arguments for the embedded WebView2 environment.
//
// The WebView2 runtime is the dominant idle-memory consumer in the desktop
// shell. Isolated measurements on Windows (see work/memory-optimization.md)
// show that --disable-gpu removes the hardware D3D device from the GPU process
// (it falls back to ANGLE/WARP and costs ~10 MB) and saves roughly 47 MB of
// private working set in total; the renderer grows by ~5 MB and the process
// count is unchanged. Nothing else that was tried (feature/background/crash
// switches) reduced memory or the process count.
//
// webview2ArgsEnv is the documented WebView2 environment variable that behaves
// like ICoreWebView2EnvironmentOptions::AdditionalBrowserArguments for the
// environment created next. It is applied only around environment creation.
const (
	webview2ArgsEnv = "WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS"

	// webviewGPUOptOutEnv is a support/diagnostics escape hatch: setting it to
	// 1/true/yes/on keeps hardware GPU acceleration (no --disable-gpu) for a
	// machine where software compositing is measurably slower.
	webviewGPUOptOutEnv = "PENGPAI_DESKTOP_KEEP_GPU"

	webviewDisableGPUSwitch = "--disable-gpu"
)

// keepGPURequested reports whether the operator explicitly opted out of the
// software-rendering default.
func keepGPURequested() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(webviewGPUOptOutEnv))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// webviewBrowserArguments returns the AdditionalBrowserArguments value for the
// embedded browser: any arguments already supplied by the user or an
// administrator, plus --disable-gpu unless hardware acceleration was requested.
func webviewBrowserArguments() string {
	return mergeBrowserArguments(os.Getenv(webview2ArgsEnv), keepGPURequested())
}

// mergeBrowserArguments is the pure argument policy used by
// webviewBrowserArguments. Existing arguments are preserved verbatim apart
// from surrounding whitespace; the default switch is appended once.
func mergeBrowserArguments(existing string, keepGPU bool) string {
	existing = strings.TrimSpace(existing)
	if keepGPU {
		return existing
	}
	if hasBrowserSwitch(existing, webviewDisableGPUSwitch) {
		return existing
	}
	if existing == "" {
		return webviewDisableGPUSwitch
	}
	return existing + " " + webviewDisableGPUSwitch
}

// hasBrowserSwitch reports whether args already contains the exact switch.
func hasBrowserSwitch(args, name string) bool {
	for _, field := range strings.Fields(args) {
		if strings.Trim(field, `"'`) == name {
			return true
		}
	}
	return false
}

// applyWebViewBrowserArguments sets WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS for
// the duration of WebView2 environment creation and returns a function that
// restores the previous process environment. The browser process is launched
// during CreateCoreWebView2EnvironmentWithOptions and inherits the value, as
// do its children, so restoring the host environment afterwards does not
// change the running WebView2 processes and never leaks the switch to later
// backend restarts.
func applyWebViewBrowserArguments() (restore func()) {
	old, had := os.LookupEnv(webview2ArgsEnv)
	merged := webviewBrowserArguments()
	if merged == "" || (had && old == merged) {
		return func() {}
	}
	if err := os.Setenv(webview2ArgsEnv, merged); err != nil {
		return func() {}
	}
	return func() {
		if had {
			_ = os.Setenv(webview2ArgsEnv, old)
		} else {
			_ = os.Unsetenv(webview2ArgsEnv)
		}
	}
}
