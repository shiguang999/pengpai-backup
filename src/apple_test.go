package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	appleTestUDID1 = "00008110-001234567890001E"
	appleTestUDID2 = "00008110-001234567890002E"
	appleTestUDID3 = "00008110-001234567890003E"
)

var errAppleTestNotFound = errors.New("not found")

func appleToolExt() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

func appleWriteFakeTools(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir tools: %v", err)
	}
	for _, key := range appleToolKeys {
		p := filepath.Join(dir, appleToolFileName(key, runtime.GOOS))
		if err := os.WriteFile(p, []byte("fake tool placeholder"), 0o755); err != nil {
			t.Fatalf("write fake tool %s: %v", p, err)
		}
		if runtime.GOOS != "windows" {
			_ = os.Chmod(p, 0o755)
		}
	}
}

func appleWriteFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// appleWriteStandardBackupFiles writes a minimal standard iOS backup layout
// (Manifest.db / Manifest.plist / Status.plist / Info.plist + two data blobs).
// It has no *testing.T so fake runners can call it from their goroutine.
func appleWriteStandardBackupFiles(appleRoot, udid, name, snapshotState string, encrypted bool) (string, error) {
	dir := filepath.Join(appleRoot, udid)
	if err := os.MkdirAll(filepath.Join(dir, "00"), 0o755); err != nil {
		return dir, err
	}
	enc := "false"
	if encrypted {
		enc = "true"
	}
	files := map[string]string{
		"Manifest.db":    "SQLite format 3\x00 fake manifest index (never parsed)",
		"Manifest.plist": "bplist00fake-manifest",
		"00/0000000000000000000000000000000000000000": strings.Repeat("A", 123),
		"00/0000000000000000000000000000000000000001": strings.Repeat("B", 77),
		"Status.plist": `<?xml version="1.0" encoding="UTF-8"?>` + "\n" +
			`<plist version="1.0"><dict>` +
			`<key>BackupState</key><string>new</string>` +
			`<key>SnapshotState</key><string>` + snapshotState + `</string>` +
			`<key>IsEncrypted</key><` + enc + `/>` +
			`</dict></plist>`,
		"Info.plist": `<?xml version="1.0" encoding="UTF-8"?>` + "\n" +
			`<plist version="1.0"><dict>` +
			`<key>Device Name</key><string>` + name + `</string>` +
			`<key>Product Type</key><string>iPhone15,2</string>` +
			`<key>Product Version</key><string>17.5</string>` +
			`<key>Last Backup Date</key><date>2026-12-25T10:00:00Z</date>` +
			`<key>IsEncrypted</key><` + enc + `/>` +
			`</dict></plist>`,
	}
	for rel, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return dir, err
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			return dir, err
		}
	}
	ts := time.Unix(1760000000, 0)
	_ = os.Chtimes(filepath.Join(dir, "Info.plist"), ts, ts)
	return dir, nil
}

func appleWriteStandardBackup(t *testing.T, appleRoot, udid, name, snapshotState string, encrypted bool) string {
	t.Helper()
	dir, err := appleWriteStandardBackupFiles(appleRoot, udid, name, snapshotState, encrypted)
	if err != nil {
		t.Fatalf("write backup %s: %v", udid, err)
	}
	return dir
}

// appleTestSumFiles is an independent (non-production) byte/file counter used
// to cross-check appleDirUsage results.
func appleTestSumFiles(t *testing.T, dir string) (int64, int) {
	t.Helper()
	var total int64
	files := 0
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return ierr
		}
		total += info.Size()
		files++
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
	return total, files
}

type appleTestEnv struct {
	mgr        *AppleManager
	st         *Storage
	automation *Automation
	shareDir   string
	dataDir    string
	toolsDir   string
}

func appleNewEnv(t *testing.T) *appleTestEnv {
	t.Helper()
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
	if _, err := st.Select("Backup", true); err != nil {
		t.Fatalf("Select: %v", err)
	}
	auto, err := NewAutomation(st, dataDir, log)
	if err != nil {
		t.Fatalf("NewAutomation: %v", err)
	}
	toolsDir := filepath.Join(root, "tools")
	appleWriteFakeTools(t, toolsDir)
	mgr := NewAppleManager(st, log)
	empty := filepath.Join(root, "empty")
	if err := os.MkdirAll(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	mgr.exeDir = empty
	mgr.cwd = empty
	mgr.lookPath = func(string) (string, error) { return "", errAppleTestNotFound }
	mgr.listTimeout = 500 * time.Millisecond
	mgr.infoTimeout = 300 * time.Millisecond
	mgr.getenv = func(k string) string {
		if k == "PENGPAI_APPLE_TOOLS_DIR" {
			return toolsDir
		}
		return ""
	}
	mgr.AttachAutomation(auto)
	return &appleTestEnv{mgr: mgr, st: st, automation: auto, shareDir: shareDir, dataDir: dataDir, toolsDir: toolsDir}
}

// appleRoot resolves the selected backup root fresh each call, mirroring the
// manager's dynamic resolution (the root may have changed since setup).
func (e *appleTestEnv) appleRoot(t *testing.T) string {
	t.Helper()
	root, err := e.st.SelectedRoot()
	if err != nil {
		t.Fatalf("SelectedRoot: %v", err)
	}
	return filepath.Join(root, appleDirName)
}

func (e *appleTestEnv) activeJobs() int {
	e.mgr.mu.Lock()
	defer e.mgr.mu.Unlock()
	return len(e.mgr.jobs)
}

func appleWait(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for %s", timeout, what)
}

// ---------------------------------------------------------------------------
// Fake runner
// ---------------------------------------------------------------------------

type appleFakeRunner struct {
	mu         sync.Mutex
	backupArgs map[string][]string
	run        func(ctx context.Context, name string, args []string, onLine func(string)) (int, error)
}

func (f *appleFakeRunner) Run(ctx context.Context, name string, args []string, onLine func(string)) (int, error) {
	if name == "idevicebackup2" {
		udid := ""
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "-u" {
				udid = args[i+1]
			}
		}
		f.mu.Lock()
		if f.backupArgs == nil {
			f.backupArgs = map[string][]string{}
		}
		f.backupArgs[udid] = append([]string(nil), args...)
		f.mu.Unlock()
	}
	if f.run == nil {
		return 1, errors.New("fake runner has no handler")
	}
	return f.run(ctx, name, args, onLine)
}

func (f *appleFakeRunner) recordedArgs(udid string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.backupArgs[udid]...)
}

type appleFakeBackupFunc func(ctx context.Context, udid string, full bool, appleRoot string, onLine func(string)) (int, error)

