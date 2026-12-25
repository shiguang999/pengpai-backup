package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func mustWriteFile(t *testing.T, p string, content []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(p), err)
	}
	if err := os.WriteFile(p, content, 0o644); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
}

// newUnifiedStorage builds managed unified storage under a fresh temp base and
// creates the canonical Xiaomi device dir "Xiaomi 15 Ultra--eb8a6971fb1d" with
// one complete record.
func newUnifiedStorage(t *testing.T) (*Storage, string, string, *AppLog) {
	t.Helper()
	root := t.TempDir()
	base := filepath.Join(root, "Pengpai")
	recDir := filepath.Join(base, "pengpaiback", devicesDirName, "Xiaomi 15 Ultra--eb8a6971fb1d", ".AllBackup", "20261213_223000")
	mustWriteFile(t, filepath.Join(recDir, "descript.xml"), []byte("<backup/>"))
	mustWriteFile(t, filepath.Join(recDir, "相册", "photo 1.jpg"), []byte("JPEGDATA"))
	mustWriteFile(t, filepath.Join(recDir, "end"), nil)
	dataDir := filepath.Join(root, "data")
	log := quietLog(t, filepath.Join(dataDir, "logs"))
	st, err := NewStorageForBackupRoot(dataDir, base, log)
	if err != nil {
		t.Fatalf("NewStorageForBackupRoot: %v", err)
	}
	if _, err := st.Select(st.ConfiguredRel(), true); err != nil {
		t.Fatalf("select configured root: %v", err)
	}
	return st, base, root, log
}

func TestUnifiedLayoutDerivesXiaomiAndAppleRoots(t *testing.T) {
	st, base, _, _ := newUnifiedStorage(t)
	xiaomi := filepath.Join(base, "pengpaiback")
	apple := filepath.Join(base, "apple")
	layout := st.EffectiveLayout()
	if layout.BaseRoot != base || layout.XiaomiRoot != xiaomi || layout.AppleRoot != apple || layout.LegacyXiaomiRoot {
		t.Fatalf("layout = %+v, want base=%q xiaomi=%q apple=%q", layout, base, xiaomi, apple)
	}
	if st.ShareDir() != base || st.BaseRoot() != base {
		t.Fatalf("base accessors: ShareDir=%q BaseRoot=%q want %q", st.ShareDir(), st.BaseRoot(), base)
	}
	if got, err := st.XiaomiRoot(); err != nil || got != xiaomi {
		t.Fatalf("XiaomiRoot = %q %v", got, err)
	}
	if got, err := st.AppleRoot(); err != nil || got != apple {
		t.Fatalf("AppleRoot = %q %v", got, err)
	}
	if got, err := st.SelectedRoot(); err != nil || got != xiaomi {
		t.Fatalf("SelectedRoot = %q %v, want Xiaomi root %q", got, err, xiaomi)
	}
	for _, d := range []string{xiaomi, filepath.Join(xiaomi, devicesDirName), apple} {
		if !plainDirExists(d) {
			t.Fatalf("platform dir missing after startup: %s", d)
		}
	}
	// Config-style derive from a native.7 saved child root maps to the parent base.
	l, err := deriveBackupLayout(xiaomi)
	if err != nil || l.BaseRoot != base || l.XiaomiRoot != xiaomi || l.AppleRoot != apple {
		t.Fatalf("deriveBackupLayout(child) = %+v err=%v", l, err)
	}
}

