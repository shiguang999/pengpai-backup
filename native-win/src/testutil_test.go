package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// makeBackupFixture creates a small realistic backup tree under shareDir and
// returns the paths. No junctions are created here (tests add them explicitly).
func makeBackupFixture(t *testing.T, shareDir string) (backup string) {
	t.Helper()
	backup = filepath.Join(shareDir, "backups")
	devroot := filepath.Join(backup, ".guicang-devices")
	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(backup, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(p), err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
	r1 := ".guicang-devices/Mi 12S--a1b2c3d4e5f6/.AllBackup/20261213_223000"
	write(r1+"/descript.xml", "<backup/>")
	write(r1+"/notes.txt", "hello smoke 你好")
	write(r1+"/相册/照片 1.jpg", "JPEGDATA")
	write(r1+"/end", "")

	r2 := ".guicang-devices/Mi 12S--a1b2c3d4e5f6/.AllBackup/20261214_010203"
	write(r2+"/descript.xml", "<partial/>")
	write(r2+"/partial.bin", "0123456789")

	r3 := ".guicang-devices/Mi 12S--a1b2c3d4e5f6/.AppBackup/20261215_120000"
	write(r3+"/descript.xml", "<apps/>")
	write(r3+"/app.dat", strings.Repeat("A", 77))
	write(r3+"/end", "")

	r4 := ".guicang-devices/R--deadbeefcafe/.AllBackup/20261101_090000"
	write(r4+"/descript.xml", "<redmi/>")
	write(r4+"/redmi.bin", strings.Repeat("R", 33))
	write(r4+"/end", "")

	// Noise that must be ignored.
	if err := os.MkdirAll(filepath.Join(devroot, "not-a-device-dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(devroot, ".hidden--0123456789ab"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(devroot, "R--deadbeefcafe", ".AllBackup", ".hidden-record"), 0o755); err != nil {
		t.Fatal(err)
	}
	return backup
}

// makeJunction tries to create a Windows directory junction at link pointing to
// target. It returns false when the environment does not allow it (tests then
// skip the junction-specific assertions rather than fail spuriously).
func makeJunction(t *testing.T, link, target string) bool {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		return false
	}
	cmd := exec.Command("cmd", "/c", "mklink", "/J", filepath.Base(link), target)
	cmd.Dir = filepath.Dir(link)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Logf("junction creation skipped (%v): %s", err, strings.TrimSpace(string(out)))
		return false
	}
	return true
}

// quietLog creates an AppLog that writes only to a file (no console goroutine),
// keeping `go test` output clean while still exercising log tail endpoints.
func quietLog(t *testing.T, dataDir string) *AppLog {
	t.Helper()
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dataDir, logFileName)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	l := &AppLog{file: f, path: path, console: make(chan string, 1)}
	t.Cleanup(l.Close)
	return l
}

// newTestServer wires an App with a temp data/share dir, a quiet logger and a
// protocol runtime that is guaranteed to be undiscoverable unless the test
// overrides fields.
func newTestServer(t *testing.T, mutate func(*Config)) (*App, *httptest.Server, Config) {
	t.Helper()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	shareDir := filepath.Join(root, "share")
	if err := os.MkdirAll(shareDir, 0o755); err != nil {
		t.Fatal(err)
	}
	makeBackupFixture(t, shareDir)

	cfg := Config{
		DataDir:         dataDir,
		ShareDir:        shareDir,
		Listen:          "127.0.0.1:0",
		ProtocolDataDir: filepath.Join(dataDir, "protocol"),
		CSRF:            true,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	log := quietLog(t, dataDir)
	storage, err := NewStorage(cfg.DataDir, cfg.ShareDir, log)
	if err != nil {
		t.Fatalf("NewStorage: %v", err)
	}
	// ExeDir/Cwd point at an empty directory so host auto-discovery never picks
	// up native-win/protocol or the repo's work/pydeps during unit tests.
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
	t.Cleanup(func() {
		app.BeginShutdown()
		srv.Close()
	})
	return app, srv, cfg
}

type testClient struct {
	t      *testing.T
	base   string
	csrf   string
	token  string
	client *http.Client
}

func newTestClient(t *testing.T, srv *httptest.Server) *testClient {
	t.Helper()
	return &testClient{
		t:      t,
		base:   srv.URL,
		client: &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error { return http.ErrUseLastResponse }},
	}
}

func (c *testClient) request(method, path string, body any, headers map[string]string) (*http.Response, []byte) {
	c.t.Helper()
	var rdr io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			c.t.Fatalf("marshal body: %v", err)
		}
		rdr = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, c.base+path, rdr)
	if err != nil {
		c.t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if method != http.MethodGet && c.csrf != "" {
		req.Header.Set("X-Guicang-Request", "1")
		req.Header.Set("X-Guicang-CSRF", c.csrf)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		c.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp, raw
}

func (c *testClient) json(method, path string, body any) (int, map[string]any, http.Header) {
	c.t.Helper()
	resp, raw := c.request(method, path, body, nil)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return resp.StatusCode, m, resp.Header
}

func (c *testClient) loadCSRF() {
	c.t.Helper()
	status, m, _ := c.json(http.MethodGet, "/api/v1/capabilities", nil)
	if status != 200 {
		c.t.Fatalf("capabilities status=%d", status)
	}
	auth, _ := m["auth"].(map[string]any)
	tok, _ := auth["csrfToken"].(string)
	if tok == "" {
		c.t.Fatalf("capabilities did not return a CSRF token: %v", m["auth"])
	}
	c.csrf = tok
}