// appleFakeWithBackup builds a runner that behaves like the three upstream
// tools: idevice_id -l lists udids, ideviceinfo -u UDID -k KEY returns the
// canned field, idevicebackup2 runs the supplied backup handler after checking
// the argv contract. names missing from the map fall back to the UDID for
// DeviceName (like a failed ideviceinfo query).
func appleFakeWithBackup(udids []string, names map[string]string, backup appleFakeBackupFunc) *appleFakeRunner {
	return &appleFakeRunner{run: func(ctx context.Context, name string, args []string, onLine func(string)) (int, error) {
		switch name {
		case "idevice_id":
			if len(args) != 1 || args[0] != "-l" {
				return 2, fmt.Errorf("unexpected idevice_id args %v", args)
			}
			for _, u := range udids {
				onLine(u)
			}
			return 0, nil
		case "ideviceinfo":
			udid, key := "", ""
			for i := 0; i+1 < len(args); i++ {
				if args[i] == "-u" {
					udid = args[i+1]
				}
				if args[i] == "-k" {
					key = args[i+1]
				}
			}
			if len(args) != 4 || udid == "" || key == "" {
				return 2, fmt.Errorf("unexpected ideviceinfo args %v", args)
			}
			nm, known := names[udid]
			switch key {
			case "DeviceName":
				if known {
					onLine(nm)
				} else {
					return 1, errors.New("device not found")
				}
			case "ProductType":
				onLine("iPhone15,2")
			case "ProductVersion":
				onLine("17.5")
			default:
				return 2, fmt.Errorf("unexpected ideviceinfo key %q", key)
			}
			return 0, nil
		case "idevicebackup2":
			if len(args) < 4 || args[0] != "-u" || args[2] != "backup" {
				return 2, fmt.Errorf("unexpected idevicebackup2 args %v", args)
			}
			udid := args[1]
			full := false
			root := args[len(args)-1]
			if len(args) == 5 {
				if args[3] != "--full" {
					return 2, fmt.Errorf("expected --full before appleRoot, got %v", args)
				}
				full = true
			} else if len(args) != 4 || args[3] != root {
				return 2, fmt.Errorf("unexpected idevicebackup2 args %v", args)
			}
			if backup == nil {
				return 0, nil
			}
			return backup(ctx, udid, full, root, onLine)
		}
		return 1, fmt.Errorf("unexpected tool %q", name)
	}}
}

// ---------------------------------------------------------------------------
// Pure helpers
// ---------------------------------------------------------------------------

func TestAppleValidUDID(t *testing.T) {
	valid := []string{
		"00008110-001234567890001E",
		"00008030-001A2B3C4D5E6F70",
		"a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", // 40-char legacy hex
		"ABCDEF12",
		"abcdefgh-1234",
		"--------",
		"00008110-001234567890001",
		"0000-0811",
	}
	for _, s := range valid {
		if !validAppleUDID(s) {
			t.Errorf("validAppleUDID(%q) = false, want true", s)
		}
	}
	invalid := []string{
		"", "short", "abc1234", strings.Repeat("A", 65),
		"00008110 001234567890001E", // space
		"00008110/001234567890001E", // slash
		`00008110\001234567890001E`, // backslash
		"00008110-001234567890001E\n",
		"00008110-001234567890001E;id",
		"00008110-001234567890001E\x00",
		"$(whoami)", "../../etc/passwd", "-u", "--full",
		"00008110-001234567890001E'",
	}
	for _, s := range invalid {
		if validAppleUDID(s) {
			t.Errorf("validAppleUDID(%q) = true, want false", s)
		}
	}
}

func TestAppleReadLinesPercentAndSanitizers(t *testing.T) {
	var got []string
	appleReadLines(strings.NewReader("one\ntwo\rthree\r\nfour\n"), 100, func(s string) { got = append(got, s) })
	if want := []string{"one", "two", "three", "four"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("appleReadLines = %#v, want %#v", got, want)
	}

	// Over-long lines are bounded and the remainder of the logical line is dropped.
	var gotLong []string
	appleReadLines(strings.NewReader(strings.Repeat("x", 5000)+"\nshort\n"), 10, func(s string) { gotLong = append(gotLong, s) })
	if len(gotLong) != 2 || gotLong[0] != "xxxxxxxxxx…" || gotLong[1] != "short" {
		t.Fatalf("long-line handling = %#v", gotLong)
	}

	pctCases := []struct {
		line string
		pct  int
		ok   bool
	}{
		{"[==========]  42%", 42, true},
		{"[====      ]  99.9%", 99, true},
		{"100%", 100, true},
		{"101%", 0, false},
		{"no percentage here", 0, false},
		{"12.5 %", 12, true},
	}
	for _, c := range pctCases {
		pct, ok := appleParsePercent(c.line)
		if pct != c.pct || ok != c.ok {
			t.Errorf("appleParsePercent(%q) = (%d,%v), want (%d,%v)", c.line, pct, ok, c.pct, c.ok)
		}
	}

	for _, line := range []string{"Enter backup password:", "Please enter the passcode", "This is an encrypted backup."} {
		if !appleLineNeedsPassword(line) {
			t.Errorf("appleLineNeedsPassword(%q) = false, want true", line)
		}
	}
	for _, line := range []string{"Backup started", "Receiving files", "[=====] 50%"} {
		if appleLineNeedsPassword(line) {
			t.Errorf("appleLineNeedsPassword(%q) = true, want false", line)
		}
	}

	env := appleChildEnv([]string{"PATH=/bin", "BACKUP_PASSWORD=secret1", "backup_password_new=secret2", "HOME=/h", "BACKUP_PASSWORD-extra=keep"})
	joined := strings.Join(env, "|")
	if strings.Contains(joined, "secret1") || strings.Contains(joined, "secret2") {
		t.Fatalf("password variables leaked into child env: %v", env)
	}
	if !strings.Contains(joined, "PATH=/bin") || !strings.Contains(joined, "HOME=/h") || !strings.Contains(joined, "BACKUP_PASSWORD-extra=keep") {
		t.Fatalf("unrelated env entries were dropped: %v", env)
	}

	san := appleSanitizeOutputLine("\x1b[31mERROR\x1b[0m\tboom\r\n")
	if strings.ContainsRune(san, 0x1b) || strings.ContainsAny(san, "\r\n\t") {
		t.Fatalf("control characters survived sanitization: %q", san)
	}
	if !strings.Contains(san, "ERROR") || !strings.Contains(san, "boom") {
		t.Fatalf("sanitize dropped visible text: %q", san)
	}

	tail := appleJoinTail([]string{"write /tmp/root/apple/udid failed", "second"}, 300, "/tmp/root/apple", "/tmp/root")
	if strings.Contains(tail, "/tmp/root") {
		t.Fatalf("absolute root leaked into tail: %q", tail)
	}
	if !strings.Contains(tail, "[备份目录]") || !strings.Contains(tail, "second") {
		t.Fatalf("tail = %q", tail)
	}
	if got := appleHumanBytes(1536); got != "1.5 KB" {
		t.Fatalf("appleHumanBytes(1536) = %q", got)
	}
}

// ---------------------------------------------------------------------------
// Tool discovery
// ---------------------------------------------------------------------------

