package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func readUISettingsRaw(t *testing.T, dataDir string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dataDir, uiSettingsFileName))
	if err != nil {
		t.Fatalf("read %s: %v", uiSettingsFileName, err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("ui-settings.json is not valid JSON: %v\n%s", err, data)
	}
	return m
}

func objField(t *testing.T, m map[string]any, key string) map[string]any {
	t.Helper()
	v, ok := m[key].(map[string]any)
	if !ok {
		t.Fatalf("field %q is not an object: %#v", key, m[key])
	}
	return v
}

func TestOpenUISettingsFirstRunDefaults(t *testing.T) {
	dataDir := t.TempDir()
	log := quietLog(t, filepath.Join(dataDir, "logs"))
	s, err := OpenUISettings(dataDir, log)
	if err != nil {
		t.Fatalf("OpenUISettings: %v", err)
	}
	path := filepath.Join(dataDir, uiSettingsFileName)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("ui-settings.json not created: %v", err)
	}
	raw := readUISettingsRaw(t, dataDir)
	settings := objField(t, raw, "settings")
	wantDefault := sanitizeDefaultDisplayName(computerName())
	if got := settings["displayName"]; got != wantDefault {
		t.Fatalf("default displayName = %#v, want %q (hostname %q)", got, wantDefault, computerName())
	}
	if got := s.DisplayName(); got != wantDefault {
		t.Fatalf("store DisplayName = %q, want %q", got, wantDefault)
	}
	if utf8.RuneCountInString(wantDefault) < 1 || utf8.RuneCountInString(wantDefault) > 32 {
		t.Fatalf("default display name rune length out of range: %q", wantDefault)
	}
	targets, ok := settings["broadcastTargets"].([]any)
	if !ok || len(targets) != 0 {
		t.Fatalf("settings.broadcastTargets must be an empty array, got %#v", settings["broadcastTargets"])
	}
	if raw["defaultStorageNameMigrated"] != true {
		t.Fatalf("defaultStorageNameMigrated = %#v, want true", raw["defaultStorageNameMigrated"])
	}
	desktop := objField(t, raw, "desktop")
	if desktop["webEnabled"] != false {
		t.Fatalf("desktop.webEnabled = %#v, want false by default", desktop["webEnabled"])
	}
	if locs, ok := desktop["locations"].([]any); !ok || len(locs) != 0 {
		t.Fatalf("desktop.locations must start as [], got %#v", desktop["locations"])
	}
	if s.WebEnabled() {
		t.Fatal("web service must default to disabled")
	}
}

func TestHostDisplayNameSanitising(t *testing.T) {
	cases := []struct {
		host string
		want string
	}{
		{"DESKTOP-H760B18", "DESKTOP-H760B18"},
		{"  My-PC  ", "My-PC"},
		{"", fallbackDisplayName},
		{"   ", fallbackDisplayName},
		{"\x00\x01\x02", fallbackDisplayName},
		{"bad\x00host\nname", "badhostname"},
		{"tab\there", "tabhere"},
		{"  many   spaces  ", "many spaces"},
		{strings.Repeat("A", 40), strings.Repeat("A", 32)},
		{strings.Repeat("澎", 40), strings.Repeat("澎", 32)},
	}
	for _, tc := range cases {
		got := sanitizeDefaultDisplayName(tc.host)
		if got != tc.want {
			t.Errorf("sanitizeDefaultDisplayName(%q) = %q, want %q", tc.host, got, tc.want)
		}
		if utf8.RuneCountInString(got) < 1 || utf8.RuneCountInString(got) > 32 {
			t.Errorf("sanitizeDefaultDisplayName(%q) rune length out of range: %q", tc.host, got)
		}
	}
}