func TestFriendlyAliasXiaomiCreatedQueriedAndNotDoubleCounted(t *testing.T) {
	if runtime.GOOS != "windows" && runtime.GOOS != "linux" {
		t.Skip("alias primitives covered on windows/linux")
	}
	st, base, _, _ := newUnifiedStorage(t)
	xiaomi := filepath.Join(base, "pengpaiback")
	canonical := filepath.Join(xiaomi, devicesDirName, "Xiaomi 15 Ultra--eb8a6971fb1d")
	alias := filepath.Join(xiaomi, "Xiaomi 15 Ultra")

	// Missing before sync, created by sync as a directory link to the canonical dir.
	if _, err := os.Lstat(alias); !os.IsNotExist(err) {
		t.Fatalf("alias exists before sync: %v", err)
	}
	st.SyncFriendlyAliases()
	info, err := os.Lstat(alias)
	if err != nil {
		t.Fatalf("friendly alias not created: %v", err)
	}
	if !isLinkOrReparse(info) {
		t.Fatalf("alias is not a link/reparse point: mode=%v", info.Mode())
	}
	if st, serr := os.Stat(alias); serr != nil || !st.IsDir() {
		t.Fatalf("alias does not resolve to a directory: %v", serr)
	}
	target, ok := readAliasTarget(alias)
	if !ok || !sameAliasTarget(target, canonical) {
		t.Fatalf("alias target = %q ok=%v, want %q", target, ok, canonical)
	}
	// Reading through the friendly dir reaches the real backup data.
	if b, rerr := os.ReadFile(filepath.Join(alias, ".AllBackup", "20261213_223000", "相册", "photo 1.jpg")); rerr != nil || string(b) != "JPEGDATA" {
		t.Fatalf("data through alias = %q %v", b, rerr)
	}

	// Records scan canonical .guicang-devices only: the alias must not duplicate
	// devices or records.
	rv := st.RecordsView("", "", "")
	if len(rv.Devices) != 1 || len(rv.Records) != 1 || rv.Summary.Records != 1 || rv.Summary.Devices != 1 {
		t.Fatalf("records scan double-counted alias: devices=%d records=%d summary=%+v", len(rv.Devices), len(rv.Records), rv.Summary)
	}
	if rv.Devices[0].Name != "Xiaomi 15 Ultra" || rv.Devices[0].Directory != "Xiaomi 15 Ultra--eb8a6971fb1d" {
		t.Fatalf("device view = %+v", rv.Devices[0])
	}
	if rv.Devices[0].TotalBytes != int64(len("<backup/>")+len("JPEGDATA")) {
		t.Fatalf("device bytes = %d (alias followed?)", rv.Devices[0].TotalBytes)
	}

	// Layout view lists the existing alias with relative canonical target.
	lv := (&App{storage: st}).storageLayoutView()
	if lv.BaseRoot != base || lv.XiaomiRoot != xiaomi || lv.AppleRoot != filepath.Join(base, "apple") {
		t.Fatalf("layout view roots = %+v", lv)
	}
	if lv.Platforms["xiaomi"] != xiaomi || lv.Platforms["apple"] != filepath.Join(base, "apple") {
		t.Fatalf("layout view platforms = %+v", lv.Platforms)
	}
	if len(lv.Aliases.Xiaomi) != 1 {
		t.Fatalf("layout view xiaomi aliases = %+v", lv.Aliases.Xiaomi)
	}
	a := lv.Aliases.Xiaomi[0]
	if a.Name != "Xiaomi 15 Ultra" || a.Path != alias || a.DeviceDir != "Xiaomi 15 Ultra--eb8a6971fb1d" || a.DeviceID != "eb8a6971fb1d" {
		t.Fatalf("xiaomi alias payload = %+v", a)
	}
	wantRel := filepath.Join(devicesDirName, "Xiaomi 15 Ultra--eb8a6971fb1d")
	if a.Target != wantRel {
		t.Fatalf("xiaomi alias target = %q, want relative %q", a.Target, wantRel)
	}
	if len(lv.Aliases.Apple) != 0 {
		t.Fatalf("unexpected apple aliases: %+v", lv.Aliases.Apple)
	}
	if raw, jerr := json.Marshal(lv); jerr != nil || !strings.Contains(string(raw), `"aliases":{"xiaomi":[`) {
		t.Fatalf("layout JSON = %s err=%v", raw, jerr)
	}

	// Sync is idempotent: same alias, still exactly one alias entry.
	st.SyncFriendlyAliases()
	lv = (&App{storage: st}).storageLayoutView()
	if len(lv.Aliases.Xiaomi) != 1 || lv.Aliases.Xiaomi[0].Name != "Xiaomi 15 Ultra" {
		t.Fatalf("second sync changed aliases: %+v", lv.Aliases.Xiaomi)
	}
}