func TestAppleToolDiscovery(t *testing.T) {
	newManager := func(env map[string]string) *AppleManager {
		m := NewAppleManager(nil, nil)
		m.exeDir = t.TempDir()
		m.cwd = t.TempDir()
		m.getenv = func(k string) string { return env[k] }
		m.lookPath = func(string) (string, error) { return "", errAppleTestNotFound }
		return m
	}

	t.Run("none", func(t *testing.T) {
		m := newManager(map[string]string{})
		tools, bins := m.resolveTools()
		if tools.Found || tools.IDeviceID != "" || tools.IDeviceInfo != "" || tools.IDeviceBackup2 != "" {
			t.Fatalf("expected no tools, got %+v", tools)
		}
		if tools.Missing == nil || len(tools.Missing) != 3 {
			t.Fatalf("Missing = %#v, want 3 entries", tools.Missing)
		}
		for _, k := range appleToolKeys {
			if bins[k] != "" {
				t.Fatalf("bin[%s] = %q, want empty", k, bins[k])
			}
		}
	})

	t.Run("env tools dir", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "bin")
		appleWriteFakeTools(t, dir)
		m := newManager(map[string]string{"PENGPAI_APPLE_TOOLS_DIR": dir})
		tools, _ := m.resolveTools()
		if !tools.Found || len(tools.Missing) != 0 {
			t.Fatalf("tools = %+v, want found", tools)
		}
		if tools.Dir != dir {
			t.Fatalf("Dir = %q, want %q", tools.Dir, dir)
		}
		if want := filepath.Join(dir, appleToolFileName("idevicebackup2", runtime.GOOS)); tools.IDeviceBackup2 != want {
			t.Fatalf("IDeviceBackup2 = %q, want %q", tools.IDeviceBackup2, want)
		}
	})

	t.Run("env bin dir alias", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "bin")
		appleWriteFakeTools(t, dir)
		m := newManager(map[string]string{"PENGPAI_APPLE_BIN_DIR": dir})
		tools, _ := m.resolveTools()
		if !tools.Found || tools.Dir != dir {
			t.Fatalf("tools = %+v", tools)
		}
	})

	t.Run("exeDir apple-kit bin", func(t *testing.T) {
		m := newManager(map[string]string{})
		dir := filepath.Join(m.exeDir, "apple-kit", "bin")
		appleWriteFakeTools(t, dir)
		tools, _ := m.resolveTools()
		if !tools.Found || tools.Dir != dir || !strings.HasPrefix(tools.IDeviceID, dir) {
			t.Fatalf("tools = %+v, want under %q", tools, dir)
		}
	})

	t.Run("cwd apple-kit bin", func(t *testing.T) {
		m := newManager(map[string]string{})
		dir := filepath.Join(m.cwd, "apple-kit", "bin")
		appleWriteFakeTools(t, dir)
		tools, _ := m.resolveTools()
		if !tools.Found || tools.Dir != dir {
			t.Fatalf("tools = %+v, want under %q", tools, dir)
		}
	})

	t.Run("PATH fallback", func(t *testing.T) {
		m := newManager(map[string]string{})
		dir := filepath.Join(t.TempDir(), "path-bin")
		appleWriteFakeTools(t, dir)
		m.lookPath = func(name string) (string, error) {
			p := filepath.Join(dir, name)
			if _, err := os.Stat(p); err == nil {
				return p, nil
			}
			return "", errAppleTestNotFound
		}
		tools, _ := m.resolveTools()
		if !tools.Found || tools.Dir != dir {
			t.Fatalf("tools = %+v, want PATH dir %q", tools, dir)
		}
	})

	t.Run("per tool override absolute path", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "bin")
		appleWriteFakeTools(t, dir)
		customDir := t.TempDir()
		custom := filepath.Join(customDir, "my-ideviceinfo"+appleToolExt())
		if err := os.WriteFile(custom, []byte("custom"), 0o755); err != nil {
			t.Fatal(err)
		}
		m := newManager(map[string]string{"PENGPAI_APPLE_TOOLS_DIR": dir, "PENGPAI_APPLE_IDEVICEINFO": custom})
		tools, _ := m.resolveTools()
		if !tools.Found || tools.IDeviceInfo != custom {
			t.Fatalf("override not honoured: %+v", tools)
		}
		if want := filepath.Join(dir, appleToolFileName("idevice_id", runtime.GOOS)); tools.IDeviceID != want {
			t.Fatalf("IDeviceID = %q, want %q", tools.IDeviceID, want)
		}
	})

	t.Run("override missing does not fall back", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "bin")
		appleWriteFakeTools(t, dir)
		m := newManager(map[string]string{"PENGPAI_APPLE_TOOLS_DIR": dir, "PENGPAI_APPLE_IDEVICEINFO": filepath.Join(t.TempDir(), "does-not-exist")})
		tools, _ := m.resolveTools()
		if tools.Found || len(tools.Missing) != 1 || tools.Missing[0] != "ideviceinfo" {
			t.Fatalf("tools = %+v, want only ideviceinfo missing", tools)
		}
	})

	t.Run("partial install", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, appleToolFileName("idevice_id", runtime.GOOS)), []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
		m := newManager(map[string]string{"PENGPAI_APPLE_TOOLS_DIR": dir})
		tools, _ := m.resolveTools()
		if tools.Found || len(tools.Missing) != 2 || tools.Missing[0] != "ideviceinfo" || tools.Missing[1] != "idevicebackup2" {
			t.Fatalf("tools = %+v", tools)
		}
		if tools.IDeviceID == "" {
			t.Fatalf("idevice_id should still be reported as found: %+v", tools)
		}
	})

	t.Run("non executable ignored on unix", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows tool validity is based on the .exe extension")
		}
		dir := t.TempDir()
		for _, key := range appleToolKeys {
			if err := os.WriteFile(filepath.Join(dir, key), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		m := newManager(map[string]string{"PENGPAI_APPLE_TOOLS_DIR": dir})
		tools, _ := m.resolveTools()
		if tools.Found {
			t.Fatalf("non-executable files must not count as tools: %+v", tools)
		}
	})

	t.Run("max concurrency env", func(t *testing.T) {
		cases := map[string]int{"": 2, "abc": 2, "0": 2, "-1": 2, "1": 1, "3": 3, "99": 8}
		for raw, want := range cases {
			got := appleMaxConcurrentFromEnv(func(k string) string {
				if k == "PENGPAI_APPLE_MAX_CONCURRENT" {
					return raw
				}
				return ""
			})
			if got != want {
				t.Errorf("appleMaxConcurrentFromEnv(%q) = %d, want %d", raw, got, want)
			}
		}
	})
}

// ---------------------------------------------------------------------------
// Plist parsing and backup directory scanning
// ---------------------------------------------------------------------------

