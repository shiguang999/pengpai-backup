package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// prefsAppOpts configures newPrefsApp, a test harness that mirrors run()'s
// desktop startup order: ui-settings.json -> backup-root resolution -> managed
// storage -> App (-> primary listener -> optional public web listener).
type prefsAppOpts struct {
	desktop    bool
	rootDir    string // reuse an existing root to simulate a restart
	mutate     func(*Config)
	beforeOpen func(dataDir string)
}

func newPrefsApp(t *testing.T, opts prefsAppOpts) (*App, *httptest.Server, Config) {
	t.Helper()
	root := opts.rootDir
	if root == "" {
		root = t.TempDir()
	}
	dataDir := filepath.Join(root, "data")
	shareDir := filepath.Join(root, "share")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(shareDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		DataDir:         dataDir,
		ShareDir:        shareDir,
		Listen:          "127.0.0.1:0",
		ProtocolDataDir: filepath.Join(dataDir, "protocol"),
		CSRF:            true,
		Desktop:         opts.desktop,
		WebListen:       "127.0.0.1:0",
	}
	if opts.mutate != nil {
		opts.mutate(&cfg)
	}
	if opts.beforeOpen != nil {
		opts.beforeOpen(cfg.DataDir)
	}
	log := quietLog(t, cfg.DataDir)
	prefs, err := OpenUISettings(cfg.DataDir, log)
	if err != nil {
		t.Fatalf("OpenUISettings: %v", err)
	}
	savedRoot := prefs.BackupRoot()
	res := resolveStartupBackupRoot(savedRoot, filepath.Join(cfg.ShareDir, "Backup"), cfg.DataDir, cfg.ProtocolDataDir, log)
	cfg.BackupRoot = res.Root
	cfg.XiaomiRoot = res.Layout.XiaomiRoot
	cfg.AppleRoot = res.Layout.AppleRoot
	cfg.uiSettings = prefs
	if res.Fallback {
		cfg.backupRootWarning = res.Warning
	} else if res.Warning != "" {
		cfg.backupRootWarning = res.Warning
	}
	if res.Fallback || (strings.TrimSpace(savedRoot) != "" && !sameBackupPath(savedRoot, res.Root)) {
		if serr := prefs.SetBackupRoot(res.Root); serr != nil {
			t.Fatalf("persist unified backup base: %v", serr)
		}
	}
	if serr := prefs.MigrateBackupLocations(func(p string) string {
		return basePathForStoredLocation(p, cfg.ShareDir)
	}); serr != nil {
		t.Fatalf("migrate legacy backup locations: %v", serr)
	}
	storage, err := NewStorageWithLayout(cfg.DataDir, res.Layout, log)
	if err != nil {
		t.Fatalf("NewStorageForBackupRoot: %v", err)
	}
	if _, serr := storage.Select(storage.ConfiguredRel(), true); serr != nil {
		t.Fatalf("select configured backup root: %v", serr)
	}
	storage.SyncFriendlyAliases()
	emptyDir := filepath.Join(root, "empty")
	if err := os.MkdirAll(emptyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sess := NewSessionManager(SessionConfig{
		Python:         cfg.Python,
		ProtocolDir:    cfg.ProtocolDir,
		DataDir:        cfg.ProtocolDataDir,
		PydepsDirs:     cfg.PydepsDirs,
		PublicRootFile: cfg.PublicRootFile,
		ExtraArgs:      cfg.ProtocolArgs,
		ExeDir:         emptyDir,
		Cwd:            emptyDir,
	}, log)
	app, err := NewApp(cfg, log, storage, sess)
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}
	srv := httptest.NewServer(app)
	app.SetListenAddr(srv.Listener.Addr().String())
	if cfg.Desktop {
		app.startWebService()
	}
	t.Cleanup(func() {
		app.BeginShutdown()
		app.stopWebService(1 * time.Second)
		srv.Close()
	})
	return app, srv, cfg
}

type treeEntry struct {
	Size int64
	SHA  string
}

func snapshotTree(t *testing.T, root string) map[string]treeEntry {
	t.Helper()
	out := map[string]treeEntry{}
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return rerr
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if d.IsDir() {
			out[rel] = treeEntry{Size: -1}
			return nil
		}
		f, oerr := os.Open(p)
		if oerr != nil {
			return oerr
		}
		h := sha256.New()
		n, cerr := io.Copy(h, f)
		_ = f.Close()
		if cerr != nil {
			return cerr
		}
		out[rel] = treeEntry{Size: n, SHA: hex.EncodeToString(h.Sum(nil))}
		return nil
	})
	if err != nil {
		t.Fatalf("snapshotTree(%s): %v", root, err)
	}
	return out
}

func writeTreeFile(t *testing.T, root, rel string, content []byte) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, content, 0o644); err != nil {
		t.Fatal(err)
	}
}

func locationsByID(t *testing.T, m map[string]any) map[string]map[string]any {
	t.Helper()
	raw, ok := m["locations"].([]any)
	if !ok {
		t.Fatalf("locations is not an array: %#v", m["locations"])
	}
	out := map[string]map[string]any{}
	for _, it := range raw {
		e, ok := it.(map[string]any)
		if !ok {
			t.Fatalf("location entry is not an object: %#v", it)
		}
		id, _ := e["id"].(string)
		out[id] = e
	}
	return out
}

