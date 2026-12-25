package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type restoreTestEnv struct {
	root       string
	share      string
	dataDir    string
	backupRoot string
	storage    *Storage
	cfg        Config
	log        *AppLog
	m          *RestoreManager
}

func newRestoreTestEnv(t *testing.T) *restoreTestEnv {
	t.Helper()
	root := t.TempDir()
	share := filepath.Join(root, "share")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(share, 0o755); err != nil {
		t.Fatal(err)
	}
	makeBackupFixture(t, share)
	log := quietLog(t, dataDir)
	storage, err := NewStorage(dataDir, share, log)
	if err != nil {
		t.Fatalf("NewStorage: %v", err)
	}
	if _, err := storage.Select("backups", false); err != nil {
		t.Fatalf("Select(backups): %v", err)
	}
	cfg := Config{DataDir: dataDir, ShareDir: share, CSRF: false}
	m := NewRestoreManager(storage, cfg, log)
	env := &restoreTestEnv{
		root: root, share: share, dataDir: dataDir,
		backupRoot: filepath.Join(share, "backups"),
		storage:    storage, cfg: cfg, log: log, m: m,
	}
	t.Cleanup(func() { m.Shutdown() })
	return env
}

func (e *restoreTestEnv) app() *App {
	return &App{cfg: e.cfg, log: e.log, storage: e.storage, restore: e.m}
}

func (e *restoreTestEnv) doRestore(t *testing.T, method, sub, body string) (int, map[string]any, string) {
	t.Helper()
	req := httptest.NewRequest(method, "/api/v1/"+sub, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	handled := e.app().routeRestore(rec, req, sub)
	if !handled {
		t.Fatalf("routeRestore did not claim %s %s", method, sub)
	}
	ct := rec.Header().Get("Content-Type")
	var out map[string]any
	if strings.Contains(ct, "application/json") {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("invalid JSON for %s %s (status %d): %v; body=%q", method, sub, rec.Code, err, rec.Body.String())
		}
	}
	return rec.Code, out, ct
}

func waitRestoreReady(t *testing.T, m *RestoreManager, timeout time.Duration) RestoreView {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last RestoreView
	for {
		last = m.View()
		if last.Active != nil && last.Active.State == restoreStateWaiting && last.Active.Ready {
			return last
		}
		if last.Active == nil {
			t.Fatalf("restore staging ended without becoming ready; history=%+v", last.History)
		}
		if time.Now().After(deadline) {
			t.Fatalf("restore share did not become ready: active=%+v", last.Active)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// hashTree returns a stable content+metadata digest of every regular file under
// root (relative path, size, mode, mtime, sha256). It never follows links.
func hashTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, ierr := os.Lstat(p)
		if ierr != nil {
			return ierr
		}
		if isLinkOrReparse(info) || !info.Mode().IsRegular() {
			return nil
		}
		f, oerr := os.Open(p)
		if oerr != nil {
			return oerr
		}
		h := sha256.New()
		_, cerr := io.Copy(h, f)
		_ = f.Close()
		if cerr != nil {
			return cerr
		}
		rel, _ := filepath.Rel(root, p)
		out[filepath.ToSlash(rel)] = fmt.Sprintf("%d|%o|%d|%s", info.Size(), info.Mode().Perm(), info.ModTime().UnixNano(), hex.EncodeToString(h.Sum(nil)))
		return nil
	})
	if err != nil {
		t.Fatalf("hashTree %s: %v", root, err)
	}
	return out
}

func sameStringMap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func activeSource(t *testing.T, v RestoreView, id string) RestoreSource {
	t.Helper()
	for _, s := range v.Sources {
		if s.DeviceID == id {
			return s
		}
	}
	t.Fatalf("source %s not found in %+v", id, v.Sources)
	return RestoreSource{}
}