func TestAppleParsePlistXML(t *testing.T) {
	xml := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Device Name</key><string>小明的 iPhone &amp; iPad</string>
	<key>Product Type</key><string>iPhone15,2</string>
	<key>Last Backup Date</key><date>2026-12-25T10:00:00Z</date>
	<key>IsEncrypted</key><false/>
	<key>WillEncrypt</key><true/>
	<key>Build</key><integer>42</integer>
	<key>Nested</key><dict><key>Apps</key><array><string>a</string><string>b</string></array></dict>
</dict>
</plist>`
	m, ok := appleParsePlistXML([]byte(xml))
	if !ok {
		t.Fatal("appleParsePlistXML failed on valid XML plist")
	}
	if got := applePlistString(m, "Device Name"); got != "小明的 iPhone & iPad" {
		t.Errorf("Device Name = %q", got)
	}
	if got := applePlistString(m, "Product Type"); got != "iPhone15,2" {
		t.Errorf("Product Type = %q", got)
	}
	if got := applePlistString(m, "Last Backup Date"); got != "2026-12-25T10:00:00Z" {
		t.Errorf("Last Backup Date = %q", got)
	}
	if applePlistBool(m, "IsEncrypted") {
		t.Errorf("IsEncrypted should be false")
	}
	if !applePlistBool(m, "WillEncrypt") {
		t.Errorf("WillEncrypt should be true")
	}
	if got := applePlistString(m, "Build"); got != "" {
		t.Errorf("integer value must not be reported as string, got %q", got)
	}
	if v, ok := m["Build"].(int64); !ok || v != 42 {
		t.Errorf("Build = %#v, want int64(42)", m["Build"])
	}

	for name, data := range map[string]string{
		"binary":  "bplist00\xd1\x01\x02",
		"garbage": "not a plist at all",
		"empty":   "",
		"broken":  `<plist version="1.0"><dict><key>Device Name</key><string>oops</dict></plist>`,
		"other":   `<notplist><dict><key>a</key><string>b</string></dict></notplist>`,
	} {
		if _, ok := appleParsePlistXML([]byte(data)); ok {
			t.Errorf("appleParsePlistXML accepted %s input", name)
		}
	}
}

func TestAppleScanBackups(t *testing.T) {
	appleRoot := filepath.Join(t.TempDir(), appleDirName)
	if err := os.MkdirAll(appleRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	// Complete backup with XML plists.
	completeDir := appleWriteStandardBackup(t, appleRoot, appleTestUDID1, "小明的 iPhone", "finished", false)
	completeBytes, completeFiles := appleTestSumFiles(t, completeDir)

	// Missing Info.plist -> incomplete, name falls back to the UDID.
	incompleteDir := appleWriteStandardBackup(t, appleRoot, appleTestUDID2, "缺少 Info 的 iPhone", "finished", false)
	if err := os.Remove(filepath.Join(incompleteDir, "Info.plist")); err != nil {
		t.Fatal(err)
	}
	incompleteBytes, incompleteFiles := appleTestSumFiles(t, incompleteDir)

	// All four files but the snapshot is not finished -> incomplete.
	runningDir := appleWriteStandardBackup(t, appleRoot, appleTestUDID3, "进行中的 iPhone", "running", false)
	runningBytes, runningFiles := appleTestSumFiles(t, runningDir)

	// Encrypted backup reported as encrypted.
	encryptedUDID := "00008110-001234567890004E"
	encDir := appleWriteStandardBackup(t, appleRoot, encryptedUDID, "加密的 iPhone", "finished", true)
	encBytes, encFiles := appleTestSumFiles(t, encDir)

	// Noise that must be ignored.
	// "not_a_device" fails UDID validation (underscore); a folder such as
	// "not-a-device" would satisfy the documented [A-Za-z0-9-]{8,64} shape.
	if err := os.MkdirAll(filepath.Join(appleRoot, "not_a_device", "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	appleWriteFile(t, filepath.Join(appleRoot, "README.txt"), "ignore me", 0o644)

	env := appleNewEnv(t)
	// Point the manager at our fixture root (do not use the env's default root).
	got := env.mgr.scanAppleRoot(appleRoot)
	if len(got) != 4 {
		t.Fatalf("scanAppleRoot returned %d entries, want 4: %+v", len(got), got)
	}
	byUDID := map[string]AppleBackup{}
	for _, b := range got {
		byUDID[b.UDID] = b
	}

	b1, ok := byUDID[appleTestUDID1]
	if !ok {
		t.Fatalf("missing complete backup for %s", appleTestUDID1)
	}
	if b1.ID != appleBackupIDPrefix+appleTestUDID1 || b1.Kind != appleKindIOSBackup {
		t.Errorf("identity = %+v", b1)
	}
	if !b1.Complete || b1.Encrypted {
		t.Errorf("complete=%v encrypted=%v, want true/false", b1.Complete, b1.Encrypted)
	}
	if b1.DeviceName != "小明的 iPhone" || b1.ProductType != "iPhone15,2" || b1.ProductVersion != "17.5" {
		t.Errorf("metadata = %+v", b1)
	}
	if b1.LastBackupDate != "2026-12-25T10:00:00Z" || b1.SnapshotState != "finished" {
		t.Errorf("plist fields = %+v", b1)
	}
	if b1.CreatedAt != 1760000000 {
		t.Errorf("CreatedAt = %d, want Info.plist mtime 1760000000", b1.CreatedAt)
	}
	if b1.Bytes != completeBytes || b1.Files != completeFiles {
		t.Errorf("usage = (%d,%d), want (%d,%d)", b1.Bytes, b1.Files, completeBytes, completeFiles)
	}

	b2 := byUDID[appleTestUDID2]
	if b2.Complete {
		t.Errorf("backup without Info.plist must be incomplete: %+v", b2)
	}
	if b2.DeviceName != appleTestUDID2 {
		t.Errorf("DeviceName fallback = %q, want UDID", b2.DeviceName)
	}
	if b2.Bytes != incompleteBytes || b2.Files != incompleteFiles {
		t.Errorf("usage (incomplete) = (%d,%d), want (%d,%d)", b2.Bytes, b2.Files, incompleteBytes, incompleteFiles)
	}

	b3 := byUDID[appleTestUDID3]
	if b3.Complete {
		t.Errorf("running snapshot must be incomplete: %+v", b3)
	}
	if b3.SnapshotState != "running" || b3.DeviceName != "进行中的 iPhone" {
		t.Errorf("b3 = %+v", b3)
	}
	if b3.Bytes != runningBytes || b3.Files != runningFiles {
		t.Errorf("usage (running) = (%d,%d)?", b3.Bytes, b3.Files)
	}

	b4 := byUDID[encryptedUDID]
	if !b4.Encrypted || !b4.Complete || b4.Bytes != encBytes || b4.Files != encFiles {
		t.Errorf("encrypted backup = %+v", b4)
	}

	// No absolute paths in the JSON view.
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"path"`) || strings.Contains(string(raw), appleRoot) {
		t.Errorf("backup JSON leaks an absolute path: %s", raw)
	}

	// Missing root is an empty list, not an error; a missing device dir yields
	// a zero-value incomplete entry for pre-checks.
	if list := env.mgr.scanAppleRoot(filepath.Join(t.TempDir(), "absent")); len(list) != 0 {
		t.Errorf("missing root should scan to no backups, got %+v", list)
	}
	if empty := env.mgr.scanAppleUDIDDir(appleRoot, "00008110-00123456789000FF"); empty.Complete || empty.Bytes != 0 {
		t.Errorf("missing UDID dir = %+v", empty)
	}
}

