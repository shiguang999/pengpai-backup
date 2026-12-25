package main

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"html"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"time"
)

// App bundles configuration, storage, the protocol session manager and the
// embedded/static web UI behind one http.Handler.
type App struct {
	cfg        Config
	log        *AppLog
	storage    *Storage
	session    *SessionManager
	csrfToken  string
	webFS      fs.FS
	webMode    string // "embedded" or "dir"
	webDir     string
	listen     string // actual listener address once serving
	started    time.Time
	allowed    map[string]struct{}
	localIPs   map[string]struct{}
	smbHelper  bool
	smb        *SMBRuntime
	automation *Automation
	cloud      *CloudManager
	restore    *RestoreManager
	apple      *AppleManager
	appleMu    sync.Mutex
	publicRoot string

	settings          *uiSettingsStore
	web               *webServiceManager
	backupRootWarning string
	pickFolder        func() (string, bool, error)
	runtimeMu         sync.Mutex
	primaryReady      bool

	shutdownCh   chan struct{}
	shutdownOnce sync.Once
}

func NewApp(cfg Config, log *AppLog, storage *Storage, session *SessionManager) (*App, error) {
	a := &App{
		cfg:        cfg,
		log:        log,
		storage:    storage,
		session:    session,
		csrfToken:  randomHex(32),
		started:    time.Now(),
		listen:     cfg.Listen,
		allowed:    map[string]struct{}{},
		localIPs:   map[string]struct{}{},
		shutdownCh: make(chan struct{}),
	}
	for _, h := range cfg.AllowedHosts {
		a.allowed[h] = struct{}{}
	}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, addr := range addrs {
			var ip net.IP
			switch v := addr.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil {
				continue
			}
			a.localIPs[strings.ToLower(ip.String())] = struct{}{}
		}
	}
	if exe, err := os.Executable(); err == nil {
		if fileExists(filepath.Join(filepath.Dir(exe), "pengpai-smbd.exe")) {
			a.smbHelper = true
		}
	}
	// Web UI selection: --web-dir if it contains index.html, else embedded.
	if cfg.WebDir != "" {
		if fileExists(filepath.Join(cfg.WebDir, "index.html")) {
			a.webFS = os.DirFS(cfg.WebDir)
			a.webMode = "dir"
			a.webDir = cfg.WebDir
		} else if log != nil {
			log.Warnf("web: --web-dir %q has no index.html; using embedded fallback UI", cfg.WebDir)
		}
	}
	if a.webFS == nil {
		sub, err := fs.Sub(embeddedWeb, "web")
		if err != nil {
			return nil, fmt.Errorf("embedded web assets: %w", err)
		}
		a.webFS = sub
		a.webMode = "embedded"
	}
	if _, err := fs.Stat(a.webFS, "index.html"); err != nil {
		return nil, fmt.Errorf("web UI index.html is missing: %w", err)
	}
	// Desktop preferences. run() opens ui-settings.json before storage/SMB so the
	// configured backup root drives startup; direct NewApp callers (tests) get it
	// loaded here. Unknown fields are preserved by the store.
	if cfg.uiSettings != nil {
		a.settings = cfg.uiSettings
	} else {
		st, serr := OpenUISettings(cfg.DataDir, log)
		if serr != nil {
			if log != nil {
				log.Warnf("preferences: cannot open %s: %v (using in-memory defaults)", uiSettingsFileName, serr)
			}
			st = newVolatileUISettings()
		}
		a.settings = st
	}
	a.backupRootWarning = cfg.backupRootWarning
	a.pickFolder = pickFolderWindows
	webListen := strings.TrimSpace(cfg.WebListen)
	if webListen == "" {
		webListen = publicWebListenDefault
	}
	a.web = newWebServiceManager(cfg.Desktop, webListen, a.settings, a, log, func() { _ = a.writeDesktopRuntime() })
	a.web.SetPrimary(a.listen)
	a.ensureSavedLocations()
	return a, nil
}

// SetListenAddr records the actual listener address (useful when --listen uses
// port 0). In desktop mode it also publishes desktop-runtime.json, which is
// only written once the primary listener is ready.
func (a *App) SetListenAddr(addr string) {
	a.runtimeMu.Lock()
	a.listen = addr
	a.primaryReady = true
	a.runtimeMu.Unlock()
	if a.web != nil {
		a.web.SetPrimary(addr)
	}
	_ = a.writeDesktopRuntime()
}