func TestRestoreViewSourceEligibility(t *testing.T) {
	env := newRestoreTestEnv(t)
	scan := ScanBackup(env.backupRoot)
	byName := map[string]Record{}
	for _, r := range scan.Records {
		byName[r.Name] = r
	}
	r1, r3 := byName["20261213_223000"], byName["20261215_120000"]
	if r1.SizeBytes == 0 || r3.SizeBytes == 0 {
		t.Fatalf("fixture records missing: %+v", byName)
	}

	v := env.m.View()
	if v.Active != nil {
		t.Fatalf("fresh manager has active share: %+v", v.Active)
	}
	if len(v.History) != 0 {
		t.Fatalf("fresh history not empty: %+v", v.History)
	}
	mi := activeSource(t, v, "a1b2c3d4e5f6")
	if mi.EligibleRecords != 2 || mi.RecordCount != 3 || mi.TotalRecords != 3 || !mi.Eligible || mi.Active {
		t.Errorf("Mi 12S source wrong: %+v", mi)
	}
	if want := r1.SizeBytes + r3.SizeBytes; mi.EligibleBytes != want {
		t.Errorf("Mi 12S eligibleBytes=%d want %d", mi.EligibleBytes, want)
	}
	redmi := activeSource(t, v, "deadbeefcafe")
	if redmi.EligibleRecords != 1 || !redmi.Eligible {
		t.Errorf("Redmi source wrong: %+v", redmi)
	}

	// An incomplete-only device is listed but not eligible.
	incomplete := filepath.Join(env.backupRoot, ".guicang-devices", "R--eeeeeeeeeeee", ".AllBackup", "20260101_000000")
	if err := os.MkdirAll(incomplete, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(incomplete, "descript.xml"), []byte("<x/>"), 0o644); err != nil {
		t.Fatal(err)
	}
	v = env.m.View()
	ee := activeSource(t, v, "eeeeeeeeeeee")
	if ee.EligibleRecords != 0 || ee.RecordCount != 1 || ee.Eligible {
		t.Errorf("incomplete-only source should be ineligible: %+v", ee)
	}

	if _, e := env.m.Start("not-a-device"); e == nil || e.Status != http.StatusBadRequest || e.Code != "invalid_request" {
		t.Errorf("invalid id: %+v", e)
	}
	if _, e := env.m.Start("eeeeeeeeeeee"); e == nil || e.Status != http.StatusConflict || e.Code != "source_not_eligible" {
		t.Errorf("ineligible source: %+v", e)
	}
	if _, e := env.m.Start("000000000000"); e == nil || e.Status != http.StatusNotFound || e.Code != "source_not_found" {
		t.Errorf("unknown source: %+v", e)
	}
	if env.m.Active() != nil {
		t.Fatalf("failed starts must not leave an active share: %+v", env.m.Active())
	}
	if len(env.m.TasksInfo()) != 0 {
		t.Fatalf("failed starts must not add history: %+v", env.m.TasksInfo())
	}
	// No active pointer or staging directories may be created by failed starts.
	if _, err := os.Lstat(filepath.Join(env.backupRoot, ".guicang-restore", "active.json")); !os.IsNotExist(err) {
		t.Errorf("failed starts created active.json: %v", err)
	}
}

