//go:build windows

package main

import (
	"os"
	"strings"
	"testing"
)

func TestMergeBrowserArguments(t *testing.T) {
	cases := []struct {
		name     string
		existing string
		keepGPU  bool
		want     string
	}{
		{"empty adds default", "", false, "--disable-gpu"},
		{"existing args preserved", "--foo --bar=1", false, "--foo --bar=1 --disable-gpu"},
		{"surrounding whitespace trimmed", "  --foo  ", false, "--foo --disable-gpu"},
		{"existing disable-gpu not duplicated", "--foo --disable-gpu", false, "--foo --disable-gpu"},
		{"quoted disable-gpu recognised", `--foo "--disable-gpu"`, false, `--foo "--disable-gpu"`},
		{"prefix of another switch not matched", "--disable-gpu-compositing", false, "--disable-gpu-compositing --disable-gpu"},
		{"keep GPU leaves empty", "", true, ""},
		{"keep GPU keeps existing verbatim", "--foo --bar=1", true, "--foo --bar=1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := mergeBrowserArguments(tc.existing, tc.keepGPU); got != tc.want {
				t.Fatalf("mergeBrowserArguments(%q, %v) = %q, want %q", tc.existing, tc.keepGPU, got, tc.want)
			}
		})
	}
}

func TestWebviewBrowserArgumentsReadsEnvironment(t *testing.T) {
	// t.Setenv restores both variables when the test ends.
	t.Setenv(webview2ArgsEnv, "")
	t.Setenv(webviewGPUOptOutEnv, "")
	if got := webviewBrowserArguments(); got != "--disable-gpu" {
		t.Fatalf("default = %q, want --disable-gpu", got)
	}

	t.Setenv(webview2ArgsEnv, "--foo --bar")
	if got := webviewBrowserArguments(); got != "--foo --bar --disable-gpu" {
		t.Fatalf("existing + default = %q", got)
	}

	for _, v := range []string{"1", "true", "TRUE", "yes", "on"} {
		t.Setenv(webviewGPUOptOutEnv, v)
		if got := webviewBrowserArguments(); got != "--foo --bar" {
			t.Fatalf("keepGPU=%q: got %q, want existing args only", v, got)
		}
	}
	for _, v := range []string{"0", "false", "", "no"} {
		t.Setenv(webviewGPUOptOutEnv, v)
		if got := webviewBrowserArguments(); got != "--foo --bar --disable-gpu" {
			t.Fatalf("keepGPU=%q: got %q, want default applied", v, got)
		}
	}
}

func TestApplyWebViewBrowserArgumentsRestoresEnvironment(t *testing.T) {
	oldArgs, hadArgs := os.LookupEnv(webview2ArgsEnv)
	oldKeep, hadKeep := os.LookupEnv(webviewGPUOptOutEnv)
	defer func() {
		if hadArgs {
			_ = os.Setenv(webview2ArgsEnv, oldArgs)
		} else {
			_ = os.Unsetenv(webview2ArgsEnv)
		}
		if hadKeep {
			_ = os.Setenv(webviewGPUOptOutEnv, oldKeep)
		} else {
			_ = os.Unsetenv(webviewGPUOptOutEnv)
		}
	}()

	// No pre-existing arguments: apply, observe, restore to unset.
	_ = os.Unsetenv(webview2ArgsEnv)
	_ = os.Unsetenv(webviewGPUOptOutEnv)
	restore := applyWebViewBrowserArguments()
	if got := os.Getenv(webview2ArgsEnv); got != "--disable-gpu" {
		t.Fatalf("while applied = %q, want --disable-gpu", got)
	}
	restore()
	if _, ok := os.LookupEnv(webview2ArgsEnv); ok {
		t.Fatal("restore did not unset a previously absent variable")
	}
	restore() // idempotent

	// Pre-existing arguments are extended and then restored verbatim.
	_ = os.Setenv(webview2ArgsEnv, "--foo=bar")
	restore = applyWebViewBrowserArguments()
	if got := os.Getenv(webview2ArgsEnv); got != "--foo=bar --disable-gpu" {
		t.Fatalf("merged value = %q", got)
	}
	restore()
	if got := os.Getenv(webview2ArgsEnv); got != "--foo=bar" {
		t.Fatalf("after restore = %q, want --foo=bar", got)
	}

	// Opt-out: the environment is not touched at all.
	_ = os.Unsetenv(webview2ArgsEnv)
	_ = os.Setenv(webviewGPUOptOutEnv, "1")
	restore = applyWebViewBrowserArguments()
	if _, ok := os.LookupEnv(webview2ArgsEnv); ok {
		t.Fatal("keep-GPU opt-out still set browser arguments")
	}
	restore()
}

func TestDisableGPUOptOutDoesNotLeakToBackendArgs(t *testing.T) {
	// The browser switch is applied only around environment creation; the
	// backend command line built by the supervisor must never contain it.
	for _, arg := range backendArgs(`C:\tmp\data`) {
		if strings.Contains(arg, "--disable-gpu") {
			t.Fatalf("backend arg %q unexpectedly carries a WebView2 switch", arg)
		}
	}
}
