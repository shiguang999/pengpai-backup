package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func httpGetString(t *testing.T, url string) (int, string, error) {
	t.Helper()
	client := &http.Client{Timeout: 4 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), nil
}

func portOfURL(t *testing.T, raw string) string {
	t.Helper()
	rest := strings.TrimPrefix(raw, "http://")
	host := rest
	if i := strings.Index(rest, "/"); i >= 0 {
		host = rest[:i]
	}
	_, port, err := net.SplitHostPort(host)
	if err != nil {
		t.Fatalf("url %q host %q: %v", raw, host, err)
	}
	return port
}

func readDesktopRuntime(t *testing.T, dataDir string) desktopRuntimeView {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dataDir, desktopRuntimeFileName))
	if err != nil {
		t.Fatalf("read %s: %v", desktopRuntimeFileName, err)
	}
	var rt desktopRuntimeView
	if err := json.Unmarshal(raw, &rt); err != nil {
		t.Fatalf("desktop-runtime.json is not valid JSON: %v\n%s", err, raw)
	}
	return rt
}

func TestWebServiceNonDesktopReportsPrimary(t *testing.T) {
	m := newWebServiceManager(false, "127.0.0.1:8080", nil, http.NewServeMux(), nil, nil)
	v := m.View()
	if v.Enabled || v.Listening || v.URL != "http://127.0.0.1:8080"+appPrefix {
		t.Fatalf("non-desktop initial view = %+v", v)
	}
	m.SetPrimary("127.0.0.1:8080")
	v = m.View()
	if !v.Enabled || !v.Listening || v.URL != "http://127.0.0.1:8080"+appPrefix || v.Error != "" {
		t.Fatalf("non-desktop primary-at-web-listen view = %+v, want enabled+listening self", v)
	}
	m.SetPrimary("127.0.0.1:54321")
	v = m.View()
	if v.Enabled || v.Listening {
		t.Fatalf("non-desktop primary-elsewhere view = %+v, want disabled", v)
	}
	// Toggling is not supported outside desktop mode and must not bind anything.
	if err := m.Toggle(true); err != ErrWebServiceUnavailable {
		t.Fatalf("non-desktop Toggle(true) err = %v, want ErrWebServiceUnavailable", err)
	}
	if v := m.View(); v.Enabled || v.Listening {
		t.Fatalf("non-desktop Toggle changed view: %+v", v)
	}
	// IPv6 loopback / localhost spellings are the same endpoint.
	if !sameListenEndpoint("127.0.0.1:8080", "localhost:8080") || !sameListenEndpoint("127.0.0.1:8080", "[::1]:8080") {
		t.Fatal("loopback endpoint comparison failed")
	}
	if sameListenEndpoint("127.0.0.1:8080", "127.0.0.1:8081") || sameListenEndpoint("127.0.0.1:8080", "127.0.0.1:0") {
		t.Fatal("different ports must not compare equal")
	}
	m.Stop(time.Second) // no listener: must be a no-op
}

func TestWebServiceNonDesktopAPIReadOnly(t *testing.T) {
	_, srv, _ := newPrefsApp(t, prefsAppOpts{desktop: false})
	c := newTestClient(t, srv)
	c.loadCSRF()
	status, m, _ := c.json(http.MethodGet, "/api/v1/web-service", nil)
	if status != http.StatusOK || m["enabled"] != false || m["listening"] != false {
		t.Fatalf("non-desktop GET web-service = %d %v", status, m)
	}
	url, _ := m["url"].(string)
	if !strings.HasPrefix(url, "http://127.0.0.1:") || !strings.HasSuffix(url, appPrefix) {
		t.Fatalf("non-desktop web-service url = %q", url)
	}
	status, m, _ = c.json(http.MethodPut, "/api/v1/web-service", map[string]any{"enabled": true})
	if status != http.StatusConflict || m["code"] != "web_service_unavailable" {
		t.Fatalf("non-desktop PUT web-service = %d %v, want 409 web_service_unavailable", status, m)
	}
	if status, m, _ = c.json(http.MethodGet, "/api/v1/web-service", nil); status != http.StatusOK || m["enabled"] != false {
		t.Fatalf("non-desktop state changed after rejected toggle: %v", m)
	}
}

