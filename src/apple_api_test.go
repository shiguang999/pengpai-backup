package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// appleNewAPIServer builds the standard httptest server from testutil_test.go,
// injects an AppleManager with deterministic tool discovery, optionally selects
// the fixture backup root and attaches an Automation service so Apple tasks are
// persisted and visible through /api/v1/tasks.
func appleNewAPIServer(t *testing.T, withTools bool, fake *appleFakeRunner) (app *App, srv *httptest.Server, client *testClient, mgr *AppleManager, appleRoot string) {
	t.Helper()
	app, srv, cfg := newTestServer(t, nil)
	toolsDir := t.TempDir()
	if withTools {
		appleWriteFakeTools(t, toolsDir)
	}
	t.Setenv("PENGPAI_APPLE_TOOLS_DIR", toolsDir)
	t.Setenv("PENGPAI_APPLE_BIN_DIR", "")
	t.Setenv("PENGPAI_APPLE_IDEVICE_ID", "")
	t.Setenv("PENGPAI_APPLE_IDEVICEINFO", "")
	t.Setenv("PENGPAI_APPLE_IDEVICEBACKUP2", "")
	mgr = app.appleManager()
	empty := t.TempDir()
	mgr.exeDir = empty
	mgr.cwd = empty
	mgr.lookPath = func(string) (string, error) { return "", errAppleTestNotFound }
	mgr.listTimeout = 600 * time.Millisecond
	mgr.infoTimeout = 300 * time.Millisecond
	if fake != nil {
		mgr.runner = fake
	}
	auto, err := NewAutomation(app.storage, cfg.DataDir, app.log)
	if err != nil {
		t.Fatalf("NewAutomation: %v", err)
	}
	app.automation = auto
	mgr.AttachAutomation(auto)
	if _, err := app.storage.Select("backups", false); err != nil {
		t.Fatalf("select fixture backup root: %v", err)
	}
	root, err := app.storage.SelectedRoot()
	if err != nil {
		t.Fatalf("SelectedRoot: %v", err)
	}
	client = newTestClient(t, srv)
	return app, srv, client, mgr, filepath.Join(root, appleDirName)
}

func appleJSONMap(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("expected JSON object, got %T (%v)", v, v)
	}
	return m
}

func appleJSONArray(t *testing.T, v any) []any {
	t.Helper()
	a, ok := v.([]any)
	if !ok {
		t.Fatalf("expected JSON array, got %T (%v)", v, v)
	}
	return a
}

func appleAPITaskByID(t *testing.T, m map[string]any, id string) map[string]any {
	t.Helper()
	for _, raw := range appleJSONArray(t, m["tasks"]) {
		tk := appleJSONMap(t, raw)
		if tk["id"] == id {
			return tk
		}
	}
	return nil
}

func TestXiaomiPlatformReadiness(t *testing.T) {
	cases := []struct {
		protocol, smb bool
		status        string
		want          string
	}{
		{true, true, "ready", "工具已就绪"},
		{false, true, "not_ready", "Python 协议运行时不可用"},
		{true, false, "not_ready", "SMB 助手缺失"},
		{false, false, "not_ready", "SMB 助手缺失"},
	}
	for _, tc := range cases {
		status, summary, _ := xiaomiPlatformStatus(tc.protocol, tc.smb)
		if status != tc.status || !strings.Contains(summary, tc.want) {
			t.Errorf("xiaomiPlatformStatus(%v,%v)=(%q,%q), want status=%q containing %q", tc.protocol, tc.smb, status, summary, tc.status, tc.want)
		}
	}
}

