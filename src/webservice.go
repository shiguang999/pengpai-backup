package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// publicWebListenDefault is the optional public listener managed in desktop
// mode. It is OFF by default (desktop.webEnabled=false in ui-settings.json).
const publicWebListenDefault = "127.0.0.1:8080"

// ErrWebServiceUnavailable is returned when a non-desktop (CLI) process is
// asked to toggle the web service at runtime. The CLI has only its primary
// listener, configured with --listen / --web-listen.
var ErrWebServiceUnavailable = errors.New("仅桌面版支持在运行时开关 Web 服务；命令行模式请使用 --listen / --web-listen 启动参数")

// webServiceView is the payload of GET/PUT /api/v1/web-service.
type webServiceView struct {
	Enabled   bool   `json:"enabled"`
	Listening bool   `json:"listening"`
	URL       string `json:"url"`
	Error     string `json:"error,omitempty"`
}

// webBindError wraps a secondary-listener bind failure for PUT /web-service.
type webBindError struct {
	Addr string
	Err  error
}

func (e *webBindError) Error() string {
	return fmt.Sprintf("无法在 %s 启动 Web 服务（端口可能被其他程序占用）：%v", e.Addr, e.Err)
}
func (e *webBindError) Unwrap() error { return e.Err }

// webServiceManager owns the optional secondary public listener in desktop
// mode. A non-desktop process never opens a second listener: its view reports
// the primary listener when that is already bound to the web-listen address.
type webServiceManager struct {
	mu         sync.Mutex
	desktop    bool
	listen     string // configured public address, e.g. 127.0.0.1:8080
	primary    string // actual primary listener address
	enabled    bool
	listening  bool
	bound      string // actual secondary listener address
	lastErr    string
	srv        *http.Server
	ln         net.Listener
	generation uint64
	handler    http.Handler
	store      *uiSettingsStore
	log        *AppLog
	onChange   func()
}

func newWebServiceManager(desktop bool, listen string, store *uiSettingsStore, handler http.Handler, log *AppLog, onChange func()) *webServiceManager {
	listen = strings.TrimSpace(listen)
	if listen == "" {
		listen = publicWebListenDefault
	}
	m := &webServiceManager{
		desktop:  desktop,
		listen:   listen,
		store:    store,
		handler:  handler,
		log:      log,
		onChange: onChange,
	}
	if desktop && store != nil {
		m.enabled = store.WebEnabled()
	}
	return m
}

func (m *webServiceManager) logf(format string, args ...any) {
	if m != nil && m.log != nil {
		m.log.Infof(format, args...)
	}
}

func (m *webServiceManager) warnf(format string, args ...any) {
	if m != nil && m.log != nil {
		m.log.Warnf(format, args...)
	}
}

func (m *webServiceManager) notify() {
	if m != nil && m.onChange != nil {
		m.onChange()
	}
}

// normalizeListenHost unifies loopback spellings for endpoint comparison.
func normalizeListenHost(h string) string {
	h = strings.ToLower(strings.Trim(strings.TrimSpace(h), "[]"))
	switch h {
	case "localhost", "::1":
		return "loopback"
	}
	if h == "" || h == "0.0.0.0" || h == "::" {
		return "wildcard"
	}
	return h
}

// sameListenEndpoint reports whether two host:port strings refer to the same
// listening endpoint (wildcard and loopback spellings are considered to
// overlap only when the ports match).
func sameListenEndpoint(a, b string) bool {
	ha, pa, err1 := net.SplitHostPort(strings.TrimSpace(a))
	hb, pb, err2 := net.SplitHostPort(strings.TrimSpace(b))
	if err1 != nil || err2 != nil {
		return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
	}
	if pa != pb {
		return false
	}
	na, nb := normalizeListenHost(ha), normalizeListenHost(hb)
	if na == nb || na == "wildcard" || nb == "wildcard" {
		return true
	}
	// 127.0.0.1, localhost and ::1 all mean this machine's loopback.
	isLoop := func(h string) bool { return h == "loopback" || h == "127.0.0.1" }
	return isLoop(na) && isLoop(nb)
}

// SetPrimary records the actual primary listener address.
func (m *webServiceManager) SetPrimary(addr string) {
	m.mu.Lock()
	m.primary = strings.TrimSpace(addr)
	m.mu.Unlock()
}

// View returns the current web-service state.
func (m *webServiceManager) View() webServiceView {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.desktop {
		listening := m.primary != "" && sameListenEndpoint(m.primary, m.listen)
		return webServiceView{Enabled: listening, Listening: listening, URL: displayURL(m.listen)}
	}
	url := displayURL(m.listen)
	if m.bound != "" {
		url = displayURL(m.bound)
	}
	return webServiceView{Enabled: m.enabled, Listening: m.listening, URL: url, Error: m.lastErr}
}