// setAppleManager installs the Apple backup manager created by main (tests
// inject one with a fake runner through the same setter).
func (a *App) setAppleManager(m *AppleManager) {
	a.appleMu.Lock()
	a.apple = m
	a.appleMu.Unlock()
}

// appleManager returns the Apple backup manager, creating it lazily for direct
// NewApp callers (tests, embedded use) that do not go through main's wiring.
// Once created it is reused for the lifetime of the App, so in-flight backups
// and the per-UDID job map stay consistent.
func (a *App) appleManager() *AppleManager {
	a.appleMu.Lock()
	defer a.appleMu.Unlock()
	if a.apple == nil {
		m := NewAppleManager(a.storage, a.log)
		if a.automation != nil {
			m.AttachAutomation(a.automation)
		}
		a.apple = m
	}
	return a.apple
}

// WebMode reports which UI is active ("embedded" or "dir").
func (a *App) WebMode() string { return a.webMode }

// BeginShutdown wakes long-lived SSE handlers so http.Server.Shutdown can
// finish promptly. Safe to call more than once.
func (a *App) BeginShutdown() {
	a.shutdownOnce.Do(func() { close(a.shutdownCh) })
}

// URL returns the browser URL for the actual listener address.
func (a *App) URL() string { return displayURL(a.listen) }

func (a *App) setSecurityHeaders(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=()")
	if a.webMode == "dir" {
		// Recovered original UI assets may rely on inline styles/scripts. They
		// are same-origin only; no external network sources are permitted.
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data: blob:; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline'; connect-src 'self'; font-src 'self' data:; media-src 'self' blob:; worker-src 'self' blob:; object-src 'none'; base-uri 'self'; frame-ancestors 'none'")
	} else {
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; connect-src 'self'; font-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
	}
}

func apiSubpath(p string) (string, bool) {
	if strings.HasPrefix(p, "/api/v1/") {
		return strings.TrimPrefix(p, "/api/v1/"), true
	}
	if strings.HasPrefix(p, appPrefix+"api/v1/") {
		return strings.TrimPrefix(p, appPrefix+"api/v1/"), true
	}
	return "", false
}

func isHealthPath(p string) bool {
	switch p {
	case "/healthz", "/api/v1/health", appPrefix + "healthz", appPrefix + "api/v1/health":
		return true
	}
	return false
}

// hostAllowed implements Host-header validation to blunt DNS rebinding: only
// loopback names, IP literals of local interfaces, the concrete listen address
// and explicitly allowed host names are accepted.
func (a *App) hostAllowed(r *http.Request) bool {
	host := strings.TrimSpace(r.Host)
	if host == "" {
		return false
	}
	h := host
	if hh, _, err := net.SplitHostPort(host); err == nil {
		h = hh
	} else if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		h = strings.Trim(host, "[]")
	}
	h = strings.ToLower(strings.TrimSuffix(strings.Trim(h, "[]"), "."))
	if h == "" {
		return false
	}
	if h == "localhost" {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		if ip.IsLoopback() {
			return true
		}
		if _, ok := a.localIPs[h]; ok {
			return true
		}
		if _, ok := a.allowed[h]; ok {
			return true
		}
		return false
	}
	if _, ok := a.allowed[h]; ok {
		return true
	}
	return false
}

func (a *App) tokenFromRequest(r *http.Request) string {
	if v := r.Header.Get("X-Guicang-Token"); v != "" {
		return v
	}
	if v := r.Header.Get("Authorization"); v != "" {
		if len(v) > 7 && strings.EqualFold(v[:7], "Bearer ") {
			return strings.TrimSpace(v[7:])
		}
	}
	if v := r.URL.Query().Get("access_token"); v != "" {
		return v
	}
	if c, err := r.Cookie("guicang_token"); err == nil && c.Value != "" {
		return c.Value
	}
	return ""
}