func TestApplePlatformsAPI(t *testing.T) {
	platforms := func(t *testing.T, client *testClient) []map[string]any {
		t.Helper()
		status, m, hdr := client.json(http.MethodGet, "/api/v1/platforms", nil)
		if status != http.StatusOK {
			t.Fatalf("GET platforms status=%d body=%v", status, m)
		}
		if ct := hdr.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Fatalf("Content-Type = %q", ct)
		}
		arr := appleJSONArray(t, m["platforms"])
		if len(arr) != 3 {
			t.Fatalf("platforms len=%d, want 3", len(arr))
		}
		out := make([]map[string]any, 0, 3)
		for _, v := range arr {
			out = append(out, appleJSONMap(t, v))
		}
		return out
	}
	checkStatic := func(t *testing.T, ps []map[string]any) (apple map[string]any) {
		t.Helper()
		xiaomi, apple, harmony := ps[0], ps[1], ps[2]
		if xiaomi["id"] != "xiaomi" || xiaomi["name"] != "小米" || xiaomi["status"] != "not_ready" {
			t.Errorf("xiaomi = %v", xiaomi)
		}
		if !strings.Contains(fmt.Sprint(xiaomi["summary"]), "未就绪") {
			t.Errorf("xiaomi summary = %v", xiaomi["summary"])
		}
		xc := appleJSONMap(t, xiaomi["capabilities"])
		if xc["backup"] != true || xc["restore"] != true {
			t.Errorf("xiaomi capabilities = %v", xc)
		}

		if apple["id"] != "apple" || apple["name"] != "Apple iPhone / iPad" {
			t.Errorf("apple identity = %v", apple)
		}
		ac := appleJSONMap(t, apple["capabilities"])
		wantCaps := map[string]any{"backup": true, "multipleDevices": true, "restore": false, "contentBrowse": false, "encryptedBackup": false}
		for k, want := range wantCaps {
			if ac[k] != want {
				t.Errorf("apple capabilities[%s] = %v, want %v", k, ac[k], want)
			}
		}

		if harmony["id"] != "harmony" || harmony["name"] != "鸿蒙" || harmony["status"] != "evaluation" {
			t.Errorf("harmony = %v", harmony)
		}
		if harmony["summary"] != "规划：先照片/文件导入；系统全量备份需评估" {
			t.Errorf("harmony summary = %v", harmony["summary"])
		}
		hc := appleJSONMap(t, harmony["capabilities"])
		for _, k := range []string{"backup", "fileImport", "fullBackup"} {
			if hc[k] != false {
				t.Errorf("harmony capabilities[%s] = %v, want false", k, hc[k])
			}
		}
		return apple
	}

	t.Run("tools missing", func(t *testing.T) {
		_, _, client, _, _ := appleNewAPIServer(t, false, nil)
		apple := checkStatic(t, platforms(t, client))
		if apple["status"] != "tools_missing" {
			t.Errorf("apple status = %v", apple["status"])
		}
		if s, _ := apple["summary"].(string); !strings.Contains(s, "未找到 Apple 备份工具") && !strings.Contains(s, "暂不可备份") {
			t.Errorf("apple summary = %q", s)
		}
		if d, _ := apple["detail"].(string); !strings.Contains(d, "libimobiledevice") {
			t.Errorf("apple detail = %q", d)
		}
	})

	t.Run("ready", func(t *testing.T) {
		fake := appleFakeWithBackup(nil, nil, nil)
		_, _, client, _, _ := appleNewAPIServer(t, true, fake)
		apple := checkStatic(t, platforms(t, client))
		if apple["status"] != "ready" {
			t.Errorf("apple status = %v", apple["status"])
		}
		if s, _ := apple["summary"].(string); !strings.Contains(s, "就绪") {
			t.Errorf("apple summary = %q", s)
		}
	})

	t.Run("driver missing", func(t *testing.T) {
		fake := &appleFakeRunner{run: func(ctx context.Context, name string, args []string, onLine func(string)) (int, error) {
			if name == "idevice_id" {
				onLine("ERROR: Unable to retrieve device list!")
				return -1, errors.New("exit status -1")
			}
			return 1, errors.New("unexpected")
		}}
		_, _, client, _, _ := appleNewAPIServer(t, true, fake)
		apple := checkStatic(t, platforms(t, client))
		if apple["status"] != "driver_missing" {
			t.Errorf("apple status = %v", apple["status"])
		}
		if s, _ := apple["summary"].(string); !strings.Contains(s, "设备服务") {
			t.Errorf("apple summary = %q", s)
		}
		if d, _ := apple["detail"].(string); !strings.Contains(d, "Apple Mobile Device Service") {
			t.Errorf("apple detail = %q", d)
		}
	})

	t.Run("method not allowed", func(t *testing.T) {
		_, _, client, _, _ := appleNewAPIServer(t, false, nil)
		resp, raw := client.request(http.MethodPost, "/api/v1/platforms", map[string]any{}, nil)
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET" {
			t.Errorf("POST platforms = %d Allow=%q body=%s", resp.StatusCode, resp.Header.Get("Allow"), raw)
		}
	})
}