func TestFriendlyAliasCollisionsAreDeterministicAndNeverOverwrite(t *testing.T) {
	if runtime.GOOS == "" {
		t.Skip()
	}
	root := t.TempDir()
	base := filepath.Join(root, "Pengpai")
	xiaomi := filepath.Join(base, "pengpaiback")
	devRoot := filepath.Join(xiaomi, devicesDirName)
	canonA := filepath.Join(devRoot, "Mi 12--aaaaaaaaaaaa")
	canonB := filepath.Join(devRoot, "Mi 12--bbbbbbbbbbbb")
	canonC := filepath.Join(devRoot, "Mi 12--cccccccccccc")
	for _, d := range []string{canonA, canonB, canonC} {
		mustWriteFile(t, filepath.Join(d, ".AllBackup", "r", "a.bin"), []byte("x"))
	}
	// A plain user folder named "Mi 12": never overwritten, alias gets a suffix.
	mustWriteFile(t, filepath.Join(xiaomi, "Mi 12", "user.txt"), []byte("keep me"))
	// A foreign link named "Mi 12 (2)" pointing at a victim: never overwritten or
	// followed, alias gets the next suffix.
	victim := filepath.Join(root, "victim")
	mustWriteFile(t, filepath.Join(victim, "precious.txt"), []byte("precious"))
	foreign := filepath.Join(xiaomi, "Mi 12 (2)")
	if runtime.GOOS == "windows" {
		if !makeJunction(t, foreign, victim) {
			t.Skip("junction creation not permitted in this environment")
		}
	} else {
		if err := os.Symlink(victim, foreign); err != nil {
			t.Skipf("symlink creation not permitted: %v", err)
		}
	}
	dataDir := filepath.Join(root, "data")
	log := quietLog(t, filepath.Join(dataDir, "logs"))
	st, err := NewStorageForBackupRoot(dataDir, base, log)
	if err != nil {
		t.Fatalf("NewStorageForBackupRoot: %v", err)
	}
	st.SyncFriendlyAliases()
	// First device (sorted by canonical dir name) gets "Mi 12 (3)".
	first := filepath.Join(xiaomi, "Mi 12 (3)")
	second := filepath.Join(xiaomi, "Mi 12 (4)")
	third := filepath.Join(xiaomi, "Mi 12 (5)")
	for i, want := range []struct {
		path  string
		canon string
	}{{first, canonA}, {second, canonB}, {third, canonC}} {
		info, lerr := os.Lstat(want.path)
		if lerr != nil || !isLinkOrReparse(info) {
			t.Fatalf("alias %d missing at %q: %v", i, want.path, lerr)
		}
		if target, ok := readAliasTarget(want.path); !ok || !sameAliasTarget(target, want.canon) {
			t.Fatalf("alias %d target = %q ok=%v, want %q", i, target, ok, want.canon)
		}
	}
	// Existing real folder untouched.
	if b, _ := os.ReadFile(filepath.Join(xiaomi, "Mi 12", "user.txt")); string(b) != "keep me" {
		t.Fatalf("existing real folder was modified: %q", b)
	}
	// Foreign link untouched and still points at victim; victim untouched.
	if target, ok := readAliasTarget(foreign); !ok || !sameAliasTarget(target, victim) {
		t.Fatalf("foreign link was replaced: %q %v", target, ok)
	}
	if b, _ := os.ReadFile(filepath.Join(victim, "precious.txt")); string(b) != "precious" {
		t.Fatalf("victim modified: %q", b)
	}
	// Stable on resync: names do not shift.
	st.SyncFriendlyAliases()
	for _, p := range []string{first, second, third} {
		if info, lerr := os.Lstat(p); lerr != nil || !isLinkOrReparse(info) {
			t.Fatalf("alias %q lost after resync: %v", p, lerr)
		}
	}
	lv := (&App{storage: st}).storageLayoutView()
	if len(lv.Aliases.Xiaomi) != 3 {
		t.Fatalf("aliases after resync = %+v", lv.Aliases.Xiaomi)
	}
}