func (a *App) isAuthorized(r *http.Request) bool {
	if a.cfg.AccessToken == "" {
		return true
	}
	if isHealthPath(r.URL.Path) {
		return true
	}
	if _, ok := apiSubpath(r.URL.Path); !ok {
		return true // static UI is safe to load; it prompts for the token and retries
	}
	got := a.tokenFromRequest(r)
	want := a.cfg.AccessToken
	return len(got) == len(want) && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// OriginOK rejects cross-origin writes even when CSRF checks are disabled. The
// Origin header must match the Host header exactly; requests without Origin
// (curl, native tools) are allowed to proceed to the CSRF token check.
func (a *App) originOK(r *http.Request) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site == "cross-site" {
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

func (a *App) checkWrite(w http.ResponseWriter, r *http.Request) bool {
	if !a.originOK(r) {
		a.writeError(w, http.StatusForbidden, "cross_origin", "已拒绝跨站写入请求（Origin 与 Host 不一致）")
		return false
	}
	if a.cfg.CSRF {
		if r.Header.Get("X-Guicang-Request") != "1" {
			a.writeError(w, http.StatusForbidden, "csrf_required", "写操作需要 X-Guicang-Request: 1 请求头")
			return false
		}
		got := r.Header.Get("X-Guicang-CSRF")
		if got == "" || len(got) != len(a.csrfToken) || subtle.ConstantTimeCompare([]byte(got), []byte(a.csrfToken)) != 1 {
			a.writeError(w, http.StatusForbidden, "csrf_failed", "缺少或无效的 CSRF 令牌（X-Guicang-CSRF），请刷新页面后重试")
			return false
		}
	}
	return true
}

// statusWriter records status/bytes for access logs while preserving Flush and
// Unwrap (for http.ResponseController and SSE).
type statusWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
	bytes       int64
}

func (s *statusWriter) WriteHeader(code int) {
	if s.wroteHeader {
		return
	}
	s.wroteHeader = true
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Write(b []byte) (int, error) {
	if !s.wroteHeader {
		s.WriteHeader(http.StatusOK)
	}
	n, err := s.ResponseWriter.Write(b)
	s.bytes += int64(n)
	return n, err
}

func (s *statusWriter) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *statusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (a *App) writeJSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		a.log.Errorf("json encode failed: %v", err)
		http.Error(w, `{"error":{"code":"encode_failed","message":"response encoding failed"}}`, http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(append(body, '\n'))
}

func (a *App) writeError(w http.ResponseWriter, status int, code, message string) {
	// `message`/`code` at the top level keep compatibility with the recovered
	// original UI, which reads result.message; `error` is the native shape.
	a.writeJSON(w, status, map[string]any{
		"error":   map[string]any{"code": code, "message": message},
		"code":    code,
		"message": message,
	})
}

func (a *App) route(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	if p == "/" || p == "/app" || p == "/app/" {
		http.Redirect(w, r, appPrefix, http.StatusFound)
		return
	}
	if isHealthPath(p) {
		a.handleHealth(w, r)
		return
	}
	if sub, ok := apiSubpath(p); ok {
		a.routeAPI(w, r, sub)
		return
	}
	if p == strings.TrimSuffix(appPrefix, "/") {
		http.Redirect(w, r, appPrefix, http.StatusFound)
		return
	}
	if strings.HasPrefix(p, appPrefix) {
		a.serveStatic(w, r, strings.TrimPrefix(p, appPrefix))
		return
	}
	if p == "/favicon.ico" {
		if _, err := fs.Stat(a.webFS, "favicon.ico"); err == nil {
			a.serveStatic(w, r, "favicon.ico")
		} else {
			http.Redirect(w, r, appPrefix+"favicon.svg", http.StatusFound)
		}
		return
	}
	a.staticNotFound(w, r)
}

func (a *App) staticNotFound(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNotFound)
	_, _ = fmt.Fprintln(w, "404 page not found")
}

func (a *App) logRequest(r *http.Request, sw *statusWriter, start time.Time) {
	if a.log == nil {
		return
	}
	// SSE connections live until the client leaves; duration would be meaningless.
	if strings.HasSuffix(r.URL.Path, "/events") {
		return
	}
	status := sw.status
	if status == 0 {
		status = http.StatusOK
	}
	// Never log query strings: they may carry access_token for SSE.
	a.log.Infof("http method=%s path=%q status=%d bytes=%d dur=%s remote=%s", r.Method, r.URL.Path, status, sw.bytes, time.Since(start).Round(time.Millisecond), r.RemoteAddr)
}

// ServeHTTP is the single top-level middleware chain.
func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
	defer func() {
		if rec := recover(); rec != nil {
			a.log.Errorf("panic serving %s %s: %v\n%s", r.Method, r.URL.Path, rec, debug.Stack())
			if !sw.wroteHeader {
				a.writeError(sw, http.StatusInternalServerError, "internal_error", "服务器内部错误")
			}
		}
		a.logRequest(r, sw, start)
	}()
	a.setSecurityHeaders(sw, r)
	if !a.hostAllowed(r) {
		a.writeError(sw, http.StatusForbidden, "invalid_host", "Host 不在允许列表中；请通过 127.0.0.1/localhost 访问，或用 --allowed-hosts 添加主机名")
		return
	}
	if !a.isAuthorized(r) {
		a.writeError(sw, http.StatusUnauthorized, "unauthorized", "需要本地访问令牌（Authorization: Bearer / X-Guicang-Token / access_token）")
		return
	}
	a.route(sw, r)
}