func TestWebServiceDesktopToggleLifecycle(t *testing.T) {
	app, srv, cfg := newPrefsApp(t, prefsAppOpts{desktop: true})
	c := newTestClient(t, srv)
	c.loadCSRF()
	primaryPort := portOfURL(t, srv.URL)
	def := filepath.Join(cfg.ShareDir, "Backup")

	// Default OFF.
	status, m, _ := c.json(http.MethodGet, "/api/v1/web-service", nil)
	if status != http.StatusOK || m["enabled"] != false || m["listening"] != false {
		t.Fatalf("desktop default web-service = %d %v, want disabled", status, m)
	}
	if _, ok := m["error"]; ok {
		t.Fatalf("fresh web-service must not report an error: %v", m)
	}
	if raw := readUISettingsRaw(t, cfg.DataDir); objField(t, raw, "desktop")["webEnabled"] != false {
		t.Fatalf("desktop.webEnabled default = %v, want false", objField(t, raw, "desktop")["webEnabled"])
	}
	rt := readDesktopRuntime(t, cfg.DataDir)
	if rt.PID != os.Getpid() || rt.Port != mustAtoi(t, primaryPort) || rt.URL != srv.URL+appPrefix || rt.WebEnabled || rt.WebListening {
		t.Fatalf("initial desktop-runtime.json wrong: %+v (primary %s)", rt, srv.URL)
	}
	if !strings.HasPrefix(rt.WebURL, "http://127.0.0.1:") || !strings.HasSuffix(rt.WebURL, appPrefix) {
		t.Fatalf("runtime webUrl = %q", rt.WebURL)
	}

	// CSRF is required.
	nc := newTestClient(t, srv)
	if status, m, _ := nc.json(http.MethodPut, "/api/v1/web-service", map[string]any{"enabled": true}); status != http.StatusForbidden || m["code"] != "csrf_required" {
		t.Fatalf("PUT web-service without CSRF = %d %v", status, m)
	}

	// Enable: binds an ephemeral port for this test (--web-listen 127.0.0.1:0).
	status, m, _ = c.json(http.MethodPut, "/api/v1/web-service", map[string]any{"enabled": true})
	if status != http.StatusOK || m["enabled"] != true || m["listening"] != true {
		t.Fatalf("PUT web-service enabled=true = %d %v", status, m)
	}
	webURL, _ := m["url"].(string)
	webPort := portOfURL(t, webURL)
	if webPort == "0" || webPort == primaryPort {
		t.Fatalf("web url %q must use a real port distinct from the primary %s", webURL, primaryPort)
	}
	if !strings.HasPrefix(webURL, "http://127.0.0.1:") || !strings.HasSuffix(webURL, appPrefix) {
		t.Fatalf("web url = %q", webURL)
	}
	// Persisted + runtime file updated.
	if raw := readUISettingsRaw(t, cfg.DataDir); objField(t, raw, "desktop")["webEnabled"] != true {
		t.Fatalf("desktop.webEnabled not persisted true: %v", objField(t, raw, "desktop")["webEnabled"])
	}
	rt = readDesktopRuntime(t, cfg.DataDir)
	if !rt.WebEnabled || !rt.WebListening || rt.WebURL != webURL || rt.URL != srv.URL+appPrefix || rt.Port != mustAtoi(t, primaryPort) {
		t.Fatalf("desktop-runtime.json after enable wrong: %+v (webURL %s)", rt, webURL)
	}
	// GET preferences reflects the enabled service.
	_, pm, _ := c.json(http.MethodGet, "/api/v1/preferences", nil)
	ws, _ := pm["webService"].(map[string]any)
	if ws == nil || ws["enabled"] != true || ws["listening"] != true || ws["url"] != webURL {
		t.Fatalf("preferences.webService = %v", pm["webService"])
	}

	// The secondary listener serves the same App handler: UI, health, API + CSRF.
	if st, body, err := httpGetString(t, webURL); err != nil || st != http.StatusOK || !strings.Contains(strings.ToLower(body), "<!doctype html>") || !strings.Contains(body, "澎湃") {
		t.Fatalf("web UI on public listener: status=%d err=%v body=%.120s", st, err, body)
	}
	if st, body, err := httpGetString(t, "http://127.0.0.1:"+webPort+"/healthz"); err != nil || st != http.StatusOK || !strings.Contains(body, `"status":"ok"`) {
		t.Fatalf("health on public listener: status=%d err=%v body=%.160s", st, err, body)
	}
	// capabilities on the public listener must carry the same App CSRF token.
	resp, rerr := http.Get(webURL + "api/v1/capabilities")
	if rerr != nil {
		t.Fatalf("GET capabilities on public listener: %v", rerr)
	}
	rawCaps, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("capabilities on public listener = %d", resp.StatusCode)
	}
	var capsDoc struct {
		Auth struct {
			CSRFToken string `json:"csrfToken"`
		} `json:"auth"`
	}
	if err := json.Unmarshal(rawCaps, &capsDoc); err != nil || capsDoc.Auth.CSRFToken != app.csrfToken {
		t.Fatalf("secondary listener CSRF token differs (err=%v)", err)
	}

	// Disable through the secondary listener's API (same handler, same CSRF).
	bodyReader := strings.NewReader(`{"enabled":false}`)
	putReq, _ := http.NewRequest(http.MethodPut, webURL+"api/v1/web-service", bodyReader)
	putReq.Header.Set("Content-Type", "application/json")
	putReq.Header.Set("X-Guicang-Request", "1")
	putReq.Header.Set("X-Guicang-CSRF", app.csrfToken)
	presp, perr := (&http.Client{Timeout: 3 * time.Second}).Do(putReq)
	if perr != nil {
		t.Fatalf("PUT web-service via secondary listener: %v", perr)
	}
	praw, _ := io.ReadAll(presp.Body)
	_ = presp.Body.Close()
	if presp.StatusCode != http.StatusOK {
		t.Fatalf("PUT via secondary = %d %s", presp.StatusCode, praw)
	}
	if status, m, _ = c.json(http.MethodGet, "/api/v1/web-service", nil); status != http.StatusOK || m["enabled"] != false || m["listening"] != false {
		t.Fatalf("web-service after disabling via public listener = %d %v", status, m)
	}
	rt = readDesktopRuntime(t, cfg.DataDir)
	if rt.WebEnabled || rt.WebListening {
		t.Fatalf("runtime after disable still says enabled/listening: %+v", rt)
	}
	if raw := readUISettingsRaw(t, cfg.DataDir); objField(t, raw, "desktop")["webEnabled"] != false {
		t.Fatalf("desktop.webEnabled not persisted false: %v", objField(t, raw, "desktop")["webEnabled"])
	}
	waitWebClosed(t, "http://127.0.0.1:"+webPort+"/healthz")
	// Primary keeps working.
	if status, m, _ = c.json(http.MethodGet, "/api/v1/preferences", nil); status != http.StatusOK || m["displayName"] == "" {
		t.Fatalf("primary stopped working after web toggle: %d %v", status, m)
	}

	// Enable again (fresh ephemeral port), then use the API on the primary to
	// disable: state stays accurate both ways.
	status, m, _ = c.json(http.MethodPut, "/api/v1/web-service", map[string]any{"enabled": true})
	if status != http.StatusOK || m["enabled"] != true || m["listening"] != true {
		t.Fatalf("re-enable = %d %v", status, m)
	}
	webURL2, _ := m["url"].(string)
	if st, _, err := httpGetString(t, webURL2+"api/v1/web-service"); err != nil || st != http.StatusOK {
		t.Fatalf("re-enabled listener not answering: %d %v", st, err)
	}
	status, m, _ = c.json(http.MethodPut, "/api/v1/web-service", map[string]any{"enabled": false})
	if status != http.StatusOK || m["enabled"] != false || m["listening"] != false {
		t.Fatalf("disable via primary = %d %v", status, m)
	}

	// Invalid request bodies.
	if status, m, _ = c.json(http.MethodPut, "/api/v1/web-service", map[string]any{}); status != http.StatusBadRequest || m["code"] != "invalid_request" {
		t.Fatalf("PUT {} = %d %v, want 400 invalid_request", status, m)
	}
	if status, m, _ = c.json(http.MethodPut, "/api/v1/web-service", map[string]any{"enabled": "yes"}); status != http.StatusBadRequest || m["code"] != "bad_json" {
		t.Fatalf("PUT string enabled = %d %v, want 400 bad_json", status, m)
	}
	if status, _, _ = c.json(http.MethodPost, "/api/v1/web-service", map[string]any{"enabled": true}); status != http.StatusMethodNotAllowed {
		t.Fatalf("POST web-service = %d, want 405", status)
	}
	_ = def
}