func TestFriendlyAliasSanitizesInvalidWindowsNames(t *testing.T) {
	cases := []struct{ in, want string }{
		{`iPhone: 15/Pro?"<x>|*`, "iPhone_ 15_Pro___x___"},
		{"iPhone 15.", "iPhone 15"},
		{"  iPhone 15   ", "iPhone 15"},
		{"CON", "_CON"},
		{"con.txt", "_con.txt"},
		{"NUL", "_NUL"},
		{"COM1", "_COM1"},
		{"LPT9", "_LPT9"},
		{"....", ""},
		{"", ""},
		{"bad\x00name\x01", "badname"},
		{"AY", "AY"},
	}
	for _, tc := range cases {
		if got := sanitizeAliasFolderName(tc.in); got != tc.want {
			t.Errorf("sanitizeAliasFolderName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if got := sanitizeAliasFolderName(strings.Repeat("澎", 100)); len([]rune(got)) != 64 {
		t.Errorf("long name not bounded: %d runes", len([]rune(got)))
	}
}

func TestAppleAliasCreatedFromInfoPlistOnlyWhenCanonicalDirExists(t *testing.T) {
	st, base, root, log := newUnifiedStorage(t)
	appleRoot := filepath.Join(base, "apple")
	// No canonical UDID dir yet: a name alone must not create an alias.
	udid := appleTestUDID1
	alias := filepath.Join(appleRoot, "iPhone 15")
	if warns := syncAppleDeviceAlias(appleRoot, udid, "iPhone 15"); len(warns) != 0 {
		t.Fatalf("unexpected warnings for missing canonical dir: %v", warns)
	}
	if _, err := os.Lstat(alias); !os.IsNotExist(err) {
		t.Fatalf("alias created before canonical backup dir existed: %v", err)
	}

	// Synthetic iOS backup with Device Name "iPhone 15" in Info.plist.
	appleWriteStandardBackup(t, appleRoot, udid, "iPhone 15", "finished", false)

	mgr := NewAppleManager(st, log)
	mgr.getenv = func(string) string { return "" }
	mgr.exeDir = filepath.Join(root, "empty-exe")
	mgr.cwd = filepath.Join(root, "empty-cwd")
	mgr.lookPath = func(string) (string, error) { return "", os.ErrNotExist }
	status := mgr.Status()
	if status.BackupRoot != appleRoot {
		t.Fatalf("Apple Status.BackupRoot = %q, want unified apple root %q", status.BackupRoot, appleRoot)
	}
	if len(status.Devices) != 1 || status.Devices[0].UDID != udid || status.Devices[0].Name != "iPhone 15" {
		t.Fatalf("Apple devices = %+v", status.Devices)
	}
	if len(status.Backups) != 1 || !status.Backups[0].Complete {
		t.Fatalf("Apple backups = %+v", status.Backups)
	}
	info, err := os.Lstat(alias)
	if err != nil || !isLinkOrReparse(info) {
		t.Fatalf("apple friendly alias missing: %v", err)
	}
	if target, ok := readAliasTarget(alias); !ok || !sameAliasTarget(target, filepath.Join(appleRoot, udid)) {
		t.Fatalf("apple alias target = %q ok=%v, want %q", target, ok, filepath.Join(appleRoot, udid))
	}
	// Scanning the Apple root still sees exactly one canonical backup: the alias
	// (non-UDID name, and a link) is skipped and never double counted.
	scanned := mgr.scanAppleRoot(appleRoot)
	if len(scanned) != 1 || scanned[0].UDID != udid || scanned[0].Files != status.Backups[0].Files {
		t.Fatalf("apple scan double-counted alias: %+v", scanned)
	}
	// Layout view reports the Apple alias.
	lv := (&App{storage: st}).storageLayoutView()
	if len(lv.Aliases.Apple) != 1 {
		t.Fatalf("layout apple aliases = %+v", lv.Aliases.Apple)
	}
	aa := lv.Aliases.Apple[0]
	if aa.Name != "iPhone 15" || aa.Path != alias || aa.UDID != udid {
		t.Fatalf("apple alias payload = %+v", aa)
	}
	if aa.Target == "" || !sameAliasTarget(aa.Target, filepath.Join(appleRoot, udid)) {
		t.Fatalf("apple alias target = %q", aa.Target)
	}
}

func TestAppleAliasSanitizedAndCollidingNames(t *testing.T) {
	st, base, _, log := newUnifiedStorage(t)
	appleRoot := filepath.Join(base, "apple")
	udid1 := appleTestUDID1
	udid2 := appleTestUDID2
	// ':', '/', '?', '*', '|' are all valid in an XML attribute text but invalid
	// in Windows folder names, so they must be sanitized.
	appleWriteStandardBackup(t, appleRoot, udid1, `iPhone: 15/Pro?*|`, "finished", false)
	appleWriteStandardBackup(t, appleRoot, udid2, "iPhone 15", "finished", false)
	mgr := NewAppleManager(st, log)
	mgr.getenv = func(string) string { return "" }
	mgr.exeDir = filepath.Join(base, "no-exe")
	mgr.cwd = filepath.Join(base, "no-cwd")
	mgr.lookPath = func(string) (string, error) { return "", os.ErrNotExist }
	_ = mgr.Status()
	// Both alias names are valid folder names; the sanitized one exists and is safe.
	entries, err := os.ReadDir(appleRoot)
	if err != nil {
		t.Fatal(err)
	}
	aliases := 0
	for _, e := range entries {
		if !validAppleUDID(e.Name()) {
			if strings.ContainsAny(e.Name(), `<>:"/\|?*`) {
				t.Fatalf("unsanitized apple alias name: %q", e.Name())
			}
			aliases++
		}
	}
	if aliases != 2 {
		t.Fatalf("expected 2 friendly apple aliases, got %d (%v)", aliases, entries)
	}
}

func TestLegacyXiaomiRootKeptInPlaceWithoutMovingData(t *testing.T) {
	root := t.TempDir()
	legacy := filepath.Join(root, "我的旧备份")
	recDir := filepath.Join(legacy, devicesDirName, "R--deadbeefcafe", ".AllBackup", "20261101_090000")
	mustWriteFile(t, filepath.Join(recDir, "end"), nil)
	mustWriteFile(t, filepath.Join(legacy, "keep.txt"), []byte("keep"))
	mustWriteFile(t, filepath.Join(legacy, appleDirName, appleTestUDID1, "Info.plist"), []byte("<plist/>"))
	dataDir := filepath.Join(root, "data")
	log := quietLog(t, filepath.Join(dataDir, "logs"))
	st, err := NewStorageForBackupRoot(dataDir, legacy, log)
	if err != nil {
		t.Fatalf("NewStorageForBackupRoot(legacy): %v", err)
	}
	if _, err := st.Select(st.ConfiguredRel(), true); err != nil {
		t.Fatalf("select legacy root: %v", err)
	}
	layout := st.EffectiveLayout()
	if !layout.LegacyXiaomiRoot || layout.BaseRoot != legacy || layout.XiaomiRoot != legacy || layout.AppleRoot != filepath.Join(legacy, appleDirName) {
		t.Fatalf("legacy layout = %+v", layout)
	}
	if got, err := st.SelectedRoot(); err != nil || got != legacy {
		t.Fatalf("legacy SelectedRoot = %q %v, want %q", got, err, legacy)
	}
	if _, err := os.Stat(filepath.Join(legacy, "keep.txt")); err != nil {
		t.Fatalf("legacy data moved/deleted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(legacy, xiaomiPlatformDirName)); !os.IsNotExist(err) {
		t.Fatalf("legacy layout must not create an empty pengpaiback sibling (err=%v)", err)
	}
	rv := st.RecordsView("", "", "")
	if len(rv.Devices) != 1 || len(rv.Records) != 1 {
		t.Fatalf("legacy records not visible: %+v", rv)
	}
	if len(layout.Warnings) == 0 || !strings.Contains(strings.Join(layout.Warnings, " "), "旧版布局") {
		t.Fatalf("legacy layout must carry a warning: %v", layout.Warnings)
	}
}

func TestStartupSavedChildRootMigratesAppleAndKeepsXiaomiPath(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, "Pengpai")
	xiaomi := filepath.Join(base, "pengpaiback")
	oldApple := filepath.Join(xiaomi, "apple")
	recDir := filepath.Join(xiaomi, devicesDirName, "Mi 12S--a1b2c3d4e5f6", ".AllBackup", "20261213_223000")
	mustWriteFile(t, filepath.Join(recDir, "end"), nil)
	appleWriteStandardBackup(t, oldApple, appleTestUDID1, "iPhone 15", "finished", false)
	dataDir := filepath.Join(root, "data")
	log := quietLog(t, filepath.Join(dataDir, "logs"))
	def := filepath.Join(root, "share", "Backup")
	res := resolveStartupBackupRoot(xiaomi, def, dataDir, filepath.Join(dataDir, "protocol"), log)
	if res.Root != base || res.Fallback || !res.Custom {
		t.Fatalf("resolution = %+v, want custom base %q", res, base)
	}
	if res.Layout.XiaomiRoot != xiaomi || res.Layout.LegacyXiaomiRoot {
		t.Fatalf("Xiaomi root must stay exactly %q: %+v", xiaomi, res.Layout)
	}
	if res.Layout.AppleRoot != filepath.Join(base, "apple") {
		t.Fatalf("Apple root = %q, want %q", res.Layout.AppleRoot, filepath.Join(base, "apple"))
	}
	// Existing Xiaomi data untouched at the old path.
	if b, _ := os.ReadFile(filepath.Join(recDir, "end")); b == nil {
		t.Fatal("Xiaomi record disappeared")
	}
	// Old Apple backups now live under the new sibling root, non-empty.
	if !plainDirExists(filepath.Join(base, "apple", appleTestUDID1)) {
		t.Fatalf("old Apple backup was not migrated to %q", filepath.Join(base, "apple"))
	}
	if _, err := os.Stat(filepath.Join(base, "apple", appleTestUDID1, "Manifest.db")); err != nil {
		t.Fatalf("migrated Apple backup incomplete: %v", err)
	}
}

func TestLegacyAppleMigrationNeverOverwritesNonEmptyNewRoot(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, "Pengpai")
	xiaomi := filepath.Join(base, "pengpaiback")
	oldApple := filepath.Join(xiaomi, "apple")
	newApple := filepath.Join(base, "apple")
	appleWriteStandardBackup(t, oldApple, appleTestUDID1, "Old iPhone", "finished", false)
	mustWriteFile(t, filepath.Join(newApple, "keep.txt"), []byte("new content"))
	dataDir := filepath.Join(root, "data")
	log := quietLog(t, filepath.Join(dataDir, "logs"))
	res := resolveStartupBackupRoot(xiaomi, filepath.Join(root, "share", "Backup"), dataDir, filepath.Join(dataDir, "protocol"), log)
	if res.Layout.AppleRoot != newApple {
		t.Fatalf("Apple root = %q, want existing new root %q", res.Layout.AppleRoot, newApple)
	}
	if b, _ := os.ReadFile(filepath.Join(newApple, "keep.txt")); string(b) != "new content" {
		t.Fatalf("existing new Apple root was modified: %q", b)
	}
	if !plainDirExists(filepath.Join(oldApple, appleTestUDID1)) {
		t.Fatal("old Apple backup was removed/overwritten")
	}
	if !strings.Contains(strings.Join(res.Layout.Warnings, " "), "未自动合并") {
		t.Fatalf("expected a no-merge warning, got %v", res.Layout.Warnings)
	}
}

// Startup upgrade through the real API stack: saved desktop.backupRoot and
// locations hold the native.7 child root; after open they are rewritten to the
// base, deduped, the real Xiaomi path stays, and the layout endpoint reports
// the base + platform roots + friendly alias.
func TestSavedChildRootConfigMigratesAndLayoutEndpoint(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(root, "Pengpai")
	xiaomi := filepath.Join(base, "pengpaiback")
	recDir := filepath.Join(xiaomi, devicesDirName, "Xiaomi 15 Ultra--eb8a6971fb1d", ".AllBackup", "20261213_223000")
	mustWriteFile(t, filepath.Join(recDir, "end"), nil)

	// Simulate the current real ui-settings.json: desktop.backupRoot and its
	// locations entry both hold the Xiaomi child root.
	raw := map[string]any{
		"settings": map[string]any{"displayName": "测试电脑", "broadcastTargets": []any{}},
		"desktop": map[string]any{
			"backupRoot": xiaomi,
			"webEnabled": false,
			"locations": []any{
				map[string]any{"id": "legacy-id", "path": xiaomi, "label": "旧位置", "createdAt": 1},
			},
		},
	}
	data, _ := json.MarshalIndent(raw, "", "  ")
	mustWriteFile(t, filepath.Join(dataDir, uiSettingsFileName), data)

	app, srv, _ := newPrefsApp(t, prefsAppOpts{desktop: true, rootDir: root})
	c := newTestClient(t, srv)
	if app.cfg.BackupRoot != base || app.storage.BaseRoot() != base {
		t.Fatalf("cfg base = %q storage base = %q, want %q", app.cfg.BackupRoot, app.storage.BaseRoot(), base)
	}
	if app.settings.BackupRoot() != base {
		t.Fatalf("persisted backupRoot = %q, want base %q", app.settings.BackupRoot(), base)
	}
	if got, err := app.storage.SelectedRoot(); err != nil || got != xiaomi {
		t.Fatalf("SelectedRoot = %q %v, want unchanged Xiaomi root %q", got, err, xiaomi)
	}
	// Persisted locations were rewritten to the base and deduped.
	locs := app.settings.Locations()
	// The legacy child entry was rewritten to the base; the always-present
	// default base entry was added by ensureSavedLocations (no child remains).
	foundBase := false
	for _, loc := range locs {
		if strings.EqualFold(loc.Path, xiaomi) || strings.HasSuffix(strings.ToLower(loc.Path), `\pengpaiback`) {
			t.Fatalf("legacy child root still persisted in locations: %+v", loc)
		}
		if loc.Path == base && loc.ID == locationID(base) {
			foundBase = true
		}
	}
	if !foundBase {
		t.Fatalf("persisted locations = %+v, want an entry for base %q", locs, base)
	}
	if len(locs) != 2 {
		t.Fatalf("persisted locations = %+v, want base + default only", locs)
	}
	// API: GET backup-locations lists base paths only.
	status, lm, _ := c.json(http.MethodGet, "/api/v1/backup-locations", nil)
	if status != http.StatusOK {
		t.Fatalf("GET backup-locations = %d %v", status, lm)
	}
	if lm["current"] != base || lm["desired"] != base || lm["currentActive"] != base {
		t.Fatalf("backup-locations current/desired/active = %v/%v/%v, want base %q", lm["current"], lm["desired"], lm["currentActive"], base)
	}
	byID := locationsByID(t, lm)
	e := byID[locationID(base)]
	if e == nil || e["path"] != base || e["active"] != true || e["current"] != true {
		t.Fatalf("base location entry missing/wrong: %v", byID)
	}
	for _, v := range byID {
		p, _ := v["path"].(string)
		if strings.HasSuffix(strings.ToLower(p), `\pengpaiback`) {
			t.Errorf("child root leaked into locations: %v", v)
		}
	}
	// Preferences are base-rooted too.
	status, pm, _ := c.json(http.MethodGet, "/api/v1/preferences", nil)
	if status != http.StatusOK || pm["backupRoot"] != base || pm["backupRootCurrent"] != base {
		t.Fatalf("preferences = %d %v", status, pm)
	}
	// GET layout (no CSRF) returns base + platform roots + friendly alias.
	status, lv, _ := c.json(http.MethodGet, "/api/v1/storage/layout", nil)
	if status != http.StatusOK {
		t.Fatalf("GET storage/layout = %d %v", status, lv)
	}
	if lv["baseRoot"] != base || lv["xiaomiRoot"] != xiaomi || lv["appleRoot"] != filepath.Join(base, "apple") {
		t.Fatalf("layout roots = %v", lv)
	}
	plats, _ := lv["platforms"].(map[string]any)
	if plats["xiaomi"] != xiaomi || plats["apple"] != filepath.Join(base, "apple") {
		t.Fatalf("layout platforms = %v", lv["platforms"])
	}
	aliases, _ := lv["aliases"].(map[string]any)
	xAliases, _ := aliases["xiaomi"].([]any)
	if len(xAliases) != 1 {
		t.Fatalf("layout xiaomi aliases = %v", aliases["xiaomi"])
	}
	xa, _ := xAliases[0].(map[string]any)
	if xa["name"] != "Xiaomi 15 Ultra" || xa["path"] != filepath.Join(xiaomi, "Xiaomi 15 Ultra") || xa["target"] != filepath.Join(devicesDirName, "Xiaomi 15 Ultra--eb8a6971fb1d") {
		t.Fatalf("layout xiaomi alias = %v", xa)
	}
	if aAliases, _ := aliases["apple"].([]any); aAliases == nil {
		t.Fatalf("aliases.apple must be an array (empty): %v", aliases["apple"])
	}
	warnings, ok := lv["warnings"].([]any)
	if !ok || warnings == nil {
		t.Fatalf("warnings must be an array: %v", lv["warnings"])
	}
	// Friendly alias is a real junction/symlink to the canonical device dir.
	if info, err := os.Lstat(filepath.Join(xiaomi, "Xiaomi 15 Ultra")); err != nil || !isLinkOrReparse(info) {
		t.Fatalf("friendly alias not created at startup: %v", err)
	}
	// capabilities advertises the layout feature/endpoint.
	_, caps, _ := c.json(http.MethodGet, "/api/v1/capabilities", nil)
	features, _ := caps["features"].(map[string]any)
	if features["unifiedBackupLayout"] != true {
		t.Fatalf("capabilities.features.unifiedBackupLayout = %v", features["unifiedBackupLayout"])
	}
	if rawEndpoints, _ := caps["endpoints"].([]any); rawEndpoints == nil || !strings.Contains(toStrings(rawEndpoints), "/api/v1/storage/layout") {
		t.Fatalf("capabilities endpoints missing GET /api/v1/storage/layout")
	}
	// The alias itself must not add duplicate records in the API.
	status, rec, _ := c.json(http.MethodGet, "/api/v1/records", nil)
	if status != http.StatusOK {
		t.Fatalf("GET records = %d", status)
	}
	if recs, _ := rec["records"].([]any); len(recs) != 1 {
		t.Fatalf("records = %v, want exactly 1", rec["records"])
	}
}

func toStrings(items []any) string {
	var b strings.Builder
	for _, it := range items {
		if s, ok := it.(string); ok {
			b.WriteString(s)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// Old default <share>\Backup holding real Xiaomi and Apple backups is upgraded
// through the full startup/API stack: the Xiaomi root stays exactly
// <share>\Backup (legacy override preserved by NewStorageWithLayout), Apple
// moves to <share>\apple, the persisted old-default path becomes base <share>,
// and records + friendly aliases still work.
func TestOldDefaultUpgradeKeepsLegacyXiaomiAndMigratesApple(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	share := filepath.Join(root, "share")
	legacyDefault := filepath.Join(share, "Backup")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	recDir := filepath.Join(legacyDefault, devicesDirName, "Mi 12S--a1b2c3d4e5f6", ".AllBackup", "20261213_223000")
	mustWriteFile(t, filepath.Join(recDir, "end"), nil)
	appleWriteStandardBackup(t, filepath.Join(legacyDefault, "apple"), appleTestUDID1, "Old iPhone", "finished", false)
	// Saved config still points at the old default root.
	mustWriteFile(t, filepath.Join(dataDir, uiSettingsFileName), []byte(`{"settings":{"displayName":"测试电脑","broadcastTargets":[]},"desktop":{"backupRoot":`+quoteJSON(legacyDefault)+`,"webEnabled":false,"locations":[{"id":"old-id","path":`+quoteJSON(legacyDefault)+`,"label":"旧默认","createdAt":1}]}}`))

	app, srv, _ := newPrefsApp(t, prefsAppOpts{desktop: true, rootDir: root})
	layout := app.storage.EffectiveLayout()
	if app.cfg.BackupRoot != share || app.storage.BaseRoot() != share {
		t.Fatalf("base = %q / %q, want upgraded base %q", app.cfg.BackupRoot, app.storage.BaseRoot(), share)
	}
	if layout.XiaomiRoot != legacyDefault || !layout.LegacyXiaomiRoot || layout.AppleRoot != filepath.Join(share, "apple") {
		t.Fatalf("upgraded layout = %+v", layout)
	}
	if got, err := app.storage.SelectedRoot(); err != nil || got != legacyDefault {
		t.Fatalf("SelectedRoot = %q %v, want legacy Xiaomi root %q", got, err, legacyDefault)
	}
	if app.settings.BackupRoot() != share {
		t.Fatalf("persisted backupRoot = %q, want %q", app.settings.BackupRoot(), share)
	}
	for _, loc := range app.settings.Locations() {
		if sameBackupPath(loc.Path, legacyDefault) {
			t.Fatalf("old default child path still persisted as a location: %+v", loc)
		}
	}
	// Xiaomi data untouched at the legacy path; Apple moved to the sibling root.
	if _, err := os.Stat(filepath.Join(recDir, "end")); err != nil {
		t.Fatalf("legacy Xiaomi data lost: %v", err)
	}
	if !plainDirExists(filepath.Join(share, "apple", appleTestUDID1)) {
		t.Fatalf("old Apple backup not migrated to %q", filepath.Join(share, "apple"))
	}
	if _, err := os.Lstat(filepath.Join(share, "pengpaiback")); !os.IsNotExist(err) {
		t.Fatalf("legacy default upgrade must not create an empty pengpaiback sibling (err=%v)", err)
	}
	// Friendly alias is created inside the legacy Xiaomi root.
	alias := filepath.Join(legacyDefault, "Mi 12S")
	if info, err := os.Lstat(alias); err != nil || !isLinkOrReparse(info) {
		t.Fatalf("legacy Xiaomi friendly alias missing at %q: %v", alias, err)
	}
	c := newTestClient(t, srv)
	status, rec, _ := c.json(http.MethodGet, "/api/v1/records", nil)
	if status != http.StatusOK {
		t.Fatalf("GET records = %d", status)
	}
	if recs, _ := rec["records"].([]any); len(recs) != 1 {
		t.Fatalf("legacy Xiaomi records = %v, want 1", rec["records"])
	}
	status, lv, _ := c.json(http.MethodGet, "/api/v1/storage/layout", nil)
	if status != http.StatusOK || lv["baseRoot"] != share || lv["xiaomiRoot"] != legacyDefault || lv["legacyXiaomiRoot"] != true {
		t.Fatalf("layout endpoint after legacy upgrade = %d %v", status, lv)
	}
	appleAliases, _ := lv["aliases"].(map[string]any)["apple"].([]any)
	if len(appleAliases) != 1 {
		t.Fatalf("apple alias after upgrade = %v", lv["aliases"])
	}
}

func quoteJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// POST backup-locations with a child path reinterprets it as the base folder.
func TestBackupLocationsReinterpretsChildPathAsBase(t *testing.T) {
	_, srv, _ := newPrefsApp(t, prefsAppOpts{desktop: true})
	c := newTestClient(t, srv)
	c.loadCSRF()
	root := t.TempDir()
	base := filepath.Join(root, "Pengpai")
	xiaomi := filepath.Join(base, "pengpaiback")
	mustWriteFile(t, filepath.Join(xiaomi, devicesDirName, "Mi 12S--a1b2c3d4e5f6", ".AllBackup", "r", "end"), nil)
	status, m, _ := c.json(http.MethodPost, "/api/v1/backup-locations", map[string]any{"path": xiaomi, "activate": false})
	if status != http.StatusOK || m["ok"] != true {
		t.Fatalf("POST child path = %d %v", status, m)
	}
	loc, _ := m["location"].(map[string]any)
	if loc == nil || loc["path"] != base || loc["id"] != locationID(base) {
		t.Fatalf("child path was not reinterpreted as base %q: %v", base, loc)
	}
	byID := locationsByID(t, m)
	if _, bad := byID[locationID(xiaomi)]; bad {
		t.Fatalf("child root stored as its own location: %v", byID)
	}
	if e := byID[locationID(base)]; e == nil || e["path"] != base {
		t.Fatalf("base location missing: %v", byID)
	}
	// Selecting the base again is idempotent (same id).
	status, m, _ = c.json(http.MethodPost, "/api/v1/backup-locations", map[string]any{"path": base, "activate": false})
	if status != http.StatusOK || m["location"].(map[string]any)["id"] != locationID(base) {
		t.Fatalf("POST base not idempotent: %d %v", status, m)
	}
}
