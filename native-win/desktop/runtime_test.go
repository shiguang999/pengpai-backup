//go:build windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIsLoopbackURL(t *testing.T) {
	good := []string{
		"http://127.0.0.1:8080/app/",
		"http://127.0.0.1/",
		"http://localhost:1234/x",
		"http://LOCALHOST/",
		"http://[::1]:9000/",
		"https://127.0.0.2:443/",
	}
	for _, u := range good {
		if !isLoopbackURL(u) {
			t.Errorf("isLoopbackURL(%q) = false, want true", u)
		}
	}
	bad := []string{
		"",
		"   ",
		"http://192.168.1.10:8080/",
		"http://example.com/",
		"http://127.0.0.1.evil.example/",
		"http://localhost.evil.example/",
		"file:///C:/Windows/win.ini",
		"javascript:alert(1)",
		"ftp://127.0.0.1/",
		"//127.0.0.1:8080/",
		"http:///nohost",
		"http://10.0.0.1/",
	}
	for _, u := range bad {
		if isLoopbackURL(u) {
			t.Errorf("isLoopbackURL(%q) = true, want false", u)
		}
	}
}

func TestHealthURLFor(t *testing.T) {
	got, err := healthURLFor("http://127.0.0.1:56780/app/pengpai-yueqihe/")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if want := "http://127.0.0.1:56780/healthz"; got != want {
		t.Fatalf("healthURLFor = %q, want %q", got, want)
	}
	if _, err := healthURLFor("not a url"); err == nil {
		t.Fatal("healthURLFor(invalid) succeeded, want error")
	}
}

func TestWebAdminAvailable(t *testing.T) {
	base := RuntimeInfo{PID: 1, Port: 8080, URL: "http://127.0.0.1:9000/app/"}
	off := base
	off.WebEnabled = false
	off.WebURL = "http://127.0.0.1:8080/app/"
	if webAdminAvailable(off) {
		t.Fatal("webAdminAvailable must be false when WebEnabled is false")
	}
	on := base
	on.WebEnabled = true
	on.WebURL = "http://127.0.0.1:8080/app/pengpai-yueqihe/"
	if !webAdminAvailable(on) {
		t.Fatal("webAdminAvailable must be true for enabled loopback webUrl")
	}
	external := on
	external.WebURL = "http://192.168.1.5:8080/app/"
	if webAdminAvailable(external) {
		t.Fatal("webAdminAvailable must reject a non-loopback webUrl")
	}
	empty := on
	empty.WebURL = ""
	if webAdminAvailable(empty) {
		t.Fatal("webAdminAvailable must be false for an empty webUrl")
	}
}

func TestRuntimeForPID(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, runtimeFileName)
	doc := `{"pid":4321,"port":56780,"url":"http://127.0.0.1:56780/app/","webEnabled":true,"webListening":true,"webUrl":"http://127.0.0.1:8080/app/"}`
	if err := os.WriteFile(path, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	r, ok := runtimeForPID(path, 4321)
	if !ok {
		t.Fatal("runtimeForPID did not accept a matching runtime file")
	}
	if r.Port != 56780 || !r.WebEnabled || !r.WebListening || r.WebURL == "" {
		t.Fatalf("unexpected runtime: %+v", r)
	}
	if _, ok := runtimeForPID(path, 9999); ok {
		t.Fatal("runtimeForPID accepted a runtime file for a different pid")
	}
	if _, ok := runtimeForPID(filepath.Join(dir, "missing.json"), 4321); ok {
		t.Fatal("runtimeForPID accepted a missing file")
	}
	if err := os.WriteFile(path, []byte(`{"pid":4321,"port":1,"url":""}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := runtimeForPID(path, 4321); ok {
		t.Fatal("runtimeForPID accepted a runtime without a url")
	}
	if err := os.WriteFile(path, []byte(`{"pid":`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := runtimeForPID(path, 4321); ok {
		t.Fatal("runtimeForPID accepted malformed JSON")
	}
}

func TestBackendArgs(t *testing.T) {
	args := backendArgs(`C:\Data\Pengpai`)
	want := []string{"--desktop", "--listen", "127.0.0.1:0", "--no-browser", "--data-dir", `C:\Data\Pengpai`}
	if strings.Join(args, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("backendArgs = %q, want %q", args, want)
	}
}

func TestDataDirPaths(t *testing.T) {
	rt, qt, rst := dataDirPaths(`C:\Data\Pengpai`)
	if filepath.Base(rt) != "desktop-runtime.json" || filepath.Base(qt) != "desktop-quit.signal" || filepath.Base(rst) != "desktop-restart.signal" {
		t.Fatalf("unexpected paths: %q %q %q", rt, qt, rst)
	}
	if filepath.Dir(rt) != `C:\Data\Pengpai` {
		t.Fatalf("runtime path not in data dir: %q", rt)
	}
}

func TestPagesEscapeUntrustedText(t *testing.T) {
	page := errorPageHTML(`<script>alert("x")</script>`, "http://127.0.0.1:1234/?a=1&b=2", `C:\Data`)
	if strings.Contains(page, `<script>alert`) {
		t.Fatal("errorPageHTML did not escape HTML in the message")
	}
	if !strings.Contains(page, "&lt;script&gt;") {
		t.Fatal("errorPageHTML is missing the escaped message")
	}
	if !strings.Contains(page, "127.0.0.1:1234/?a=1&amp;b=2") && !strings.Contains(page, "127.0.0.1:1234/") {
		t.Fatal("errorPageHTML is missing the url")
	}
	loading := loadingPageHTML("正在启动后台服务…", "准备中 <b>")
	if strings.Contains(loading, "准备中 <b>") {
		t.Fatal("loadingPageHTML did not escape the detail")
	}
}

func TestFallbackText(t *testing.T) {
	st := BackendStatus{Phase: PhaseRunning, HasRuntime: true, Runtime: RuntimeInfo{URL: "http://127.0.0.1:5555/"}}
	text := fallbackText(os.ErrNotExist, st)
	if !strings.Contains(text, "http://127.0.0.1:5555/") || !strings.Contains(text, "WebView2") {
		t.Fatalf("fallbackText is missing diagnostics/url: %q", text)
	}
}
