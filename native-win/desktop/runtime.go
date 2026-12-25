//go:build windows

package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// File names that form the desktop <-> backend contract, all relative to the
// selected data directory.
const (
	runtimeFileName   = "desktop-runtime.json"
	quitSignalName    = "desktop-quit.signal"
	restartSignalName = "desktop-restart.signal"
)

// RuntimeInfo is the JSON document written atomically by the backend once its
// primary loopback listener is ready (and re-written whenever the optional web
// service state changes).
type RuntimeInfo struct {
	PID          int    `json:"pid"`
	Port         int    `json:"port"`
	URL          string `json:"url"`
	WebEnabled   bool   `json:"webEnabled"`
	WebListening bool   `json:"webListening"`
	WebURL       string `json:"webUrl"`
}

func (r RuntimeInfo) same(other RuntimeInfo) bool {
	return r == other
}

// readRuntimeFile reads and parses <dataDir>/desktop-runtime.json.  The backend
// is expected to write it atomically; a transient parse error is simply
// retried on the next poll.
func readRuntimeFile(path string) (RuntimeInfo, error) {
	var r RuntimeInfo
	data, err := os.ReadFile(path)
	if err != nil {
		return r, err
	}
	if len(data) == 0 {
		return r, fmt.Errorf("runtime file is empty")
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return r, fmt.Errorf("parse runtime file: %w", err)
	}
	return r, nil
}

// isLoopbackURL reports whether raw is an absolute http(s) URL whose host is a
// loopback address.  The desktop shell refuses to load or open anything else
// from the runtime file.
func isLoopbackURL(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "localhost" || host == "localhost.localdomain" {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsLoopback()
}

// healthURLFor derives the backend health-check endpoint from a runtime URL.
// The backend always serves /healthz at the root of its listener.
func healthURLFor(runtimeURL string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(runtimeURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("invalid runtime url %q", runtimeURL)
	}
	return u.Scheme + "://" + u.Host + "/healthz", nil
}

// runtimeForPID reads the runtime file and returns it only when it belongs to
// pid and carries a usable management URL.  This rejects a stale file left by
// a previous backend instance.
func runtimeForPID(path string, pid int) (RuntimeInfo, bool) {
	r, err := readRuntimeFile(path)
	if err != nil {
		return RuntimeInfo{}, false
	}
	if r.PID != pid || r.PID <= 0 {
		return RuntimeInfo{}, false
	}
	if strings.TrimSpace(r.URL) == "" {
		return RuntimeInfo{}, false
	}
	return r, true
}

// webAdminAvailable reports whether the tray's web-administration actions
// should be enabled: the backend must say the optional web service is enabled
// and expose a loopback web URL.
func webAdminAvailable(r RuntimeInfo) bool {
	return r.WebEnabled && strings.TrimSpace(r.WebURL) != "" && isLoopbackURL(r.WebURL)
}

func dataDirPaths(dataDir string) (runtime, quit, restart string) {
	return filepath.Join(dataDir, runtimeFileName), filepath.Join(dataDir, quitSignalName), filepath.Join(dataDir, restartSignalName)
}

// BackendPhase is the lifecycle state of the supervised backend process.
type BackendPhase int

const (
	PhaseStarting BackendPhase = iota
	PhaseRunning
	PhaseRestarting
	PhaseCrashed
	PhaseStopped
)

func (p BackendPhase) String() string {
	switch p {
	case PhaseStarting:
		return "starting"
	case PhaseRunning:
		return "running"
	case PhaseRestarting:
		return "restarting"
	case PhaseCrashed:
		return "crashed"
	case PhaseStopped:
		return "stopped"
	default:
		return "unknown"
	}
}

// BackendStatus is the snapshot the supervisor sends to the UI.  It is always
// delivered on the UI thread (through postUI).
type BackendStatus struct {
	Phase      BackendPhase
	PID        int
	Runtime    RuntimeInfo
	HasRuntime bool
	Message    string
	ExitCode   int
	At         time.Time
}

func (s BackendStatus) webAvailable() bool {
	return s.Phase == PhaseRunning && s.HasRuntime && webAdminAvailable(s.Runtime)
}