func TestUISettingsPreservesUnknownFields(t *testing.T) {
	dataDir := t.TempDir()
	in := `{
  "settings": {"displayName": "旧名字", "broadcastTargets": ["192.168.1.77"], "customFlag": true, "nested": {"a": [1,2,3]}},
  "defaultStorageNameMigrated": true,
  "futureTop": {"mode": "x"},
  "desktop": {"webEnabled": false, "someDesktopExtra": "keep-me", "locations": [
     {"id": "abc123def456", "path": "C:\\Old\\Backup", "label": "旧目录", "createdAt": 1700000000, "extraLoc": 7}
  ]}
}`
	if err := os.WriteFile(filepath.Join(dataDir, uiSettingsFileName), []byte(in), 0o644); err != nil {
		t.Fatal(err)
	}
	log := quietLog(t, filepath.Join(dataDir, "logs"))
	s, err := OpenUISettings(dataDir, log)
	if err != nil {
		t.Fatalf("OpenUISettings: %v", err)
	}
	if err := s.SetDisplayName("新名字"); err != nil {
		t.Fatalf("SetDisplayName: %v", err)
	}
	if err := s.SetWebEnabled(true); err != nil {
		t.Fatalf("SetWebEnabled: %v", err)
	}
	if err := s.SetBackupRoot(`D:\Backups\New`); err != nil {
		t.Fatalf("SetBackupRoot: %v", err)
	}
	if _, _, err := s.AddLocation(`D:\Backups\New`, "新目录", "fallback"); err != nil {
		t.Fatalf("AddLocation: %v", err)
	}

	raw := readUISettingsRaw(t, dataDir)
	settings := objField(t, raw, "settings")
	if settings["displayName"] != "新名字" {
		t.Fatalf("displayName = %#v, want 新名字", settings["displayName"])
	}
	if settings["customFlag"] != true {
		t.Fatalf("unknown settings.customFlag lost: %#v", settings["customFlag"])
	}
	if _, ok := settings["nested"].(map[string]any); !ok {
		t.Fatalf("unknown nested settings field lost: %#v", settings["nested"])
	}
	targets, _ := settings["broadcastTargets"].([]any)
	if len(targets) != 1 || targets[0] != "192.168.1.77" {
		t.Fatalf("broadcastTargets must be preserved, got %#v", settings["broadcastTargets"])
	}
	if _, ok := raw["futureTop"].(map[string]any); !ok {
		t.Fatalf("unknown top-level field lost: %#v", raw["futureTop"])
	}
	if raw["defaultStorageNameMigrated"] != true {
		t.Fatalf("defaultStorageNameMigrated lost: %#v", raw["defaultStorageNameMigrated"])
	}
	desktop := objField(t, raw, "desktop")
	if desktop["someDesktopExtra"] != "keep-me" {
		t.Fatalf("unknown desktop field lost: %#v", desktop["someDesktopExtra"])
	}
	if desktop["webEnabled"] != true {
		t.Fatalf("webEnabled = %#v, want true", desktop["webEnabled"])
	}
	if desktop["backupRoot"] != `D:\Backups\New` {
		t.Fatalf("backupRoot = %#v", desktop["backupRoot"])
	}
	locs, _ := desktop["locations"].([]any)
	if len(locs) != 2 {
		t.Fatalf("locations count = %d, want 2: %#v", len(locs), locs)
	}
	first, _ := locs[0].(map[string]any)
	if first["label"] != "旧目录" || first["path"] != `C:\Old\Backup` {
		t.Fatalf("existing location entry was not preserved: %#v", first)
	}
	// Re-open to prove the merged document round-trips.
	s2, err := OpenUISettings(dataDir, log)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if s2.DisplayName() != "新名字" || !s2.WebEnabled() || s2.BackupRoot() != `D:\Backups\New` {
		t.Fatalf("reopened state mismatch: name=%q web=%v root=%q", s2.DisplayName(), s2.WebEnabled(), s2.BackupRoot())
	}
}

func TestUISettingsNormalizesInvalidSavedName(t *testing.T) {
	dataDir := t.TempDir()
	in := `{"settings":{"displayName":"bad\u0001name\u0002"},"defaultStorageNameMigrated":true}`
	if err := os.WriteFile(filepath.Join(dataDir, uiSettingsFileName), []byte(in), 0o644); err != nil {
		t.Fatal(err)
	}
	log := quietLog(t, filepath.Join(dataDir, "logs"))
	s, err := OpenUISettings(dataDir, log)
	if err != nil {
		t.Fatalf("OpenUISettings: %v", err)
	}
	want := sanitizeDefaultDisplayName(computerName())
	if s.DisplayName() != want {
		t.Fatalf("invalid saved name not normalized: %q, want %q", s.DisplayName(), want)
	}
	raw := readUISettingsRaw(t, dataDir)
	if got := objField(t, raw, "settings")["displayName"]; got != want {
		t.Fatalf("normalized name was not persisted: %#v", got)
	}
}

