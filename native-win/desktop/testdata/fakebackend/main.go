// Command fakebackend is a tiny stand-in for pengpai-win.exe used to test the
// desktop shell's process supervision without the real backend.  It implements
// just enough of the desktop contract:
//
//	--desktop --listen 127.0.0.1:0 --no-browser --data-dir <dir>
//	<dir>/desktop-runtime.json  {pid,port,url,webEnabled,webListening,webUrl}
//	<dir>/desktop-restart.signal -> exit 75 (leaving the signal)
//	<dir>/desktop-quit.signal    -> exit 0
//	GET /healthz -> 200 "ok"
//
// Build: go build -o fakebackend.exe ./testdata/fakebackend
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type runtimeDoc struct {
	PID          int    `json:"pid"`
	Port         int    `json:"port"`
	URL          string `json:"url"`
	WebEnabled   bool   `json:"webEnabled"`
	WebListening bool   `json:"webListening"`
	WebURL       string `json:"webUrl"`
}

func main() {
	var desktop, noBrowser bool
	var listen, dataDir string
	flag.BoolVar(&desktop, "desktop", false, "")
	flag.BoolVar(&noBrowser, "no-browser", false, "")
	flag.StringVar(&listen, "listen", "127.0.0.1:0", "")
	flag.StringVar(&dataDir, "data-dir", "", "")
	flag.Parse()
	_ = noBrowser
	if !desktop {
		fmt.Fprintln(os.Stderr, "fakebackend: --desktop is required")
		os.Exit(2)
	}
	if dataDir == "" {
		dataDir = "fakebackend-data"
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "fakebackend:", err)
		os.Exit(1)
	}
	runtimePath := filepath.Join(dataDir, "desktop-runtime.json")
	quitPath := filepath.Join(dataDir, "desktop-quit.signal")
	restartPath := filepath.Join(dataDir, "desktop-restart.signal")
	// Contract: the backend removes stale signals on startup.
	_ = os.Remove(quitPath)
	_ = os.Remove(restartPath)
	_ = os.Remove(runtimePath)

	ln, err := net.Listen("tcp", listen)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakebackend: listen:", err)
		os.Exit(1)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	baseURL := fmt.Sprintf("http://127.0.0.1:%d/", port)

	var mu sync.Mutex
	doc := runtimeDoc{PID: os.Getpid(), Port: port, URL: baseURL}
	if strings.TrimSpace(os.Getenv("PENGPAI_FAKE_WEB")) == "1" {
		doc.WebEnabled = true
		doc.WebListening = true
		doc.WebURL = baseURL
	}
	writeRuntime := func() {
		mu.Lock()
		defer mu.Unlock()
		b, _ := json.Marshal(doc)
		tmp := runtimePath + ".tmp"
		if err := os.WriteFile(tmp, b, 0o644); err == nil {
			_ = os.Rename(tmp, runtimePath)
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("/api/fake/web", func(w http.ResponseWriter, r *http.Request) {
		on := r.URL.Query().Get("on") == "1"
		mu.Lock()
		doc.WebEnabled = on
		doc.WebListening = on
		if on {
			doc.WebURL = baseURL
		} else {
			doc.WebURL = ""
		}
		mu.Unlock()
		writeRuntime()
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = fmt.Fprintf(w, "webEnabled=%v\n", on)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		webOn := doc.WebEnabled
		mu.Unlock()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><title>澎湃备份 · 假后台</title>
<style>body{font-family:"Microsoft YaHei UI",sans-serif;background:#eef3fb;color:#1f2a3d;display:flex;align-items:center;justify-content:center;height:100vh;margin:0}
.card{background:#fff;border-radius:18px;padding:40px 48px;box-shadow:0 20px 50px rgba(31,42,61,.12);max-width:720px}
h1{margin:0 0 8px;font-size:24px}.tag{display:inline-block;background:#e7f7ee;color:#1d7a46;border-radius:999px;padding:3px 10px;font-size:12px;font-weight:600}
p{color:#5a667a;line-height:1.7}code{background:#f3f6fb;padding:2px 6px;border-radius:6px}</style></head><body><div class="card">
<div class="tag">FAKE BACKEND · 仅用于桌面壳联调</div><h1>澎湃备份 · 假后台管理界面</h1>
<p>这是 <code>pengpai-desktop.exe</code> 嵌入 WebView2 的联调页面。真实管理界面由 <code>pengpai-win.exe</code> 提供。</p>
<p>PID <b>%d</b> · 端口 <b>%d</b> · Web 管理：<b>%v</b></p>
<p><a href="/api/fake/web?on=1">开启 Web 管理</a> · <a href="/api/fake/web?on=0">关闭 Web 管理</a> · <a href="/healthz">/healthz</a></p>
</div></body></html>`, os.Getpid(), port, webOn)
	})

	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()

	if os.Getenv("PENGPAI_FAKE_NO_RUNTIME") != "1" {
		writeRuntime()
	}

	// Simulate a crash after N milliseconds when requested (for retry tests).
	if v := os.Getenv("PENGPAI_FAKE_EXIT_AFTER_MS"); v != "" {
		if ms, err := strconv.Atoi(v); err == nil && ms > 0 {
			go func() {
				time.Sleep(time.Duration(ms) * time.Millisecond)
				fmt.Fprintln(os.Stderr, "fakebackend: simulated crash")
				os.Exit(3)
			}()
		}
	}

	// Signal watcher: restart (exit 75, leave signal) and quit (exit 0).
	stop := make(chan int, 1)
	go func() {
		t := time.NewTicker(100 * time.Millisecond)
		defer t.Stop()
		for range t.C {
			if _, err := os.Stat(restartPath); err == nil {
				stop <- 75
				return
			}
			if _, err := os.Stat(quitPath); err == nil {
				stop <- 0
				return
			}
		}
	}()
	code := <-stop
	_ = srv.Close()
	os.Exit(code)
}