func TestAppleStatusAPI(t *testing.T) {
	t.Run("ready with connected and offline devices", func(t *testing.T) {
		fake := appleFakeWithBackup([]string{appleTestUDID1}, map[string]string{appleTestUDID1: "小明的 iPhone"}, nil)
		_, _, client, _, appleRoot := appleNewAPIServer(t, true, fake)
		// Offline device from an existing standard backup directory.
		appleWriteStandardBackup(t, appleRoot, appleTestUDID2, "乙的 iPad", "finished", false)

		status, m, hdr := client.json(http.MethodGet, "/api/v1/apple/status", nil)
		if status != http.StatusOK {
			t.Fatalf("status=%d body=%v", status, m)
		}
		if ct := hdr.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") || hdr.Get("Cache-Control") != "no-store" {
			t.Errorf("headers: Content-Type=%q Cache-Control=%q", ct, hdr.Get("Cache-Control"))
		}
		if m["available"] != true || m["status"] != "ready" || m["toolsFound"] != true || m["toolsMissing"] != false {
			t.Errorf("status flags = %v", m)
		}
		if m["backupRoot"] != appleRoot {
			t.Errorf("backupRoot = %v, want %q", m["backupRoot"], appleRoot)
		}
		if m["driverError"] != nil {
			t.Errorf("driverError should be absent for ready status: %v", m["driverError"])
		}
		if m["installDocs"] == "" || m["message"] == "" {
			t.Errorf("installDocs/message missing: %v", m)
		}
		tools := appleJSONMap(t, m["tools"])
		if tools["found"] != true || tools["dir"] == "" {
			t.Errorf("tools = %v", tools)
		}
		if missing := appleJSONArray(t, tools["missing"]); len(missing) != 0 {
			t.Errorf("tools.missing = %v, want []", missing)
		}
		if tools["ideviceId"] == "" || tools["ideviceInfo"] == "" || tools["ideviceBackup2"] == "" {
			t.Errorf("tool paths missing: %v", tools)
		}

		connected := appleJSONArray(t, m["connected"])
		if len(connected) != 1 {
			t.Fatalf("connected len=%d, want 1", len(connected))
		}
		c := appleJSONMap(t, connected[0])
		if c["udid"] != appleTestUDID1 || c["name"] != "小明的 iPhone" || c["productType"] != "iPhone15,2" ||
			c["productVersion"] != "17.5" || c["connection"] != "usb" || c["connected"] != true {
			t.Errorf("connected[0] = %v", c)
		}

		devices := appleJSONArray(t, m["devices"])
		if len(devices) != 2 {
			t.Fatalf("devices len=%d, want 2: %v", len(devices), devices)
		}
		dA, dB := appleJSONMap(t, devices[0]), appleJSONMap(t, devices[1])
		if dA["udid"] != appleTestUDID1 || dA["connected"] != true || dA["connection"] != "usb" ||
			dA["backupCount"] != float64(0) || dA["totalBytes"] != float64(0) || dA["lastBackupAt"] != float64(0) ||
			len(appleJSONArray(t, dA["backups"])) != 0 {
			t.Errorf("connected device without backups = %v", dA)
		}
		if dB["udid"] != appleTestUDID2 || dB["connected"] != false || dB["name"] != "乙的 iPad" ||
			dB["productType"] != "iPhone15,2" || dB["productVersion"] != "17.5" || dB["backupCount"] != float64(1) {
			t.Errorf("offline device = %v", dB)
		}
		if dB["totalBytes"].(float64) <= 0 || dB["lastBackupAt"].(float64) <= 0 {
			t.Errorf("offline totals = %v", dB)
		}
		dBackups := appleJSONArray(t, dB["backups"])
		if len(dBackups) != 1 {
			t.Fatalf("offline device backups = %v", dBackups)
		}

		backups := appleJSONArray(t, m["backups"])
		if len(backups) != 1 {
			t.Fatalf("backups len=%d, want 1", len(backups))
		}
		b := appleJSONMap(t, backups[0])
		if b["id"] != "apple-"+appleTestUDID2 || b["udid"] != appleTestUDID2 || b["deviceName"] != "乙的 iPad" ||
			b["productType"] != "iPhone15,2" || b["productVersion"] != "17.5" || b["kind"] != "ios-backup" ||
			b["complete"] != true || b["encrypted"] != false || b["files"] != float64(6) || b["bytes"].(float64) <= 0 ||
			b["createdAt"] != float64(1760000000) || b["lastBackupDate"] != "2026-12-25T10:00:00Z" {
			t.Errorf("backup = %v", b)
		}
		for _, forbidden := range []string{"path", "dir", "absPath"} {
			if _, ok := b[forbidden]; ok {
				t.Errorf("backup entry exposes %q: %v", forbidden, b)
			}
		}
		if !reflect.DeepEqual(appleJSONArray(t, dB["backups"])[0], b) {
			t.Errorf("device.backups[0] differs from top-level backup entry")
		}

		// backupRoot is intentionally absolute (spec), but the listing entries
		// themselves must not carry a filesystem path.
		raw, _ := json.Marshal(map[string]any{"backups": m["backups"], "devices": m["devices"], "connected": m["connected"]})
		if strings.Contains(string(raw), appleRoot) || strings.Contains(string(raw), jsonQuote(appleRoot)) {
			t.Errorf("backup/device entries leak the absolute backup root: %s", raw)
		}

		// /apple/backups and /apple/devices are aliases of the same view.
		status2, m2, _ := client.json(http.MethodGet, "/api/v1/apple/backups", nil)
		if status2 != http.StatusOK || !reflect.DeepEqual(m, m2) {
			t.Errorf("/apple/backups is not the same view: status=%d equal=%v", status2, reflect.DeepEqual(m, m2))
		}
		status3, m3, _ := client.json(http.MethodGet, "/api/v1/apple/devices", nil)
		if status3 != http.StatusOK || !reflect.DeepEqual(m, m3) {
			t.Errorf("/apple/devices is not the same view: status=%d", status3)
		}
	})

	t.Run("tools missing shape", func(t *testing.T) {
		_, _, client, _, appleRoot := appleNewAPIServer(t, false, nil)
		status, m, _ := client.json(http.MethodGet, "/api/v1/apple/status", nil)
		if status != http.StatusOK {
			t.Fatalf("status=%d body=%v", status, m)
		}
		if m["available"] != false || m["status"] != "tools_missing" || m["toolsFound"] != false || m["toolsMissing"] != true {
			t.Errorf("flags = %v", m)
		}
		if s, _ := m["installHint"].(string); !strings.Contains(s, "libimobiledevice") {
			t.Errorf("installHint = %q", s)
		}
		if m["installDocs"] != appleInstallDocsURL {
			t.Errorf("installDocs = %v", m["installDocs"])
		}
		tools := appleJSONMap(t, m["tools"])
		if tools["found"] != false {
			t.Errorf("tools.found = %v", tools["found"])
		}
		missing := appleJSONArray(t, tools["missing"])
		if len(missing) != 3 || missing[0] != "idevice_id" || missing[1] != "ideviceinfo" || missing[2] != "idevicebackup2" {
			t.Errorf("tools.missing = %v", missing)
		}
		if m["backupRoot"] != appleRoot {
			t.Errorf("backupRoot = %v, want %q", m["backupRoot"], appleRoot)
		}
		// GET must never create the apple directory.
		if _, err := os.Stat(appleRoot); !os.IsNotExist(err) {
			t.Errorf("status GET created %s (err=%v)", appleRoot, err)
		}
		for _, key := range []string{"connected", "devices", "backups"} {
			if arr, ok := m[key].([]any); !ok || len(arr) != 0 {
				t.Errorf("%s = %v, want []", key, m[key])
			}
		}
	})

	t.Run("driver missing shape", func(t *testing.T) {
		fake := &appleFakeRunner{run: func(ctx context.Context, name string, args []string, onLine func(string)) (int, error) {
			if name == "idevice_id" {
				onLine("ERROR: Unable to retrieve device list!")
				return -1, errors.New("exit status -1")
			}
			return 1, errors.New("unexpected")
		}}
		_, _, client, _, _ := appleNewAPIServer(t, true, fake)
		status, m, _ := client.json(http.MethodGet, "/api/v1/apple/status", nil)
		if status != http.StatusOK {
			t.Fatalf("status=%d body=%v", status, m)
		}
		if m["available"] != false || m["status"] != "driver_missing" || m["toolsFound"] != true || m["toolsMissing"] != false {
			t.Errorf("flags = %v", m)
		}
		if s, _ := m["driverError"].(string); !strings.Contains(s, "Unable to retrieve device list") {
			t.Errorf("driverError = %q", s)
		}
		if s, _ := m["installHint"].(string); !strings.Contains(s, "Apple Mobile Device Service") {
			t.Errorf("installHint = %q", s)
		}
		tools := appleJSONMap(t, m["tools"])
		if tools["found"] != true || len(appleJSONArray(t, tools["missing"])) != 0 {
			t.Errorf("tools = %v", tools)
		}
	})

	t.Run("unknown apple path", func(t *testing.T) {
		_, _, client, _, _ := appleNewAPIServer(t, false, nil)
		for _, path := range []string{"/api/v1/apple/nope", "/api/v1/apple", "/api/v1/apple/devices/" + appleTestUDID1} {
			status, m, _ := client.json(http.MethodGet, path, nil)
			if status != http.StatusNotFound || m["code"] != "not_found" {
				t.Errorf("GET %s = %d %v", path, status, m)
			}
		}
	})
}