// ---------------------------------------------------------------------------
// Status
// ---------------------------------------------------------------------------

func TestAppleStatusOfflineAndDynamicRoot(t *testing.T) {
	env := appleNewEnv(t)
	env.mgr.runner = appleFakeWithBackup(nil, nil, nil)

	// Ready tools, empty root: no dir created by status, no backups yet.
	st := env.mgr.Status()
	if st.Status != appleStatusReady || !st.Available || !st.ToolsFound || st.ToolsMissing {
		t.Fatalf("empty status = %+v", st)
	}
	if st.Tools.Dir != env.toolsDir || !st.Tools.Found || len(st.Tools.Missing) != 0 {
		t.Fatalf("tools = %+v", st.Tools)
	}
	root1 := env.appleRoot(t)
	if st.BackupRoot != root1 {
		t.Fatalf("BackupRoot = %q, want %q", st.BackupRoot, root1)
	}
	if st.Connected == nil || st.Devices == nil || st.Backups == nil {
		t.Fatalf("arrays must be non-nil in the status payload: %+v", st)
	}
	if len(st.Connected) != 0 || len(st.Devices) != 0 || len(st.Backups) != 0 {
		t.Fatalf("expected empty listings: %+v", st)
	}
	if _, err := os.Stat(root1); !os.IsNotExist(err) {
		t.Fatalf("Status must not create %s (err=%v)", root1, err)
	}

	// Offline backup appears under devices/backups with metadata from plists.
	appleWriteStandardBackup(t, root1, appleTestUDID1, "小明的 iPhone", "finished", false)
	dirInfo, err := os.Lstat(filepath.Join(root1, appleTestUDID1))
	if err != nil {
		t.Fatal(err)
	}
	_ = dirInfo
	st = env.mgr.Status()
	if len(st.Connected) != 0 {
		t.Fatalf("offline backup must not fabricate a connected device: %+v", st.Connected)
	}
	if len(st.Devices) != 1 || len(st.Backups) != 1 {
		t.Fatalf("devices=%d backups=%d, want 1/1", len(st.Devices), len(st.Backups))
	}
	d := st.Devices[0]
	if d.UDID != appleTestUDID1 || d.Connected || d.Name != "小明的 iPhone" || d.ProductType != "iPhone15,2" || d.ProductVersion != "17.5" {
		t.Errorf("offline device = %+v", d)
	}
	b := st.Backups[0]
	if d.BackupCount != 1 || d.TotalBytes != b.Bytes || d.LastBackupAt != b.CreatedAt || len(d.Backups) != 1 {
		t.Errorf("aggregation = %+v (backup %+v)", d, b)
	}
	if b.ID != appleBackupIDPrefix+appleTestUDID1 || b.Complete != true || b.Kind != appleKindIOSBackup || b.Files != 6 {
		t.Errorf("backup = %+v", b)
	}

	// Switch the storage selection: the manager must resolve the new root on
	// the next call (no stale cached root, no copying of old backups).
	if _, err := env.st.Select("Second", true); err != nil {
		t.Fatalf("Select Second: %v", err)
	}
	root2, err := env.st.SelectedRoot()
	if err != nil {
		t.Fatal(err)
	}
	root2 = filepath.Join(root2, appleDirName)
	st2 := env.mgr.Status()
	if st2.BackupRoot != root2 {
		t.Fatalf("after select, BackupRoot = %q, want %q", st2.BackupRoot, root2)
	}
	if len(st2.Backups) != 0 || len(st2.Devices) != 0 {
		t.Fatalf("new root must not show old root backups: %+v", st2)
	}
	appleWriteStandardBackup(t, root2, appleTestUDID2, "乙的 iPhone", "finished", false)
	st2 = env.mgr.Status()
	if len(st2.Backups) != 1 || st2.Backups[0].UDID != appleTestUDID2 {
		t.Fatalf("new root backups = %+v", st2.Backups)
	}
	if _, err := env.st.Select("Backup", true); err != nil {
		t.Fatalf("Select Backup: %v", err)
	}
	st3 := env.mgr.Status()
	if st3.BackupRoot != root1 || len(st3.Backups) != 1 || st3.Backups[0].UDID != appleTestUDID1 {
		t.Fatalf("switching back must see the first root only: root=%q backups=%+v", st3.BackupRoot, st3.Backups)
	}
}

func TestAppleStatusToolsAndDriverMissing(t *testing.T) {
	t.Run("tools_missing", func(t *testing.T) {
		env := appleNewEnv(t)
		empty := t.TempDir()
		env.mgr.getenv = func(string) string { return "" }
		env.mgr.exeDir = empty
		env.mgr.cwd = empty
		env.mgr.runner = appleFakeWithBackup(nil, nil, nil)
		// An offline backup is still listed even when the tools are missing.
		appleWriteStandardBackup(t, env.appleRoot(t), appleTestUDID1, "小明的 iPhone", "finished", false)

		st := env.mgr.Status()
		if st.Status != appleStatusToolsMissing || st.Available || st.ToolsFound || !st.ToolsMissing {
			t.Fatalf("status = %+v", st)
		}
		if st.ToolsFound == st.ToolsMissing {
			t.Fatalf("toolsFound/toolsMissing must be complementary: %+v", st)
		}
		if st.Tools.Found || st.Tools.Missing == nil || len(st.Tools.Missing) != 3 {
			t.Fatalf("tools = %+v", st.Tools)
		}
		if st.DriverError != "" {
			t.Errorf("driverError should be empty when tools are missing, got %q", st.DriverError)
		}
		if st.InstallHint == "" || !strings.Contains(st.InstallHint, "libimobiledevice") || !strings.Contains(st.InstallHint, "PENGPAI_APPLE_TOOLS_DIR") {
			t.Errorf("installHint = %q", st.InstallHint)
		}
		if st.InstallDocs == "" || !strings.Contains(st.Message, "未找到 Apple 备份工具") {
			t.Errorf("message=%q docs=%q", st.Message, st.InstallDocs)
		}
		if len(st.Devices) != 1 || len(st.Backups) != 1 {
			t.Fatalf("offline listing should still work: devices=%d backups=%d", len(st.Devices), len(st.Backups))
		}

		raw, _ := json.Marshal(st)
		for _, key := range []string{`"toolsFound":false`, `"toolsMissing":true`, `"found":false`, `"missing":["idevice_id","ideviceinfo","idevicebackup2"]`} {
			if !strings.Contains(string(raw), key) {
				t.Errorf("status JSON missing %s: %s", key, raw)
			}
		}
	})

	t.Run("driver_missing", func(t *testing.T) {
		env := appleNewEnv(t)
		fake := &appleFakeRunner{run: func(ctx context.Context, name string, args []string, onLine func(string)) (int, error) {
			if name == "idevice_id" {
				onLine("ERROR: Unable to retrieve device list!")
				return -1, errors.New("exit status -1")
			}
			return 1, fmt.Errorf("should not call %s when the device list fails", name)
		}}
		env.mgr.runner = fake
		st := env.mgr.Status()
		if st.Status != appleStatusDriverMissing || st.Available || !st.ToolsFound || st.ToolsMissing {
			t.Fatalf("status = %+v", st)
		}
		if st.Tools.Found != true || len(st.Tools.Missing) != 0 {
			t.Fatalf("tools should be found: %+v", st.Tools)
		}
		if !strings.Contains(st.DriverError, "Unable to retrieve device list") || !strings.Contains(st.DriverError, "退出码 -1") {
			t.Fatalf("driverError = %q", st.DriverError)
		}
		if st.InstallHint == "" || !strings.Contains(st.InstallHint, "Apple Mobile Device Service") || !strings.Contains(st.InstallHint, "usbmuxd") {
			t.Fatalf("installHint = %q", st.InstallHint)
		}
		if !strings.Contains(st.Message, "无法连接 Apple 设备服务") {
			t.Fatalf("message = %q", st.Message)
		}
		if len(st.Connected) != 0 || len(st.Devices) != 0 || len(st.Backups) != 0 {
			t.Fatalf("listings should be empty: %+v", st)
		}
		raw, _ := json.Marshal(st)
		for _, key := range []string{`"status":"driver_missing"`, `"available":false`, `"toolsFound":true`, `"toolsMissing":false`, `"found":true`, `"missing":[]`, `"driverError":`} {
			if !strings.Contains(string(raw), key) {
				t.Errorf("status JSON missing %s: %s", key, raw)
			}
		}
	})
}