// waitWebClosed waits until url stops answering (async graceful stop after a
// disable request) and fails the test if it is still serving at the deadline.
func waitWebClosed(t *testing.T, url string) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for {
		if _, _, err := httpGetString(t, url); err != nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("secondary listener still answers at %s after disable", url)
		}
		time.Sleep(40 * time.Millisecond)
	}
}

func mustAtoi(t *testing.T, s string) int {
	t.Helper()
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			t.Fatalf("not a port: %q", s)
		}
		n = n*10 + int(r-'0')
	}
	return n
}

func TestWebServiceBindFailureKeepsPrimaryAndPersistsFalse(t *testing.T) {
	blocker, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("occupy port: %v", err)
	}
	occupied := blocker.Addr().String()
	defer func() { _ = blocker.Close() }()

	app, srv, cfg := newPrefsApp(t, prefsAppOpts{desktop: true, mutate: func(c *Config) { c.WebListen = occupied }})
	c := newTestClient(t, srv)
	c.loadCSRF()
	status, m, _ := c.json(http.MethodPut, "/api/v1/web-service", map[string]any{"enabled": true})
	if status != http.StatusConflict || m["code"] != "web_bind_failed" {
		t.Fatalf("bind failure = %d %v, want 409 web_bind_failed", status, m)
	}
	if msg, _ := m["message"].(string); !strings.Contains(msg, occupied) {
		t.Fatalf("bind failure message should name the address %q: %q", occupied, msg)
	}
	ws, _ := m["webService"].(map[string]any)
	if ws == nil || ws["enabled"] != false || ws["listening"] != false {
		t.Fatalf("bind failure state = %#v", m["webService"])
	}
	if raw := readUISettingsRaw(t, cfg.DataDir); objField(t, raw, "desktop")["webEnabled"] != false {
		t.Fatalf("bind failure must persist webEnabled=false, got %v", objField(t, raw, "desktop")["webEnabled"])
	}
	rt := readDesktopRuntime(t, cfg.DataDir)
	if rt.WebEnabled || rt.WebListening {
		t.Fatalf("runtime after bind failure = %+v, want web disabled", rt)
	}
	// Primary stays fully functional.
	if status, m, _ := c.json(http.MethodGet, "/api/v1/preferences", nil); status != http.StatusOK {
		t.Fatalf("primary broken after bind failure: %d %v", status, m)
	}
	if v := app.webServiceView(); v.Enabled || v.Listening || v.Error == "" {
		t.Fatalf("webServiceView after bind failure = %+v, want error surfaced", v)
	}

	// Free the port: retrying now succeeds on the same address and runtime updates.
	_ = blocker.Close()
	status, m, _ = c.json(http.MethodPut, "/api/v1/web-service", map[string]any{"enabled": true})
	if status != http.StatusOK || m["enabled"] != true || m["listening"] != true {
		t.Fatalf("retry after freeing port = %d %v", status, m)
	}
	webURL, _ := m["url"].(string)
	if webURL != "http://"+occupied+appPrefix {
		t.Fatalf("retry web url = %q, want http://%s%s", webURL, occupied, appPrefix)
	}
	if st, _, err := httpGetString(t, webURL+"api/v1/web-service"); err != nil || st != http.StatusOK {
		t.Fatalf("retried listener not serving: %d %v", st, err)
	}
	rt = readDesktopRuntime(t, cfg.DataDir)
	if !rt.WebEnabled || !rt.WebListening || rt.WebURL != webURL {
		t.Fatalf("runtime after retry = %+v", rt)
	}
	if raw := readUISettingsRaw(t, cfg.DataDir); objField(t, raw, "desktop")["webEnabled"] != true {
		t.Fatalf("retry did not persist webEnabled=true")
	}
	// Leave no listener running for the rest of the suite.
	if status, m, _ = c.json(http.MethodPut, "/api/v1/web-service", map[string]any{"enabled": false}); status != http.StatusOK {
		t.Fatalf("cleanup disable = %d %v", status, m)
	}
}

