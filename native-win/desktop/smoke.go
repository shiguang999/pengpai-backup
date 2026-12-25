//go:build windows

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"
)

// SmokeReport is both printed to stdout and written to
// <dataDir>/desktop-smoke.json by --smoke-test.
type SmokeReport struct {
	OK           bool     `json:"ok"`
	Version      string   `json:"version"`
	ShellPID     int      `json:"shellPid"`
	Backend      string   `json:"backend"`
	DataDir      string   `json:"dataDir"`
	Args         []string `json:"args"`
	PID          int      `json:"pid"`
	Port         int      `json:"port"`
	URL          string   `json:"url"`
	WebEnabled   bool     `json:"webEnabled"`
	WebListening bool     `json:"webListening"`
	WebURL       string   `json:"webUrl"`
	ReadyMs      int64    `json:"readyMs"`
	HealthURL    string   `json:"healthUrl"`
	HealthStatus int      `json:"healthStatus"`
	HealthBody   string   `json:"healthBody,omitempty"`
	QuitGraceful bool     `json:"quitGraceful"`
	QuitExitCode int      `json:"quitExitCode"`
	QuitMs       int64    `json:"quitMs"`
	Error        string   `json:"error,omitempty"`
	Time         string   `json:"time"`
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	const processQueryLimitedInformation = 0x1000
	h, err := windows.OpenProcess(processQueryLimitedInformation, false, uint32(pid))
	if err != nil {
		return false
	}
	_ = windows.CloseHandle(h)
	return true
}