func TestPreferencesDefaultsAndDeviceNameAPI(t *testing.T) {
	_, srv, cfg := newPrefsApp(t, prefsAppOpts{desktop: true})
	c := newTestClient(t, srv)

	// Writes need the CSRF headers.
	status, body, _ := c.json(http.MethodPut, "/api/v1/device/name", map[string]any{"displayName": "X"})
	if status != http.StatusForbidden || body["code"] != "csrf_required" {
		t.Fatalf("PUT device/name without CSRF = %d %v, want 403 csrf_required", status, body)
	}
	c.loadCSRF()

	status, m, _ := c.json(http.MethodGet, "/api/v1/preferences", nil)
	if status != http.StatusOK {
		t.Fatalf("GET preferences status = %d: %v", status, m)
	}
	wantDefault := sanitizeDefaultDisplayName(computerName())
	if m["displayName"] != wantDefault || m["defaultDisplayName"] != wantDefault {
		t.Fatalf("displayName/defaultDisplayName = %v/%v, want %q", m["displayName"], m["defaultDisplayName"], wantDefault)
	}
	if m["computerName"] != computerName() {
		t.Fatalf("computerName = %v, want %q", m["computerName"], computerName())
	}
	wantRoot := cfg.ShareDir
	if got, _ := m["backupRoot"].(string); got != wantRoot {
		t.Fatalf("backupRoot = %q, want %q", got, wantRoot)
	}
	if got, _ := m["backupRootCurrent"].(string); !sameBackupPath(got, wantRoot) {
		t.Fatalf("backupRootCurrent = %q, want %q", got, wantRoot)
	}
	if m["defaultBackupRoot"] != wantRoot || m["customBackupRoot"] != false || m["desktop"] != true || m["restartRequired"] != false {
		t.Fatalf("preferences defaults wrong: %v", m)
	}
	ws, _ := m["webService"].(map[string]any)
	if ws == nil || ws["enabled"] != false || ws["listening"] != false {
		t.Fatalf("webService defaults wrong: %#v", m["webService"])
	}
	if url, _ := ws["url"].(string); !strings.HasPrefix(url, "http://127.0.0.1:") || !strings.HasSuffix(url, appPrefix) {
		t.Fatalf("webService.url = %q", url)
	}

	path := filepath.Join(cfg.DataDir, uiSettingsFileName)
	before, _ := os.Stat(path)

	status, m, _ = c.json(http.MethodPut, "/api/v1/device/name", map[string]any{"displayName": "  机房 NAS  "})
	if status != http.StatusOK {
		t.Fatalf("PUT device/name = %d: %v", status, m)
	}
	if m["displayName"] != "机房 NAS" {
		t.Fatalf("PUT device/name response displayName = %v", m["displayName"])
	}
	raw := readUISettingsRaw(t, cfg.DataDir)
	settings := objField(t, raw, "settings")
	if settings["displayName"] != "机房 NAS" {
		t.Fatalf("ui-settings.json displayName = %#v", settings["displayName"])
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(path)
	if after.ModTime().UnixNano() == before.ModTime().UnixNano() {
		t.Fatal("mtime did not change after saving a new device name (protocol would miss it)")
	}
	if targets, _ := settings["broadcastTargets"].([]any); targets == nil {
		t.Fatalf("broadcastTargets lost after device-name write: %#v", settings)
	}

	// GET reflects the saved name; default remains the hostname.
	status, m, _ = c.json(http.MethodGet, "/api/v1/preferences", nil)
	if status != http.StatusOK || m["displayName"] != "机房 NAS" || m["defaultDisplayName"] != wantDefault {
		t.Fatalf("GET preferences after rename = %d %v", status, m)
	}

	// Exactly 32 runes is accepted.
	if status, m, _ = c.json(http.MethodPut, "/api/v1/device/name", map[string]any{"displayName": strings.Repeat("澎", 32)}); status != http.StatusOK {
		t.Fatalf("32-rune name rejected: %d %v", status, m)
	}
	for _, bad := range []string{"", "   ", strings.Repeat("a", 33), "bad\nname", "bad\x01name", "\t"} {
		status, m, _ = c.json(http.MethodPut, "/api/v1/device/name", map[string]any{"displayName": bad})
		if status != http.StatusBadRequest || m["code"] != "invalid_display_name" {
			t.Errorf("PUT device/name %q = %d %v, want 400 invalid_display_name", bad, status, m)
		}
	}
	// Invalid names must not have been saved.
	if got := objField(t, readUISettingsRaw(t, cfg.DataDir), "settings")["displayName"]; got != strings.Repeat("澎", 32) {
		t.Fatalf("invalid names overwrote the saved name: %#v", got)
	}
	// Wrong method is rejected.
	if status, _, _ = c.json(http.MethodPost, "/api/v1/device/name", map[string]any{"displayName": "x"}); status != http.StatusMethodNotAllowed {
		t.Fatalf("POST device/name status = %d, want 405", status)
	}
}

func TestBackupLocationsDefaultViewAndAddSwitchDesktop(t *testing.T) {
	app, srv, cfg := newPrefsApp(t, prefsAppOpts{desktop: true})
	c := newTestClient(t, srv)
	c.loadCSRF()
	def := cfg.ShareDir
	defID := locationID(def)

	// Put some real data in the default root; it must survive everything below.
	writeTreeFile(t, filepath.Join(def, "pengpaiback"), ".guicang-devices/dev-A/.AllBackup/20260101/a.bin", []byte("old data"))

	status, m, _ := c.json(http.MethodGet, "/api/v1/backup-locations", nil)
	if status != http.StatusOK {
		t.Fatalf("GET backup-locations = %d %v", status, m)
	}
	if m["current"] != def || m["desired"] != def || m["default"] != def || m["restartRequired"] != false {
		t.Fatalf("default locations view wrong: %v", m)
	}
	if got, _ := m["currentActive"].(string); !sameBackupPath(got, def) {
		t.Fatalf("currentActive = %q, want %q", got, def)
	}
	locs := locationsByID(t, m)
	entry := locs[defID]
	if entry == nil {
		t.Fatalf("default entry %s missing from %v", defID, locs)
	}
	if entry["path"] != def || entry["current"] != true || entry["active"] != true || entry["isDefault"] != true || entry["exists"] != true {
		t.Fatalf("default entry flags wrong: %v", entry)
	}
	if entry["label"] != defaultLocationLabel {
		t.Fatalf("default label = %v", entry["label"])
	}

	// Pick a new empty absolute directory outside the default root.
	target := filepath.Join(t.TempDir(), "新备份 位置", "手机备份")
	status, m, _ = c.json(http.MethodPost, "/api/v1/backup-locations", map[string]any{"path": target})
	if status != http.StatusOK {
		t.Fatalf("POST backup-locations = %d %v", status, m)
	}
	if m["ok"] != true || m["restartRequired"] != true || m["restartScheduled"] != true {
		t.Fatalf("add switch response flags wrong: %v", m)
	}
	if m["current"] != target || m["desired"] != target {
		t.Fatalf("desired root after switch = %v / %v, want %q", m["current"], m["desired"], target)
	}
	if got, _ := m["currentActive"].(string); !sameBackupPath(got, def) {
		t.Fatalf("currentActive before restart = %q, want old root %q", got, def)
	}
	loc, _ := m["location"].(map[string]any)
	if loc == nil || loc["path"] != target || loc["id"] != locationID(target) || loc["current"] != true || loc["active"] != false || loc["isDefault"] != false || loc["exists"] != true || loc["label"] != "手机备份" {
		t.Fatalf("location in add response wrong: %v", loc)
	}
	locs = locationsByID(t, m)
	if locs[defID]["active"] != true || locs[defID]["current"] != false || locs[defID]["isDefault"] != true {
		t.Fatalf("old default entry flags after switch wrong: %v", locs[defID])
	}
	if n := len(locs); n != 2 {
		t.Fatalf("locations count after add = %d, want 2: %v", n, locs)
	}

	// No hot swap: cfg/storage still serve the old root until restart.
	if app.cfg.BackupRoot != def {
		t.Fatalf("cfg.BackupRoot changed without restart: %q", app.cfg.BackupRoot)
	}
	if root, err := app.storage.SelectedRoot(); err != nil || !sameBackupPath(root, filepath.Join(def, "pengpaiback")) {
		t.Fatalf("storage active root changed without restart: %q %v", root, err)
	}
	if b, _ := os.ReadFile(filepath.Join(def, "pengpaiback", ".guicang-devices", "dev-A", ".AllBackup", "20260101", "a.bin")); string(b) != "old data" {
		t.Fatal("old default data was modified by switching")
	}

	// Restart signal written atomically for the desktop shell.
	sigPath := filepath.Join(cfg.DataDir, desktopRestartSignalName)
	sigRaw, err := os.ReadFile(sigPath)
	if err != nil {
		t.Fatalf("desktop restart signal not written: %v", err)
	}
	var sig desktopSignal
	if err := json.Unmarshal(sigRaw, &sig); err != nil {
		t.Fatalf("restart signal is not JSON: %v (%s)", err, sigRaw)
	}
	if sig.Reason != "backupRootChanged" || sig.PID != os.Getpid() {
		t.Fatalf("restart signal content = %+v", sig)
	}

	// Preferences view reflects desired vs active and the persisted file.
	status, pm, _ := c.json(http.MethodGet, "/api/v1/preferences", nil)
	if status != http.StatusOK {
		t.Fatalf("GET preferences = %d", status)
	}
	if pm["backupRoot"] != target || pm["customBackupRoot"] != true || pm["restartRequired"] != true || pm["desktop"] != true {
		t.Fatalf("preferences after switch wrong: %v", pm)
	}
	if got, _ := pm["backupRootCurrent"].(string); !sameBackupPath(got, def) {
		t.Fatalf("preferences.backupRootCurrent = %q, want active %q", got, def)
	}
	raw := readUISettingsRaw(t, cfg.DataDir)
	desktop := objField(t, raw, "desktop")
	if desktop["backupRoot"] != target {
		t.Fatalf("persisted desktop.backupRoot = %#v, want %q", desktop["backupRoot"], target)
	}
	if savedLocs, _ := desktop["locations"].([]any); len(savedLocs) != 2 {
		t.Fatalf("persisted locations = %v, want 2 entries", savedLocs)
	}

	// Restart: the same data dir now starts on the custom root, serving records.
	app2, srv2, cfg2 := newPrefsApp(t, prefsAppOpts{desktop: true, rootDir: filepath.Dir(cfg.DataDir)})
	if app2.cfg.BackupRoot != target {
		t.Fatalf("after restart cfg.BackupRoot = %q, want %q", app2.cfg.BackupRoot, target)
	}
	targetXiaomi := filepath.Join(target, "pengpaiback")
	if app2.storage.ShareDir() != target || app2.storage.SelectedRel() != "pengpaiback" {
		t.Fatalf("after restart storage share=%q selected=%q, want base=%q selected=pengpaiback", app2.storage.ShareDir(), app2.storage.SelectedRel(), target)
	}
	if root, err := app2.storage.SelectedRoot(); err != nil || !sameBackupPath(root, targetXiaomi) {
		t.Fatalf("after restart SelectedRoot = %q %v, want %q", root, err, targetXiaomi)
	}
	if app2.storage.BaseRoot() != target || !plainDirExists(filepath.Join(target, "apple")) {
		t.Fatalf("after restart base=%q apple root missing=%v", app2.storage.BaseRoot(), plainDirExists(filepath.Join(target, "apple")))
	}
	smb2 := newSMBRuntime(cfg2, app2.log)
	if !sameBackupPath(smb2.Info().Root, targetXiaomi) || smb2.Info().Directory != "pengpaiback" || smb2.shareDir != target {
		t.Fatalf("SMB runtime does not follow custom root after restart: %+v parent=%q", smb2.Info(), smb2.shareDir)
	}
	c2 := newTestClient(t, srv2)
	status, pm2, _ := c2.json(http.MethodGet, "/api/v1/preferences", nil)
	if status != http.StatusOK {
		t.Fatalf("GET preferences after restart = %d", status)
	}
	if pm2["backupRoot"] != target || pm2["customBackupRoot"] != true || pm2["restartRequired"] != false {
		t.Fatalf("preferences after restart wrong: %v", pm2)
	}
	if got, _ := pm2["backupRootCurrent"].(string); !sameBackupPath(got, target) {
		t.Fatalf("backupRootCurrent after restart = %q, want %q", got, target)
	}
	status, lm2, _ := c2.json(http.MethodGet, "/api/v1/backup-locations", nil)
	if status != http.StatusOK || lm2["restartRequired"] != false || lm2["current"] != target {
		t.Fatalf("backup-locations after restart = %d %v", status, lm2)
	}
	locs2 := locationsByID(t, lm2)
	if locs2[locationID(target)]["active"] != true || locs2[locationID(target)]["current"] != true {
		t.Fatalf("new root not active after restart: %v", locs2[locationID(target)])
	}
	if locs2[defID]["active"] != false || locs2[defID]["isDefault"] != true {
		t.Fatalf("old default flags after restart wrong: %v", locs2[defID])
	}
	// Old default data still exists untouched.
	if b, _ := os.ReadFile(filepath.Join(def, "pengpaiback", ".guicang-devices", "dev-A", ".AllBackup", "20260101", "a.bin")); string(b) != "old data" {
		t.Fatal("old default data lost after switching to custom root")
	}
}

func TestBackupLocationAddNonDesktopDoesNotSignal(t *testing.T) {
	app, srv, cfg := newPrefsApp(t, prefsAppOpts{desktop: false})
	c := newTestClient(t, srv)
	c.loadCSRF()
	target := filepath.Join(t.TempDir(), "OtherBackup")
	status, m, _ := c.json(http.MethodPost, "/api/v1/backup-locations", map[string]any{"path": target})
	if status != http.StatusOK || m["ok"] != true {
		t.Fatalf("POST backup-locations = %d %v", status, m)
	}
	if m["restartScheduled"] != false || m["restartRequired"] != true {
		t.Fatalf("non-desktop flags wrong: %v", m)
	}
	for _, name := range []string{desktopRestartSignalName, desktopRuntimeFileName, desktopQuitSignalName} {
		if _, err := os.Stat(filepath.Join(cfg.DataDir, name)); !os.IsNotExist(err) {
			t.Errorf("non-desktop mode created %s (err=%v)", name, err)
		}
	}
	if app.cfg.BackupRoot != cfg.ShareDir {
		t.Fatalf("non-desktop cfg.BackupRoot changed: %q", app.cfg.BackupRoot)
	}
	// A direct request to write the desktop restart signal must be refused too.
	if err := app.writeDesktopRestartSignal("test"); err == nil {
		t.Fatal("writeDesktopRestartSignal succeeded in non-desktop mode")
	}
	// preferences API reports desktop:false and the pending restart.
	status, pm, _ := c.json(http.MethodGet, "/api/v1/preferences", nil)
	if status != http.StatusOK || pm["desktop"] != false || pm["restartRequired"] != true || pm["backupRoot"] != target {
		t.Fatalf("non-desktop preferences = %d %v", status, pm)
	}
}

func TestBackupLocationValidationAndIdempotentSwitch(t *testing.T) {
	_, srv, cfg := newPrefsApp(t, prefsAppOpts{desktop: true})
	c := newTestClient(t, srv)
	c.loadCSRF()
	def := cfg.ShareDir
	existingFile := filepath.Join(t.TempDir(), "file.txt")
	if err := os.WriteFile(existingFile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	volRoot := filepath.VolumeName(cfg.DataDir) + `\`
	bad := map[string]string{
		"empty":           "",
		"relative":        `relative\backup`,
		"drive-root":      volRoot,
		"dotdot":          t.TempDir() + string(filepath.Separator) + "a" + string(filepath.Separator) + ".." + string(filepath.Separator) + "b",
		"existing-file":   existingFile,
		"data-dir":        cfg.DataDir,
		"inside-protocol": filepath.Join(cfg.ProtocolDataDir, "backup"),
		"nul":             "C:\\bad\x00path",
	}
	for name, p := range bad {
		status, m, _ := c.json(http.MethodPost, "/api/v1/backup-locations", map[string]any{"path": p})
		if status != http.StatusBadRequest || m["code"] != "invalid_path" {
			t.Errorf("%s: POST %q = %d %v, want 400 invalid_path", name, p, status, m)
		}
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir, desktopRestartSignalName)); !os.IsNotExist(err) {
		t.Fatal("invalid adds must not leave a restart signal")
	}
	// Too-long/control labels are rejected.
	if status, m, _ := c.json(http.MethodPost, "/api/v1/backup-locations", map[string]any{"path": filepath.Join(t.TempDir(), "a"), "label": "bad\nlabel"}); status != http.StatusBadRequest || m["code"] != "invalid_label" {
		t.Fatalf("bad label accepted: %d %v", status, m)
	}

	// Re-adding the default root is an idempotent success without a restart.
	status, m, _ := c.json(http.MethodPost, "/api/v1/backup-locations", map[string]any{"path": def})
	if status != http.StatusOK || m["ok"] != true || m["restartRequired"] != false || m["restartScheduled"] != false {
		t.Fatalf("re-add default = %d %v", status, m)
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir, desktopRestartSignalName)); !os.IsNotExist(err) {
		t.Fatal("idempotent add wrote a restart signal")
	}

	// Missing path -> 400 bad_json; non-JSON body -> 400; wrong method -> 405.
	if status, m, _ := c.json(http.MethodPost, "/api/v1/backup-locations", map[string]any{}); status != http.StatusBadRequest || m["code"] != "invalid_path" {
		t.Fatalf("POST without path = %d %v", status, m)
	}
	if status, _, _ := c.json(http.MethodDelete, "/api/v1/backup-locations", nil); status != http.StatusMethodNotAllowed {
		t.Fatalf("DELETE collection status = %d, want 405", status)
	}
	if status, _, hdr := c.json(http.MethodGet, "/api/v1/backup-locations/nope", nil); status != http.StatusMethodNotAllowed || !strings.Contains(hdr.Get("Allow"), http.MethodDelete) {
		t.Fatalf("GET item status = %d Allow=%q, want 405 with Allow: DELETE", status, hdr.Get("Allow"))
	}
	if status, _, _ := c.json(http.MethodDelete, "/api/v1/backup-locations/a/b?deleteFiles=false", nil); status != http.StatusNotFound {
		t.Fatalf("DELETE nested item path status = %d, want 404", status)
	}
	// CSRF is enforced for POST.
	c2 := newTestClient(t, srv)
	if status, m, _ := c2.json(http.MethodPost, "/api/v1/backup-locations", map[string]any{"path": filepath.Join(t.TempDir(), "x")}); status != http.StatusForbidden || m["code"] != "csrf_required" {
		t.Fatalf("POST without CSRF = %d %v", status, m)
	}
}

func TestBackupLocationsRejectWhileSessionRunning(t *testing.T) {
	app, srv, cfg := newPrefsApp(t, prefsAppOpts{desktop: true})
	c := newTestClient(t, srv)
	c.loadCSRF()

	app.session.mu.Lock()
	app.session.st.Running = true
	app.session.mu.Unlock()

	target := filepath.Join(t.TempDir(), "WhileBusy")
	status, m, _ := c.json(http.MethodPost, "/api/v1/backup-locations", map[string]any{"path": target, "migrate": true})
	if status != http.StatusConflict || m["code"] != "backup_in_progress" {
		t.Fatalf("switch while session running = %d %v, want 409 backup_in_progress", status, m)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatal("busy rejection must not create the target directory")
	}
	if raw := readUISettingsRaw(t, cfg.DataDir); objField(t, raw, "desktop")["backupRoot"] != "" {
		t.Fatalf("busy rejection changed backupRoot: %v", objField(t, raw, "desktop")["backupRoot"])
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir, desktopRestartSignalName)); !os.IsNotExist(err) {
		t.Fatal("busy rejection wrote a restart signal")
	}
	// Adding a bookmark without switching or migrating is still allowed.
	bookmark := filepath.Join(t.TempDir(), "Bookmark")
	status, m, _ = c.json(http.MethodPost, "/api/v1/backup-locations", map[string]any{"path": bookmark, "activate": false})
	if status != http.StatusOK || m["ok"] != true || m["restartRequired"] != false {
		t.Fatalf("activate:false while running = %d %v", status, m)
	}
	app.session.mu.Lock()
	app.session.st.Running = false
	app.session.mu.Unlock()
}

func TestBackupLocationAddActivateFalseAndDeleteListOnly(t *testing.T) {
	_, srv, cfg := newPrefsApp(t, prefsAppOpts{desktop: true})
	c := newTestClient(t, srv)
	c.loadCSRF()
	def := cfg.ShareDir

	other := filepath.Join(t.TempDir(), "SavedOnly")
	writeTreeFile(t, other, "keep/record.bin", []byte("do not delete me"))
	status, m, _ := c.json(http.MethodPost, "/api/v1/backup-locations", map[string]any{"path": other, "label": "第二位置", "activate": false})
	if status != http.StatusOK || m["ok"] != true {
		t.Fatalf("POST activate:false = %d %v", status, m)
	}
	if m["current"] != def || m["restartRequired"] != false || m["restartScheduled"] != false {
		t.Fatalf("activate:false changed the current root: %v", m)
	}
	entry, _ := m["location"].(map[string]any)
	if entry == nil || entry["current"] != false || entry["active"] != false || entry["isDefault"] != false || entry["label"] != "第二位置" || entry["exists"] != true {
		t.Fatalf("bookmark entry wrong: %v", entry)
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir, desktopRestartSignalName)); !os.IsNotExist(err) {
		t.Fatal("activate:false wrote a restart signal")
	}
	if raw := readUISettingsRaw(t, cfg.DataDir); objField(t, raw, "desktop")["backupRoot"] != "" {
		t.Fatalf("activate:false changed persisted backupRoot: %v", objField(t, raw, "desktop")["backupRoot"])
	}
	// Label update on an existing entry.
	status, m, _ = c.json(http.MethodPost, "/api/v1/backup-locations", map[string]any{"path": other, "label": "改名位置", "activate": false})
	if status != http.StatusOK {
		t.Fatalf("label update = %d %v", status, m)
	}
	if e, _ := m["location"].(map[string]any); e["label"] != "改名位置" {
		t.Fatalf("label not updated: %v", e)
	}
	id := locationID(other)

	// Remove from list only: disk untouched.
	status, m, _ = c.json(http.MethodDelete, "/api/v1/backup-locations/"+id+"?deleteFiles=false&confirm=false", nil)
	if status != http.StatusOK || m["ok"] != true || m["deletedFiles"] != false || m["path"] != other || m["removed"] != true {
		t.Fatalf("list-only delete = %d %v", status, m)
	}
	if _, ok := locationsByID(t, m)[id]; ok {
		t.Fatalf("entry %s still listed after list-only delete", id)
	}
	if b, err := os.ReadFile(filepath.Join(other, "keep", "record.bin")); err != nil || string(b) != "do not delete me" {
		t.Fatalf("list-only delete touched disk: %q %v", b, err)
	}
	// Deleting an unknown id is 404.
	if status, m, _ := c.json(http.MethodDelete, "/api/v1/backup-locations/000000000000?deleteFiles=false", nil); status != http.StatusNotFound || m["code"] != "location_not_found" {
		t.Fatalf("delete unknown id = %d %v", status, m)
	}
}

func TestBackupLocationsProtectedFromRemoval(t *testing.T) {
	_, srv, cfg := newPrefsApp(t, prefsAppOpts{desktop: true})
	c := newTestClient(t, srv)
	c.loadCSRF()
	def := cfg.ShareDir
	defID := locationID(def)

	// Default == current == active: never removable/deletable.
	for _, q := range []string{"?deleteFiles=false&confirm=false", "?deleteFiles=true&confirm=true"} {
		status, m, _ := c.json(http.MethodDelete, "/api/v1/backup-locations/"+defID+q, nil)
		if status != http.StatusConflict || m["code"] != "location_protected" {
			t.Errorf("DELETE default %s = %d %v, want 409 location_protected", q, status, m)
		}
	}
	if !plainDirExists(def) {
		t.Fatal("protected default root was deleted")
	}

	// Switch to B without restarting: B is desired/current, default is active.
	b := filepath.Join(t.TempDir(), "B")
	writeTreeFile(t, b, "b.bin", []byte("bbb"))
	status, m, _ := c.json(http.MethodPost, "/api/v1/backup-locations", map[string]any{"path": b})
	if status != http.StatusOK {
		t.Fatalf("switch to B = %d %v", status, m)
	}
	bID := locationID(b)
	for _, q := range []string{"?deleteFiles=false&confirm=false", "?deleteFiles=true&confirm=true"} {
		if status, m, _ := c.json(http.MethodDelete, "/api/v1/backup-locations/"+bID+q, nil); status != http.StatusConflict || m["code"] != "location_protected" {
			t.Errorf("DELETE current-desired %s = %d %v, want protected", q, status, m)
		}
		if status, m, _ := c.json(http.MethodDelete, "/api/v1/backup-locations/"+defID+q, nil); status != http.StatusConflict || m["code"] != "location_protected" {
			t.Errorf("DELETE active-but-not-desired %s = %d %v, want protected", q, status, m)
		}
	}
	if _, err := os.Stat(filepath.Join(b, "b.bin")); err != nil {
		t.Fatalf("current desired B was touched: %v", err)
	}

	// Saved custom entry that is neither current nor active is removable.
	old := filepath.Join(t.TempDir(), "OldSaved")
	writeTreeFile(t, old, "old.bin", []byte("old"))
	if status, m, _ := c.json(http.MethodPost, "/api/v1/backup-locations", map[string]any{"path": old, "activate": false}); status != http.StatusOK {
		t.Fatalf("save OldSaved = %d %v", status, m)
	}
	// Adding the share root itself is allowed, but deleting it is not: it
	// contains the default/current backup roots.
	shareRoot := cfg.ShareDir
	if status, m, _ := c.json(http.MethodPost, "/api/v1/backup-locations", map[string]any{"path": shareRoot, "activate": false}); status != http.StatusOK {
		t.Fatalf("save share root = %d %v", status, m)
	}
	if status, m, _ := c.json(http.MethodDelete, "/api/v1/backup-locations/"+locationID(shareRoot)+"?deleteFiles=true&confirm=true", nil); status != http.StatusConflict || m["code"] != "location_protected" {
		t.Fatalf("DELETE ancestor-of-backup-root = %d %v, want 409 location_protected", status, m)
	}
	if !plainDirExists(def) || !plainDirExists(filepath.Join(shareRoot, "pengpaiback")) {
		t.Fatal("ancestor guard failed; backup root was deleted")
	}
}

func TestBackupLocationDeleteFilesGuardsAndCounts(t *testing.T) {
	_, srv, cfg := newPrefsApp(t, prefsAppOpts{desktop: true})
	c := newTestClient(t, srv)
	c.loadCSRF()
	def := cfg.ShareDir

	a := filepath.Join(t.TempDir(), "ToDelete")
	writeTreeFile(t, a, "a.bin", make([]byte, 100))
	writeTreeFile(t, a, "sub/b.bin", []byte("1234567"))
	writeTreeFile(t, a, "sub/deeper/empty.txt", nil)
	writeTreeFile(t, a, ".guicang-trash/trash.bin", []byte("trash"))
	writeTreeFile(t, a, "相册/照片 1.jpg", []byte("jpeg"))
	if err := os.MkdirAll(filepath.Join(a, "empty-dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	before := snapshotTree(t, a)
	// Save the custom entry (not current). The target must already exist and is
	// validated by POST.
	if status, m, _ := c.json(http.MethodPost, "/api/v1/backup-locations", map[string]any{"path": a, "activate": false}); status != http.StatusOK {
		t.Fatalf("save A = %d %v", status, m)
	}
	aID := locationID(a)
	// Snapshotting must not have changed the tree.
	after := snapshotTree(t, a)
	if len(before) != len(after) {
		t.Fatalf("tree changed before delete: %d vs %d", len(before), len(after))
	}

	// deleteFiles=true without confirm=true is refused and leaves the folder.
	status, m, _ := c.json(http.MethodDelete, "/api/v1/backup-locations/"+aID+"?deleteFiles=true&confirm=false", nil)
	if status != http.StatusBadRequest || m["code"] != "confirm_required" {
		t.Fatalf("delete without confirm = %d %v, want 400 confirm_required", status, m)
	}
	if !plainDirExists(a) {
		t.Fatal("folder deleted without confirm=true")
	}
	// Missing confirm parameter behaves the same.
	if status, m, _ = c.json(http.MethodDelete, "/api/v1/backup-locations/"+aID+"?deleteFiles=true", nil); status != http.StatusBadRequest || m["code"] != "confirm_required" {
		t.Fatalf("delete without confirm param = %d %v", status, m)
	}

	// Explicit guarded recursive delete.
	status, m, _ = c.json(http.MethodDelete, "/api/v1/backup-locations/"+aID+"?deleteFiles=true&confirm=true", nil)
	if status != http.StatusOK {
		t.Fatalf("delete with confirm = %d %v", status, m)
	}
	if m["ok"] != true || m["deletedFiles"] != true || m["path"] != a || m["removed"] != true {
		t.Fatalf("delete response wrong: %v", m)
	}
	// 5 files; bytes = 100 + 7 + 0 + 5 + 4.
	if m["files"] != float64(5) || m["bytes"] != float64(116) {
		t.Fatalf("delete counts = files %v bytes %v, want 5 / 116", m["files"], m["bytes"])
	}
	if _, err := os.Lstat(a); !os.IsNotExist(err) {
		t.Fatalf("folder still exists after confirmed delete: %v", err)
	}
	if _, ok := locationsByID(t, m)[aID]; ok {
		t.Fatal("deleted location still in listing")
	}
	// Default root and its data untouched.
	if !plainDirExists(def) {
		t.Fatal("default root was removed by deleting another saved location")
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir, desktopRestartSignalName)); !os.IsNotExist(err) {
		t.Fatal("deleting a non-current location wrote a restart signal")
	}

	// Deleting a saved entry whose folder is already gone succeeds, drops the
	// entry, and reports deletedFiles=false / missing=true.
	gone := filepath.Join(t.TempDir(), "Gone")
	if err := os.MkdirAll(gone, 0o755); err != nil {
		t.Fatal(err)
	}
	if status, m, _ := c.json(http.MethodPost, "/api/v1/backup-locations", map[string]any{"path": gone, "activate": false}); status != http.StatusOK {
		t.Fatalf("save gone = %d %v", status, m)
	}
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}
	status, m, _ = c.json(http.MethodDelete, "/api/v1/backup-locations/"+locationID(gone)+"?deleteFiles=true&confirm=true", nil)
	if status != http.StatusOK || m["ok"] != true || m["deletedFiles"] != false || m["missing"] != true {
		t.Fatalf("delete missing folder = %d %v", status, m)
	}
	if _, ok := locationsByID(t, m)[locationID(gone)]; ok {
		t.Fatal("missing-folder entry still listed")
	}
}

func TestBackupDeleteRefusesReparsePoint(t *testing.T) {
	_, srv, cfg := newPrefsApp(t, prefsAppOpts{desktop: true})
	c := newTestClient(t, srv)
	c.loadCSRF()
	victim := filepath.Join(t.TempDir(), "victim")
	writeTreeFile(t, victim, "precious.txt", []byte("must survive"))
	link := filepath.Join(t.TempDir(), "linked-location")
	if err := os.MkdirAll(link, 0o755); err != nil {
		t.Fatal(err)
	}
	if status, m, _ := c.json(http.MethodPost, "/api/v1/backup-locations", map[string]any{"path": link, "activate": false}); status != http.StatusOK {
		t.Fatalf("save link path = %d %v", status, m)
	}
	// Replace the saved plain directory with a junction pointing at the victim.
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if !makeJunction(t, link, victim) {
		t.Skip("junction creation not permitted in this environment")
	}
	status, m, _ := c.json(http.MethodDelete, "/api/v1/backup-locations/"+locationID(link)+"?deleteFiles=true&confirm=true", nil)
	if status != http.StatusConflict {
		t.Fatalf("delete junction target = %d %v, want 409", status, m)
	}
	if b, err := os.ReadFile(filepath.Join(victim, "precious.txt")); err != nil || string(b) != "must survive" {
		t.Fatalf("junction target was modified: %q %v", b, err)
	}
	// The link path may remain saved; importantly the victim was not followed.
	_ = cfg
}

func TestBackupMigrationCopiesVerifiesAndKeepsSource(t *testing.T) {
	app, srv, cfg := newPrefsApp(t, prefsAppOpts{desktop: true})
	c := newTestClient(t, srv)
	c.loadCSRF()
	def := cfg.ShareDir
	// Realistic backup tree in the default base's canonical Xiaomi root.
	srcXiaomi := filepath.Join(def, "pengpaiback")
	writeTreeFile(t, srcXiaomi, ".guicang-devices/Mi 12S--a1b2c3d4e5f6/.AllBackup/20261213_223000/descript.xml", []byte("<backup/>"))
	writeTreeFile(t, srcXiaomi, ".guicang-devices/Mi 12S--a1b2c3d4e5f6/.AllBackup/20261213_223000/相册/照片 1.jpg", []byte("JPEGDATA-你好"))
	writeTreeFile(t, srcXiaomi, ".guicang-trash/old/trash.bin", make([]byte, 333))
	writeTreeFile(t, srcXiaomi, "extra-root-file.txt", []byte("root content"))
	if err := os.MkdirAll(filepath.Join(srcXiaomi, "empty-folder"), 0o755); err != nil {
		t.Fatal(err)
	}
	source := snapshotTree(t, srcXiaomi)
	var wantFiles, wantBytes int64
	for _, e := range source {
		if e.Size >= 0 {
			wantFiles++
			wantBytes += e.Size
		}
	}

	target := filepath.Join(t.TempDir(), "Migrated Target")
	status, m, _ := c.json(http.MethodPost, "/api/v1/backup-locations", map[string]any{"path": target, "migrate": true})
	if status != http.StatusOK {
		t.Fatalf("migrate POST = %d %v", status, m)
	}
	if m["ok"] != true || m["restartRequired"] != true || m["restartScheduled"] != true {
		t.Fatalf("migrate response flags = %v", m)
	}
	mig, _ := m["migrated"].(map[string]any)
	if mig == nil {
		t.Fatalf("migrated summary missing: %v", m)
	}
	if mig["files"] != float64(wantFiles) || mig["bytes"] != float64(wantBytes) || mig["verified"] != true {
		t.Fatalf("migrated summary = %v, want files=%d bytes=%d verified", mig, wantFiles, wantBytes)
	}
	if got, _ := mig["source"].(string); !sameBackupPath(got, def) {
		t.Fatalf("migrated.source = %q, want %q", got, def)
	}
	if mig["target"] != target {
		t.Fatalf("migrated.target = %v", mig["target"])
	}

	// Target's pengpaiback root contains the complete tree; source is preserved.
	gotTarget := snapshotTree(t, filepath.Join(target, "pengpaiback"))
	gotSource := snapshotTree(t, srcXiaomi)
	if len(gotTarget) != len(source) {
		t.Fatalf("target entries = %d, want %d\n%v", len(gotTarget), len(source), gotTarget)
	}
	for rel, want := range source {
		got, ok := gotTarget[rel]
		if !ok {
			t.Errorf("target is missing %q", rel)
			continue
		}
		if got != want {
			t.Errorf("target %q = %+v, want %+v", rel, got, want)
		}
		if gs, ok := gotSource[rel]; !ok || gs != want {
			t.Errorf("source %q changed during migration: %+v", rel, gs)
		}
	}
	// No staging directory left inside the target's Xiaomi root.
	for _, e := range mustReadDir(t, filepath.Join(target, "pengpaiback")) {
		if strings.HasPrefix(e.Name(), ".pengpai-migration-") {
			t.Fatalf("staging directory left behind: %s", e.Name())
		}
	}
	// The old root is still the active one until restart.
	if root, err := app.storage.SelectedRoot(); err != nil || !sameBackupPath(root, srcXiaomi) {
		t.Fatalf("active root changed immediately after migration: %q %v", root, err)
	}
	if !plainDirExists(filepath.Join(target, "apple")) {
		t.Fatal("migration did not prepare the target apple root")
	}
}

func mustReadDir(t *testing.T, dir string) []os.DirEntry {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", dir, err)
	}
	return entries
}

func TestBackupMigrationRefusesNonEmptyTargetAndNestedTargets(t *testing.T) {
	_, srv, cfg := newPrefsApp(t, prefsAppOpts{desktop: true})
	c := newTestClient(t, srv)
	c.loadCSRF()
	def := cfg.ShareDir
	srcXiaomi := filepath.Join(def, "pengpaiback")
	writeTreeFile(t, srcXiaomi, ".guicang-devices/dev/.AllBackup/r/a.bin", []byte("source-data"))

	// Non-empty target: reject with 409, leave both trees and prefs untouched.
	nonEmpty := filepath.Join(t.TempDir(), "NonEmpty")
	writeTreeFile(t, nonEmpty, "keep.bin", []byte("existing target file"))
	writeTreeFile(t, nonEmpty, "nested/a.bin", []byte("another"))
	beforeTarget := snapshotTree(t, nonEmpty)
	status, m, _ := c.json(http.MethodPost, "/api/v1/backup-locations", map[string]any{"path": nonEmpty, "migrate": true})
	if status != http.StatusConflict || m["code"] != "target_not_empty" {
		t.Fatalf("migrate into non-empty target = %d %v, want 409 target_not_empty", status, m)
	}
	diff := snapshotTree(t, nonEmpty)
	if len(diff) != len(beforeTarget) {
		t.Fatalf("non-empty target was modified: %v -> %v", beforeTarget, diff)
	}
	for rel, want := range beforeTarget {
		if got := diff[rel]; got != want {
			t.Fatalf("target file %q clobbered: %+v -> %+v", rel, want, got)
		}
	}
	if raw := readUISettingsRaw(t, cfg.DataDir); objField(t, raw, "desktop")["backupRoot"] != "" {
		t.Fatalf("failed migration changed backupRoot: %v", objField(t, raw, "desktop")["backupRoot"])
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir, desktopRestartSignalName)); !os.IsNotExist(err) {
		t.Fatal("failed migration wrote a restart signal")
	}
	if _, ok := locationsByID(t, mustLocations(t, c))[locationID(nonEmpty)]; ok {
		t.Fatal("failed migration still saved the target location")
	}
	// Source untouched.
	if b, err := os.ReadFile(filepath.Join(srcXiaomi, ".guicang-devices", "dev", ".AllBackup", "r", "a.bin")); err != nil || string(b) != "source-data" {
		t.Fatalf("source changed after refused migration: %q %v", b, err)
	}

	// Target nested inside the source tree is rejected.
	nested := filepath.Join(def, "nested-target")
	status, m, _ = c.json(http.MethodPost, "/api/v1/backup-locations", map[string]any{"path": nested, "migrate": true})
	if status != http.StatusBadRequest || m["code"] != "invalid_path" {
		t.Fatalf("migrate into nested target = %d %v, want 400 invalid_path", status, m)
	}
	if _, err := os.Stat(nested); !os.IsNotExist(err) {
		t.Fatal("nested target directory was created before rejection")
	}
	// Target that contains the source/app data (an ancestor of the base) is
	// rejected too.
	status, m, _ = c.json(http.MethodPost, "/api/v1/backup-locations", map[string]any{"path": filepath.Dir(cfg.ShareDir), "migrate": true})
	if status != http.StatusBadRequest || m["code"] != "invalid_path" {
		t.Fatalf("migrate into ancestor of source = %d %v, want 400 invalid_path", status, m)
	}

	// Migration into an existing EMPTY directory works (activate:false -> saved only).
	emptyTarget := filepath.Join(t.TempDir(), "EmptyTarget")
	if err := os.MkdirAll(emptyTarget, 0o755); err != nil {
		t.Fatal(err)
	}
	status, m, _ = c.json(http.MethodPost, "/api/v1/backup-locations", map[string]any{"path": emptyTarget, "migrate": true, "activate": false})
	if status != http.StatusOK || m["ok"] != true {
		t.Fatalf("migrate into empty dir = %d %v", status, m)
	}
	if m["restartRequired"] != false || m["restartScheduled"] != false {
		t.Fatalf("activate:false migration flags wrong: %v", m)
	}
	if b, _ := os.ReadFile(filepath.Join(emptyTarget, "pengpaiback", ".guicang-devices", "dev", ".AllBackup", "r", "a.bin")); string(b) != "source-data" {
		t.Fatal("activate:false migration did not copy the tree")
	}
	if _, err := os.Stat(filepath.Join(emptyTarget, "pengpaiback", "nested-target")); !os.IsNotExist(err) {
		t.Fatal("rejected nested target content leaked into a later migration")
	}
	// Source preserved throughout.
	if !plainDirExists(filepath.Join(srcXiaomi, ".guicang-devices", "dev")) {
		t.Fatal("source was removed by migration")
	}
}
func mustLocations(t *testing.T, c *testClient) map[string]any {
	t.Helper()
	status, m, _ := c.json(http.MethodGet, "/api/v1/backup-locations", nil)
	if status != http.StatusOK {
		t.Fatalf("GET backup-locations = %d %v", status, m)
	}
	return m
}

func TestPickFolderInjected(t *testing.T) {
	app, srv, _ := newPrefsApp(t, prefsAppOpts{desktop: true})
	c := newTestClient(t, srv)
	c.loadCSRF()

	picked := filepath.Join(t.TempDir(), "Picked Folder")
	app.pickFolder = func() (string, bool, error) { return picked, false, nil }
	status, m, _ := c.json(http.MethodPost, "/api/v1/backup-locations/pick-folder", map[string]any{})
	if status != http.StatusOK || m["path"] != picked || m["cancelled"] != false {
		t.Fatalf("pick-folder picked = %d %v", status, m)
	}

	app.pickFolder = func() (string, bool, error) { return "", true, nil }
	status, m, _ = c.json(http.MethodPost, "/api/v1/backup-locations/pick-folder", nil)
	if status != http.StatusOK || m["cancelled"] != true {
		t.Fatalf("pick-folder cancelled = %d %v", status, m)
	}

	app.pickFolder = func() (string, bool, error) { return "", false, errors.New("powershell boom") }
	status, m, _ = c.json(http.MethodPost, "/api/v1/backup-locations/pick-folder", map[string]any{})
	if status != http.StatusBadGateway || m["code"] != "picker_failed" || !strings.Contains(m["message"].(string), "powershell boom") {
		t.Fatalf("pick-folder error = %d %v", status, m)
	}

	// An error must never be reported as success/cancel; and the picker must not
	// be invoked at all without CSRF headers.
	called := false
	app.pickFolder = func() (string, bool, error) { called = true; return picked, false, nil }
	c2 := newTestClient(t, srv)
	if status, m, _ := c2.json(http.MethodPost, "/api/v1/backup-locations/pick-folder", map[string]any{}); status != http.StatusForbidden || m["code"] != "csrf_required" {
		t.Fatalf("pick-folder without CSRF = %d %v", status, m)
	}
	if called {
		t.Fatal("picker was launched without CSRF headers")
	}
}

func TestCapabilitiesAndHealthExposeDesktopFeatures(t *testing.T) {
	_, srv, _ := newPrefsApp(t, prefsAppOpts{desktop: true})
	c := newTestClient(t, srv)
	status, caps, _ := c.json(http.MethodGet, "/api/v1/capabilities", nil)
	if status != http.StatusOK {
		t.Fatalf("capabilities = %d", status)
	}
	features, _ := caps["features"].(map[string]any)
	for _, key := range []string{"desktop", "preferences", "deviceNameEditable", "backupLocations", "webService"} {
		if _, ok := features[key]; !ok {
			t.Errorf("capabilities.features missing %q: %v", key, features)
		}
	}
	if features["desktop"] != true || features["preferences"] != true || features["backupLocations"] != true || features["webService"] != true || features["deviceNameEditable"] != true {
		t.Fatalf("capabilities.features values wrong: %v", features)
	}
	endpoints, _ := caps["endpoints"].([]any)
	joined := ""
	for _, e := range endpoints {
		joined += e.(string) + "\n"
	}
	for _, want := range []string{"/api/v1/preferences", "PUT /api/v1/device/name", "GET /api/v1/backup-locations", "POST /api/v1/backup-locations", "pick-folder", "DELETE /api/v1/backup-locations/{id}", "/api/v1/web-service"} {
		if !strings.Contains(joined, want) {
			t.Errorf("capabilities.endpoints missing %q", want)
		}
	}
	status, health, _ := c.json(http.MethodGet, "/api/v1/health", nil)
	if status != http.StatusOK || health["desktop"] != true {
		t.Fatalf("health desktop = %d %v", status, health["desktop"])
	}
	ws, _ := health["webService"].(map[string]any)
	if ws == nil || ws["enabled"] != false || ws["listening"] != false {
		t.Fatalf("health.webService = %v", health["webService"])
	}
}

func TestCapabilitiesNonDesktopReportsDesktopFalse(t *testing.T) {
	_, srv, _ := newPrefsApp(t, prefsAppOpts{desktop: false})
	c := newTestClient(t, srv)
	_, caps, _ := c.json(http.MethodGet, "/api/v1/capabilities", nil)
	features, _ := caps["features"].(map[string]any)
	if features["desktop"] != false || features["preferences"] != true {
		t.Fatalf("non-desktop features = %v", features)
	}
	_, pm, _ := c.json(http.MethodGet, "/api/v1/preferences", nil)
	if pm["desktop"] != false {
		t.Fatalf("non-desktop preferences.desktop = %v", pm["desktop"])
	}
}