func TestUISettingsCorruptFileIsKeptAside(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, uiSettingsFileName)
	const garbage = "{not valid json at all"
	if err := os.WriteFile(path, []byte(garbage), 0o644); err != nil {
		t.Fatal(err)
	}
	log := quietLog(t, filepath.Join(dataDir, "logs"))
	s, err := OpenUISettings(dataDir, log)
	if err != nil {
		t.Fatalf("OpenUISettings on corrupt file: %v", err)
	}
	if s.DisplayName() != sanitizeDefaultDisplayName(computerName()) {
		t.Fatalf("expected hostname default after corrupt file, got %q", s.DisplayName())
	}
	entries, _ := os.ReadDir(dataDir)
	foundBackup := false
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), uiSettingsFileName+".corrupt-") {
			foundBackup = true
			b, rerr := os.ReadFile(filepath.Join(dataDir, e.Name()))
			if rerr != nil || string(b) != garbage {
				t.Fatalf("corrupt backup %s does not contain the original bytes: %v %q", e.Name(), rerr, b)
			}
		}
	}
	if !foundBackup {
		t.Fatalf("corrupt ui-settings.json was not kept aside: %v", entries)
	}
}

func TestValidateDisplayName(t *testing.T) {
	ok := []struct{ in, want string }{
		{"My NAS", "My NAS"},
		{"  澎湃 NAS  ", "澎湃 NAS"},
		{strings.Repeat("长", 32), strings.Repeat("长", 32)},
		{strings.Repeat("a", 32), strings.Repeat("a", 32)},
		{"Pad-1 📱", "Pad-1 📱"},
		{"a b", "a b"},
	}
	for _, tc := range ok {
		got, err := validateDisplayName(tc.in)
		if err != nil {
			t.Errorf("validateDisplayName(%q) unexpected error: %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("validateDisplayName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	bad := []string{
		"", "   ", "\t\n", strings.Repeat("a", 33), strings.Repeat("澎", 33),
		"line\nbreak", "tab\tname", "ctrl\x01char", "del\x7fchar",
	}
	for _, in := range bad {
		if got, err := validateDisplayName(in); err == nil {
			t.Errorf("validateDisplayName(%q) = %q, want error", in, got)
		}
	}
}

func TestUISettingsAtomicRenameChangesMtime(t *testing.T) {
	dataDir := t.TempDir()
	log := quietLog(t, filepath.Join(dataDir, "logs"))
	s, err := OpenUISettings(dataDir, log)
	if err != nil {
		t.Fatalf("OpenUISettings: %v", err)
	}
	path := filepath.Join(dataDir, uiSettingsFileName)
	prev := int64(0)
	// Same-size alternation is the hard case for (mtime_ns, size) caches in the
	// Python protocol: every rename must still be observable.
	for i := 0; i < 24; i++ {
		name := "AAAA"
		if i%2 == 1 {
			name = "BBBB"
		}
		if err := s.SetDisplayName(name); err != nil {
			t.Fatalf("iteration %d: SetDisplayName: %v", i, err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("iteration %d: stat: %v", i, err)
		}
		mt := info.ModTime().UnixNano()
		if mt == prev {
			t.Fatalf("iteration %d: mtime_ns did not change after rename (%d)", i, mt)
		}
		prev = mt
	}
	// No temp files left behind by atomic writes.
	entries, _ := os.ReadDir(dataDir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") || strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("leftover temp file after atomic write: %s", e.Name())
		}
	}
	if s.DisplayName() != "BBBB" {
		t.Fatalf("final name = %q", s.DisplayName())
	}
}

// TestUISettingsEquivalentRenameSameContent checks the file's mtime_ns strictly
// advances when a value is re-saved after another change (protocol reload).
func TestUISettingsFileShapeIsProtocolCompatible(t *testing.T) {
	dataDir := t.TempDir()
	log := quietLog(t, filepath.Join(dataDir, "logs"))
	s, err := OpenUISettings(dataDir, log)
	if err != nil {
		t.Fatalf("OpenUISettings: %v", err)
	}
	if err := s.SetDisplayName("机房 NAS"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dataDir, uiSettingsFileName))
	if err != nil {
		t.Fatal(err)
	}
	// Mirrors protocol/storage_brand.py: settings.displayName + legacy flag.
	var doc struct {
		Settings struct {
			DisplayName string `json:"displayName"`
		} `json:"settings"`
		DefaultStorageNameMigrated bool `json:"defaultStorageNameMigrated"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("protocol would not parse ui-settings.json: %v", err)
	}
	if doc.Settings.DisplayName != "机房 NAS" {
		t.Fatalf("protocol-visible displayName = %q", doc.Settings.DisplayName)
	}
	if !doc.DefaultStorageNameMigrated {
		t.Fatal("protocol would not see defaultStorageNameMigrated=true")
	}
	if strings.Contains(string(data), "小米存储") {
		t.Fatal("fresh ui-settings.json must not contain the legacy migrated name")
	}
}

func TestUIPropsDoNotTouchAutomationFiles(t *testing.T) {
	dataDir := t.TempDir()
	automation := []byte(`{"enabled":true,"retentionDays":30}`)
	tasks := []byte(`[{"id":"t1","kind":"cleanup"}]`)
	if err := os.WriteFile(filepath.Join(dataDir, automationFileName), automation, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, automationTasksFileName), tasks, 0o644); err != nil {
		t.Fatal(err)
	}
	log := quietLog(t, filepath.Join(dataDir, "logs"))
	s, err := OpenUISettings(dataDir, log)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetDisplayName("NAS"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetWebEnabled(true); err != nil {
		t.Fatal(err)
	}
	if err := s.SetBackupRoot(`D:\Backups\X`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AddLocation(`D:\Backups\X`, "X", ""); err != nil {
		t.Fatal(err)
	}
	gotA, _ := os.ReadFile(filepath.Join(dataDir, automationFileName))
	gotT, _ := os.ReadFile(filepath.Join(dataDir, automationTasksFileName))
	if string(gotA) != string(automation) || string(gotT) != string(tasks) {
		t.Fatalf("automation files changed by preference writes:\n%s\n%s", gotA, gotT)
	}
	raw := readUISettingsRaw(t, dataDir)
	if _, ok := raw["automation"]; ok {
		t.Fatal("automation data leaked into ui-settings.json")
	}
	if _, ok := raw["tasks"]; ok {
		t.Fatal("tasks data leaked into ui-settings.json")
	}
}

func TestProtocolArgsAlwaysIncludeSettingsFile(t *testing.T) {
	dir := t.TempDir()
	settings := filepath.Join(dir, uiSettingsFileName)
	args := withUISettingsFile([]string{"--kcp-port", "49520"}, settings)
	if len(args) != 4 || args[0] != "--kcp-port" || args[2] != "--settings-file" || args[3] != settings {
		t.Fatalf("withUISettingsFile = %#v", args)
	}
	// Appended last so it overrides a --settings-file supplied via --protocol-args.
	withDup := withUISettingsFile([]string{"--settings-file", `C:\elsewhere\ui-settings.json`}, settings)
	if withDup[len(withDup)-2] != "--settings-file" || withDup[len(withDup)-1] != settings {
		t.Fatalf("our --settings-file must be last: %#v", withDup)
	}
	info := ProtocolInfo{
		Python:    "python.exe",
		Script:    filepath.Join(dir, "ui_bridge.py"),
		DataDir:   filepath.Join(dir, "protocol"),
		ExtraArgs: args,
	}
	built := buildBridgeArgs(info, false, false)
	if !containsArgPair(built, "--settings-file", settings) {
		t.Fatalf("buildBridgeArgs did not pass --settings-file %q: %#v", settings, built)
	}
	resume := buildBridgeArgs(info, true, false)
	if !containsArgPair(resume, "--settings-file", settings) {
		t.Fatalf("resume args lost --settings-file: %#v", resume)
	}
	logout := buildBridgeArgs(info, false, true)
	if !containsArgPair(logout, "--settings-file", settings) {
		t.Fatalf("logout args lost --settings-file: %#v", logout)
	}
	// SessionManager keeps ExtraArgs and surfaces them in ProtocolInfo.
	empty := filepath.Join(dir, "empty")
	_ = os.MkdirAll(empty, 0o755)
	m := NewSessionManager(SessionConfig{Python: "python.exe", ProtocolDir: dir, DataDir: filepath.Join(dir, "protocol"), ExtraArgs: args, ExeDir: empty, Cwd: empty}, nil)
	snap := m.Snapshot()
	if !containsArgPair(snap.Protocol.ExtraArgs, "--settings-file", settings) {
		t.Fatalf("SessionManager lost --settings-file: %#v", snap.Protocol.ExtraArgs)
	}
}

func containsArgPair(args []string, flag, value string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag && args[i+1] == value {
			return true
		}
	}
	return false
}

func TestResolveStartupBackupRoot(t *testing.T) {
	logFor := func(t *testing.T, dir string) *AppLog { return quietLog(t, filepath.Join(dir, "logs")) }

	t.Run("no saved root uses default base and creates platform roots", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		shareDir := filepath.Join(root, "share")
		_ = os.MkdirAll(dataDir, 0o755)
		_ = os.MkdirAll(shareDir, 0o755)
		def := filepath.Join(shareDir, "Backup")
		res := resolveStartupBackupRoot("", def, dataDir, filepath.Join(dataDir, "protocol"), logFor(t, dataDir))
		if res.Root != shareDir || res.Fallback || res.Custom {
			t.Fatalf("resolution = %+v, want default base %q, no fallback/custom", res, shareDir)
		}
		if res.Layout.XiaomiRoot != filepath.Join(shareDir, "pengpaiback") || res.Layout.AppleRoot != filepath.Join(shareDir, "apple") {
			t.Fatalf("fresh layout = %+v, want <share>\\pengpaiback and <share>\\apple", res.Layout)
		}
		for _, d := range []string{filepath.Join(shareDir, "pengpaiback"), filepath.Join(shareDir, "pengpaiback", devicesDirName), filepath.Join(shareDir, "apple")} {
			if !plainDirExists(d) {
				t.Fatalf("platform directory was not created: %s", d)
			}
		}
		if _, err := os.Lstat(def); !os.IsNotExist(err) {
			t.Fatalf("fresh default must not create legacy %s (err=%v)", def, err)
		}
	})

	t.Run("existing valid default with data is kept", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		shareDir := filepath.Join(root, "share")
		def := filepath.Join(shareDir, "Backup")
		_ = os.MkdirAll(filepath.Join(def, ".guicang-devices", "dev"), 0o755)
		_ = os.WriteFile(filepath.Join(def, "keep.txt"), []byte("real data"), 0o644)
		res := resolveStartupBackupRoot("", def, dataDir, filepath.Join(dataDir, "protocol"), logFor(t, dataDir))
		if res.Root != shareDir || res.Fallback || res.Layout.XiaomiRoot != def || !res.Layout.LegacyXiaomiRoot {
			t.Fatalf("resolution = %+v", res)
		}
		if b, _ := os.ReadFile(filepath.Join(def, "keep.txt")); string(b) != "real data" {
			t.Fatal("existing default data was touched")
		}
		if !plainDirExists(filepath.Join(shareDir, "apple")) {
			t.Fatal("upgrade did not create <share>\\apple")
		}
		if _, err := os.Lstat(filepath.Join(shareDir, "pengpaiback")); !os.IsNotExist(err) {
			t.Fatalf("legacy upgrade created an empty pengpaiback sibling (err=%v)", err)
		}
	})

	t.Run("custom root missing is created when safe", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		shareDir := filepath.Join(root, "share")
		_ = os.MkdirAll(dataDir, 0o755)
		custom := filepath.Join(root, "我的备份", "Phone")
		def := filepath.Join(shareDir, "Backup")
		res := resolveStartupBackupRoot(custom, def, dataDir, filepath.Join(dataDir, "protocol"), logFor(t, dataDir))
		if res.Root != custom || !res.Custom || res.Fallback || res.Warning != "" {
			t.Fatalf("resolution = %+v, want custom root created", res)
		}
		if !plainDirExists(custom) {
			t.Fatalf("custom backup root was not created: %s", custom)
		}
		if res.Layout.XiaomiRoot != filepath.Join(custom, "pengpaiback") || res.Layout.AppleRoot != filepath.Join(custom, "apple") {
			t.Fatalf("custom layout = %+v", res.Layout)
		}
		for _, d := range []string{filepath.Join(custom, "pengpaiback"), filepath.Join(custom, "apple")} {
			if !plainDirExists(d) {
				t.Fatalf("custom platform dir was not created: %s", d)
			}
		}
	})

	t.Run("custom root existing wins over default data", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		def := filepath.Join(root, "share", "Backup")
		custom := filepath.Join(root, "other", "Backup")
		_ = os.MkdirAll(filepath.Join(def, ".guicang-devices"), 0o755)
		_ = os.WriteFile(filepath.Join(def, "old.bin"), []byte("old"), 0o644)
		_ = os.MkdirAll(custom, 0o755)
		res := resolveStartupBackupRoot(custom, def, dataDir, filepath.Join(dataDir, "protocol"), logFor(t, dataDir))
		if res.Root != custom || !res.Custom || res.Fallback {
			t.Fatalf("resolution = %+v, want custom root", res)
		}
		if b, _ := os.ReadFile(filepath.Join(def, "old.bin")); string(b) != "old" {
			t.Fatal("default data must be preserved when a custom root is configured")
		}
	})

	t.Run("unusable saved roots fall back clearly to default", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			saved func(root string) string
		}{
			{"relative", func(root string) string { return `relative\path` }},
			{"drive-root", func(root string) string { return filepath.VolumeName(root) + `\` }},
			{"dotdot", func(root string) string {
				return root + string(filepath.Separator) + "a" + string(filepath.Separator) + ".." + string(filepath.Separator) + "b"
			}},
			{"data-dir", func(root string) string { return filepath.Join(root, "data") }},
			{"inside-protocol", func(root string) string { return filepath.Join(root, "data", "protocol", "sub") }},
			{"existing-file", func(root string) string {
				p := filepath.Join(root, "not-a-dir.txt")
				_ = os.WriteFile(p, []byte("x"), 0o644)
				return p
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				root := t.TempDir()
				dataDir := filepath.Join(root, "data")
				_ = os.MkdirAll(dataDir, 0o755)
				def := filepath.Join(root, "share", "Backup")
				_ = os.MkdirAll(filepath.Join(def, ".guicang-devices"), 0o755)
				_ = os.WriteFile(filepath.Join(def, "precious.bin"), []byte("keep"), 0o644)
				saved := tc.saved(root)
				res := resolveStartupBackupRoot(saved, def, dataDir, filepath.Join(dataDir, "protocol"), logFor(t, dataDir))
				if res.Root != filepath.Dir(def) || !res.Fallback || res.Custom {
					t.Fatalf("resolution = %+v, want fallback to default base %q", res, filepath.Dir(def))
				}
				if res.Layout.XiaomiRoot != def || !res.Layout.LegacyXiaomiRoot {
					t.Fatalf("fallback layout = %+v, want legacy Xiaomi root %q preserved", res.Layout, def)
				}
				if res.Warning == "" {
					t.Fatal("fallback must carry a clear warning")
				}
				if b, _ := os.ReadFile(filepath.Join(def, "precious.bin")); string(b) != "keep" {
					t.Fatal("existing default data was lost on fallback")
				}
			})
		}
	})

	t.Run("saved root equal to default is not custom", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		def := filepath.Join(root, "share", "Backup")
		res := resolveStartupBackupRoot(def, def, dataDir, filepath.Join(dataDir, "protocol"), logFor(t, dataDir))
		if res.Root != filepath.Dir(def) || res.Custom || res.Fallback {
			t.Fatalf("resolution = %+v", res)
		}
		if res.Layout.XiaomiRoot != filepath.Join(filepath.Dir(def), "pengpaiback") {
			t.Fatalf("saved old-default path with no data must map to the fresh layout: %+v", res.Layout)
		}
	})
}

func TestStorageAndSMBFollowCustomBackupRoot(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	_ = os.MkdirAll(dataDir, 0o755)
	// A stale selection from the legacy layout must not override the configured root.
	if err := os.WriteFile(filepath.Join(dataDir, "settings.json"), []byte(`{"selectedRel":"Backup"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	custom := filepath.Join(root, "elsewhere", "MyBackup")
	if err := os.MkdirAll(custom, 0o755); err != nil {
		t.Fatal(err)
	}
	log := quietLog(t, filepath.Join(dataDir, "logs"))
	st, err := NewStorageForBackupRoot(dataDir, custom, log)
	if err != nil {
		t.Fatalf("NewStorageForBackupRoot: %v", err)
	}
	if st.ShareDir() != custom {
		t.Fatalf("ShareDir = %q, want base %q", st.ShareDir(), custom)
	}
	if st.SelectedRel() != "pengpaiback" {
		t.Fatalf("forced SelectedRel = %q, want pengpaiback", st.SelectedRel())
	}
	xiaomiRoot := filepath.Join(custom, "pengpaiback")
	if st.BaseRoot() != custom || st.EffectiveLayout().XiaomiRoot != xiaomiRoot || st.EffectiveLayout().AppleRoot != filepath.Join(custom, "apple") {
		t.Fatalf("unified layout not derived from custom base: %+v", st.EffectiveLayout())
	}
	// settings.json was rewritten with the forced rel.
	var saved persistedSettings
	if raw, err := os.ReadFile(filepath.Join(dataDir, "settings.json")); err == nil {
		_ = json.Unmarshal(raw, &saved)
	}
	if saved.SelectedRel != "pengpaiback" {
		t.Fatalf("settings.json selectedRel = %q, want pengpaiback", saved.SelectedRel)
	}
	gotRoot, err := st.SelectedRoot()
	if err != nil {
		t.Fatalf("SelectedRoot: %v", err)
	}
	if !sameBackupPath(gotRoot, xiaomiRoot) {
		t.Fatalf("SelectedRoot = %q, want %q", gotRoot, xiaomiRoot)
	}
	// The legacy storage API must not switch away from the configured root...
	if _, err := st.Select("Backup", true); err == nil {
		t.Fatal("managed storage accepted a selection other than the configured backup root")
	}
	if st.SelectedRel() != "pengpaiback" {
		t.Fatalf("selection changed after rejected Select: %q", st.SelectedRel())
	}
	// ...but re-selecting the configured basename works.
	if _, err := st.Select("pengpaiback", true); err != nil {
		t.Fatalf("Select(configured basename): %v", err)
	}
	if _, err := os.Stat(filepath.Join(xiaomiRoot, devicesDirName)); err != nil {
		t.Fatalf("managed marker missing in custom root: %v", err)
	}
	// View must not scan siblings; it lists only the configured candidate.
	view := st.View()
	if view.Selected != "pengpaiback" || len(view.Candidates) != 1 || view.Candidates[0].Rel != "pengpaiback" || !view.Candidates[0].Selected {
		t.Fatalf("managed storage view mismatch: selected=%q candidates=%+v", view.Selected, view.Candidates)
	}
	if view.BasePath != custom || view.XiaomiRoot != xiaomiRoot || view.AppleRoot != filepath.Join(custom, "apple") {
		t.Fatalf("storage view platform roots wrong: %+v", view)
	}

	cfg := Config{DataDir: dataDir, ShareDir: filepath.Join(root, "share"), BackupRoot: custom}
	smb := newSMBRuntime(cfg, log)
	info := smb.Info()
	if !sameBackupPath(info.Root, xiaomiRoot) {
		t.Fatalf("SMBInfo.Root = %q, want %q", info.Root, xiaomiRoot)
	}
	if info.Directory != "pengpaiback" {
		t.Fatalf("SMBInfo.Directory = %q, want pengpaiback", info.Directory)
	}
	if smb.shareDir != custom {
		t.Fatalf("SMB served parent = %q, want base %q", smb.shareDir, custom)
	}
	// config mirrors what Start() writes: localRoot=custom, directory=basename,
	// and the helper would be launched with -serve-root=parent.
	sc := smbStorageConfig{Share: "XiaomiStorage", Directory: filepath.Base(smb.root), LocalRoot: smb.root, Enabled: true}
	// managed_storage.py requires directory == localRoot.name; dfs_root is then
	// /XiaomiStorage/<directory>, which is what restore mapping uses.
	if filepath.Base(sc.Directory) != filepath.Base(sc.LocalRoot) {
		t.Fatalf("directory %q must equal localRoot basename %q", sc.Directory, filepath.Base(sc.LocalRoot))
	}
}

func TestSMBRuntimeDefaultRootStillBackup(t *testing.T) {
	root := t.TempDir()
	shareDir := filepath.Join(root, "share")
	cfg := Config{DataDir: filepath.Join(root, "data"), ShareDir: shareDir} // BackupRoot unset -> legacy default
	log := quietLog(t, filepath.Join(root, "data", "logs"))
	smb := newSMBRuntime(cfg, log)
	if !sameBackupPath(smb.root, filepath.Join(shareDir, "pengpaiback")) {
		t.Fatalf("default SMB root = %q", smb.root)
	}
	if info := smb.Info(); info.Directory != "pengpaiback" {
		t.Fatalf("default SMB directory = %q, want pengpaiback", info.Directory)
	}
}

func TestParseConfigDesktopFlags(t *testing.T) {
	dir := t.TempDir()
	cfg, _, err := parseConfig([]string{"--desktop", "--data-dir", filepath.Join(dir, "data"), "--share-dir", filepath.Join(dir, "share")}, &strings.Builder{}, &strings.Builder{})
	if err != nil {
		t.Fatalf("parseConfig --desktop: %v", err)
	}
	if !cfg.Desktop || !cfg.NoBrowser {
		t.Fatalf("--desktop must set Desktop and imply NoBrowser: %+v", cfg)
	}
	if cfg.Listen != "127.0.0.1:0" {
		t.Fatalf("desktop default listen = %q, want ephemeral loopback", cfg.Listen)
	}
	if cfg.WebListen != "127.0.0.1:8080" {
		t.Fatalf("default web-listen = %q", cfg.WebListen)
	}
	if cfg.BackupRoot != cfg.ShareDir || cfg.XiaomiRoot != filepath.Join(cfg.ShareDir, "pengpaiback") || cfg.AppleRoot != filepath.Join(cfg.ShareDir, "apple") {
		t.Fatalf("default unified roots = base %q xiaomi %q apple %q", cfg.BackupRoot, cfg.XiaomiRoot, cfg.AppleRoot)
	}

	cfg2, _, err := parseConfig([]string{"--desktop", "--listen", "127.0.0.1:18099", "--web-listen", "127.0.0.1:18098", "--data-dir", filepath.Join(dir, "d2")}, &strings.Builder{}, &strings.Builder{})
	if err != nil {
		t.Fatalf("parseConfig explicit: %v", err)
	}
	if cfg2.Listen != "127.0.0.1:18099" || cfg2.WebListen != "127.0.0.1:18098" || !cfg2.Desktop || !cfg2.NoBrowser {
		t.Fatalf("explicit desktop flags not honoured: %+v", cfg2)
	}

	// Non-desktop behaviour is unchanged: default listen 8080, no-browser false.
	cfg3, _, err := parseConfig([]string{"--data-dir", filepath.Join(dir, "d3")}, &strings.Builder{}, &strings.Builder{})
	if err != nil {
		t.Fatalf("parseConfig cli: %v", err)
	}
	if cfg3.Desktop || cfg3.Listen != defaultListen || cfg3.NoBrowser {
		t.Fatalf("non-desktop defaults changed: %+v", cfg3)
	}
	if _, _, err := parseConfig([]string{"--web-listen", "not-an-addr"}, &strings.Builder{}, &strings.Builder{}); err == nil {
		t.Fatal("invalid --web-listen accepted")
	}
}