func truncateText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// runSmoke implements --smoke-test: a headless end-to-end lifecycle check of
// the shell's backend contract.  It never creates windows, a tray icon or a
// WebView2 controller.
func runSmoke(o options, dataDir, backendPath, exeDir string) int {
	autoTemp := o.dataDir == ""
	report := SmokeReport{
		Version:  appVersion,
		ShellPID: os.Getpid(),
		Backend:  backendPath,
		DataDir:  dataDir,
		Args:     backendArgs(dataDir),
		Time:     time.Now().Format(time.RFC3339),
	}

	if st, err := os.Stat(backendPath); err != nil || st.IsDir() {
		report.Error = fmt.Sprintf("未找到后台服务程序 %s", backendPath)
		return smokeFinish(report, autoTemp)
	}

	runtimePath, quitPath, restartPath := dataDirPaths(dataDir)

	// Refuse to touch a data dir that appears to belong to a live backend.
	if !autoTemp {
		if r, err := readRuntimeFile(runtimePath); err == nil && pidAlive(r.PID) {
			report.Error = fmt.Sprintf("数据目录正在被进程 %d 使用；--smoke-test 请使用独立的临时目录", r.PID)
			return smokeFinish(report, autoTemp)
		}
	}
	_ = os.Remove(runtimePath)
	_ = os.Remove(quitPath)
	_ = os.Remove(restartPath)

	started := time.Now()
	proc, job, err := startProcessInJob(backendPath, dataDir)
	if err != nil {
		report.Error = err.Error()
		return smokeFinish(report, autoTemp)
	}
	defer closeJob(job)
	report.PID = proc.pid

	// 1. Wait up to 15s for a runtime file that belongs to this child.
	var info RuntimeInfo
	ready := false
	readyTimer := time.NewTimer(15 * time.Second)
	poll := time.NewTicker(100 * time.Millisecond)
waitReady:
	for {
		select {
		case werr := <-proc.wait:
			readyTimer.Stop()
			poll.Stop()
			report.Error = fmt.Sprintf("后台服务在就绪前退出（退出码 %d）: %v", exitCodeOf(werr), werr)
			return smokeFinish(report, autoTemp)
		case <-readyTimer.C:
			break waitReady
		case <-poll.C:
			r, ok := runtimeForPID(runtimePath, proc.pid)
			if !ok {
				continue
			}
			if !isLoopbackURL(r.URL) {
				report.Error = fmt.Sprintf("runtime.url 不是本机回环地址: %q", r.URL)
				_ = killTree(proc.pid)
				waitAfterKill(proc.wait)
				return smokeFinish(report, autoTemp)
			}
			info = r
			ready = true
			break waitReady
		}
	}
	readyTimer.Stop()
	poll.Stop()
	report.ReadyMs = time.Since(started).Milliseconds()
	if !ready {
		report.Error = "后台服务在 15s 内未写出匹配子进程 pid 的 desktop-runtime.json"
		_ = killTree(proc.pid)
		waitAfterKill(proc.wait)
		return smokeFinish(report, autoTemp)
	}
	report.Port = info.Port
	report.URL = info.URL
	report.WebEnabled = info.WebEnabled
	report.WebListening = info.WebListening
	report.WebURL = info.WebURL

	// 2. HTTP GET /healthz on the advertised loopback listener.
	healthURL, err := healthURLFor(info.URL)
	if err != nil {
		report.Error = err.Error()
		_ = killTree(proc.pid)
		waitAfterKill(proc.wait)
		return smokeFinish(report, autoTemp)
	}
	report.HealthURL = healthURL
	client := &http.Client{Timeout: 4 * time.Second}
	resp, err := client.Get(healthURL)
	if err != nil {
		report.Error = fmt.Sprintf("GET %s 失败: %v", healthURL, err)
		_ = killTree(proc.pid)
		waitAfterKill(proc.wait)
		return smokeFinish(report, autoTemp)
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	_ = resp.Body.Close()
	report.HealthStatus = resp.StatusCode
	report.HealthBody = truncateText(string(body), 200)
	if resp.StatusCode != http.StatusOK {
		report.Error = fmt.Sprintf("healthz 返回 HTTP %d（期望 200）: %s", resp.StatusCode, truncateText(string(body), 200))
		_ = killTree(proc.pid)
		waitAfterKill(proc.wait)
		return smokeFinish(report, autoTemp)
	}

	// 3. Ask the backend to quit gracefully via desktop-quit.signal.
	quitStart := time.Now()
	if err := os.WriteFile(quitPath, []byte("smoke-test\n"), 0o644); err != nil {
		report.Error = fmt.Sprintf("写入退出信号失败: %v", err)
		_ = killTree(proc.pid)
		waitAfterKill(proc.wait)
		return smokeFinish(report, autoTemp)
	}
	quitTimer := time.NewTimer(10 * time.Second)
	var exitErr error
	gotExit := false
	select {
	case exitErr = <-proc.wait:
		gotExit = true
	case <-quitTimer.C:
	}
	quitTimer.Stop()
	report.QuitMs = time.Since(quitStart).Milliseconds()
	if !gotExit {
		report.Error = "后台服务未在 10s 内响应 desktop-quit.signal"
		_ = killTree(proc.pid)
		waitAfterKill(proc.wait)
		return smokeFinish(report, autoTemp)
	}
	report.QuitGraceful = true
	report.QuitExitCode = exitCodeOf(exitErr)
	_ = os.Remove(quitPath)
	_ = os.Remove(restartPath)
	if report.QuitExitCode != 0 {
		report.Error = fmt.Sprintf("后台服务收到退出信号后退出码为 %d（期望 0）", report.QuitExitCode)
		return smokeFinish(report, autoTemp)
	}
	report.OK = report.HealthStatus == http.StatusOK && report.QuitGraceful && report.QuitExitCode == 0
	if report.OK {
		report.Error = ""
	}
	return smokeFinish(report, autoTemp)
}

func waitAfterKill(wait <-chan error) {
	select {
	case <-wait:
	case <-time.After(4 * time.Second):
	}
}

func smokeFinish(report SmokeReport, autoTemp bool) int {
	if report.OK {
		report.Error = ""
	}
	data, _ := json.MarshalIndent(report, "", "  ")
	if report.DataDir != "" {
		_ = os.WriteFile(filepath.Join(report.DataDir, "desktop-smoke.json"), append(data, '\n'), 0o644)
	}
	// For a GUI-subsystem EXE stdout is only connected when the caller
	// redirects it; writing is best-effort.
	fmt.Println(string(data))
	if report.OK {
		if autoTemp {
			_ = os.RemoveAll(report.DataDir)
		}
		return 0
	}
	return 1
}