func TestAppleBackupAPI(t *testing.T) {
	names := map[string]string{
		appleTestUDID1: "小明的 iPhone",
		appleTestUDID2: "乙的 iPhone",
		appleTestUDID3: "丙的 iPhone",
	}
	started := make(chan string, 8)
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseAll := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseAll()

	// UDID3 is not connected: it is used for the apple_device_not_found case.
	fake := appleFakeWithBackup([]string{appleTestUDID1, appleTestUDID2}, names,
		func(ctx context.Context, udid string, full bool, root string, onLine func(string)) (int, error) {
			onLine("Receiving files")
			onLine("[====      ]  50%\r")
			started <- udid
			select {
			case <-release:
			case <-ctx.Done():
				return -1, ctx.Err()
			}
			if _, err := appleWriteStandardBackupFiles(root, udid, names[udid], "finished", false); err != nil {
				return 1, err
			}
			onLine("[==========] 100%\r")
			onLine("Backup completed")
			return 0, nil
		})
	_, _, client, mgr, appleRoot := appleNewAPIServer(t, true, fake)
	path := "/api/v1/apple/devices/" + appleTestUDID1 + "/backup"
	waitJob := func(udid string) {
		t.Helper()
		select {
		case got := <-started:
			if got != udid {
				t.Fatalf("started %s, want %s", got, udid)
			}
		case <-time.After(4 * time.Second):
			t.Fatalf("backup for %s did not start", udid)
		}
	}
	waitIdle := func() {
		t.Helper()
		appleWait(t, 5*time.Second, "backup jobs to finish", func() bool {
			mgr.mu.Lock()
			defer mgr.mu.Unlock()
			return len(mgr.jobs) == 0
		})
	}

	// --- CSRF / origin checks (existing checkWrite semantics) ---
	status, m, _ := client.json(http.MethodPost, path, map[string]any{"full": false})
	if status != http.StatusForbidden || m["code"] != "csrf_required" {
		t.Fatalf("POST without CSRF = %d %v, want 403 csrf_required", status, m)
	}
	client.loadCSRF()
	resp, raw := client.request(http.MethodPost, path, map[string]any{}, map[string]string{"X-Guicang-CSRF": "wrong"})
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(raw), "csrf_failed") {
		t.Fatalf("POST with wrong CSRF = %d %s", resp.StatusCode, raw)
	}
	resp, raw = client.request(http.MethodPost, path, nil, map[string]string{"X-Guicang-Request": ""})
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(raw), "csrf_required") {
		t.Fatalf("POST with missing request header = %d %s", resp.StatusCode, raw)
	}
	resp, raw = client.request(http.MethodPost, path, nil, map[string]string{"Origin": "http://evil.example"})
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(raw), "cross_origin") {
		t.Fatalf("cross-origin POST = %d %s", resp.StatusCode, raw)
	}
	resp, raw = client.request(http.MethodPost, path, nil, map[string]string{"Sec-Fetch-Site": "cross-site"})
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(raw), "cross_origin") {
		t.Fatalf("cross-site POST = %d %s", resp.StatusCode, raw)
	}

	// --- input validation / not found / method ---
	status, m, _ = client.json(http.MethodPost, "/api/v1/apple/devices/abc/backup", nil)
	if status != http.StatusBadRequest || m["code"] != "invalid_udid" {
		t.Errorf("invalid UDID POST = %d %v", status, m)
	}
	status, m, _ = client.json(http.MethodPost, "/api/v1/apple/devices/..%2F..%2Fetc/backup", nil)
	if status != http.StatusNotFound {
		t.Errorf("path-traversal style UDID POST = %d %v, want 404", status, m)
	}
	status, m, _ = client.json(http.MethodPost, "/api/v1/apple/devices/"+appleTestUDID3+"/backup", nil)
	if status != http.StatusNotFound || m["code"] != "apple_device_not_found" {
		t.Errorf("unknown UDID POST = %d %v", status, m)
	}
	resp, raw = client.request(http.MethodGet, path, nil, nil)
	if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "POST" {
		t.Errorf("GET backup path = %d Allow=%q", resp.StatusCode, resp.Header.Get("Allow"))
	}
	status, m, _ = client.json(http.MethodPost, path, map[string]any{"full": "yes"})
	if status != http.StatusBadRequest || m["code"] != "bad_json" {
		t.Errorf("malformed body = %d %v", status, m)
	}

	// --- start incremental (default body omitted) ---
	status, m, _ = client.json(http.MethodPost, path, nil)
	if status != http.StatusAccepted {
		t.Fatalf("POST backup = %d %v, want 202", status, m)
	}
	if m["ok"] != true || m["full"] != false || m["mode"] != "incremental" {
		t.Errorf("start response = %v", m)
	}
	task := appleJSONMap(t, m["task"])
	if task["id"] != "apple-backup-"+appleTestUDID1 || task["kind"] != "backup" || task["state"] != "running" ||
		task["source"] != "apple" || task["title"] != "小明的 iPhone 的 Apple 备份" ||
		task["deviceId"] != appleTestUDID1 || task["recordId"] != "apple-"+appleTestUDID1 {
		t.Errorf("task = %v", task)
	}
	waitJob(appleTestUDID1)

	// Same UDID while active -> 409.
	status, m, _ = client.json(http.MethodPost, path, nil)
	if status != http.StatusConflict || m["code"] != "apple_backup_active" {
		t.Errorf("duplicate POST = %d %v, want 409 apple_backup_active", status, m)
	}

	// Task visible through the generic tasks API while running.
	status, m, _ = client.json(http.MethodGet, "/api/v1/tasks", nil)
	if status != http.StatusOK {
		t.Fatalf("GET tasks = %d", status)
	}
	if tk := appleAPITaskByID(t, m, "apple-backup-"+appleTestUDID1); tk == nil || tk["state"] != "running" || tk["source"] != "apple" {
		t.Errorf("running task not in /tasks: %v", tk)
	}

	// --- release: job completes, task and listing reflect it ---
	releaseAll()
	waitIdle()
	status, m, _ = client.json(http.MethodGet, "/api/v1/tasks", nil)
	tk := appleAPITaskByID(t, m, "apple-backup-"+appleTestUDID1)
	if tk == nil {
		t.Fatal("completed Apple task missing from /tasks")
	}
	if tk["state"] != "completed" || tk["percent"] != float64(100) || tk["bytes"].(float64) <= 0 ||
		tk["totalBytes"] != tk["bytes"] || tk["source"] != "apple" || tk["deviceId"] != appleTestUDID1 ||
		tk["kind"] != "backup" {
		t.Errorf("completed task = %v", tk)
	}
	if _, hasErr := tk["error"]; hasErr {
		t.Errorf("completed task should not carry an error: %v", tk["error"])
	}
	if s, _ := tk["summary"].(string); !strings.Contains(s, "增量备份完成") {
		t.Errorf("summary = %q", s)
	}

	status, m, _ = client.json(http.MethodGet, "/api/v1/apple/status", nil)
	if status != http.StatusOK {
		t.Fatalf("GET status = %d", status)
	}
	backups := appleJSONArray(t, m["backups"])
	if len(backups) != 1 {
		t.Fatalf("backups after completion = %v", backups)
	}
	b := appleJSONMap(t, backups[0])
	if b["id"] != "apple-"+appleTestUDID1 || b["udid"] != appleTestUDID1 || b["complete"] != true ||
		b["encrypted"] != false || b["kind"] != "ios-backup" || b["files"] != float64(6) || b["bytes"].(float64) <= 0 {
		t.Errorf("backup after completion = %v", b)
	}
	if got, want := fake.recordedArgs(appleTestUDID1), []string{"-u", appleTestUDID1, "backup", appleRoot}; !reflect.DeepEqual(got, want) {
		t.Errorf("incremental args = %#v, want %#v", got, want)
	}

	// --- explicit full backup for another UDID ---
	path2 := "/api/v1/apple/devices/" + appleTestUDID2 + "/backup"
	status, m, _ = client.json(http.MethodPost, path2, map[string]any{"full": true})
	if status != http.StatusAccepted {
		t.Fatalf("POST full backup = %d %v, want 202", status, m)
	}
	if m["ok"] != true || m["full"] != true || m["mode"] != "full" {
		t.Errorf("full start response = %v", m)
	}
	if tk2, _ := m["task"].(map[string]any); tk2["title"] != "乙的 iPhone 的 Apple 备份" || tk2["state"] != "running" {
		t.Errorf("full task = %v", m["task"])
	}
	waitJob(appleTestUDID2)
	waitIdle()
	if got, want := fake.recordedArgs(appleTestUDID2), []string{"-u", appleTestUDID2, "backup", "--full", appleRoot}; !reflect.DeepEqual(got, want) {
		t.Errorf("full args = %#v, want %#v", got, want)
	}
	status, m, _ = client.json(http.MethodGet, "/api/v1/tasks", nil)
	tk2 := appleAPITaskByID(t, m, "apple-backup-"+appleTestUDID2)
	if tk2 == nil || tk2["state"] != "completed" || !strings.Contains(tk2["summary"].(string), "完整备份完成") {
		t.Errorf("full task after completion = %v", tk2)
	}
}