// ---------------------------------------------------------------------------
// Backup jobs with a fake runner
// ---------------------------------------------------------------------------

func TestAppleBackupMultipleDevicesConcurrent(t *testing.T) {
	env := appleNewEnv(t)
	udids := []string{appleTestUDID1, appleTestUDID2, appleTestUDID3}
	names := map[string]string{
		appleTestUDID1: "iPhone 甲",
		appleTestUDID2: "iPhone 乙",
		appleTestUDID3: "iPhone 丙",
	}
	started := map[string]chan struct{}{
		appleTestUDID1: make(chan struct{}, 1),
		appleTestUDID2: make(chan struct{}, 1),
		appleTestUDID3: make(chan struct{}, 1),
	}
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseAll := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseAll()

	fake := appleFakeWithBackup(udids, names, func(ctx context.Context, udid string, full bool, appleRoot string, onLine func(string)) (int, error) {
		if _, err := appleWriteStandardBackupFiles(appleRoot, udid, names[udid], "finished", false); err != nil {
			return 1, err
		}
		onLine("Receiving files")
		onLine("[====      ]  42%\r")
		select {
		case started[udid] <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-ctx.Done():
			return -1, ctx.Err()
		}
		onLine("[==========] 100%\r")
		onLine("Backup completed")
		return 0, nil
	})
	env.mgr.runner = fake

	taskA, err := env.mgr.StartBackup(appleTestUDID1, false)
	if err != nil {
		t.Fatalf("StartBackup A: %v", err)
	}
	taskB, err := env.mgr.StartBackup(appleTestUDID2, true)
	if err != nil {
		t.Fatalf("StartBackup B: %v", err)
	}
	if taskA.ID != appleTaskIDPrefix+appleTestUDID1 || taskA.Kind != "backup" || taskA.State != automationStateRunning ||
		taskA.Source != "apple" || taskA.DeviceID != appleTestUDID1 || taskA.RecordID != appleBackupIDPrefix+appleTestUDID1 ||
		taskA.Title != "iPhone 甲 的 Apple 备份" {
		t.Fatalf("taskA = %+v", taskA)
	}
	if taskB.Title != "iPhone 乙 的 Apple 备份" || taskB.ID != appleTaskIDPrefix+appleTestUDID2 {
		t.Fatalf("taskB = %+v", taskB)
	}

	// Both processes must be in flight at the same time: wait for both started
	// signals before releasing either.
	for _, u := range []string{appleTestUDID1, appleTestUDID2} {
		select {
		case <-started[u]:
		case <-time.After(3 * time.Second):
			t.Fatalf("backup for %s did not start concurrently", u)
		}
	}

	// Same UDID while running -> 409 apple_backup_active.
	if _, err := env.mgr.StartBackup(appleTestUDID1, false); err == nil {
		t.Fatal("second backup for the same UDID must be rejected")
	} else {
		var ae *AppleError
		if !errors.As(err, &ae) || ae.Status != 409 || ae.Code != "apple_backup_active" {
			t.Fatalf("same-UDID error = %#v", err)
		}
	}
	// Third UDID over the default limit of 2 -> 429 apple_backup_limit.
	if _, err := env.mgr.StartBackup(appleTestUDID3, false); err == nil {
		t.Fatal("third concurrent backup must be rejected with the default limit of 2")
	} else {
		var ae *AppleError
		if !errors.As(err, &ae) || ae.Status != 429 || ae.Code != "apple_backup_limit" {
			t.Fatalf("limit error = %#v", err)
		}
	}

	// Progress lines were parsed into the persistent task while running.
	appleWait(t, 3*time.Second, "task A progress", func() bool {
		tk, ok := env.automation.TaskByID(taskA.ID)
		return ok && tk.State == automationStateRunning && tk.Percent == 42
	})
	running, _ := env.automation.TaskByID(taskA.ID)
	if running.Source != "apple" || running.Kind != "backup" {
		t.Fatalf("running task = %+v", running)
	}

	releaseAll()
	appleWait(t, 5*time.Second, "both backup jobs to finish", func() bool { return env.activeJobs() == 0 })

	checkDone := func(udid, wantTitle, wantSummaryPart string) {
		t.Helper()
		tk, ok := env.automation.TaskByID(appleTaskIDPrefix + udid)
		if !ok {
			t.Fatalf("task for %s not in automation history", udid)
		}
		if tk.State != automationStateCompleted || tk.Error != "" || tk.Percent != 100 {
			t.Fatalf("completed task %s = %+v", udid, tk)
		}
		if tk.Bytes <= 0 || tk.TotalBytes != tk.Bytes || tk.Source != "apple" || tk.Kind != "backup" ||
			tk.DeviceID != udid || tk.RecordID != appleBackupIDPrefix+udid || tk.Title != wantTitle ||
			tk.CompletedAt <= 0 {
			t.Fatalf("completed task fields %s = %+v", udid, tk)
		}
		if !strings.Contains(tk.Summary, wantSummaryPart) {
			t.Fatalf("task %s summary = %q, want %q", udid, tk.Summary, wantSummaryPart)
		}
	}
	checkDone(appleTestUDID1, "iPhone 甲 的 Apple 备份", "增量备份完成")
	checkDone(appleTestUDID2, "iPhone 乙 的 Apple 备份", "完整备份完成")

	// Command line contract: options before the command, --full only for the
	// full backup, appleRoot passed as one argv entry (no shell quoting).
	root := env.appleRoot(t)
	if got, want := fake.recordedArgs(appleTestUDID1), []string{"-u", appleTestUDID1, "backup", root}; !reflect.DeepEqual(got, want) {
		t.Errorf("incremental args = %#v, want %#v", got, want)
	}
	if got, want := fake.recordedArgs(appleTestUDID2), []string{"-u", appleTestUDID2, "backup", "--full", root}; !reflect.DeepEqual(got, want) {
		t.Errorf("full args = %#v, want %#v", got, want)
	}
	if got := fake.recordedArgs(appleTestUDID3); len(got) != 0 {
		t.Errorf("rejected start for UDID3 must not execute anything: %v", got)
	}

	// Listing isolation: one backup per device, each scoped to its own UDID dir.
	st := env.mgr.Status()
	// Two devices have backups; UDID3 is USB-connected without any backup yet.
	if len(st.Backups) != 2 || len(st.Devices) != 3 || len(st.Connected) != 3 {
		t.Fatalf("status backups=%d devices=%d connected=%d, want 2/3/3", len(st.Backups), len(st.Devices), len(st.Connected))
	}
	for _, d := range st.Devices {
		if d.UDID == appleTestUDID3 {
			if d.BackupCount != 0 || d.TotalBytes != 0 || d.LastBackupAt != 0 || len(d.Backups) != 0 || !d.Connected {
				t.Errorf("connected device without backups = %+v", d)
			}
			continue
		}
		if d.BackupCount != 1 || len(d.Backups) != 1 || d.Backups[0].UDID != d.UDID {
			t.Errorf("device listing crossed UDIDs: %+v", d)
		}
		if !d.Connected || d.Connection != "usb" {
			t.Errorf("device %s should be connected: %+v", d.UDID, d)
		}
	}
	byUDID := map[string]AppleBackup{}
	for _, b := range st.Backups {
		byUDID[b.UDID] = b
	}
	for _, u := range []string{appleTestUDID1, appleTestUDID2} {
		b, ok := byUDID[u]
		if !ok {
			t.Fatalf("no backup for %s", u)
		}
		if !b.Complete || b.Encrypted || b.ID != appleBackupIDPrefix+u || b.Kind != appleKindIOSBackup || b.Files == 0 || b.Bytes == 0 {
			t.Errorf("backup %s = %+v", u, b)
		}
		wantBytes, wantFiles := appleTestSumFiles(t, filepath.Join(root, u))
		if b.Bytes != wantBytes || b.Files != wantFiles {
			t.Errorf("backup %s usage = (%d,%d), want (%d,%d)", u, b.Bytes, b.Files, wantBytes, wantFiles)
		}
	}
	// backupRoot/tools are intentionally absolute in the status payload; the
	// backup and device listing entries must not carry a filesystem path.
	raw, _ := json.Marshal(st.Backups)
	if strings.Contains(string(raw), `"path"`) || strings.Contains(string(raw), env.shareDir) || strings.Contains(string(raw), jsonQuote(env.shareDir)) {
		t.Errorf("status JSON leaks an absolute path: %s", raw)
	}

	// The generic task history view includes both Apple tasks.
	view := env.automation.Tasks()
	appleTasks := 0
	for _, tk := range view.Tasks {
		if tk.Source == "apple" {
			appleTasks++
		}
	}
	if appleTasks < 2 {
		t.Errorf("task history has %d apple tasks, want 2", appleTasks)
	}
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestAppleBackupFailureModes(t *testing.T) {
	newRunning := func(t *testing.T, handler appleFakeBackupFunc) (*appleTestEnv, Task) {
		t.Helper()
		env := appleNewEnv(t)
		env.mgr.runner = appleFakeWithBackup([]string{appleTestUDID1}, map[string]string{appleTestUDID1: "iPhone 甲"}, handler)
		task, err := env.mgr.StartBackup(appleTestUDID1, false)
		if err != nil {
			t.Fatalf("StartBackup: %v", err)
		}
		return env, task
	}
	waitTerminal := func(t *testing.T, env *appleTestEnv, id string) Task {
		t.Helper()
		appleWait(t, 4*time.Second, "task "+id+" to become terminal", func() bool {
			tk, ok := env.automation.TaskByID(id)
			return ok && automationTaskStateTerminal(tk.State)
		})
		appleWait(t, 3*time.Second, "job slot release", func() bool { return env.activeJobs() == 0 })
		tk, _ := env.automation.TaskByID(id)
		return tk
	}

	t.Run("process error is redacted and recorded", func(t *testing.T) {
		env, task := newRunning(t, func(ctx context.Context, udid string, full bool, root string, onLine func(string)) (int, error) {
			onLine("Receiving files")
			onLine("ERROR: failed to write " + filepath.Join(root, udid, "00", "0000000000000000000000000000000000000000") + ": disk full")
			onLine("ERROR: boom")
			return 1, errors.New("exit status 1")
		})
		tk := waitTerminal(t, env, task.ID)
		if tk.State != automationStateFailed || tk.CompletedAt <= 0 {
			t.Fatalf("task = %+v", tk)
		}
		if !strings.Contains(tk.Error, "退出码 1") || !strings.Contains(tk.Error, "boom") {
			t.Fatalf("task error = %q", tk.Error)
		}
		if tk.Summary != "Apple 备份失败" {
			t.Fatalf("summary = %q", tk.Summary)
		}
		if strings.Contains(tk.Error, env.shareDir) {
			t.Fatalf("absolute backup root leaked into task error: %q", tk.Error)
		}
		if !strings.Contains(tk.Error, "[备份目录]") {
			t.Errorf("expected redacted root marker in error: %q", tk.Error)
		}
	})

	t.Run("password prompt aborts as needs_password", func(t *testing.T) {
		start := time.Now()
		env, task := newRunning(t, func(ctx context.Context, udid string, full bool, root string, onLine func(string)) (int, error) {
			onLine("Enter backup password:")
			<-ctx.Done()
			return -1, ctx.Err()
		})
		tk := waitTerminal(t, env, task.ID)
		if time.Since(start) > 3*time.Second {
			t.Fatalf("password prompt was not aborted promptly (%s)", time.Since(start))
		}
		if tk.State != automationStateFailed || !strings.Contains(tk.Error, "apple_backup_needs_password") {
			t.Fatalf("task = %+v", tk)
		}
		if !strings.Contains(tk.Error, "加密") {
			t.Errorf("needs_password message should explain encrypted backups: %q", tk.Error)
		}
	})

	t.Run("timeout kills the process and fails the task", func(t *testing.T) {
		env := appleNewEnv(t)
		env.mgr.backupTimeout = 40 * time.Millisecond
		env.mgr.runner = appleFakeWithBackup([]string{appleTestUDID1}, map[string]string{appleTestUDID1: "iPhone 甲"},
			func(ctx context.Context, udid string, full bool, root string, onLine func(string)) (int, error) {
				onLine("Receiving files")
				<-ctx.Done()
				return -1, ctx.Err()
			})
		task, err := env.mgr.StartBackup(appleTestUDID1, false)
		if err != nil {
			t.Fatalf("StartBackup: %v", err)
		}
		tk := waitTerminal(t, env, task.ID)
		if tk.State != automationStateFailed || !strings.Contains(tk.Error, "apple_backup_timeout") {
			t.Fatalf("task = %+v", tk)
		}
		if sortedState := tk.State; sortedState != "failed" {
			t.Fatalf("state = %q", tk.State)
		}
	})

	t.Run("exit 0 without a complete backup is failed", func(t *testing.T) {
		env, task := newRunning(t, func(ctx context.Context, udid string, full bool, root string, onLine func(string)) (int, error) {
			onLine("Backup completed")
			return 0, nil
		})
		tk := waitTerminal(t, env, task.ID)
		if tk.State != automationStateFailed || tk.Summary != "Apple 备份不完整" {
			t.Fatalf("task = %+v", tk)
		}
		if !strings.Contains(tk.Error, "不完整") || !strings.Contains(tk.Error, "Manifest.db") {
			t.Fatalf("task error = %q", tk.Error)
		}
	})

	t.Run("shutdown cancels the process and marks interrupted", func(t *testing.T) {
		env := appleNewEnv(t)
		started := make(chan struct{})
		var once sync.Once
		env.mgr.runner = appleFakeWithBackup([]string{appleTestUDID1}, map[string]string{appleTestUDID1: "iPhone 甲"},
			func(ctx context.Context, udid string, full bool, root string, onLine func(string)) (int, error) {
				once.Do(func() { close(started) })
				<-ctx.Done()
				return -1, ctx.Err()
			})
		task, err := env.mgr.StartBackup(appleTestUDID1, false)
		if err != nil {
			t.Fatalf("StartBackup: %v", err)
		}
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("backup did not start")
		}
		done := make(chan struct{})
		go func() {
			env.mgr.Shutdown(2 * time.Second)
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("Shutdown did not return within 5s")
		}
		if env.activeJobs() != 0 {
			t.Fatalf("jobs still active after Shutdown: %d", env.activeJobs())
		}
		tk, ok := env.automation.TaskByID(task.ID)
		if !ok || tk.State != automationStateFailed || !strings.Contains(tk.Error, "apple_backup_interrupted") {
			t.Fatalf("task after shutdown = %+v", tk)
		}
		if _, err := env.mgr.StartBackup(appleTestUDID1, false); err == nil {
			t.Fatal("StartBackup after Shutdown must fail")
		}
	})

	t.Run("history-only cancel is not overwritten by progress or completion", func(t *testing.T) {
		env := appleNewEnv(t)
		started := make(chan struct{}, 1)
		release := make(chan struct{})
		var once sync.Once
		releaseNow := func() { once.Do(func() { close(release) }) }
		defer releaseNow()
		env.mgr.runner = appleFakeWithBackup([]string{appleTestUDID1}, map[string]string{appleTestUDID1: "iPhone 甲"},
			func(ctx context.Context, udid string, full bool, root string, onLine func(string)) (int, error) {
				onLine("[=         ]  10%\r")
				started <- struct{}{}
				<-release
				if _, err := appleWriteStandardBackupFiles(root, udid, "iPhone 甲", "finished", false); err != nil {
					return 1, err
				}
				onLine("[==========] 100%\r")
				return 0, nil
			})
		task, err := env.mgr.StartBackup(appleTestUDID1, false)
		if err != nil {
			t.Fatalf("StartBackup: %v", err)
		}
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("backup did not start")
		}
		cancelled, err := env.automation.TaskAction(task.ID, "cancel")
		if err != nil {
			t.Fatalf("TaskAction cancel: %v", err)
		}
		if cancelled.State != automationStateCancelled {
			t.Fatalf("cancel returned state %q", cancelled.State)
		}
		releaseNow()
		appleWait(t, 5*time.Second, "backup job to finish after cancel", func() bool { return env.activeJobs() == 0 })
		tk, _ := env.automation.TaskByID(task.ID)
		if tk.State != automationStateCancelled {
			t.Fatalf("history-only cancel was overwritten: %+v", tk)
		}
		if !strings.Contains(tk.Summary, "任务已取消") || strings.Contains(tk.Summary, "备份完成") {
			t.Fatalf("cancelled summary was overwritten: %q", tk.Summary)
		}
		// The process was not killed by the history-only cancel: files are on disk.
		root := env.appleRoot(t)
		if _, err := os.Stat(filepath.Join(root, appleTestUDID1, "Manifest.db")); err != nil {
			t.Fatalf("backup files should remain after history-only cancel: %v", err)
		}
	})
}