// startLocked binds the secondary listener. The caller holds mu and has
// checked desktop mode and that the listener is not already running.
func (m *webServiceManager) startLocked() error {
	if m.listening && m.srv != nil {
		return nil
	}
	ln, err := net.Listen("tcp", m.listen)
	if err != nil {
		return err
	}
	actual := ln.Addr().String()
	srv := &http.Server{
		Handler:           m.handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      0,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	m.generation++
	gen := m.generation
	m.srv, m.ln = srv, ln
	m.bound = actual
	m.listening = true
	m.lastErr = ""
	m.logf("web-service: listening on http://%s (configured %s) url=%s", actual, m.listen, displayURL(actual))
	go func() {
		serr := srv.Serve(ln)
		if serr == nil || errors.Is(serr, http.ErrServerClosed) {
			return
		}
		m.mu.Lock()
		if m.generation == gen {
			m.listening = false
			m.srv, m.ln, m.bound = nil, nil, ""
			m.lastErr = "Web 服务监听意外终止：" + serr.Error()
		}
		m.mu.Unlock()
		m.warnf("web-service: listener %s stopped unexpectedly: %v", actual, serr)
		m.notify()
	}()
	return nil
}

// StartIfEnabled starts the secondary listener when desktop.webEnabled is true.
// A bind failure is non-fatal: the preference is persisted as false, the error
// is surfaced through View().Error, and the primary listener keeps working.
func (m *webServiceManager) StartIfEnabled() {
	m.mu.Lock()
	if !m.desktop || !m.enabled || m.listening {
		m.mu.Unlock()
		return
	}
	if err := m.startLocked(); err != nil {
		m.enabled = false
		m.lastErr = err.Error()
		if m.store != nil {
			if serr := m.store.SetWebEnabled(false); serr != nil {
				m.warnf("web-service: cannot persist webEnabled=false: %v", serr)
			}
		}
		m.mu.Unlock()
		m.warnf("web-service: cannot start on %s: %v (primary listener unaffected; webEnabled reset to false)", m.listen, err)
		m.notify()
		return
	}
	m.mu.Unlock()
	m.notify()
}

// Toggle enables or disables the secondary public listener at runtime. Only
// desktop mode supports it. On a bind failure the desired state is persisted as
// false and a *webBindError is returned; the primary listener stays up.
func (m *webServiceManager) Toggle(enabled bool) error {
	m.mu.Lock()
	if !m.desktop {
		m.mu.Unlock()
		return ErrWebServiceUnavailable
	}
	if enabled {
		if m.enabled && m.listening {
			m.mu.Unlock()
			return nil
		}
		if err := m.startLocked(); err != nil {
			m.enabled = false
			m.lastErr = err.Error()
			if m.store != nil {
				if serr := m.store.SetWebEnabled(false); serr != nil {
					m.warnf("web-service: cannot persist webEnabled=false: %v", serr)
				}
			}
			addr := m.listen
			m.mu.Unlock()
			m.warnf("web-service: bind %s failed: %v", addr, err)
			m.notify()
			return &webBindError{Addr: addr, Err: err}
		}
		m.enabled = true
		m.lastErr = ""
		if m.store != nil {
			if serr := m.store.SetWebEnabled(true); serr != nil {
				m.warnf("web-service: cannot persist webEnabled=true: %v", serr)
			}
		}
		m.mu.Unlock()
		m.notify()
		return nil
	}
	// Disable.
	srv := m.srv
	hadListener := m.listening || srv != nil
	m.enabled = false
	m.listening = false
	m.srv, m.ln, m.bound = nil, nil, ""
	m.lastErr = ""
	m.generation++
	if m.store != nil {
		if serr := m.store.SetWebEnabled(false); serr != nil {
			m.warnf("web-service: cannot persist webEnabled=false: %v", serr)
		}
	}
	m.mu.Unlock()
	if hadListener {
		// Shut down asynchronously: when the toggle request itself arrives on the
		// public listener (the redesigned UI served at :8080), a synchronous
		// Shutdown would wait for that in-flight request and never deliver its
		// response. Server.Shutdown closes listeners immediately and then waits
		// for active requests, so the caller still receives this response.
		go shutdownHTTPServer(srv, 2*time.Second)
	}
	m.logf("web-service: disabled (listener bypassed; graceful stop scheduled)")
	m.notify()
	return nil
}

// Stop gracefully shuts the secondary listener down (process shutdown).
func (m *webServiceManager) Stop(timeout time.Duration) {
	if m == nil {
		return
	}
	m.mu.Lock()
	srv := m.srv
	m.enabled = false
	m.listening = false
	m.srv, m.ln, m.bound = nil, nil, ""
	m.generation++
	m.mu.Unlock()
	if srv != nil {
		shutdownHTTPServer(srv, timeout)
	}
}

// shutdownHTTPServer performs a bounded graceful shutdown, falling back to an
// immediate close when long-lived connections (SSE) do not end in time.
func shutdownHTTPServer(srv *http.Server, timeout time.Duration) {
	if srv == nil {
		return
	}
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		_ = srv.Close()
	}
}
