package main

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServerStaticUIAndSecurityHeaders(t *testing.T) {
	_, srv, _ := newTestServer(t, nil)
	c := newTestClient(t, srv)

	resp, _ := c.request(http.MethodGet, "/", nil, nil)
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/app/pengpai-yueqihe/" {
		t.Fatalf("root redirect wrong: status=%d location=%q", resp.StatusCode, resp.Header.Get("Location"))
	}
	resp, raw := c.request(http.MethodGet, "/app/pengpai-yueqihe/", nil, nil)
	html := string(raw)
	if resp.StatusCode != 200 || !strings.Contains(html, "澎湃备份") || !strings.Contains(html, "app.js") {
		t.Fatalf("fallback index wrong: status=%d len=%d", resp.StatusCode, len(raw))
	}
	for h, want := range map[string]string{"X-Content-Type-Options": "nosniff", "X-Frame-Options": "DENY", "Referrer-Policy": "no-referrer"} {
		if got := resp.Header.Get(h); got != want {
			t.Errorf("header %s=%q, want %q", h, got, want)
		}
	}
	csp := resp.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "script-src 'self'") || strings.Contains(csp, "unsafe-inline") || !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Errorf("embedded CSP not strict: %q", csp)
	}
	c.loadCSRF()
	if !strings.Contains(html, `<meta name="guicang-csrf" content="`+c.csrf+`">`) || !strings.Contains(html, `<meta name="guicang-csrf-token" content="`+c.csrf+`">`) {
		t.Errorf("CSRF meta tags not injected into fallback index")
	}

	// Assets + missing asset.
	for _, asset := range []string{"app.js", "app.css", "favicon.svg"} {
		resp, raw := c.request(http.MethodGet, "/app/pengpai-yueqihe/"+asset, nil, nil)
		if resp.StatusCode != 200 || len(raw) < 100 || resp.Header.Get("Content-Type") == "" {
			t.Errorf("asset %s: status=%d len=%d ctype=%q", asset, resp.StatusCode, len(raw), resp.Header.Get("Content-Type"))
		}
	}
	if resp, _ := c.request(http.MethodGet, "/app/pengpai-yueqihe/nope.js", nil, nil); resp.StatusCode != 404 {
		t.Errorf("missing asset status=%d, want 404", resp.StatusCode)
	}
	if resp, _ := c.request(http.MethodGet, "/app/pengpai-yueqihe/../go.mod", nil, nil); resp.StatusCode != 404 {
		t.Errorf("dotfile/traversal static status=%d, want 404", resp.StatusCode)
	}

	// Health endpoints: bare, prefixed, and app-prefixed API alias.
	for _, p := range []string{"/healthz", "/api/v1/health", "/app/pengpai-yueqihe/api/v1/health"} {
		status, m, h := c.json(http.MethodGet, p, nil)
		if status != 200 || m["status"] != "ok" || m["version"] != appVersion {
			t.Errorf("health %s: status=%d body=%v", p, status, m)
		}
		if ct := h.Get("Content-Type"); !strings.Contains(ct, "application/json") {
			t.Errorf("health %s content-type=%q", p, ct)
		}
		if cc := h.Get("Cache-Control"); cc != "no-store" {
			t.Errorf("health %s cache-control=%q", p, cc)
		}
	}

	// Host-header validation (DNS rebinding guard).
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/healthz", nil)
	req.Host = "evil.example"
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("evil host request: %v", err)
	}
	body, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if resp2.StatusCode != 403 || !strings.Contains(string(body), "invalid_host") {
		t.Errorf("evil Host: status=%d body=%s", resp2.StatusCode, truncateRunes(string(body), 120))
	}
	req, _ = http.NewRequest(http.MethodGet, srv.URL+"/healthz", nil)
	req.Host = "localhost:1234"
	resp3, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("localhost host request: %v", err)
	}
	resp3.Body.Close()
	if resp3.StatusCode != 200 {
		t.Errorf("localhost Host status=%d, want 200", resp3.StatusCode)
	}
	// DNS-rebinding style hostname that merely starts with 127.0.0.1 is rejected.
	req, _ = http.NewRequest(http.MethodGet, srv.URL+"/healthz", nil)
	req.Host = "127.0.0.1.evil.example"
	resp4, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("rebind host request: %v", err)
	}
	resp4.Body.Close()
	if resp4.StatusCode != 403 {
		t.Errorf("rebinding-style Host status=%d, want 403", resp4.StatusCode)
	}
}