func TestRestoreStagePrivateViewAndHTTPLifecycle(t *testing.T) {
	env := newRestoreTestEnv(t)
	source := "a1b2c3d4e5f6"
	before := hashTree(t, filepath.Join(env.backupRoot, devicesDirName))

	// GET is JSON and cheap.
	code, body, ct := env.doRestore(t, http.MethodGet, "restore-shares", "")
	if code != http.StatusOK || !strings.Contains(ct, "application/json") {
		t.Fatalf("GET status=%d ct=%q body=%v", code, ct, body)
	}
	if body["active"] != nil {
		t.Fatalf("GET active=%v, want null", body["active"])
	}
	if _, ok := body["sources"].([]any); !ok {
		t.Fatalf("GET sources missing/not array: %v", body["sources"])
	}
	if _, ok := body["history"].([]any); !ok {
		t.Fatalf("GET history missing/not array: %v", body["history"])
	}

	// Validation errors are JSON with the UI-readable `message` and `code`.
	code, body, _ = env.doRestore(t, http.MethodPost, "restore-shares", `{"sourceDeviceId":"zzz"}`)
	if code != http.StatusBadRequest || body["code"] != "invalid_request" || body["message"] == "" {
		t.Fatalf("bad POST: status=%d body=%v", code, body)
	}
	code, body, _ = env.doRestore(t, http.MethodPost, "restore-shares", `{}`)
	if code != http.StatusBadRequest || body["code"] != "invalid_request" {
		t.Fatalf("empty POST: status=%d body=%v", code, body)
	}
	code, body, _ = env.doRestore(t, http.MethodPost, "restore-shares", `not json`)
	if code != http.StatusBadRequest || body["code"] != "bad_json" {
		t.Fatalf("malformed POST: status=%d body=%v", code, body)
	}

	// POST starts staging and returns the same view shape.
	code, body, ct = env.doRestore(t, http.MethodPost, "restore-shares", `{"sourceDeviceId":"a1b2c3d4e5f6"}`)
	if code != http.StatusOK || !strings.Contains(ct, "application/json") {
		t.Fatalf("POST status=%d ct=%q body=%v", code, ct, body)
	}
	active, ok := body["active"].(map[string]any)
	if !ok {
		t.Fatalf("POST active missing: %v", body)
	}
	if active["sourceDeviceId"] != source || active["taskId"] == "" {
		t.Fatalf("POST active wrong: %v", active)
	}
	taskID, _ := active["taskId"].(string)
	if len(taskID) != 24 || !isLowerHex(taskID) {
		t.Fatalf("taskId not 24 lower hex: %q", taskID)
	}
	if active["state"] != restoreStateStaging && active["state"] != restoreStateWaiting {
		t.Fatalf("POST active state=%v", active["state"])
	}
	if task, ok := body["task"].(map[string]any); !ok || task["id"] != taskID || task["kind"] != restoreTaskKind {
		t.Fatalf("POST task wrong: %v", body["task"])
	}

	v := waitRestoreReady(t, env.m, 10*time.Second)
	a := v.Active
	if a.TaskID != taskID || a.SourceDeviceID != source || a.SourceDeviceName != "Mi 12S" {
		t.Fatalf("ready active wrong: %+v", a)
	}
	if !a.Ready || a.State != restoreStateWaiting || a.CreatedAt <= 0 || a.UpdatedAt < a.CreatedAt {
		t.Fatalf("ready flags wrong: %+v", a)
	}
	if a.StagedRecords != 2 || a.TotalRecords != 2 || a.StagedBytes <= 0 || a.StagedBytes != a.TotalBytes || a.Percent != 100 {
		t.Fatalf("ready progress wrong: %+v", a)
	}
	if len(v.History) != 1 || v.History[0].ID != taskID || v.History[0].State != restoreStateWaiting || v.History[0].DeviceID != source {
		t.Fatalf("history after start wrong: %+v", v.History)
	}
	if !activeSource(t, v, source).Active {
		t.Errorf("active source not marked: %+v", activeSource(t, v, source))
	}
	if activeSource(t, v, "deadbeefcafe").Active {
		t.Errorf("inactive source marked active")
	}

	// active.json is the exact original pointer contract, with only two keys.
	base := filepath.Join(env.backupRoot, ".guicang-restore")
	pointer := filepath.Join(base, "active.json")
	raw, err := os.ReadFile(pointer)
	if err != nil {
		t.Fatalf("active.json missing: %v", err)
	}
	var ptr map[string]any
	if err := json.Unmarshal(raw, &ptr); err != nil {
		t.Fatalf("active.json invalid: %v (%q)", err, raw)
	}
	if len(ptr) != 2 || ptr["taskId"] != taskID || ptr["sourceDeviceId"] != source {
		t.Fatalf("active.json wrong: %v", ptr)
	}
	// The protocol's own parser must accept it.
	pp, perr := readRestorePointer(pointer)
	if perr != nil || pp.TaskID != taskID || pp.SourceDeviceID != source {
		t.Fatalf("readRestorePointer: %+v err=%v", pp, perr)
	}

	viewRoot := filepath.Join(base, source, taskID)
	scan := ScanBackup(env.backupRoot)
	wantFiles := map[string]string{} // view-relative -> source file absolute
	for _, r := range scan.Records {
		if r.DeviceID != source || !restoreEligible(r) {
			continue
		}
		kindDir := ".AllBackup"
		if r.Kind == "app" {
			kindDir = ".AppBackup"
		}
		srcDir := filepath.Join(env.backupRoot, filepath.FromSlash(r.RelPath))
		wantFiles[filepath.Join(kindDir, r.Name, "descript.xml")] = filepath.Join(srcDir, "descript.xml")
		wantFiles[filepath.Join(kindDir, r.Name, "end")] = filepath.Join(srcDir, "end")
		if r.Kind == "all" {
			wantFiles[filepath.Join(kindDir, r.Name, "notes.txt")] = filepath.Join(srcDir, "notes.txt")
		} else {
			wantFiles[filepath.Join(kindDir, r.Name, "app.dat")] = filepath.Join(srcDir, "app.dat")
		}
	}
	for rel, src := range wantFiles {
		want, err := os.ReadFile(src)
		if err != nil {
			t.Fatalf("read source %s: %v", src, err)
		}
		got, err := os.ReadFile(filepath.Join(viewRoot, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("staged view missing %s: %v", rel, err)
		}
		if string(got) != string(want) {
			t.Errorf("staged %s differs from source", rel)
		}
		si, _ := os.Stat(src)
		di, _ := os.Stat(filepath.Join(viewRoot, filepath.FromSlash(rel)))
		if os.SameFile(si, di) {
			t.Errorf("staged %s is a hardlink to source; must be an independent copy", rel)
		}
	}
	// Every regular file in an eligible record must be present and identical.
	for _, r := range scan.Records {
		if r.DeviceID != source || !restoreEligible(r) {
			continue
		}
		kindDir := ".AllBackup"
		if r.Kind == "app" {
			kindDir = ".AppBackup"
		}
		srcTree := hashTree(t, filepath.Join(env.backupRoot, filepath.FromSlash(r.RelPath)))
		dstTree := hashTree(t, filepath.Join(viewRoot, kindDir, r.Name))
		// Paths are relative to different roots; compare content hashes only.
		if len(srcTree) != len(dstTree) {
			t.Errorf("record %s: file count src=%d view=%d", r.Name, len(srcTree), len(dstTree))
		}
		for rel, meta := range srcTree {
			got, ok := dstTree[rel]
			if !ok {
				t.Errorf("record %s: missing staged file %s", r.Name, rel)
				continue
			}
			if strings.Split(meta, "|")[3] != strings.Split(got, "|")[3] {
				t.Errorf("record %s: staged %s content differs", r.Name, rel)
			}
		}
	}
	// Incomplete record and the other device are not exposed.
	for _, absent := range []string{
		filepath.Join(viewRoot, ".AllBackup", "20261214_010203"),
		filepath.Join(viewRoot, ".AllBackup", "20261101_090000"),
		filepath.Join(viewRoot, ".AppBackup", "20261213_223000"),
	} {
		if _, err := os.Lstat(absent); !os.IsNotExist(err) {
			t.Errorf("view unexpectedly exposes %s: %v", absent, err)
		}
	}
	// Files listed as "restoring" transient markers are not copied.
	for rel := range hashTree(t, viewRoot) {
		if filepath.Base(rel) == "restoring" {
			t.Errorf("view exposes restoring marker: %s", rel)
		}
	}

	// The phone can write inside its private copy without touching the source.
	staged := filepath.Join(viewRoot, ".AllBackup", "20261213_223000", "notes.txt")
	f, err := os.OpenFile(staged, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("staged copy should be writable: %v", err)
	}
	if _, err := f.WriteString("phone-restore-metadata"); err != nil {
		t.Fatalf("write staged copy: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	srcNotes := filepath.Join(env.backupRoot, ".guicang-devices", "Mi 12S--a1b2c3d4e5f6", ".AllBackup", "20261213_223000", "notes.txt")
	srcBytes, err := os.ReadFile(srcNotes)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(srcBytes), "phone-restore-metadata") {
		t.Fatalf("writing the staged copy mutated the source file")
	}
	if !sameStringMap(before, hashTree(t, filepath.Join(env.backupRoot, devicesDirName))) {
		t.Fatalf("source backup tree changed during staging/writes")
	}

	// Only one active share.
	code, body, _ = env.doRestore(t, http.MethodPost, "restore-shares", `{"sourceDeviceId":"deadbeefcafe"}`)
	if code != http.StatusConflict || body["code"] != "restore_share_active" {
		t.Fatalf("second share: status=%d body=%v", code, body)
	}
	code, body, _ = env.doRestore(t, http.MethodPost, "restore-shares", `{"sourceDeviceId":"a1b2c3d4e5f6"}`)
	if code != http.StatusConflict || body["code"] != "restore_share_active" {
		t.Fatalf("same source second start: status=%d body=%v", code, body)
	}
	if cur := env.m.Active(); cur == nil || cur.TaskID != taskID {
		t.Fatalf("conflicting POST disturbed active share: %+v", cur)
	}

	// Refresh is a cheap view refresh for the active source only.
	code, body, _ = env.doRestore(t, http.MethodPost, "restore-shares/"+source+"/refresh", `{}`)
	if code != http.StatusOK || body["active"] == nil {
		t.Fatalf("refresh: status=%d body=%v", code, body)
	}
	code, body, _ = env.doRestore(t, http.MethodPost, "restore-shares/deadbeefcafe/refresh", `{}`)
	if code != http.StatusConflict || body["code"] != "source_mismatch" {
		t.Fatalf("refresh wrong source: status=%d body=%v", code, body)
	}
	code, body, _ = env.doRestore(t, http.MethodPost, "restore-shares/nothex/refresh", `{}`)
	if code != http.StatusBadRequest || body["code"] != "invalid_request" {
		t.Fatalf("refresh bad id: status=%d body=%v", code, body)
	}

	// Deleting another device's share is refused and changes nothing.
	code, body, _ = env.doRestore(t, http.MethodDelete, "restore-shares/deadbeefcafe", `{}`)
	if code != http.StatusConflict || body["code"] != "source_mismatch" {
		t.Fatalf("DELETE wrong source: status=%d body=%v", code, body)
	}
	if cur := env.m.Active(); cur == nil || cur.TaskID != taskID {
		t.Fatalf("DELETE with wrong source disturbed active share: %+v", cur)
	}
	if _, err := os.Stat(pointer); err != nil {
		t.Fatalf("pointer removed by wrong-source DELETE: %v", err)
	}

	// DELETE with the matching source ends the share and removes the staging.
	code, body, ct = env.doRestore(t, http.MethodDelete, "restore-shares/"+source, `{}`)
	if code != http.StatusOK || !strings.Contains(ct, "application/json") {
		t.Fatalf("DELETE: status=%d ct=%q body=%v", code, ct, body)
	}
	if body["ok"] != true || body["active"] != nil {
		t.Fatalf("DELETE response active/ok wrong: %v", body)
	}
	hist, _ := body["history"].([]any)
	if len(hist) == 0 {
		t.Fatalf("DELETE history missing: %v", body)
	}
	first, _ := hist[0].(map[string]any)
	if first["id"] != taskID || first["state"] != restoreStateCompleted || first["deviceId"] != source || first["sourceDeviceId"] != source {
		t.Fatalf("history after DELETE wrong: %v", first)
	}
	if _, err := os.Lstat(pointer); !os.IsNotExist(err) {
		t.Errorf("active.json still present after DELETE: %v", err)
	}
	if _, err := os.Lstat(viewRoot); !os.IsNotExist(err) {
		t.Errorf("staging view still present after DELETE: %v", err)
	}
	if _, err := os.ReadFile(srcNotes); err != nil {
		t.Errorf("source file gone after DELETE: %v", err)
	}
	if !sameStringMap(before, hashTree(t, filepath.Join(env.backupRoot, devicesDirName))) {
		t.Fatalf("source backup tree changed after DELETE")
	}

	// A repeated DELETE for a known device is idempotent at the view level.
	code, body, _ = env.doRestore(t, http.MethodDelete, "restore-shares/"+source, `{}`)
	if code != http.StatusOK || body["active"] != nil || body["ok"] != true {
		t.Fatalf("idempotent DELETE: status=%d body=%v", code, body)
	}
	// An unknown device has no history at all.
	code, body, _ = env.doRestore(t, http.MethodDelete, "restore-shares/000000000000", `{}`)
	if code != http.StatusNotFound || body["code"] != "not_found" {
		t.Fatalf("unknown DELETE: status=%d body=%v", code, body)
	}

	// Routing edges.
	code, body, _ = env.doRestore(t, http.MethodGet, "restore-shares/nothex", "")
	if code != http.StatusBadRequest || body["code"] != "invalid_request" {
		t.Fatalf("bad id GET: status=%d body=%v", code, body)
	}
	code, body, _ = env.doRestore(t, http.MethodPost, "restore-shares/"+source+"/bogus", `{}`)
	if code != http.StatusNotFound || body["code"] != "not_found" {
		t.Fatalf("unknown action: status=%d body=%v", code, body)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/other", nil)
	if env.app().routeRestore(rec, req, "other") {
		t.Errorf("routeRestore claimed unrelated path")
	}
}

func TestRestoreStopDuringStagingAndNoLeftovers(t *testing.T) {
	env := newRestoreTestEnv(t)
	// Add a sizeable eligible record so there is a real staging window.
	big := filepath.Join(env.backupRoot, ".guicang-devices", "Big--bbbbbbbbbbbb", ".AllBackup", "20261220_101010")
	if err := os.MkdirAll(big, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(big, "descript.xml"), []byte("<big/>"), 0o644); err != nil {
		t.Fatal(err)
	}
	payload := make([]byte, 24<<20)
	for i := range payload {
		payload[i] = byte(i * 31)
	}
	if err := os.WriteFile(filepath.Join(big, "big.bin"), payload, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(big, "end"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	before := hashTree(t, filepath.Join(env.backupRoot, devicesDirName))
	v, rerr := env.m.Start("bbbbbbbbbbbb")
	if rerr != nil {
		t.Fatalf("Start: %v", rerr)
	}
	taskID := v.Active.TaskID
	// Stop immediately: it must either cancel staging or cleanly finish and stop.
	v2, rerr := env.m.Stop("bbbbbbbbbbbb")
	if rerr != nil {
		t.Fatalf("Stop during staging: %v", rerr)
	}
	if v2.Active != nil || !v2.OK {
		t.Fatalf("Stop left active share or ok=false: %+v", v2)
	}
	// Wait a moment for any goroutine cleanup to settle.
	deadline := time.Now().Add(3 * time.Second)
	viewRoot := filepath.Join(env.backupRoot, ".guicang-restore", "bbbbbbbbbbbb", taskID)
	for {
		_, verr := os.Lstat(viewRoot)
		if os.IsNotExist(verr) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("staging directory not cleaned after Stop during staging: %v", verr)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := os.Lstat(filepath.Join(env.backupRoot, ".guicang-restore", "active.json")); !os.IsNotExist(err) {
		t.Errorf("active.json left behind: %v", err)
	}
	task, ok := env.m.TaskByID(taskID)
	if !ok {
		t.Fatalf("task %s missing from history", taskID)
	}
	if task.State != restoreStateCancelled && task.State != restoreStateCompleted {
		t.Fatalf("task state after stop=%q, want cancelled or completed", task.State)
	}
	if task.Error != "" {
		t.Errorf("cancelled/completed task has error: %q", task.Error)
	}
	if env.m.Active() != nil {
		t.Fatalf("active share still reported after stop: %+v", env.m.Active())
	}
	if !sameStringMap(before, hashTree(t, filepath.Join(env.backupRoot, devicesDirName))) {
		t.Fatalf("source backup tree changed by cancelled staging")
	}
	// The source can be shared again afterwards.
	v3, rerr := env.m.Start("a1b2c3d4e5f6")
	if rerr != nil {
		t.Fatalf("Start after stop: %v", rerr)
	}
	if v3.Active == nil || v3.Active.SourceDeviceID != "a1b2c3d4e5f6" {
		t.Fatalf("restart returned no active share: %+v", v3.Active)
	}
	waitRestoreReady(t, env.m, 10*time.Second)
}

func TestRestoreRecoveryAndOrphanCleanup(t *testing.T) {
	env := newRestoreTestEnv(t)
	base := filepath.Join(env.backupRoot, ".guicang-restore")
	// 1. A malformed pointer and an orphan staging directory are cleaned on load.
	orphan := filepath.Join(base, "a1b2c3d4e5f6", strings.Repeat("ab", 12), ".AllBackup", "20260101_000000")
	if err := os.MkdirAll(orphan, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphan, "junk.bin"), []byte("orphan"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "active.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	m2 := NewRestoreManager(env.storage, env.cfg, env.log)
	t.Cleanup(m2.Shutdown)
	if v := m2.View(); v.Active != nil {
		t.Fatalf("malformed pointer produced active share: %+v", v.Active)
	}
	if _, err := os.Lstat(filepath.Join(base, "active.json")); !os.IsNotExist(err) {
		t.Errorf("malformed active.json not removed: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(base, "a1b2c3d4e5f6", strings.Repeat("ab", 12))); !os.IsNotExist(err) {
		t.Errorf("orphan staging directory not cleaned: %v", err)
	}

	// 2. Start a share, wait for it to become ready, then simulate a restart.
	before := hashTree(t, filepath.Join(env.backupRoot, devicesDirName))
	v, rerr := m2.Start("a1b2c3d4e5f6")
	if rerr != nil {
		t.Fatalf("Start: %v", rerr)
	}
	taskID := v.Active.TaskID
	waitRestoreReady(t, m2, 10*time.Second)

	m3 := NewRestoreManager(env.storage, env.cfg, env.log)
	t.Cleanup(m3.Shutdown)
	v3 := m3.View()
	if v3.Active == nil {
		t.Fatalf("new manager did not recover active share: %+v", v3)
	}
	if v3.Active.TaskID != taskID || v3.Active.SourceDeviceID != "a1b2c3d4e5f6" || v3.Active.State != restoreStateWaiting || !v3.Active.Ready {
		t.Fatalf("recovered active wrong: %+v", v3.Active)
	}
	if v3.Active.SourceDeviceName != "Mi 12S" || v3.Active.TotalRecords != 2 || v3.Active.StagedRecords != 2 || v3.Active.TotalBytes <= 0 {
		t.Fatalf("recovered metadata wrong: %+v", v3.Active)
	}
	if !activeSource(t, v3, "a1b2c3d4e5f6").Active {
		t.Errorf("recovered active source not flagged")
	}
	// Recovered share must still serve the staged view and be stoppable.
	staged := filepath.Join(env.backupRoot, ".guicang-restore", "a1b2c3d4e5f6", taskID, ".AllBackup", "20261213_223000", "notes.txt")
	if _, err := os.Stat(staged); err != nil {
		t.Fatalf("recovered view missing file: %v", err)
	}
	v4, rerr := m3.Stop("a1b2c3d4e5f6")
	if rerr != nil || v4.Active != nil {
		t.Fatalf("Stop recovered share: rerr=%v active=%+v", rerr, v4.Active)
	}
	if _, err := os.Lstat(filepath.Join(base, "active.json")); !os.IsNotExist(err) {
		t.Errorf("active.json left after stopping recovered share: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(base, "a1b2c3d4e5f6", taskID)); !os.IsNotExist(err) {
		t.Errorf("recovered view left after stop: %v", err)
	}
	if !sameStringMap(before, hashTree(t, filepath.Join(env.backupRoot, devicesDirName))) {
		t.Fatalf("source backup tree changed by recovery/stop")
	}
}

func TestRestoreRequiresSelectedStorage(t *testing.T) {
	root := t.TempDir()
	share := filepath.Join(root, "share")
	if err := os.MkdirAll(share, 0o755); err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(root, "data")
	log := quietLog(t, dataDir)
	storage, err := NewStorage(dataDir, share, log)
	if err != nil {
		t.Fatal(err)
	}
	m := NewRestoreManager(storage, Config{DataDir: dataDir, ShareDir: share}, log)
	t.Cleanup(m.Shutdown)
	if v := m.View(); v.Active != nil || len(v.Sources) != 0 || len(v.History) != 0 {
		t.Fatalf("empty storage view wrong: %+v", v)
	}
	if _, rerr := m.Start("a1b2c3d4e5f6"); rerr == nil || rerr.Status != http.StatusConflict || rerr.Code != "storage_not_ready" {
		t.Fatalf("Start without selection: %+v", rerr)
	}
}

// TestRestoreHTTPThroughRouter exercises the real api.routeAPI hook, the normal
// CSRF middleware, and the optional shared task store. It only uses the
// synthetic t.TempDir fixture created by newTestServer.
func TestRestoreHTTPThroughRouter(t *testing.T) {
	app, srv, _ := newTestServer(t, nil)
	auto, aerr := NewAutomation(app.storage, app.cfg.DataDir, app.log)
	if aerr != nil {
		t.Fatalf("NewAutomation: %v", aerr)
	}
	app.automation = auto
	auto.Start()
	t.Cleanup(auto.Stop)
	app.restore = NewRestoreManager(app.storage, app.cfg, app.log)
	app.restore.AttachAutomation(auto)
	t.Cleanup(app.restore.Shutdown)

	c := newTestClient(t, srv)
	c.loadCSRF()
	source := "a1b2c3d4e5f6"

	// GET through api.routeAPI.
	status, body, _ := c.json(http.MethodGet, "/api/v1/restore-shares", nil)
	if status != http.StatusOK {
		t.Fatalf("GET restore-shares status=%d body=%v", status, body)
	}
	if body["active"] != nil {
		t.Fatalf("GET active=%v want null", body["active"])
	}
	if _, ok := body["sources"].([]any); !ok {
		t.Fatalf("GET sources=%v", body["sources"])
	}
	if _, ok := body["history"].([]any); !ok {
		t.Fatalf("GET history=%v", body["history"])
	}

	// Writes without CSRF headers are rejected by the normal middleware.
	noCSRF := newTestClient(t, srv)
	resp, raw := noCSRF.request(http.MethodPost, "/api/v1/restore-shares", map[string]any{"sourceDeviceId": source}, nil)
	if resp.StatusCode == http.StatusOK {
		t.Fatalf("POST without CSRF unexpectedly succeeded: %s", raw)
	}

	status, body, _ = c.json(http.MethodPost, "/api/v1/restore-shares", map[string]any{"sourceDeviceId": source})
	if status != http.StatusOK {
		t.Fatalf("POST status=%d body=%v", status, body)
	}
	active, _ := body["active"].(map[string]any)
	taskID, _ := active["taskId"].(string)
	if len(taskID) != 24 {
		t.Fatalf("POST active=%v", active)
	}

	// Poll like the UI does until the share is ready.
	deadline := time.Now().Add(10 * time.Second)
	ready := false
	for time.Now().Before(deadline) {
		_, b, _ := c.json(http.MethodGet, "/api/v1/restore-shares", nil)
		if a, ok := b["active"].(map[string]any); ok && a["state"] == restoreStateWaiting && a["ready"] == true {
			ready = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !ready {
		t.Fatalf("share not ready before deadline: %v", app.restore.View())
	}

	// Same source again and another active source both yield 409 JSON envelope.
	status, body, _ = c.json(http.MethodPost, "/api/v1/restore-shares", map[string]any{"sourceDeviceId": "deadbeefcafe"})
	if status != http.StatusConflict || body["code"] != "restore_share_active" || body["message"] == "" {
		t.Fatalf("conflicting POST status=%d body=%v", status, body)
	}

	// The restore-share task is visible through GET /api/v1/tasks.
	status, tasksBody, _ := c.json(http.MethodGet, "/api/v1/tasks", nil)
	if status != http.StatusOK {
		t.Fatalf("GET tasks status=%d body=%v", status, tasksBody)
	}
	foundWaiting := false
	if list, ok := tasksBody["tasks"].([]any); ok {
		for _, raw := range list {
			task, _ := raw.(map[string]any)
			if task["id"] == taskID && task["kind"] == restoreTaskKind && task["state"] == restoreStateWaiting && task["deviceId"] == source {
				foundWaiting = true
			}
		}
	}
	if !foundWaiting {
		t.Fatalf("restore-share task not exposed in /api/v1/tasks: %v", tasksBody)
	}

	// Unknown action and wrong-device DELETE come back as JSON errors.
	status, body, _ = c.json(http.MethodPost, "/api/v1/restore-shares/"+source+"/bogus", map[string]any{})
	if status != http.StatusNotFound || body["code"] != "not_found" {
		t.Fatalf("bogus action status=%d body=%v", status, body)
	}
	status, body, _ = c.json(http.MethodDelete, "/api/v1/restore-shares/deadbeefcafe", map[string]any{})
	if status != http.StatusConflict || body["code"] != "source_mismatch" {
		t.Fatalf("wrong DELETE status=%d body=%v", status, body)
	}

	// Refresh endpoint accepts the active source and refreshes the view.
	status, body, _ = c.json(http.MethodPost, "/api/v1/restore-shares/"+source+"/refresh", map[string]any{})
	if status != http.StatusOK {
		t.Fatalf("refresh status=%d body=%v", status, body)
	}
	if a, ok := body["active"].(map[string]any); !ok || a["taskId"] != taskID {
		t.Fatalf("refresh active=%v", body["active"])
	}

	// DELETE through the router ends the share.
	status, body, _ = c.json(http.MethodDelete, "/api/v1/restore-shares/"+source, map[string]any{})
	if status != http.StatusOK || body["active"] != nil || body["ok"] != true {
		t.Fatalf("DELETE status=%d body=%v", status, body)
	}
	status, tasksBody, _ = c.json(http.MethodGet, "/api/v1/tasks", nil)
	if status != http.StatusOK {
		t.Fatalf("GET tasks after delete status=%d body=%v", status, tasksBody)
	}
	foundDone := false
	if list, ok := tasksBody["tasks"].([]any); ok {
		for _, raw := range list {
			task, _ := raw.(map[string]any)
			if task["id"] == taskID && task["kind"] == restoreTaskKind && task["state"] == restoreStateCompleted {
				foundDone = true
			}
		}
	}
	if !foundDone {
		t.Fatalf("restore-share task not completed in /api/v1/tasks: %v", tasksBody)
	}
}