func TestWebServiceStartsAtStartupWhenPrefEnabled(t *testing.T) {
	_, srv, cfg := newPrefsApp(t, prefsAppOpts{
		desktop: true,
		beforeOpen: func(dataDir string) {
			in := `{"settings":{"displayName":"PrefName","broadcastTargets":[]},"defaultStorageNameMigrated":true,"desktop":{"webEnabled":true}}`
			if err := os.WriteFile(filepath.Join(dataDir, uiSettingsFileName), []byte(in), 0o644); err != nil {
				t.Fatal(err)
			}
		},
	})
	c := newTestClient(t, srv)
	c.loadCSRF()
	status, m, _ := c.json(http.MethodGet, "/api/v1/web-service", nil)
	if status != http.StatusOK || m["enabled"] != true || m["listening"] != true {
		t.Fatalf("web service with persisted webEnabled=true = %d %v", status, m)
	}
	webURL, _ := m["url"].(string)
	if st, _, err := httpGetString(t, webURL+"healthz"); err != nil || st != http.StatusOK {
		t.Fatalf("auto-started listener not serving: %d %v", st, err)
	}
	rt := readDesktopRuntime(t, cfg.DataDir)
	if !rt.WebEnabled || !rt.WebListening || rt.WebURL != webURL {
		t.Fatalf("runtime for auto-started web service = %+v (webURL %s)", rt, webURL)
	}
	// Another prefs mutation must not reset webEnabled.
	if status, m, _ = c.json(http.MethodPut, "/api/v1/device/name", map[string]any{"displayName": "Other"}); status != http.StatusOK {
		t.Fatalf("rename with web enabled = %d %v", status, m)
	}
	if raw := readUISettingsRaw(t, cfg.DataDir); objField(t, raw, "desktop")["webEnabled"] != true {
		t.Fatal("rename lost webEnabled=true")
	}
}