func TestAppleBackupAPIErrors(t *testing.T) {
	t.Run("tools missing", func(t *testing.T) {
		_, _, client, _, _ := appleNewAPIServer(t, false, nil)
		client.loadCSRF()
		status, m, _ := client.json(http.MethodPost, "/api/v1/apple/devices/"+appleTestUDID1+"/backup", nil)
		if status != http.StatusConflict || m["code"] != "apple_tools_missing" {
			t.Fatalf("POST tools missing = %d %v, want 409 apple_tools_missing", status, m)
		}
		if s, _ := m["installHint"].(string); !strings.Contains(s, "libimobiledevice") {
			t.Errorf("installHint = %q", s)
		}
		if m["installDocs"] != appleInstallDocsURL {
			t.Errorf("installDocs = %v", m["installDocs"])
		}
		tools := appleJSONMap(t, m["tools"])
		if tools["found"] != false || len(appleJSONArray(t, tools["missing"])) != 3 {
			t.Errorf("tools = %v", tools)
		}
		if e, _ := m["error"].(map[string]any); e["code"] != "apple_tools_missing" {
			t.Errorf("error envelope = %v", m["error"])
		}
	})

	t.Run("no storage selected", func(t *testing.T) {
		// Build a server whose share dir has no backup layout at all, so the
		// fresh Storage has nothing to auto-select (newTestServer's fixture
		// would otherwise be auto-selected).
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		shareDir := filepath.Join(root, "share")
		if err := os.MkdirAll(shareDir, 0o755); err != nil {
			t.Fatal(err)
		}
		log := quietLog(t, dataDir)
		st, err := NewStorage(dataDir, shareDir, log)
		if err != nil {
			t.Fatalf("NewStorage: %v", err)
		}
		if st.SelectedRel() != "" {
			t.Fatalf("fresh share dir should have no selection, got %q", st.SelectedRel())
		}
		empty := filepath.Join(root, "empty")
		if err := os.MkdirAll(empty, 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := Config{DataDir: dataDir, ShareDir: shareDir, Listen: "127.0.0.1:0", ProtocolDataDir: filepath.Join(dataDir, "protocol"), CSRF: true}
		sess := NewSessionManager(SessionConfig{DataDir: cfg.ProtocolDataDir, ExeDir: empty, Cwd: empty}, log)
		app, err := NewApp(cfg, log, st, sess)
		if err != nil {
			t.Fatalf("NewApp: %v", err)
		}
		toolsDir := t.TempDir()
		appleWriteFakeTools(t, toolsDir)
		t.Setenv("PENGPAI_APPLE_TOOLS_DIR", toolsDir)
		t.Setenv("PENGPAI_APPLE_BIN_DIR", "")
		t.Setenv("PENGPAI_APPLE_IDEVICE_ID", "")
		t.Setenv("PENGPAI_APPLE_IDEVICEINFO", "")
		t.Setenv("PENGPAI_APPLE_IDEVICEBACKUP2", "")
		mgr := app.appleManager()
		mgr.exeDir = empty
		mgr.cwd = empty
		mgr.lookPath = func(string) (string, error) { return "", errAppleTestNotFound }
		mgr.runner = appleFakeWithBackup([]string{appleTestUDID1}, map[string]string{appleTestUDID1: "iPhone 甲"}, nil)
		srv := httptest.NewServer(app)
		t.Cleanup(func() {
			app.BeginShutdown()
			srv.Close()
		})
		client := newTestClient(t, srv)
		client.loadCSRF()
		status, m, _ := client.json(http.MethodPost, "/api/v1/apple/devices/"+appleTestUDID1+"/backup", nil)
		if status != http.StatusConflict || m["code"] != "no_storage_selected" {
			t.Fatalf("POST without storage selection = %d %v, want 409 no_storage_selected", status, m)
		}
	})

	t.Run("driver missing", func(t *testing.T) {
		fake := &appleFakeRunner{run: func(ctx context.Context, name string, args []string, onLine func(string)) (int, error) {
			if name == "idevice_id" {
				onLine("ERROR: Unable to retrieve device list!")
				return -1, errors.New("exit status -1")
			}
			return 1, errors.New("unexpected")
		}}
		_, _, client, _, _ := appleNewAPIServer(t, true, fake)
		client.loadCSRF()
		status, m, _ := client.json(http.MethodPost, "/api/v1/apple/devices/"+appleTestUDID1+"/backup", nil)
		if status != http.StatusServiceUnavailable || m["code"] != "apple_driver_missing" {
			t.Fatalf("POST driver missing = %d %v, want 503 apple_driver_missing", status, m)
		}
		if s, _ := m["driverError"].(string); !strings.Contains(s, "Unable to retrieve device list") {
			t.Errorf("driverError = %q", s)
		}
		if s, _ := m["installHint"].(string); !strings.Contains(s, "Apple Mobile Device Service") {
			t.Errorf("installHint = %q", s)
		}
	})

	t.Run("existing encrypted backup is rejected", func(t *testing.T) {
		fake := appleFakeWithBackup([]string{appleTestUDID1}, map[string]string{appleTestUDID1: "小明的 iPhone"}, nil)
		_, _, client, _, appleRoot := appleNewAPIServer(t, true, fake)
		appleWriteStandardBackup(t, appleRoot, appleTestUDID1, "小明的 iPhone", "finished", true)
		client.loadCSRF()
		status, m, _ := client.json(http.MethodPost, "/api/v1/apple/devices/"+appleTestUDID1+"/backup", nil)
		if status != http.StatusConflict || m["code"] != "apple_backup_needs_password" {
			t.Fatalf("POST encrypted backup = %d %v, want 409 apple_backup_needs_password", status, m)
		}
		// The rejected start must not have created a task or left a job slot behind.
		status, view, _ := client.json(http.MethodGet, "/api/v1/tasks", nil)
		if status != http.StatusOK {
			t.Fatalf("GET tasks = %d", status)
		}
		if tk := appleAPITaskByID(t, view, "apple-backup-"+appleTestUDID1); tk != nil {
			t.Errorf("rejected start created a task: %v", tk)
		}
	})
}

func TestAppleBackupAPIConcurrencyLimit(t *testing.T) {
	t.Setenv("PENGPAI_APPLE_MAX_CONCURRENT", "1")
	names := map[string]string{appleTestUDID1: "iPhone 甲", appleTestUDID2: "iPhone 乙"}
	started := make(chan string, 2)
	release := make(chan struct{})
	var once sync.Once
	releaseAll := func() { once.Do(func() { close(release) }) }
	defer releaseAll()
	fake := appleFakeWithBackup([]string{appleTestUDID1, appleTestUDID2}, names,
		func(ctx context.Context, udid string, full bool, root string, onLine func(string)) (int, error) {
			started <- udid
			select {
			case <-release:
			case <-ctx.Done():
				return -1, ctx.Err()
			}
			if _, err := appleWriteStandardBackupFiles(root, udid, names[udid], "finished", false); err != nil {
				return 1, err
			}
			return 0, nil
		})
	_, _, client, mgr, _ := appleNewAPIServer(t, true, fake)
	if mgr.maxConcurrent != 1 {
		t.Fatalf("PENGPAI_APPLE_MAX_CONCURRENT=1 not applied: maxConcurrent=%d", mgr.maxConcurrent)
	}
	client.loadCSRF()
	status, m, _ := client.json(http.MethodPost, "/api/v1/apple/devices/"+appleTestUDID1+"/backup", nil)
	if status != http.StatusAccepted {
		t.Fatalf("POST first = %d %v", status, m)
	}
	select {
	case <-started:
	case <-time.After(4 * time.Second):
		t.Fatal("first backup did not start")
	}
	status, m, _ = client.json(http.MethodPost, "/api/v1/apple/devices/"+appleTestUDID2+"/backup", nil)
	if status != http.StatusTooManyRequests || m["code"] != "apple_backup_limit" {
		t.Fatalf("POST over limit = %d %v, want 429 apple_backup_limit", status, m)
	}
	if s, _ := m["message"].(string); !strings.Contains(s, "最多同时进行 1 个") {
		t.Errorf("limit message = %q", s)
	}
	releaseAll()
	appleWait(t, 5*time.Second, "first job to finish", func() bool {
		mgr.mu.Lock()
		defer mgr.mu.Unlock()
		return len(mgr.jobs) == 0
	})
	status, m, _ = client.json(http.MethodPost, "/api/v1/apple/devices/"+appleTestUDID2+"/backup", nil)
	if status != http.StatusAccepted {
		t.Fatalf("POST after slot freed = %d %v, want 202", status, m)
	}
	select {
	case <-started:
	case <-time.After(4 * time.Second):
		t.Fatal("second backup did not start")
	}
	appleWait(t, 5*time.Second, "second job to finish", func() bool {
		mgr.mu.Lock()
		defer mgr.mu.Unlock()
		return len(mgr.jobs) == 0
	})
}

func TestAppleCapabilitiesAPI(t *testing.T) {
	fake := appleFakeWithBackup(nil, nil, nil)
	_, _, client, _, _ := appleNewAPIServer(t, true, fake)
	status, m, _ := client.json(http.MethodGet, "/api/v1/capabilities", nil)
	if status != http.StatusOK {
		t.Fatalf("GET capabilities = %d", status)
	}
	features := appleJSONMap(t, m["features"])
	if features["appleBackup"] != true || features["platforms"] != true {
		t.Errorf("features.appleBackup=%v features.platforms=%v, want true/true", features["appleBackup"], features["platforms"])
	}
	// Existing feature flags stay intact.
	for _, k := range []string{"storage", "records", "tasks"} {
		if features[k] != true {
			t.Errorf("existing feature %q = %v", k, features[k])
		}
	}
	endpoints := appleJSONArray(t, m["endpoints"])
	have := map[string]bool{}
	for _, e := range endpoints {
		if s, ok := e.(string); ok {
			have[s] = true
		}
	}
	for _, want := range []string{
		"GET /api/v1/platforms",
		"GET /api/v1/apple/status",
		"GET /api/v1/apple/backups",
		"POST /api/v1/apple/devices/{udid}/backup",
	} {
		if !have[want] {
			t.Errorf("capabilities endpoints missing %q", want)
		}
	}
}
