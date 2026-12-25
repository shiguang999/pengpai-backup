package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	logFileName    = "pengpai-win.log"
	logRotateBytes = 4 << 20
	maxLogTail     = 512 << 10
)

// AppLog is the process-wide logger. It writes synchronously to
// <data-dir>\pengpai-win.log and mirrors lines to stdout through a small
// asynchronous queue. The queue matters for reliability: if the process was
// started with stdout redirected to a pipe that nobody drains, a synchronous
// console write would block an HTTP handler after it has written its response.
// File logging (the authoritative sink) never blocks on stdout, and console
// lines are dropped when the queue is full.
type AppLog struct {
	mu      sync.Mutex
	file    *os.File
	path    string
	console chan string
	closed  bool
}

func openAppLog(dataDir string) (*AppLog, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	path := filepath.Join(dataDir, logFileName)
	rotateLog(path, logRotateBytes)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open log file: %w", err)
	}
	l := &AppLog{file: f, path: path, console: make(chan string, 512)}
	go l.consoleLoop()
	return l, nil
}

func (l *AppLog) consoleLoop() {
	for line := range l.console {
		_, _ = os.Stdout.WriteString(line)
	}
}

func rotateLog(path string, maxBytes int64) {
	info, err := os.Stat(path)
	if err != nil || info.Size() <= maxBytes {
		return
	}
	old := path + ".1"
	_ = os.Remove(old)
	_ = os.Rename(path, old)
}

func (l *AppLog) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

func (l *AppLog) write(level, format string, args ...any) {
	if l == nil {
		return
	}
	msg := redactSecrets(fmt.Sprintf(format, args...))
	line := time.Now().Format("2006/01/02 15:04:05") + " " + fmt.Sprintf("%-5s %s", level, msg) + "\n"
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || l.file == nil {
		return
	}
	if _, err := l.file.WriteString(line); err != nil {
		return
	}
	select {
	case l.console <- line:
	default: // console consumer is slow or absent; never block the caller
	}
}

func (l *AppLog) Infof(format string, args ...any)  { l.write("INFO", format, args...) }
func (l *AppLog) Warnf(format string, args ...any)  { l.write("WARN", format, args...) }
func (l *AppLog) Errorf(format string, args ...any) { l.write("ERROR", format, args...) }

func (l *AppLog) Close() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return
	}
	l.closed = true
	close(l.console)
	if l.file != nil {
		_ = l.file.Sync()
		_ = l.file.Close()
		l.file = nil
	}
}

// Secret redaction for log/status text. Backend code never intentionally logs
// tokens, QR payloads or account secrets; this is a safety net for stderr text
// coming out of the Python bridge.
var (
	secretAssignRE = regexp.MustCompile(`(?i)\b(token|password|passwd|secret|authorization|cookie|session_?key|private_?key|access_?token|refresh_?token|account_?session)\b(\s*[:=]\s*|\s+)([^\s,;'"}\]]+)`)
	bearerRE       = regexp.MustCompile(`(?i)\b(Bearer)\s+[A-Za-z0-9._~+/=-]+`)
)

func redactSecrets(s string) string {
	// Bearer tokens first: afterwards the "Authorization: Bearer ..." value has
	// already been neutralised, so the generic key=value rule cannot leak it by
	// consuming only the word "Bearer".
	s = bearerRE.ReplaceAllString(s, "$1 [redacted]")
	s = secretAssignRE.ReplaceAllString(s, "$1$2[redacted]")
	return s
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

// tailLogFile returns up to maxLines trailing lines from path. It reads at most
// maxLogTail bytes from the end of the file so a huge log cannot exhaust memory.
func tailLogFile(path string, maxLines int) (lines []string, truncated bool, err error) {
	if maxLines <= 0 {
		maxLines = 200
	}
	if maxLines > 500 {
		maxLines = 500
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	size := info.Size()
	start := int64(0)
	if size > maxLogTail {
		start = size - maxLogTail
		truncated = true
	}
	buf := make([]byte, size-start)
	if _, err := f.ReadAt(buf, start); err != nil && len(buf) == 0 {
		return nil, truncated, err
	}
	text := strings.ReplaceAll(string(buf), "\r\n", "\n")
	all := strings.Split(text, "\n")
	if truncated && len(all) > 1 {
		all = all[1:] // drop the partial first line
	}
	for len(all) > 0 && strings.TrimSpace(all[len(all)-1]) == "" {
		all = all[:len(all)-1]
	}
	if len(all) > maxLines {
		all = all[len(all)-maxLines:]
		truncated = true
	}
	return all, truncated, nil
}
