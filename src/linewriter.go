package main

import (
	"bytes"
	"strings"
	"sync"
)

// boundedLineWriter captures the tail of a child process's stderr (or stdout)
// without ever blocking the child: Write always accepts everything, keeps at
// most maxLines sanitized lines and a bounded partial line. It is safe for
// concurrent use because os/exec copies from a pipe in its own goroutine.
type boundedLineWriter struct {
	mu           sync.Mutex
	maxLines     int
	maxLineBytes int // already truncated per line by trimStderrLine
	maxPartial   int
	lines        []string
	partial      []byte
}

func newBoundedLineWriter(maxLines int) *boundedLineWriter {
	if maxLines <= 0 {
		maxLines = 20
	}
	return &boundedLineWriter{maxLines: maxLines, maxPartial: 8192}
}

func (w *boundedLineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	var data []byte
	if len(w.partial) > 0 {
		data = make([]byte, 0, len(w.partial)+len(p))
		data = append(data, w.partial...)
		data = append(data, p...)
	} else {
		data = p
	}
	for {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			break
		}
		w.appendLineLocked(string(data[:i]))
		data = data[i+1:]
	}
	if len(data) > w.maxPartial {
		data = data[len(data)-w.maxPartial:]
	}
	w.partial = append(w.partial[:0], data...)
	return len(p), nil
}

func (w *boundedLineWriter) appendLineLocked(raw string) {
	line := trimStderrLine(strings.TrimSpace(raw))
	if line == "" {
		return
	}
	w.lines = append(w.lines, line)
	if len(w.lines) > w.maxLines {
		w.lines = append([]string(nil), w.lines[len(w.lines)-w.maxLines:]...)
	}
}

// Flush commits a trailing line that had no newline (call after the process
// has exited and its pipe copy goroutine has finished).
func (w *boundedLineWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.partial) > 0 {
		w.appendLineLocked(string(w.partial))
		w.partial = nil
	}
}

// Lines returns a copy of the retained sanitized lines (oldest first).
func (w *boundedLineWriter) Lines() []string {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.lines) == 0 {
		return nil
	}
	return append([]string(nil), w.lines...)
}

// Last returns the most recent retained line, or "".
func (w *boundedLineWriter) Last() string {
	if w == nil {
		return ""
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.lines) == 0 {
		return ""
	}
	return w.lines[len(w.lines)-1]
}