func hasDotComponent(rel string) bool {
	for _, seg := range strings.Split(rel, "/") {
		if strings.HasPrefix(seg, ".") {
			return true
		}
	}
	return false
}

var webMimeTypes = map[string]string{
	".html": "text/html; charset=utf-8", ".htm": "text/html; charset=utf-8",
	".css": "text/css; charset=utf-8", ".js": "text/javascript; charset=utf-8",
	".mjs": "text/javascript; charset=utf-8", ".json": "application/json; charset=utf-8",
	".svg": "image/svg+xml", ".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg",
	".webp": "image/webp", ".gif": "image/gif", ".ico": "image/x-icon",
	".woff": "font/woff", ".woff2": "font/woff2", ".ttf": "font/ttf", ".otf": "font/otf",
	".map": "application/json; charset=utf-8", ".txt": "text/plain; charset=utf-8",
	".wasm": "application/wasm", ".mp3": "audio/mpeg", ".mp4": "video/mp4", ".webm": "video/webm",
}

func mimeFor(name string) string {
	ext := strings.ToLower(path.Ext(name))
	if v, ok := webMimeTypes[ext]; ok {
		return v
	}
	if v := mime.TypeByExtension(ext); v != "" {
		return v
	}
	return "application/octet-stream"
}

func (a *App) injectIndex(data []byte) []byte {
	token := ""
	if a.cfg.CSRF {
		token = a.csrfToken
	}
	s := string(data)
	s = strings.ReplaceAll(s, "__CSRF_TOKEN__", html.EscapeString(token))
	s = strings.ReplaceAll(s, "__VERSION__", html.EscapeString(appVersion))
	lower := strings.ToLower(s)
	if !strings.Contains(lower, `name="guicang-csrf-token"`) || !strings.Contains(lower, `name="guicang-csrf"`) {
		metas := fmt.Sprintf("<meta name=\"guicang-csrf\" content=\"%s\">\n<meta name=\"guicang-csrf-token\" content=\"%s\">\n", html.EscapeString(token), html.EscapeString(token))
		if i := strings.Index(lower, "</head>"); i >= 0 {
			s = s[:i] + metas + s[i:]
		} else {
			s = metas + s
		}
	}
	return []byte(s)
}

// serveStatic serves the embedded or --web-dir UI under the app prefix. Dotfiles
// and traversal are rejected; extension-less unknown paths fall back to
// index.html for client-side routing.
func (a *App) serveStatic(w http.ResponseWriter, r *http.Request, rest string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		a.staticNotFound(w, r)
		return
	}
	rel := strings.TrimPrefix(rest, "/")
	if rel == "" || strings.HasSuffix(rel, "/") {
		rel += "index.html"
	}
	if !fs.ValidPath(rel) || hasDotComponent(rel) || strings.ContainsAny(rel, `\`) {
		a.staticNotFound(w, r)
		return
	}
	data, err := fs.ReadFile(a.webFS, rel)
	if err != nil {
		if !strings.Contains(path.Base(rel), ".") {
			rel = "index.html"
			data, err = fs.ReadFile(a.webFS, rel)
		}
		if err != nil {
			a.staticNotFound(w, r)
			return
		}
	}
	ctype := mimeFor(rel)
	if rel == "index.html" {
		data = a.injectIndex(data)
		ctype = "text/html; charset=utf-8"
		w.Header().Set("Cache-Control", "no-store")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	w.Header().Set("Content-Type", ctype)
	http.ServeContent(w, r, path.Base(rel), time.Time{}, strings.NewReader(string(data)))
}