func TestAppleTaskReconcilerLeavesAppleTasksAlone(t *testing.T) {
	env := appleNewEnv(t)
	// Add Xiaomi-shaped records so the reconciler has work to do.
	makeBackupFixture(t, env.shareDir)
	if _, err := env.st.Select("backups", false); err != nil {
		t.Fatalf("Select backups fixture: %v", err)
	}

	appleTask := Task{
		ID: appleTaskIDPrefix + appleTestUDID1, Kind: "backup", State: automationStateFailed, Source: "apple",
		Title: "iPhone 甲 的 Apple 备份", DeviceID: appleTestUDID1, RecordID: appleBackupIDPrefix + appleTestUDID1,
		Error: "boom", Summary: "Apple 备份失败", Bytes: 123, CreatedAt: 100, UpdatedAt: 100,
	}
	if _, err := env.automation.UpsertTask(appleTask); err != nil {
		t.Fatalf("UpsertTask: %v", err)
	}
	if err := env.automation.ReconcileTasks(); err != nil {
		t.Fatalf("ReconcileTasks: %v", err)
	}
	got, ok := env.automation.TaskByID(appleTask.ID)
	if !ok {
		t.Fatal("Apple task disappeared after reconcile")
	}
	if got.State != automationStateFailed || got.Source != "apple" || got.Title != appleTask.Title || got.Error != "boom" || got.Bytes != 123 || got.Percent != 0 {
		t.Fatalf("reconciler overwrote Apple task: %+v", got)
	}
	view := env.automation.Tasks()
	sawXiaomi := false
	for _, tk := range view.Tasks {
		if tk.ID != appleTask.ID && tk.Source == "phone" && tk.Kind == "backup" {
			sawXiaomi = true
		}
	}
	if !sawXiaomi {
		t.Errorf("expected Xiaomi record tasks to still be reconciled alongside the Apple task: %+v", view.Tasks)
	}
}
