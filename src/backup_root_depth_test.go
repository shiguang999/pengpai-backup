package main

import (
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestNormalizeBackupRootPathRequiresTwoLevels(t *testing.T) {
	if runtime.GOOS == "windows" {
		// The reported real-world failure: E:\pengpaiback makes the helper
		// serve E:\, which it refuses. Reject it before saving/switching.
		for _, bad := range []string{`E:\pengpaiback`, `e:\pengpaiback\`, `E:/pengpaiback`, `Z:\anything`, `\\server\share\folder`} {
			if _, err := normalizeBackupRootPath(bad); err == nil {
				t.Errorf("normalizeBackupRootPath(%q) accepted a root whose parent is a volume root", bad)
			} else {
				if !strings.Contains(err.Error(), "至少需要两级目录") || !strings.Contains(err.Error(), "盘符根") {
					t.Errorf("error for %q is not actionable: %v", bad, err)
				}
			}
		}
		// Two levels (or more) below a drive/UNC root stay valid, including the
		// real default %LOCALAPPDATA%\Pengpai\share\Backup and the suggested fix.
		for _, good := range []string{`E:\Pengpai\pengpaiback`, `E:\pengpaiback\Backup`, `D:\Backups\New`, `\\server\share\dir\folder`} {
			clean, err := normalizeBackupRootPath(good)
			if err != nil {
				t.Errorf("normalizeBackupRootPath(%q) unexpectedly rejected: %v", good, err)
				continue
			}
			if clean == "" || !filepath.IsAbs(clean) {
				t.Errorf("normalizeBackupRootPath(%q)=%q is not absolute", good, clean)
			}
		}
		// Roots and invalid shapes keep their existing errors.
		for _, bad := range []string{`E:\`, `E:`, `\\server\share\`, `\\server\share`, `relative\path`, `E:\a\..\b`} {
			if _, err := normalizeBackupRootPath(bad); err == nil {
				t.Errorf("normalizeBackupRootPath(%q) should still be rejected", bad)
			}
		}
		return
	}
	// Unix: parent "/" is the filesystem root; the default deepest share roots
	// such as /data/share/Backup remain valid.
	for _, bad := range []string{"/backup", "/data"} {
		if _, err := normalizeBackupRootPath(bad); err == nil {
			t.Errorf("normalizeBackupRootPath(%q) accepted a root directly below /", bad)
		} else if !strings.Contains(err.Error(), "至少需要两级目录") {
			t.Errorf("unexpected error for %q: %v", bad, err)
		}
	}
	for _, good := range []string{"/data/share/Backup", "/data/pengpai/backup"} {
		if _, err := normalizeBackupRootPath(good); err != nil {
			t.Errorf("normalizeBackupRootPath(%q) unexpectedly rejected: %v", good, err)
		}
	}
}

func TestResolveStartupBackupRootFallsBackForShallowSavedRoot(t *testing.T) {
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
	saved := `E:\pengpaiback`
	res := resolveStartupBackupRoot(saved, def, dataDir, filepath.Join(dataDir, "protocol"), quietLog(t, filepath.Join(dataDir, "logs")))
	if res.Root != def || !res.Fallback || res.Custom {
		t.Fatalf("resolution=%+v, want fallback to default %q", res, def)
	}
	if !strings.Contains(res.Warning, "至少需要两级目录") || !strings.Contains(res.Warning, "pengpaiback") {
		t.Errorf("fallback warning should name the shallow root and the two-level rule: %q", res.Warning)
	}
	if b, _ := os.ReadFile(filepath.Join(def, "precious.bin")); string(b) != "keep" {
		t.Error("existing default data was touched by fallback")
	}
}

func TestBackupLocationAPIRejectsShallowRoot(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows drive-root API scenario")
	}
	app, srv, _ := newTestServer(t, nil)
	c := newTestClient(t, srv)
	c.loadCSRF()
	beforeDesired := app.settings.BackupRoot()
	status, body, _ := c.json(http.MethodPost, "/api/v1/backup-locations", map[string]any{
		"path": `Z:\pengpaiback`, "label": "", "activate": true,
	})
	if status != http.StatusBadRequest {
		t.Fatalf("status=%d body=%v, want 400", status, body)
	}
	msg, _ := body["message"].(string)
	if !strings.Contains(msg, "至少需要两级目录") || !strings.Contains(msg, "盘符根") {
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
			if p, _ := m["path"].(string); strings.HasPrefix(strings.ToLower(p), `z:\pengpaiback`) {
				t.Errorf("rejected shallow root was saved in locations: %v", m)
			}
		}
	}
	// A valid two-level path still validates through the API layer (validate
	// only; do not create directories under the test root unnecessarily).
	if _, err := app.validateBackupTarget(filepath.Join(t.TempDir(), "Pengpai", "pengpaiback")); err != nil {
		t.Errorf("valid deep root rejected: %v", err)
	}
}

func anySlice(v any) []any {
	if s, ok := v.([]any); ok {
		return s
	}
	return nil
}