func TestServerSSEInitialSnapshot(t *testing.T) {
	_, srv, _ := newTestServer(t, nil)
	resp, err := http.Get(srv.URL + "/api/v1/events")
	if err != nil {
		t.Fatalf("GET events: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("SSE status=%d ctype=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	rd := bufio.NewReader(resp.Body)
	var eventName, data string
	for i := 0; i < 30; i++ {
		line, err := rd.ReadString('\n')
		if err != nil {
			t.Fatalf("read SSE line %d: %v", i, err)
		}
		line = strings.TrimRight(line, "\r\n")
		if strings.HasPrefix(line, "event:") {
			eventName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		} else if strings.HasPrefix(line, "data:") {
			data = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		}
		if data != "" && line == "" {
			break
		}
	}
	if eventName != "session" || data == "" {
		t.Fatalf("no initial session frame: event=%q data=%q", eventName, data)
	}
	var snap map[string]any
	if err := json.Unmarshal([]byte(data), &snap); err != nil {
		t.Fatalf("SSE data not JSON: %v", err)
	}
	if snap["state"] != "idle" || snap["running"] != false {
		t.Errorf("initial SSE snapshot wrong: state=%v running=%v", snap["state"], snap["running"])
	}
	if ev, ok := snap["events"].([]any); !ok || len(ev) != 0 {
		t.Errorf("SSE events should be an empty array, got %#v", snap["events"])
	}
}

func TestServerStorageRecordsFilesAndDeleteFlow(t *testing.T) {
	_, srv, cfg := newTestServer(t, nil)
	c := newTestClient(t, srv)

	// CSRF: capture token, then write without it must fail.
	c.loadCSRF()
	token := c.csrf
	c.csrf = ""
	status, body, _ := c.json(http.MethodPost, "/api/v1/storage/select", map[string]any{"rel": "backups"})
	if status != 403 || body["code"] != "csrf_required" {
		t.Fatalf("write without CSRF: status=%d body=%v", status, body)
	}
	c.csrf = "wrong-token"
	status, body, _ = c.json(http.MethodPost, "/api/v1/storage/select", map[string]any{"rel": "backups"})
	if status != 403 || body["code"] != "csrf_failed" {
		t.Fatalf("write with wrong CSRF: status=%d body=%v", status, body)
	}
	c.csrf = token

	// Storage overview: auto-selected single candidate.
	status, sv, _ := c.json(http.MethodGet, "/api/v1/storage", nil)
	if status != 200 || sv["selected"] != "backups" || sv["selectedExists"] != true {
		t.Fatalf("storage overview wrong: status=%d selected=%v exists=%v", status, sv["selected"], sv["selectedExists"])
	}
	cands, _ := sv["candidates"].([]any)
	if len(cands) != 1 {
		t.Fatalf("candidates=%v", sv["candidates"])
	}
	capacity, _ := sv["capacity"].(map[string]any)
	if total, _ := capacity["totalBytes"].(float64); total <= 0 {
		t.Errorf("capacity totalBytes missing: %v", capacity)
	}

	// Select validation.
	status, _, _ = c.json(http.MethodPost, "/api/v1/storage/select", map[string]any{"rel": "../outside"})
	if status != 400 {
		t.Errorf("select traversal status=%d, want 400", status)
	}
	status, sv, _ = c.json(http.MethodPost, "/api/v1/storage/select", map[string]any{"rel": "新建 备份", "create": true})
	if status != 200 || sv["selected"] != "新建 备份" {
		t.Fatalf("create+select failed: status=%d body=%v", status, sv["error"])
	}
	if _, err := os.Stat(filepath.Join(cfg.ShareDir, "新建 备份", ".guicang-devices")); err != nil {
		t.Errorf("created layout missing: %v", err)
	}
	status, sv, _ = c.json(http.MethodPost, "/api/v1/storage/select", map[string]any{"rel": "backups"})
	if status != 200 || sv["selected"] != "backups" {
		t.Fatalf("re-select backups failed: status=%d", status)
	}

	// Devices + records.
	status, devs, _ := c.json(http.MethodGet, "/api/v1/devices", nil)
	if status != 200 {
		t.Fatalf("devices status=%d", status)
	}
	if list, _ := devs["devices"].([]any); len(list) != 2 {
		t.Errorf("devices=%d, want 2", len(list))
	}
	status, recs, _ := c.json(http.MethodGet, "/api/v1/records", nil)
	if status != 200 {
		t.Fatalf("records status=%d", status)
	}
	records, _ := recs["records"].([]any)
	if len(records) != 4 {
		t.Fatalf("records=%d, want 4", len(records))
	}
	byName := map[string]map[string]any{}
	for _, r := range records {
		rm := r.(map[string]any)
		byName[rm["name"].(string)] = rm
	}
	incomplete := byName["20261214_010203"]
	appRec := byName["20261215_120000"]
	if incomplete == nil || incomplete["complete"] != false || appRec == nil || appRec["kind"] != "app" {
		t.Fatalf("records missing/incorrect: %v", byName)
	}
	status, filtered, _ := c.json(http.MethodGet, "/api/v1/records?kind=app&status=complete", nil)
	if status != 200 || len(filtered["records"].([]any)) != 1 {
		t.Errorf("records filter wrong: status=%d body=%v", status, filtered["records"])
	}
	if status, _, _ := c.json(http.MethodGet, "/api/v1/records?kind=bogus", nil); status != 400 {
		t.Errorf("invalid records filter status=%d, want 400", status)
	}

	// Files: browse + download + traversal rejection.
	status, listing, _ := c.json(http.MethodGet, "/api/v1/files?path=.", nil)
	if status != 200 {
		t.Fatalf("files root status=%d", status)
	}
	entries, _ := listing["entries"].([]any)
	if len(entries) == 0 || entries[0].(map[string]any)["name"] != ".guicang-devices" {
		t.Errorf("root entries wrong: %v", listing["entries"])
	}
	recRel := ".guicang-devices/Mi 12S--a1b2c3d4e5f6/.AllBackup/20261213_223000"
	resp, raw := c.request(http.MethodGet, "/api/v1/files/download?path="+urlQueryEscape(recRel+"/notes.txt"), nil, nil)
	if resp.StatusCode != 200 || string(raw) != "hello smoke 你好" {
		t.Errorf("download notes.txt: status=%d body=%q", resp.StatusCode, truncateRunes(string(raw), 80))
	}
	if cd := resp.Header.Get("Content-Disposition"); !strings.Contains(cd, "attachment") || !strings.Contains(cd, "filename*=UTF-8''") {
		t.Errorf("download disposition=%q", cd)
	}
	resp, raw = c.request(http.MethodGet, "/api/v1/files/download?path="+urlQueryEscape(recRel+"/相册/照片 1.jpg"), nil, nil)
	if resp.StatusCode != 200 || string(raw) != "JPEGDATA" || !strings.Contains(resp.Header.Get("Content-Disposition"), "filename*=UTF-8''") {
		t.Errorf("download CJK file failed: status=%d len=%d cd=%q", resp.StatusCode, len(raw), resp.Header.Get("Content-Disposition"))
	}
	for _, bad := range []string{"../outside", "/etc/passwd", `C:\Windows\win.ini`, recRel + "/../../../../../Windows/win.ini", "a//b"} {
		status, body, _ := c.json(http.MethodGet, "/api/v1/files/download?path="+urlQueryEscape(bad), nil)
		if status != 400 {
			t.Errorf("download %q status=%d body=%v, want 400", bad, status, body["code"])
		}
	}
	status, body, _ = c.json(http.MethodGet, "/api/v1/files?path=../outside", nil)
	if status != 400 || body["code"] != "invalid_path" {
		t.Errorf("list traversal: status=%d body=%v", status, body)
	}

	// Trash -> restore.
	status, body, _ = c.json(http.MethodPost, "/api/v1/records/delete", map[string]any{"ids": []string{incomplete["id"].(string)}, "mode": "trash"})
	if status != 200 || body["ok"] != true || body["deleted"].(float64) != 1 {
		t.Fatalf("trash delete failed: status=%d body=%v", status, body)
	}
	status, trash, _ := c.json(http.MethodGet, "/api/v1/trash", nil)
	tre, _ := trash["entries"].([]any)
	if status != 200 || len(tre) != 1 {
		t.Fatalf("trash listing wrong: status=%d entries=%v", status, trash["entries"])
	}
	trashID := tre[0].(map[string]any)["id"].(string)
	status, body, _ = c.json(http.MethodPost, "/api/v1/trash/restore", map[string]any{"ids": []string{trashID}})
	if status != 200 || body["ok"] != true {
		t.Fatalf("trash restore failed: status=%d body=%v", status, body)
	}
	_, recs, _ = c.json(http.MethodGet, "/api/v1/records", nil)
	if len(recs["records"].([]any)) != 4 {
		t.Errorf("records after restore=%d, want 4", len(recs["records"].([]any)))
	}

	// Permanent delete: explicit confirm is required, and is enforced server-side.
	appID := appRec["id"].(string)
	status, body, _ = c.json(http.MethodPost, "/api/v1/records/delete", map[string]any{"ids": []string{appID}, "mode": "permanent"})
	if status != 400 || body["code"] != "confirm_required" {
		t.Fatalf("permanent delete without confirm: status=%d body=%v", status, body)
	}
	appPath := filepath.Join(cfg.ShareDir, "backups", filepath.FromSlash(appRec["relPath"].(string)))
	if _, err := os.Stat(appPath); err != nil {
		t.Fatalf("record vanished after refused permanent delete: %v", err)
	}
	status, body, _ = c.json(http.MethodPost, "/api/v1/records/delete", map[string]any{"ids": []string{appID}, "mode": "permanent", "confirm": "PERMANENT"})
	if status != 200 || body["ok"] != true {
		t.Fatalf("permanent delete failed: status=%d body=%v", status, body)
	}
	if _, err := os.Lstat(appPath); !os.IsNotExist(err) {
		t.Errorf("permanently deleted record still exists (err=%v)", err)
	}
	// Tampered record id must fail item-level and leave outside files intact.
	tampered := base64.RawURLEncoding.EncodeToString([]byte(".guicang-devices/../../outside secret"))
	status, body, _ = c.json(http.MethodPost, "/api/v1/records/delete", map[string]any{"ids": []string{tampered}, "mode": "permanent", "confirm": "PERMANENT"})
	if status != 200 || body["ok"] != false {
		t.Errorf("tampered delete: status=%d body=%v", status, body)
	}
	if status, body, _ := c.json(http.MethodPost, "/api/v1/trash/purge", map[string]any{"ids": []string{"x"}}); status != 400 || body["code"] != "confirm_required" {
		t.Errorf("trash purge without confirm: status=%d body=%v", status, body)
	}
	if status, _, _ := c.json(http.MethodPost, "/api/v1/records/delete", map[string]any{"ids": []string{appID}, "mode": "explode"}); status != 400 {
		t.Errorf("invalid delete mode status=%d, want 400", status)
	}

	// Logs tail: backend lines are served, protocol tail is an array (empty).
	status, logs, _ := c.json(http.MethodGet, "/api/v1/logs?source=backend&lines=30", nil)
	if status != 200 || len(logs["lines"].([]any)) == 0 {
		t.Errorf("backend logs tail wrong: status=%d count=%v", status, logs["count"])
	}
	status, plogs, _ := c.json(http.MethodGet, "/api/v1/logs?source=protocol&lines=30", nil)
	if status != 200 {
		t.Errorf("protocol logs status=%d", status)
	}
	if arr, ok := plogs["lines"].([]any); !ok || len(arr) != 0 {
		t.Errorf("protocol logs should be an empty array, got %#v", plogs["lines"])
	}
	if status, _, _ := c.json(http.MethodGet, "/api/v1/logs?source=bogus", nil); status != 400 {
		t.Errorf("invalid logs source status=%d, want 400", status)
	}
}

func TestServerSessionWithoutProtocol(t *testing.T) {
	_, srv, _ := newTestServer(t, nil)
	c := newTestClient(t, srv)

	_, raw := c.request(http.MethodGet, "/api/v1/session", nil, nil)
	text := string(raw)
	if !strings.Contains(text, `"events":[]`) || !strings.Contains(text, `"stderrTail":[]`) {
		t.Errorf("idle session must expose empty arrays, got: %s", truncateRunes(text, 600))
	}
	status, snap, _ := c.json(http.MethodGet, "/api/v1/session", nil)
	if status != 200 || snap["state"] != "idle" || snap["running"] != false {
		t.Fatalf("idle session wrong: status=%d state=%v", status, snap["state"])
	}
	proto := snap["protocol"].(map[string]any)
	if proto["available"] != false {
		t.Errorf("protocol should be reported unavailable in unit-test env: %v", proto)
	}

	c.loadCSRF()
	status, body, _ := c.json(http.MethodPost, "/api/v1/session/start", map[string]any{})
	if status != 503 || body["code"] != "protocol_unavailable" {
		t.Fatalf("start without protocol: status=%d body=%v", status, body["error"])
	}
	if msg, _ := body["message"].(string); !strings.Contains(msg, "ui_bridge.py") && !strings.Contains(msg, "Python") {
		t.Errorf("unavailable message not actionable: %q", msg)
	}
	// Stop is idempotent when nothing is running.
	status, snap, _ = c.json(http.MethodPost, "/api/v1/session/stop", map[string]any{})
	if status != 200 || snap["state"] != "idle" || snap["running"] != false {
		t.Errorf("stop while idle wrong: status=%d state=%v", status, snap["state"])
	}
	// Unknown API and wrong method produce JSON errors.
	status, body, _ = c.json(http.MethodGet, "/api/v1/does-not-exist", nil)
	if status != 404 || body["code"] != "not_found" {
		t.Errorf("unknown API: status=%d body=%v", status, body)
	}
	status, body, _ = c.json(http.MethodGet, "/api/v1/session/start", nil)
	if status != 405 || body["code"] != "method_not_allowed" {
		t.Errorf("wrong method: status=%d body=%v", status, body)
	}
}

func TestServerAccessTokenMode(t *testing.T) {
	const token = "unit-test-access-token"
	_, srv, _ := newTestServer(t, func(c *Config) { c.AccessToken = token })
	c := newTestClient(t, srv)

	// Health and static UI are reachable without a token so the page can prompt.
	if status, _, _ := c.json(http.MethodGet, "/healthz", nil); status != 200 {
		t.Errorf("health with token mode: status=%d", status)
	}
	if resp, _ := c.request(http.MethodGet, "/app/pengpai-yueqihe/", nil, nil); resp.StatusCode != 200 {
		t.Errorf("static index with token mode: status=%d", resp.StatusCode)
	}
	status, body, _ := c.json(http.MethodGet, "/api/v1/session", nil)
	if status != 401 || body["code"] != "unauthorized" {
		t.Fatalf("API without token: status=%d body=%v", status, body)
	}
	c.token = "wrong-token"
	if status, _, _ := c.json(http.MethodGet, "/api/v1/session", nil); status != 401 {
		t.Errorf("API with wrong token: status=%d, want 401", status)
	}
	c.token = token
	if status, _, _ := c.json(http.MethodGet, "/api/v1/session", nil); status != 200 {
		t.Errorf("API with bearer token: status=%d, want 200", status)
	}
	// X-Guicang-Token header works too.
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/session", nil)
	req.Header.Set("X-Guicang-Token", token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("token header request: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("X-Guicang-Token status=%d, want 200", resp.StatusCode)
	}
	// Authenticated write still requires CSRF + request header.
	c.loadCSRF()
	status, body, _ = c.json(http.MethodPost, "/api/v1/session/start", map[string]any{})
	if status != 503 || body["code"] != "protocol_unavailable" {
		t.Errorf("authenticated write should reach handler: status=%d body=%v", status, body)
	}
}

func TestServerOriginCheck(t *testing.T) {
	_, srv, _ := newTestServer(t, nil)
	c := newTestClient(t, srv)
	c.loadCSRF()
	// Cross-origin writes are rejected even with a valid CSRF token.
	status, body, _ := c.json(http.MethodPost, "/api/v1/session/start", map[string]any{})
	if status == 403 {
		t.Fatalf("same-origin request should not be rejected: %v", body)
	}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/session/start", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Guicang-Request", "1")
	req.Header.Set("X-Guicang-CSRF", c.csrf)
	req.Header.Set("Origin", "http://evil.example")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("cross-origin request: %v", err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 403 || !strings.Contains(string(raw), "cross_origin") {
		t.Errorf("cross-origin write: status=%d body=%s", resp.StatusCode, truncateRunes(string(raw), 120))
	}
}

// urlQueryEscape is a tiny helper so tests don't need net/url for every call.
func urlQueryEscape(s string) string {
	r := strings.NewReplacer("%", "%25", " ", "%20", "+", "%2B", "#", "%23", "&", "%26", "?", "%3F", "=", "%3D")
	return r.Replace(s)
}
