package main

import (
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The unified layout configures a BASE backup folder. One-level bases such as
// E:\Pengpai are valid: the canonical platform roots are deeper
// (E:\Pengpai\pengpaiback and E:\Pengpai\apple), so the SMB helper's served
// parent (E:\Pengpai) is never a drive root. Only the drive/volume/filesystem
// root itself is rejected.
func TestNormalizeBackupRootPathBaseSemantics(t *testing.T) {
	if runtime.GOOS == "windows" {
		for _, good := range []string{`E:\Pengpai`, `E:\pengpaiback`, `Z:\anything`, `E:\Pengpai\pengpaiback`, `D:\Backups\New`, `\\server\share\folder`} {
			clean, err := normalizeBackupRootPath(good)
			if err != nil {
				t.Errorf("normalizeBackupRootPath(%q) unexpectedly rejected: %v", good, err)
				continue
			}
			if clean == "" || !filepath.IsAbs(clean) {
				t.Errorf("normalizeBackupRootPath(%q)=%q is not absolute", good, clean)
			}
		}
		// One-level base: platform roots are its children, parent of the Xiaomi
		// root is the base (not a volume root).
		l, err := deriveBackupLayout(`E:\Pengpai`)
		if err != nil {
			t.Fatalf("deriveBackupLayout(E:\\Pengpai): %v", err)
		}
		if l.BaseRoot != `E:\Pengpai` || l.XiaomiRoot != `E:\Pengpai\pengpaiback` || l.AppleRoot != `E:\Pengpai\apple` || l.LegacyXiaomiRoot {
			t.Fatalf("layout for E:\\Pengpai = %+v", l)
		}
		if isVolumeRootPath(filepath.Dir(l.XiaomiRoot)) {
			t.Fatalf("SMB parent %q must not be a volume root", filepath.Dir(l.XiaomiRoot))
		}
		// native.7 saved child root: base becomes its parent, Xiaomi stays exact.
		l2, err := deriveBackupLayout(`E:\Pengpai\pengpaiback`)
		if err != nil {
			t.Fatalf("deriveBackupLayout(E:\\Pengpai\\pengpaiback): %v", err)
		}
		if l2.BaseRoot != `E:\Pengpai` || l2.XiaomiRoot != `E:\Pengpai\pengpaiback` || l2.AppleRoot != `E:\Pengpai\apple` {
			t.Fatalf("layout for native.7 saved child = %+v", l2)
		}
		if l2.MigrateAppleFrom != filepath.Join(`E:\Pengpai\pengpaiback`, appleDirName) {
			t.Fatalf("legacy Apple migration hint missing: %+v", l2)
		}
		// A one-level folder literally named pengpaiback is a valid BASE (its
		// canonical Xiaomi root is nested one more level), not a child root.
		l3, err := deriveBackupLayout(`E:\pengpaiback`)
		if err != nil {
			t.Fatalf("deriveBackupLayout(E:\\pengpaiback): %v", err)
		}
		if l3.BaseRoot != `E:\pengpaiback` || l3.XiaomiRoot != `E:\pengpaiback\pengpaiback` {
			t.Fatalf("layout for one-level pengpaiback base = %+v", l3)
		}
		// Roots and invalid shapes keep being rejected.
		for _, bad := range []string{`E:\`, `E:`, `\\server\share\`, `\\server\share`, `relative\path`, `E:\a\..\b`} {
			if _, err := normalizeBackupRootPath(bad); err == nil {
				t.Errorf("normalizeBackupRootPath(%q) should still be rejected", bad)
			}
		}
		if _, err := normalizeBackupRootPath(`E:\`); err == nil || !strings.Contains(err.Error(), "根目录") {
			t.Errorf("drive root error is not actionable: %v", err)
		}
		return
	}
	// Unix: "/" is the filesystem root; one-level bases like /data are valid
	// because the canonical platform roots live below them.
	if _, err := normalizeBackupRootPath("/"); err == nil {
		t.Error("normalizeBackupRootPath(\"/\") accepted the filesystem root")
	}
	for _, good := range []string{"/data", "/backup", "/data/share/Backup", "/data/pengpai/backup"} {
		if _, err := normalizeBackupRootPath(good); err != nil {
			t.Errorf("normalizeBackupRootPath(%q) unexpectedly rejected: %v", good, err)
		}
	}
	l, err := deriveBackupLayout("/data/Pengpai")
	if err != nil || l.XiaomiRoot != "/data/Pengpai/pengpaiback" || l.AppleRoot != "/data/Pengpai/apple" {
		t.Errorf("layout for /data/Pengpai = %+v err=%v", l, err)
	}
}

func TestResolveStartupBackupRootFallsBackForDriveRootSavedRoot(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows drive-root saved path scenario")
	}
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	_ = os.MkdirAll(dataDir, 0o755)
	def := filepath.Join(root, "share", "Backup")
	if err := os.MkdirAll(filepath.Join(def, ".guicang-devices"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(def, "precious.bin"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	saved := filepath.VolumeName(root) + `\`
	res := resolveStartupBackupRoot(saved, def, dataDir, filepath.Join(dataDir, "protocol"), quietLog(t, filepath.Join(dataDir, "logs")))
	if res.Root != filepath.Dir(def) || !res.Fallback || res.Custom {
		t.Fatalf("resolution=%+v, want fallback to default base %q", res, filepath.Dir(def))
	}
	if !strings.Contains(res.Warning, "根目录") || !strings.Contains(res.Warning, "回退") {
		t.Errorf("fallback warning should name the unusable root and fallback: %q", res.Warning)
	}
	// Fallback to the old default with data keeps the legacy Xiaomi root.
	if res.Layout.XiaomiRoot != def || !res.Layout.LegacyXiaomiRoot {
		t.Errorf("fallback layout = %+v, want legacy Xiaomi root %q", res.Layout, def)
	}
	if b, _ := os.ReadFile(filepath.Join(def, "precious.bin")); string(b) != "keep" {
		t.Error("existing default data was touched by fallback")
	}
}

func TestBackupLocationAPIRejectsDriveRoot(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows drive-root API scenario")
	}
	app, srv, _ := newTestServer(t, nil)
	c := newTestClient(t, srv)
	c.loadCSRF()
	beforeDesired := app.settings.BackupRoot()
	status, body, _ := c.json(http.MethodPost, "/api/v1/backup-locations", map[string]any{
		"path": `Z:\`, "label": "", "activate": true,
	})
	if status != http.StatusBadRequest {
		t.Fatalf("status=%d body=%v, want 400", status, body)
	}
	msg, _ := body["message"].(string)
	if !strings.Contains(msg, "根目录") {
		t.Errorf("API message not actionable: %q", msg)
	}
	if code, _ := body["code"].(string); code != "invalid_path" {
		t.Errorf("API code=%q, want invalid_path", code)
	}
	if after := app.settings.BackupRoot(); after != beforeDesired {
		t.Errorf("rejected root changed saved preference: %q -> %q", beforeDesired, after)
	}
	// The rejected path must not have been added to the locations list.
	status2, locs, _ := c.json(http.MethodGet, "/api/v1/backup-locations", nil)
	if status2 != http.StatusOK {
		t.Fatalf("backup-locations status=%d", status2)
	}
	for _, raw := range anySlice(locs["locations"]) {
		if m, ok := raw.(map[string]any); ok {
			if p, _ := m["path"].(string); strings.HasPrefix(strings.ToLower(p), `z:\pengpaiback`) || strings.EqualFold(strings.TrimSpace(p), `z:\`) {
				t.Errorf("rejected root was saved in locations: %v", m)
			}
		}
	}
	// A valid one-level base (E:\Pengpai style) now validates through the API.
	if _, err := app.validateBackupTarget(filepath.Join(t.TempDir(), "Pengpai")); err != nil {
		t.Errorf("valid one-level base rejected: %v", err)
	}
}

func anySlice(v any) []any {
	if s, ok := v.([]any); ok {
		return s
	}
	return nil
}