func TestDesktopRuntimeAbsentOutsideDesktop(t *testing.T) {
	_, srv, cfg := newPrefsApp(t, prefsAppOpts{desktop: false})
	c := newTestClient(t, srv)
	c.loadCSRF()
	if _, err := os.Stat(filepath.Join(cfg.DataDir, desktopRuntimeFileName)); !os.IsNotExist(err) {
		t.Fatalf("non-desktop mode wrote %s", desktopRuntimeFileName)
	}
	// Toggling is rejected and still writes nothing.
	if status, _, _ := c.json(http.MethodPut, "/api/v1/web-service", map[string]any{"enabled": true}); status != http.StatusConflict {
		t.Fatalf("non-desktop toggle status = %d", status)
	}
	for _, name := range []string{desktopRuntimeFileName, desktopRestartSignalName, desktopQuitSignalName} {
		if _, err := os.Stat(filepath.Join(cfg.DataDir, name)); !os.IsNotExist(err) {
			t.Errorf("non-desktop mode created %s", name)
		}
	}
}

func TestDesktopRuntimeRemovedOnShutdown(t *testing.T) {
	app, _, cfg := newPrefsApp(t, prefsAppOpts{desktop: true})
	if _, err := os.Stat(filepath.Join(cfg.DataDir, desktopRuntimeFileName)); err != nil {
		t.Fatalf("runtime file not written in desktop mode: %v", err)
	}
	app.removeDesktopRuntime()
	if _, err := os.Stat(filepath.Join(cfg.DataDir, desktopRuntimeFileName)); !os.IsNotExist(err) {
		t.Fatalf("runtime file not removed: %v", err)
	}
	// Idempotent, and a no-op for non-desktop apps.
	app.removeDesktopRuntime()
	nd, _, _ := newPrefsApp(t, prefsAppOpts{desktop: false})
	nd.removeDesktopRuntime()
}

func TestDesktopRestartSignalContent(t *testing.T) {
	app, _, cfg := newPrefsApp(t, prefsAppOpts{desktop: true})
	if err := app.writeDesktopRestartSignal("backupRootChanged"); err != nil {
		t.Fatalf("writeDesktopRestartSignal: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(cfg.DataDir, desktopRestartSignalName))
	if err != nil {
		t.Fatalf("restart signal not written: %v", err)
	}
	var sig desktopSignal
	if err := json.Unmarshal(raw, &sig); err != nil {
		t.Fatalf("signal not JSON: %v", err)
	}
	if sig.Reason != "backupRootChanged" || sig.PID != os.Getpid() || sig.RequestedAt == "" {
		t.Fatalf("signal = %+v", sig)
	}
	// No temp files left behind.
	for _, e := range mustReadDir(t, cfg.DataDir) {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Fatalf("leftover temp file: %s", e.Name())
		}
	}
}

func TestCheckDesktopControlSignals(t *testing.T) {
	dir := t.TempDir()
	if ev := checkDesktopControl(dir); ev != desktopControlNone {
		t.Fatalf("empty dir event = %v", ev)
	}
	restart := filepath.Join(dir, desktopRestartSignalName)
	quit := filepath.Join(dir, desktopQuitSignalName)
	if err := os.WriteFile(restart, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if ev := checkDesktopControl(dir); ev != desktopControlRestart {
		t.Fatalf("restart signal event = %v", ev)
	}
	if err := os.WriteFile(quit, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if ev := checkDesktopControl(dir); ev != desktopControlQuit {
		t.Fatalf("quit must win when both signals exist: %v", ev)
	}
	_ = os.Remove(quit)
	if ev := checkDesktopControl(dir); ev != desktopControlRestart {
		t.Fatalf("event after removing quit = %v", ev)
	}
	// A directory named like a signal is not a signal.
	_ = os.Remove(restart)
	if err := os.Mkdir(restart, 0o755); err != nil {
		t.Fatal(err)
	}
	if ev := checkDesktopControl(dir); ev != desktopControlNone {
		t.Fatalf("directory named like a signal must be ignored: %v", ev)
	}
}

func TestWatchDesktopControls(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := watchDesktopControls(ctx, dir, 5*time.Millisecond, nil)
	select {
	case ev := <-ch:
		t.Fatalf("unexpected event before signal: %v", ev)
	case <-time.After(40 * time.Millisecond):
	}
	if err := writeFileAtomic(filepath.Join(dir, desktopRestartSignalName), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-ch:
		if ev != desktopControlRestart {
			t.Fatalf("event = %v, want restart", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("watcher did not report restart signal")
	}

	// Quit signal on a fresh watcher.
	dir2 := t.TempDir()
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	ch2 := watchDesktopControls(ctx2, dir2, 5*time.Millisecond, nil)
	if err := writeFileAtomic(filepath.Join(dir2, desktopQuitSignalName), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-ch2:
		if ev != desktopControlQuit {
			t.Fatalf("event = %v, want quit", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("watcher did not report quit signal")
	}

	// A pre-existing signal is observed on the first tick.
	dir3 := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir3, desktopRestartSignalName), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	ch3 := watchDesktopControls(context.Background(), dir3, 5*time.Millisecond, nil)
	select {
	case ev := <-ch3:
		if ev != desktopControlRestart {
			t.Fatalf("event = %v, want restart", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("watcher did not observe existing restart signal")
	}

	// Cancelling stops the watcher without an event.
	dir4 := t.TempDir()
	ctx4, cancel4 := context.WithCancel(context.Background())
	ch4 := watchDesktopControls(ctx4, dir4, 5*time.Millisecond, nil)
	cancel4()
	select {
	case ev := <-ch4:
		t.Fatalf("watcher sent event after cancel: %v", ev)
	case <-time.After(80 * time.Millisecond):
	}

	clearDesktopControlSignals(dir)
	if ev := checkDesktopControl(dir); ev != desktopControlNone {
		t.Fatalf("clearDesktopControlSignals left an event: %v", ev)
	}
}

// TestDesktopHelperProcess is the child side of the desktop lifecycle test: it
// runs the real run() with the flags after "--" and exits with run()'s code.
func TestDesktopHelperProcess(t *testing.T) {
	if os.Getenv("PENGPAI_TEST_DESKTOP_RUN_CHILD") != "1" {
		return
	}
	idx := -1
	for i, a := range os.Args {
		if a == "--" {
			idx = i
			break
		}
	}
	if idx < 0 {
		fmt.Fprintln(os.Stderr, "helper: missing -- separator")
		os.Exit(3)
	}
	os.Exit(run(os.Args[idx+1:], os.Stdout, os.Stderr))
}

func TestDesktopExitCodesWithControlSignals(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	start := func() *exec.Cmd {
		args := []string{"-test.run=^TestDesktopHelperProcess$", "--", "--desktop",
			"--data-dir", dataDir, "--listen", "127.0.0.1:0", "--web-listen", "127.0.0.1:0", "--no-browser"}
		cmd := exec.Command(exe, args...)
		cmd.Env = append(os.Environ(), "PENGPAI_TEST_DESKTOP_RUN_CHILD=1", "PENGPAI_SMB=off")
		cmd.Dir = root
		cmd.Stdout = io.Discard
		cmd.Stderr = io.Discard
		if err := cmd.Start(); err != nil {
			t.Fatalf("start helper: %v", err)
		}
		return cmd
	}
	runtimePath := filepath.Join(dataDir, desktopRuntimeFileName)
	waitRuntime := func(cmd *exec.Cmd) desktopRuntimeView {
		deadline := time.Now().Add(25 * time.Second)
		for time.Now().Before(deadline) {
			if raw, rerr := os.ReadFile(runtimePath); rerr == nil {
				var rt desktopRuntimeView
				if json.Unmarshal(raw, &rt) == nil && rt.Port > 0 && rt.PID == cmd.Process.Pid {
					// Wait until the primary listener actually answers.
					if st, _, herr := httpGetString(t, fmt.Sprintf("http://127.0.0.1:%d/healthz", rt.Port)); herr == nil && st == http.StatusOK {
						return rt
					}
				}
			}
			time.Sleep(50 * time.Millisecond)
		}
		_ = cmd.Process.Kill()
		logTail, _ := os.ReadFile(filepath.Join(dataDir, logFileName))
		t.Fatalf("desktop-runtime.json not written/serving in time; log tail:\n%s", tailString(logTail, 2000))
		return desktopRuntimeView{}
	}
	waitExit := func(cmd *exec.Cmd, want int) {
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case werr := <-done:
			code := 0
			if werr != nil {
				ee, ok := werr.(*exec.ExitError)
				if !ok {
					t.Fatalf("wait helper: %v", werr)
				}
				code = ee.ExitCode()
			}
			if code != want {
				logTail, _ := os.ReadFile(filepath.Join(dataDir, logFileName))
				t.Fatalf("helper exit code = %d, want %d; log tail:\n%s", code, want, tailString(logTail, 2500))
			}
		case <-time.After(25 * time.Second):
			_ = cmd.Process.Kill()
			t.Fatal("helper did not exit in time")
		}
	}

	// Lifecycle 1: primary ready -> runtime file; restart signal -> exit 75, signal left, runtime removed.
	cmd := start()
	rt := waitRuntime(cmd)
	if rt.URL != fmt.Sprintf("http://127.0.0.1:%d%s", rt.Port, appPrefix) {
		t.Fatalf("runtime url = %q (port %d)", rt.URL, rt.Port)
	}
	if rt.WebEnabled || rt.WebListening {
		t.Fatalf("desktop web service must default to OFF: %+v", rt)
	}
	if st, body, herr := httpGetString(t, fmt.Sprintf("http://127.0.0.1:%d/api/v1/preferences", rt.Port)); herr != nil || st != http.StatusOK || !strings.Contains(body, `"desktop":true`) || !strings.Contains(body, `"webService":{"enabled":false,"listening":false`) {
		t.Fatalf("preferences from desktop primary: status=%d err=%v body=%s", st, herr, body)
	}
	restart := filepath.Join(dataDir, desktopRestartSignalName)
	if err := writeFileAtomic(restart, []byte(`{"reason":"test"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	waitExit(cmd, restartExitCode)
	if _, err := os.Stat(restart); err != nil {
		t.Fatalf("restart signal must be left for the desktop shell: %v", err)
	}
	if _, err := os.Stat(runtimePath); !os.IsNotExist(err) {
		t.Fatalf("desktop-runtime.json not removed on restart shutdown: %v", err)
	}

	// Lifecycle 2: a stale restart signal from the previous run is cleared at
	// startup (no restart loop); quit signal -> exit 0, runtime removed.
	cmd2 := start()
	waitRuntime(cmd2)
	if _, err := os.Stat(restart); !os.IsNotExist(err) {
		t.Fatalf("stale restart signal was not cleared at desktop startup: %v", err)
	}
	time.Sleep(700 * time.Millisecond) // longer than several 250ms watch ticks
	quit := filepath.Join(dataDir, desktopQuitSignalName)
	if err := writeFileAtomic(quit, []byte(`{"reason":"test"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	waitExit(cmd2, 0)
	if _, err := os.Stat(runtimePath); !os.IsNotExist(err) {
		t.Fatalf("desktop-runtime.json not removed on quit shutdown: %v", err)
	}
	_ = root
}

func tailString(b []byte, max int) string {
	s := string(b)
	if len(s) > max {
		s = s[len(s)-max:]
	}
	return s
}
