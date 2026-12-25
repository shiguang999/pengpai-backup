package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// Test fixtures
// ---------------------------------------------------------------------------

// cloudTestSession builds a SessionManager whose discovery succeeds without
// running Python: the configured "Python" is merely an existing executable
// (the test binary), which is enough for ProtocolInfo.Available. It is only
// used with fake CloudRunFuncs, which never execute it.
func cloudTestSession(t *testing.T) *SessionManager {
	t.Helper()
	root := t.TempDir()
	proto := filepath.Join(root, "protocol")
	data := filepath.Join(root, "data")
	if err := os.MkdirAll(proto, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(data, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ui_bridge.py", "cloud_devices.py"} {
		if err := os.WriteFile(filepath.Join(proto, name), []byte("# test placeholder\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	empty := filepath.Join(root, "empty")
	if err := os.MkdirAll(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	return NewSessionManager(SessionConfig{
		Python:      exe,
		ProtocolDir: proto,
		DataDir:     data,
		ExeDir:      empty,
		Cwd:         empty,
	}, nil)
}

// cloudTestPython returns a real Python 3 interpreter, skipping the test when
// none is installed. Real-subprocess tests deliberately use the production
// runner (not a fake) to verify stdin/argv/env/cwd, output limits and timeout
// termination.
func cloudTestPython(t *testing.T) string {
	t.Helper()
	candidates := []string{}
	if p := strings.TrimSpace(os.Getenv("PENGPAI_PYTHON")); p != "" {
		candidates = append(candidates, p)
	}
	candidates = append(candidates, "python", "python3")
	for _, name := range candidates {
		p, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		if out, err := exec.Command(p, "-c", "import sys;print(sys.version_info[0])").Output(); err == nil && strings.TrimSpace(string(out)) == "3" {
			return p
		}
	}
	t.Skip("no Python 3 interpreter available; skipping real-helper cloud tests")
	return ""
}

// cloudTestExecManager writes a fake cloud_devices.py and a stub ui_bridge.py
// into a temp protocol dir and returns a production CloudManager wired to the
// real Python runtime. The root dir is returned for capture files.
func cloudTestExecManager(t *testing.T, script string, opts CloudOptions) (*CloudManager, string) {
	t.Helper()
	py := cloudTestPython(t)
	root := t.TempDir()
	proto := filepath.Join(root, "protocol")
	data := filepath.Join(root, "data")
	empty := filepath.Join(root, "empty")
	for _, d := range []string{proto, data, empty} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(proto, "ui_bridge.py"), []byte("# stub only; never executed by cloud operations\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proto, "cloud_devices.py"), []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	pub := filepath.Join(root, "public-root.json")
	if err := os.WriteFile(pub, []byte(`{"testAnchor":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	sess := NewSessionManager(SessionConfig{
		Python:         py,
		ProtocolDir:    proto,
		DataDir:        data,
		PublicRootFile: pub,
		ExeDir:         empty,
		Cwd:            empty,
	}, nil)
	return NewCloudManagerWithOptions(sess, nil, opts), root
}

// cloudNewTestApp wires a cloud manager (with the supplied options) into the
// existing App test fixture and returns its full HTTP server, so handler tests
// exercise the real routeAPI -> routeCloud wiring, CSRF middleware and error
// envelope end to end.
func cloudNewTestApp(t *testing.T, opts CloudOptions) (*App, *httptest.Server) {
	t.Helper()
	app, srv, _ := newTestServer(t, nil)
	app.cloud = NewCloudManagerWithOptions(cloudTestSession(t), app.log, opts)
	return app, srv
}

func cloudFixedNow() time.Time { return time.Unix(1700000000, 0) }

const cloudListJSON = `{"version":"v1-测试","devices":[{"id":"dev-a","name":"客厅音箱 🎵","state":"online","current":true},{"id":"dev-b","name":"书房手机","state":"offline","current":false}]}`

func cloudDecodeList(t *testing.T, raw []byte) CloudList {
	t.Helper()
	var got CloudList
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("response is not a CloudList: %v; body=%s", err, raw)
	}
	return got
}

func cloudAsError(t *testing.T, err error) *CloudError {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error, got nil")
	}
	var ce *CloudError
	if !errors.As(err, &ce) || ce == nil {
		t.Fatalf("error is not a *CloudError: %T %v", err, err)
	}
	return ce
}

// ---------------------------------------------------------------------------
// Real Python helper: request line, argv, cwd, env, Unicode, error, limits
// ---------------------------------------------------------------------------

func TestCloudManagerRealHelperListInvocationAndUnicode(t *testing.T) {
	script := `
import json, os, sys
request = json.loads(sys.stdin.readline())
rest = sys.stdin.read()
capture = {
    "request": request,
    "rest": rest,
    "argv": sys.argv,
    "cwd": os.getcwd(),
    "env": {k: os.environ.get(k) for k in (
        "GUICANG_FPK_INSTALLATION", "PYTHONUTF8", "PYTHONIOENCODING",
        "PYTHONUNBUFFERED", "PYTHONPATH", "PENGPAI_PUBLIC_ROOT")},
}
with open(os.environ["PENGPAI_CLOUD_CAPTURE"], "w", encoding="utf-8") as f:
    f.write(json.dumps(capture, ensure_ascii=False))
print(json.dumps({
    "version": "v1-测试",
    "devices": [
        {"id": "dev-a", "name": "客厅音箱 🎵", "state": "online", "current": True},
        {"id": "dev-b", "name": "书房手机", "state": "offline", "current": False},
    ],
}, ensure_ascii=False))
`
	mgr, root := cloudTestExecManager(t, script, CloudOptions{Now: cloudFixedNow})
	capturePath := filepath.Join(root, "capture.json")
	t.Setenv("PENGPAI_CLOUD_CAPTURE", capturePath)

	got, err := mgr.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if got.Version != "v1-测试" {
		t.Errorf("version=%q", got.Version)
	}
	if got.RefreshedAt != 1700000000 {
		t.Errorf("refreshedAt=%d, want 1700000000", got.RefreshedAt)
	}
	if len(got.Devices) != 2 {
		t.Fatalf("devices=%+v", got.Devices)
	}
	if got.Devices[0].ID != "dev-a" || got.Devices[0].Name != "客厅音箱 🎵" || !got.Devices[0].Current || got.Devices[0].State != "online" {
		t.Errorf("device[0]=%+v", got.Devices[0])
	}
	if got.Devices[1].Name != "书房手机" || got.Devices[1].Current || got.Devices[1].State != "offline" {
		t.Errorf("device[1]=%+v", got.Devices[1])
	}

	raw, err := os.ReadFile(capturePath)
	if err != nil {
		t.Fatalf("helper did not write capture: %v", err)
	}
	var cap struct {
		Request map[string]any    `json:"request"`
		Rest    string            `json:"rest"`
		Argv    []string          `json:"argv"`
		Cwd     string            `json:"cwd"`
		Env     map[string]string `json:"env"`
	}
	if err := json.Unmarshal(raw, &cap); err != nil {
		t.Fatalf("capture decode: %v", err)
	}
	if len(cap.Request) != 1 || cap.Request["action"] != "list" {
		t.Errorf("request=%v, want only action=list", cap.Request)
	}
	if cap.Rest != "" {
		t.Errorf("helper saw extra stdin after one request line: %q", cap.Rest)
	}
	if len(cap.Argv) != 2 {
		t.Fatalf("argv=%q, want [cloud_devices.py dataDir]", cap.Argv)
	}
	if !strings.HasSuffix(filepath.ToSlash(cap.Argv[0]), "/protocol/cloud_devices.py") {
		t.Errorf("argv[0]=%q, want protocol cloud_devices.py", cap.Argv[0])
	}
	dataDir := filepath.Join(root, "data")
	if !strings.EqualFold(filepath.Clean(cap.Argv[1]), filepath.Clean(dataDir)) {
		t.Errorf("argv[1]=%q, want data dir %q", cap.Argv[1], dataDir)
	}
	if !strings.EqualFold(filepath.Clean(cap.Cwd), filepath.Clean(dataDir)) {
		t.Errorf("cwd=%q, want protocol data dir %q", cap.Cwd, dataDir)
	}
	if got := cap.Env["GUICANG_FPK_INSTALLATION"]; got != "1" {
		t.Errorf("GUICANG_FPK_INSTALLATION=%q, want 1", got)
	}
	if got := cap.Env["PYTHONUTF8"]; got != "1" {
		t.Errorf("PYTHONUTF8=%q, want 1", got)
	}
	if got := cap.Env["PYTHONIOENCODING"]; got != "utf-8" {
		t.Errorf("PYTHONIOENCODING=%q, want utf-8", got)
	}
	if got := cap.Env["PYTHONUNBUFFERED"]; got != "1" {
		t.Errorf("PYTHONUNBUFFERED=%q, want 1", got)
	}
	if got := cap.Env["PENGPAI_PUBLIC_ROOT"]; got != `{"testAnchor":true}` {
		t.Errorf("PENGPAI_PUBLIC_ROOT=%q", got)
	}
	pyPaths := strings.Split(cap.Env["PYTHONPATH"], string(os.PathListSeparator))
	protoDir := filepath.Join(root, "protocol")
	foundProto := false
	for _, p := range pyPaths {
		if strings.EqualFold(filepath.Clean(p), filepath.Clean(protoDir)) {
			foundProto = true
		}
	}
	if !foundProto {
		t.Errorf("PYTHONPATH=%q does not include protocol dir %q", cap.Env["PYTHONPATH"], protoDir)
	}
}

func TestCloudManagerRealHelperDeleteAndStructuredError(t *testing.T) {
	// The fake helper records the decoded request and exits 1 with a structured
	// error for list, or returns the post-delete directory for delete.
	script := `
import json, os, sys
request = json.loads(sys.stdin.readline())
with open(os.environ["PENGPAI_CLOUD_CAPTURE"], "w", encoding="utf-8") as f:
    f.write(json.dumps(request, ensure_ascii=False))
if request.get("action") == "delete":
    print(json.dumps({"version": "v2", "devices": [{"id": "dev-a", "name": "客厅音箱 🎵", "state": "online", "current": True}]}, ensure_ascii=False))
else:
    print(json.dumps({"error": "login_required", "message": "需要重新扫码登录"}, ensure_ascii=False))
    sys.exit(1)
`
	mgr, root := cloudTestExecManager(t, script, CloudOptions{Now: cloudFixedNow})
	capturePath := filepath.Join(root, "delete-request.json")
	t.Setenv("PENGPAI_CLOUD_CAPTURE", capturePath)

	// List failure via real exit code 1 + structured JSON.
	if _, err := mgr.List(context.Background()); err == nil {
		t.Fatal("List succeeded, want login_required")
	} else {
		ce := cloudAsError(t, err)
		if ce.Code != "login_required" || cloudHTTPStatus(err) != http.StatusConflict {
			t.Fatalf("List error=%+v status=%d", ce, cloudHTTPStatus(err))
		}
	}

	got, err := mgr.Delete(context.Background(), "dev-b", "v1-测试", true)
	if err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if got.Version != "v2" || len(got.Devices) != 1 || got.Devices[0].ID != "dev-a" || got.Devices[0].Name != "客厅音箱 🎵" {
		t.Fatalf("Delete result=%+v", got)
	}
	raw, err := os.ReadFile(capturePath)
	if err != nil {
		t.Fatalf("read delete capture: %v", err)
	}
	var sent map[string]any
	if err := json.Unmarshal(raw, &sent); err != nil {
		t.Fatalf("delete capture decode: %v", err)
	}
	if len(sent) != 4 || sent["action"] != "delete" || sent["id"] != "dev-b" || sent["version"] != "v1-测试" || sent["confirmed"] != true {
		t.Errorf("delete request=%v, want action/id/version/confirmed only", sent)
	}
}

func TestCloudManagerRealHelperTimeout(t *testing.T) {
	script := "import time\ntime.sleep(30)\n"
	mgr, _ := cloudTestExecManager(t, script, CloudOptions{ListTimeout: 300 * time.Millisecond})
	start := time.Now()
	_, err := mgr.List(context.Background())
	elapsed := time.Since(start)
	ce := cloudAsError(t, err)
	if ce.Code != "timeout" || cloudHTTPStatus(err) != http.StatusGatewayTimeout {
		t.Fatalf("error=%+v status=%d", ce, cloudHTTPStatus(err))
	}
	if elapsed < 250*time.Millisecond {
		t.Errorf("returned before the 300ms timeout: %s", elapsed)
	}
	if elapsed > 15*time.Second {
		t.Errorf("timeout did not terminate/reap helper promptly: %s", elapsed)
	}
}

func TestCloudManagerRealHelperOutputLimit(t *testing.T) {
	// More than 1 MiB of stdout must be rejected as a bounded-capture overflow,
	// not parsed or buffered without limit.
	script := "import sys\nsys.stdout.write('x' * (1024 * 1024 + 4096))\n"
	mgr, _ := cloudTestExecManager(t, script, CloudOptions{})
	_, err := mgr.List(context.Background())
	ce := cloudAsError(t, err)
	if ce.Code != "cloud_failed" || cloudHTTPStatus(err) != http.StatusBadGateway {
		t.Fatalf("error=%+v status=%d", ce, cloudHTTPStatus(err))
	}
	if !strings.Contains(ce.Message, "过大") {
		t.Errorf("message=%q, want bounded-output explanation", ce.Message)
	}
}

func TestCloudBoundedBuffer(t *testing.T) {
	var b cloudBoundedBuffer
	b.limit = 5
	if n, err := b.Write([]byte("abc")); n != 3 || err != nil {
		t.Fatalf("first write n=%d err=%v", n, err)
	}
	if n, err := b.Write([]byte("defgh")); n != 5 || err != nil {
		t.Fatalf("overflow write must consume all input: n=%d err=%v", n, err)
	}
	if b.String() != "abcde" || !b.overflow {
		t.Errorf("buf=%q overflow=%v, want abcde/true", b.String(), b.overflow)
	}
	if n, _ := b.Write(nil); n != 0 {
		t.Errorf("nil write n=%d", n)
	}
}

// ---------------------------------------------------------------------------
// Request shape, validation and error mapping (fake runner; no Python needed)
// ---------------------------------------------------------------------------

func TestCloudManagerListAndDeleteRequestShape(t *testing.T) {
	var mu sync.Mutex
	var stdins []string
	var invocations []CloudInvocation
	runner := func(ctx context.Context, inv CloudInvocation, stdin []byte) (CloudProcessResult, error) {
		mu.Lock()
		stdins = append(stdins, string(stdin))
		invocations = append(invocations, inv)
		mu.Unlock()
		var req map[string]any
		if err := json.Unmarshal(stdin, &req); err != nil {
			t.Errorf("request line is not JSON: %q (%v)", stdin, err)
		}
		if req["action"] == "delete" {
			return CloudProcessResult{Stdout: `{"version":"v2","devices":[{"id":"dev-a","name":"客厅音箱 🎵","state":"online","current":true}]}`}, nil
		}
		return CloudProcessResult{Stdout: cloudListJSON}, nil
	}
	mgr := NewCloudManagerWithOptions(cloudTestSession(t), nil, CloudOptions{Runner: runner, Now: cloudFixedNow})

	list, err := mgr.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if list.Version != "v1-测试" || len(list.Devices) != 2 || list.Devices[0].Name != "客厅音箱 🎵" || list.RefreshedAt != 1700000000 {
		t.Fatalf("List=%+v", list)
	}
	updated, err := mgr.Delete(context.Background(), "dev-b", "v1-测试", true)
	if err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if updated.Version != "v2" || len(updated.Devices) != 1 || updated.Devices[0].ID != "dev-a" || updated.RefreshedAt != 1700000000 {
		t.Fatalf("Delete=%+v", updated)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(stdins) != 2 {
		t.Fatalf("runner calls=%d, want 2", len(stdins))
	}
	if stdins[0] != "{\"action\":\"list\"}\n" {
		t.Errorf("list stdin=%q", stdins[0])
	}
	wantDelete := "{\"action\":\"delete\",\"id\":\"dev-b\",\"version\":\"v1-测试\",\"confirmed\":true}\n"
	if stdins[1] != wantDelete {
		t.Errorf("delete stdin=%q, want %q", stdins[1], wantDelete)
	}
	// The production invocation is still built for fake runners: argv must be
	// exactly interpreter flags + helper script + root (never bridge args).
	for _, inv := range invocations {
		if len(inv.Args) != 6 || inv.Args[0] != "-B" || inv.Args[1] != "-u" || inv.Args[2] != "-X" || inv.Args[3] != "utf8" {
			t.Errorf("invocation args=%q", inv.Args)
		}
		if !strings.HasSuffix(filepath.ToSlash(inv.Args[4]), "/protocol/cloud_devices.py") {
			t.Errorf("invocation script=%q", inv.Args[4])
		}
		if filepath.Base(inv.Args[5]) != "data" {
			t.Errorf("invocation root=%q", inv.Args[5])
		}
		if inv.Dir == "" || inv.Python == "" || len(inv.Env) == 0 {
			t.Errorf("invocation incomplete: %+v", inv)
		}
	}
}

func TestCloudManagerDeleteValidationNeverCallsRunner(t *testing.T) {
	var calls int32
	runner := func(ctx context.Context, inv CloudInvocation, stdin []byte) (CloudProcessResult, error) {
		atomic.AddInt32(&calls, 1)
		return CloudProcessResult{Stdout: cloudListJSON}, nil
	}
	mgr := NewCloudManagerWithOptions(cloudTestSession(t), nil, CloudOptions{Runner: runner})
	cases := []struct {
		name      string
		id        string
		version   string
		confirmed bool
		wantCode  string
		wantStat  int
	}{
		{"not confirmed", "dev-b", "v1", false, "confirmation_required", http.StatusBadRequest},
		{"empty id", "", "v1", true, "invalid_request", http.StatusBadRequest},
		{"blank id", "   ", "v1", true, "invalid_request", http.StatusBadRequest},
		{"id with space", "dev b", "v1", true, "invalid_request", http.StatusBadRequest},
		{"id too long", strings.Repeat("a", 129), "v1", true, "invalid_request", http.StatusBadRequest},
		{"id non-ascii", "设备-b", "v1", true, "invalid_request", http.StatusBadRequest},
		{"empty version", "dev-b", "", true, "invalid_request", http.StatusBadRequest},
		{"blank version", "dev-b", "  ", true, "invalid_request", http.StatusBadRequest},
		{"version too long", "dev-b", strings.Repeat("v", 1025), true, "invalid_request", http.StatusBadRequest},
		{"version control", "dev-b", "v1\nnext", true, "invalid_request", http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			list, err := mgr.Delete(context.Background(), tc.id, tc.version, tc.confirmed)
			if list.Version != "" || list.Devices != nil {
				t.Errorf("failed Delete returned data: %+v", list)
			}
			ce := cloudAsError(t, err)
			if ce.Code != tc.wantCode || cloudHTTPStatus(err) != tc.wantStat {
				t.Errorf("error=%+v status=%d, want code=%s status=%d", ce, cloudHTTPStatus(err), tc.wantCode, tc.wantStat)
			}
			if got := atomic.LoadInt32(&calls); got != 0 {
				t.Errorf("runner called %d times for invalid request", got)
			}
		})
	}
}

func TestCloudManagerErrorMapping(t *testing.T) {
	cases := []struct {
		name       string
		result     CloudProcessResult
		runErr     error
		wantCode   string
		wantStatus int
		wantMsgSub string
	}{
		{"login required", CloudProcessResult{Stdout: `{"error":"login_required","message":"generic"}`, ExitCode: 1}, nil, "login_required", 409, "登录"},
		{"identity missing alias", CloudProcessResult{Stdout: `{"error":"identity_missing","message":"generic"}`, ExitCode: 1}, nil, "login_required", 409, "登录"},
		{"directory changed", CloudProcessResult{Stdout: `{"error":"directory_changed","message":"generic"}`, ExitCode: 1}, nil, "directory_changed", 409, "刷新"},
		{"current not removable", CloudProcessResult{Stdout: `{"error":"device_not_removable","message":"generic"}`, ExitCode: 1}, nil, "device_not_removable", 409, "不可移除"},
		{"confirmation", CloudProcessResult{Stdout: `{"error":"confirmation_required"}`, ExitCode: 1}, nil, "confirmation_required", 400, "确认"},
		{"protocol invalid request", CloudProcessResult{Stdout: `{"error":"invalid_request"}`, ExitCode: 1}, nil, "invalid_request", 400, "不合法"},
		{"directory failed", CloudProcessResult{Stdout: `{"error":"directory_failed","message":"generic"}`, ExitCode: 1}, nil, "directory_failed", 502, "目录"},
		{"directory incomplete", CloudProcessResult{Stdout: `{"error":"directory_incomplete"}`, ExitCode: 1}, nil, "directory_incomplete", 502, "目录"},
		{"deletion failed", CloudProcessResult{Stdout: `{"error":"deletion_failed"}`, ExitCode: 1}, nil, "deletion_failed", 502, "删除"},
		{"deletion unconfirmed", CloudProcessResult{Stdout: `{"error":"deletion_unconfirmed"}`, ExitCode: 1}, nil, "deletion_unconfirmed", 502, "确认"},
		{"runtime unavailable", CloudProcessResult{Stdout: `{"error":"runtime_unavailable"}`, ExitCode: 1}, nil, "protocol_unavailable", 503, "不可用"},
		{"generic with message", CloudProcessResult{Stdout: `{"error":"cloud_failed","message":"云端操作未完成，请刷新目录或重新扫码登录后重试。"}`, ExitCode: 1}, nil, "cloud_failed", 502, "云端操作未完成"},
		{"unknown code uses message", CloudProcessResult{Stdout: `{"error":"some_new_code","message":"新的错误说明"}`, ExitCode: 1}, nil, "cloud_failed", 502, "新的错误说明"},
		{"legacy free-form error", CloudProcessResult{Stdout: `{"error":"云端操作未完成，请刷新目录或重新扫码登录后重试。"}`, ExitCode: 1}, nil, "cloud_failed", 502, "云端操作未完成"},
		{"error object", CloudProcessResult{Stdout: `{"error":{"code":"login_required","message":"x"}}`, ExitCode: 1}, nil, "login_required", 409, "登录"},
		{"error present on exit 0", CloudProcessResult{Stdout: `{"error":"login_required"}`}, nil, "login_required", 409, "登录"},
		{"brace noise before json", CloudProcessResult{Stdout: "warning: import note\n" + `{"error":"login_required"}`, ExitCode: 1}, nil, "login_required", 409, "登录"},
		{"exit 1 empty stdout", CloudProcessResult{ExitCode: 1}, nil, "cloud_failed", 502, ""},
		{"exit 1 valid-looking list", CloudProcessResult{Stdout: cloudListJSON, ExitCode: 1}, nil, "cloud_failed", 502, "异常退出"},
		{"exit 0 malformed json", CloudProcessResult{Stdout: `{"version":`}, nil, "cloud_failed", 502, "格式"},
		{"exit 0 missing version", CloudProcessResult{Stdout: `{"devices":[]}`}, nil, "cloud_failed", 502, "格式"},
		{"exit 0 devices wrong type", CloudProcessResult{Stdout: `{"version":"v1","devices":"nope"}`}, nil, "cloud_failed", 502, "格式"},
		{"exit 0 device bad id", CloudProcessResult{Stdout: `{"version":"v1","devices":[{"id":"bad id"}]}`}, nil, "cloud_failed", 502, "格式"},
		{"stdout overflow flag", CloudProcessResult{Stdout: "x", StdoutTruncated: true}, nil, "cloud_failed", 502, "过大"},
		{"spawn failure", CloudProcessResult{ExitCode: -1}, errors.New("exec: not found"), "cloud_failed", 502, "无法启动"},
		{"runner error exit zero", CloudProcessResult{}, errors.New("runner failed"), "cloud_failed", 502, "无法启动"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := func(ctx context.Context, inv CloudInvocation, stdin []byte) (CloudProcessResult, error) {
				return tc.result, tc.runErr
			}
			mgr := NewCloudManagerWithOptions(cloudTestSession(t), nil, CloudOptions{Runner: runner})
			list, err := mgr.List(context.Background())
			if list.Version != "" || list.Devices != nil {
				t.Errorf("failed List returned data: %+v", list)
			}
			ce := cloudAsError(t, err)
			if ce.Code != tc.wantCode {
				t.Errorf("code=%q, want %q", ce.Code, tc.wantCode)
			}
			if got := cloudHTTPStatus(err); got != tc.wantStatus {
				t.Errorf("status=%d, want %d", got, tc.wantStatus)
			}
			if ce.HTTPStatus != tc.wantStatus {
				t.Errorf("CloudError.HTTPStatus=%d, want %d", ce.HTTPStatus, tc.wantStatus)
			}
			if tc.wantMsgSub != "" && !strings.Contains(ce.Message, tc.wantMsgSub) {
				t.Errorf("message=%q, want substring %q", ce.Message, tc.wantMsgSub)
			}
			if ce.Message == "" || ce.Error() == "" {
				t.Errorf("empty error message")
			}
		})
	}
}

func TestCloudManagerErrorSanitisation(t *testing.T) {
	runner := func(ctx context.Context, inv CloudInvocation, stdin []byte) (CloudProcessResult, error) {
		return CloudProcessResult{
			Stdout:   "{\"error\":\"some_code\",\"message\":\"token=SUPERSECRET123\\nAuthorization: Bearer abc.def.ghi \\u0000 tail\"}",
			Stderr:   "password=STDERRSECRET token=STDERRTOKEN " + strings.Repeat("z", 70000),
			ExitCode: 1,
		}, nil
	}
	mgr := NewCloudManagerWithOptions(cloudTestSession(t), nil, CloudOptions{Runner: runner})
	_, err := mgr.List(context.Background())
	ce := cloudAsError(t, err)
	if strings.Contains(ce.Message, "SUPERSECRET123") || strings.Contains(ce.Message, "abc.def.ghi") || strings.Contains(ce.Message, "STDERR") {
		t.Errorf("error message leaked a secret: %q", ce.Message)
	}
	if strings.ContainsAny(ce.Message, "\x00\n\r") {
		t.Errorf("error message contains control characters: %q", ce.Message)
	}
}

func TestCloudManagerTimeoutAndCancellation(t *testing.T) {
	t.Run("list timeout", func(t *testing.T) {
		runner := func(ctx context.Context, inv CloudInvocation, stdin []byte) (CloudProcessResult, error) {
			<-ctx.Done()
			return CloudProcessResult{ExitCode: -1}, ctx.Err()
		}
		mgr := NewCloudManagerWithOptions(cloudTestSession(t), nil, CloudOptions{Runner: runner, ListTimeout: 40 * time.Millisecond})
		start := time.Now()
		_, err := mgr.List(context.Background())
		ce := cloudAsError(t, err)
		if ce.Code != "timeout" || cloudHTTPStatus(err) != http.StatusGatewayTimeout {
			t.Fatalf("error=%+v status=%d", ce, cloudHTTPStatus(err))
		}
		if time.Since(start) > 2*time.Second {
			t.Errorf("timeout took too long: %s", time.Since(start))
		}
	})
	t.Run("delete timeout warns outcome unknown", func(t *testing.T) {
		runner := func(ctx context.Context, inv CloudInvocation, stdin []byte) (CloudProcessResult, error) {
			<-ctx.Done()
			return CloudProcessResult{ExitCode: -1}, ctx.Err()
		}
		mgr := NewCloudManagerWithOptions(cloudTestSession(t), nil, CloudOptions{Runner: runner, DeleteTimeout: 40 * time.Millisecond})
		_, err := mgr.Delete(context.Background(), "dev-b", "v1", true)
		ce := cloudAsError(t, err)
		if ce.Code != "timeout" || cloudHTTPStatus(err) != http.StatusGatewayTimeout {
			t.Fatalf("error=%+v status=%d", ce, cloudHTTPStatus(err))
		}
		if !strings.Contains(ce.Message, "确认") {
			t.Errorf("delete timeout message=%q, want re-list confirmation guidance", ce.Message)
		}
	})
	t.Run("already cancelled", func(t *testing.T) {
		var calls int32
		runner := func(ctx context.Context, inv CloudInvocation, stdin []byte) (CloudProcessResult, error) {
			atomic.AddInt32(&calls, 1)
			return CloudProcessResult{Stdout: cloudListJSON}, nil
		}
		mgr := NewCloudManagerWithOptions(cloudTestSession(t), nil, CloudOptions{Runner: runner})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := mgr.List(ctx)
		ce := cloudAsError(t, err)
		if ce.Code != "canceled" || cloudHTTPStatus(err) != http.StatusRequestTimeout {
			t.Fatalf("error=%+v status=%d", ce, cloudHTTPStatus(err))
		}
		if atomic.LoadInt32(&calls) != 0 {
			t.Error("runner called for already-cancelled context")
		}
	})
	t.Run("cancelled while running", func(t *testing.T) {
		runner := func(ctx context.Context, inv CloudInvocation, stdin []byte) (CloudProcessResult, error) {
			<-ctx.Done()
			return CloudProcessResult{ExitCode: -1}, ctx.Err()
		}
		mgr := NewCloudManagerWithOptions(cloudTestSession(t), nil, CloudOptions{Runner: runner, ListTimeout: 5 * time.Second})
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(30 * time.Millisecond)
			cancel()
		}()
		_, err := mgr.List(ctx)
		ce := cloudAsError(t, err)
		if ce.Code != "canceled" || cloudHTTPStatus(err) != http.StatusRequestTimeout {
			t.Fatalf("error=%+v status=%d", ce, cloudHTTPStatus(err))
		}
	})
	t.Run("parent deadline maps to timeout", func(t *testing.T) {
		runner := func(ctx context.Context, inv CloudInvocation, stdin []byte) (CloudProcessResult, error) {
			<-ctx.Done()
			return CloudProcessResult{ExitCode: -1}, ctx.Err()
		}
		mgr := NewCloudManagerWithOptions(cloudTestSession(t), nil, CloudOptions{Runner: runner, ListTimeout: 5 * time.Second})
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		defer cancel()
		_, err := mgr.List(ctx)
		ce := cloudAsError(t, err)
		if ce.Code != "timeout" || cloudHTTPStatus(err) != http.StatusGatewayTimeout {
			t.Fatalf("error=%+v status=%d", ce, cloudHTTPStatus(err))
		}
	})
}

func TestCloudManagerUnavailable(t *testing.T) {
	t.Run("nil manager", func(t *testing.T) {
		var mgr *CloudManager
		_, err := mgr.List(context.Background())
		ce := cloudAsError(t, err)
		if ce.Code != "protocol_unavailable" || cloudHTTPStatus(err) != http.StatusServiceUnavailable {
			t.Fatalf("List error=%+v status=%d", ce, cloudHTTPStatus(err))
		}
		if _, err := mgr.Delete(context.Background(), "dev-b", "v1", true); err == nil || cloudHTTPStatus(err) != 503 {
			t.Fatalf("Delete nil manager err=%v status=%d", err, cloudHTTPStatus(err))
		}
	})
	t.Run("nil session", func(t *testing.T) {
		mgr := NewCloudManager(nil, nil)
		_, err := mgr.List(context.Background())
		if ce := cloudAsError(t, err); ce.Code != "protocol_unavailable" || cloudHTTPStatus(err) != 503 {
			t.Fatalf("error=%+v status=%d", ce, cloudHTTPStatus(err))
		}
	})
	t.Run("helper script missing", func(t *testing.T) {
		root := t.TempDir()
		proto := filepath.Join(root, "protocol")
		data := filepath.Join(root, "data")
		empty := filepath.Join(root, "empty")
		for _, d := range []string{proto, data, empty} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		// ui_bridge.py exists so ProtocolInfo.Available is true, but the cloud
		// helper is intentionally absent.
		if err := os.WriteFile(filepath.Join(proto, "ui_bridge.py"), []byte("# stub\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		sess := NewSessionManager(SessionConfig{Python: exe, ProtocolDir: proto, DataDir: data, ExeDir: empty, Cwd: empty}, nil)
		var called int32
		mgr := NewCloudManagerWithOptions(sess, nil, CloudOptions{Runner: func(ctx context.Context, inv CloudInvocation, stdin []byte) (CloudProcessResult, error) {
			atomic.AddInt32(&called, 1)
			return CloudProcessResult{Stdout: cloudListJSON}, nil
		}})
		_, err = mgr.List(context.Background())
		ce := cloudAsError(t, err)
		if ce.Code != "protocol_unavailable" || cloudHTTPStatus(err) != http.StatusServiceUnavailable {
			t.Fatalf("error=%+v status=%d", ce, cloudHTTPStatus(err))
		}
		if atomic.LoadInt32(&called) != 0 {
			t.Error("runner invoked when cloud_devices.py is missing")
		}
	})
}

func TestCloudHTTPStatus(t *testing.T) {
	if got := cloudHTTPStatus(nil); got != http.StatusOK {
		t.Errorf("nil -> %d, want 200", got)
	}
	if got := cloudHTTPStatus(errors.New("plain")); got != http.StatusBadGateway {
		t.Errorf("plain -> %d, want 502", got)
	}
	if got := cloudHTTPStatus(&CloudError{Code: "x", HTTPStatus: 0}); got != http.StatusBadGateway {
		t.Errorf("no status -> %d, want 502", got)
	}
	if got := cloudHTTPStatus(&CloudError{Code: "x", HTTPStatus: http.StatusConflict}); got != http.StatusConflict {
		t.Errorf("conflict -> %d, want 409", got)
	}
	if got := cloudHTTPStatus(&CloudError{Code: "x", HTTPStatus: 999}); got != http.StatusBadGateway {
		t.Errorf("invalid status -> %d, want 502", got)
	}
}

func TestCloudManagerSerializesConcurrentOperations(t *testing.T) {
	var active, maxActive, calls int32
	runner := func(ctx context.Context, inv CloudInvocation, stdin []byte) (CloudProcessResult, error) {
		n := atomic.AddInt32(&active, 1)
		for {
			m := atomic.LoadInt32(&maxActive)
			if n <= m || atomic.CompareAndSwapInt32(&maxActive, m, n) {
				break
			}
		}
		atomic.AddInt32(&calls, 1)
		time.Sleep(25 * time.Millisecond)
		atomic.AddInt32(&active, -1)
		if strings.Contains(string(stdin), `"action":"delete"`) {
			return CloudProcessResult{Stdout: `{"version":"v2","devices":[]}`}, nil
		}
		return CloudProcessResult{Stdout: cloudListJSON}, nil
	}
	mgr := NewCloudManagerWithOptions(cloudTestSession(t), nil, CloudOptions{Runner: runner})

	const n = 8
	var wg sync.WaitGroup
	errCh := make(chan error, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			var err error
			if i%2 == 0 {
				_, err = mgr.List(context.Background())
			} else {
				_, err = mgr.Delete(context.Background(), "dev-b", "v1", true)
			}
			if err != nil {
				errCh <- err
			}
		}(i)
	}
	close(start)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Errorf("concurrent operation failed: %v", err)
	}
	if got := atomic.LoadInt32(&calls); got != n {
		t.Errorf("runner calls=%d, want %d", got, n)
	}
	if got := atomic.LoadInt32(&maxActive); got != 1 {
		t.Errorf("max concurrent helper calls=%d, want 1 (serialised)", got)
	}
}

// ---------------------------------------------------------------------------
// HTTP routes: shapes, CSRF, validation, error mapping
// ---------------------------------------------------------------------------

func TestCloudHandlersListAndDelete(t *testing.T) {
	var mu sync.Mutex
	var requests []map[string]any
	runner := func(ctx context.Context, inv CloudInvocation, stdin []byte) (CloudProcessResult, error) {
		var req map[string]any
		if err := json.Unmarshal(stdin, &req); err != nil {
			t.Errorf("bad request line %q: %v", stdin, err)
		}
		mu.Lock()
		requests = append(requests, req)
		mu.Unlock()
		if req["action"] == "delete" {
			if req["id"] != "dev-b" || req["version"] != "v1-测试" || req["confirmed"] != true {
				t.Errorf("unexpected delete request: %v", req)
			}
			return CloudProcessResult{Stdout: `{"version":"v2","devices":[{"id":"dev-a","name":"客厅音箱 🎵","state":"online","current":true}]}`}, nil
		}
		return CloudProcessResult{Stdout: cloudListJSON}, nil
	}
	app, srv := cloudNewTestApp(t, CloudOptions{Runner: runner, Now: cloudFixedNow})
	_ = app

	c := newTestClient(t, srv)
	// GET does not need CSRF and returns the stable shape, with no extra fields.
	resp, raw := c.request(http.MethodGet, "/api/v1/cloud-devices", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET status=%d body=%s", resp.StatusCode, raw)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type=%q", ct)
	}
	if strings.Contains(string(raw), "token") || strings.Contains(string(raw), "password") {
		t.Errorf("response leaks unexpected fields: %s", raw)
	}
	got := cloudDecodeList(t, raw)
	if got.Version != "v1-测试" || len(got.Devices) != 2 || got.Devices[0].Name != "客厅音箱 🎵" || !got.Devices[0].Current || got.Devices[1].Current {
		t.Errorf("GET list=%+v", got)
	}
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	devs, _ := wire["devices"].([]any)
	if len(devs) != 2 {
		t.Fatalf("wire devices=%v", wire["devices"])
	}
	first, _ := devs[0].(map[string]any)
	if len(first) != 4 || first["id"] != "dev-a" || first["name"] != "客厅音箱 🎵" || first["state"] != "online" || first["current"] != true {
		t.Errorf("device wire shape=%v", first)
	}
	if _, ok := wire["refreshedAt"].(float64); !ok {
		t.Errorf("refreshedAt missing/not numeric: %v", wire["refreshedAt"])
	}
	if _, ok := wire["version"].(string); !ok {
		t.Errorf("version is not a JSON string: %v", wire["version"])
	}

	// Successful delete requires CSRF headers and returns the updated list.
	client := newTestClient(t, srv)
	client.csrf = app.csrfToken
	resp, raw = client.request(http.MethodPost, "/api/v1/cloud-devices/delete", map[string]any{
		"id": "dev-b", "version": "v1-测试", "confirmed": true,
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete status=%d body=%s", resp.StatusCode, raw)
	}
	updated := cloudDecodeList(t, raw)
	if updated.Version != "v2" || len(updated.Devices) != 1 || updated.Devices[0].ID != "dev-a" || updated.RefreshedAt != 1700000000 {
		t.Errorf("delete response=%+v", updated)
	}
	mu.Lock()
	if len(requests) != 2 || requests[0]["action"] != "list" || requests[1]["action"] != "delete" {
		t.Errorf("requests=%v", requests)
	}
	mu.Unlock()
}

func TestCloudHandlersCSRFAndOrigin(t *testing.T) {
	var calls int32
	runner := func(ctx context.Context, inv CloudInvocation, stdin []byte) (CloudProcessResult, error) {
		atomic.AddInt32(&calls, 1)
		return CloudProcessResult{Stdout: `{"version":"v2","devices":[]}`}, nil
	}
	app, srv := cloudNewTestApp(t, CloudOptions{Runner: runner})
	body := map[string]any{"id": "dev-b", "version": "v1", "confirmed": true}

	t.Run("no csrf headers", func(t *testing.T) {
		c := newTestClient(t, srv)
		resp, raw := c.request(http.MethodPost, "/api/v1/cloud-devices/delete", body, nil)
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(raw), "csrf_required") {
			t.Errorf("status=%d body=%s", resp.StatusCode, raw)
		}
	})
	t.Run("request header without token", func(t *testing.T) {
		c := newTestClient(t, srv)
		resp, raw := c.request(http.MethodPost, "/api/v1/cloud-devices/delete", body, map[string]string{"X-Guicang-Request": "1"})
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(raw), "csrf_failed") {
			t.Errorf("status=%d body=%s", resp.StatusCode, raw)
		}
	})
	t.Run("wrong token", func(t *testing.T) {
		c := newTestClient(t, srv)
		c.csrf = strings.Repeat("0", len(app.csrfToken))
		resp, raw := c.request(http.MethodPost, "/api/v1/cloud-devices/delete", body, nil)
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(raw), "csrf_failed") {
			t.Errorf("status=%d body=%s", resp.StatusCode, raw)
		}
	})
	t.Run("cross origin with valid token", func(t *testing.T) {
		c := newTestClient(t, srv)
		c.csrf = app.csrfToken
		resp, raw := c.request(http.MethodPost, "/api/v1/cloud-devices/delete", body, map[string]string{"Origin": "http://evil.example"})
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(raw), "cross_origin") {
			t.Errorf("status=%d body=%s", resp.StatusCode, raw)
		}
	})
	t.Run("cross site fetch with valid token", func(t *testing.T) {
		c := newTestClient(t, srv)
		c.csrf = app.csrfToken
		resp, raw := c.request(http.MethodPost, "/api/v1/cloud-devices/delete", body, map[string]string{"Sec-Fetch-Site": "cross-site"})
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(raw), "cross_origin") {
			t.Errorf("status=%d body=%s", resp.StatusCode, raw)
		}
	})
	if got := atomic.LoadInt32(&calls); got != 0 {
		t.Errorf("runner called %d times despite rejected CSRF/origin", got)
	}
}

func TestCloudHandlersDeleteValidationAndErrors(t *testing.T) {
	newRunner := func(stdout string, exitCode int) CloudRunFunc {
		return func(ctx context.Context, inv CloudInvocation, stdin []byte) (CloudProcessResult, error) {
			return CloudProcessResult{Stdout: stdout, ExitCode: exitCode}, nil
		}
	}

	t.Run("confirmed false", func(t *testing.T) {
		var calls int32
		app, srv := cloudNewTestApp(t, CloudOptions{Runner: func(ctx context.Context, inv CloudInvocation, stdin []byte) (CloudProcessResult, error) {
			atomic.AddInt32(&calls, 1)
			return CloudProcessResult{Stdout: `{"version":"v2","devices":[]}`}, nil
		}})
		c := newTestClient(t, srv)
		c.csrf = app.csrfToken
		resp, raw := c.request(http.MethodPost, "/api/v1/cloud-devices/delete", map[string]any{"id": "dev-b", "version": "v1", "confirmed": false}, nil)
		assertCloudHTTPError(t, resp.StatusCode, raw, http.StatusBadRequest, "confirmation_required")
		if atomic.LoadInt32(&calls) != 0 {
			t.Error("runner called for unconfirmed delete")
		}
	})
	t.Run("missing id", func(t *testing.T) {
		app, srv := cloudNewTestApp(t, CloudOptions{Runner: newRunner(`{"version":"v2","devices":[]}`, 0)})
		c := newTestClient(t, srv)
		c.csrf = app.csrfToken
		resp, raw := c.request(http.MethodPost, "/api/v1/cloud-devices/delete", map[string]any{"id": "", "version": "v1", "confirmed": true}, nil)
		assertCloudHTTPError(t, resp.StatusCode, raw, http.StatusBadRequest, "invalid_request")
	})
	t.Run("missing version", func(t *testing.T) {
		app, srv := cloudNewTestApp(t, CloudOptions{Runner: newRunner(`{"version":"v2","devices":[]}`, 0)})
		c := newTestClient(t, srv)
		c.csrf = app.csrfToken
		resp, raw := c.request(http.MethodPost, "/api/v1/cloud-devices/delete", map[string]any{"id": "dev-b", "confirmed": true}, nil)
		assertCloudHTTPError(t, resp.StatusCode, raw, http.StatusBadRequest, "invalid_request")
	})
	t.Run("malformed json", func(t *testing.T) {
		app, srv := cloudNewTestApp(t, CloudOptions{Runner: newRunner(`{"version":"v2","devices":[]}`, 0)})
		req, err := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/cloud-devices/delete", strings.NewReader(`{"id":"dev-b",`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Guicang-Request", "1")
		req.Header.Set("X-Guicang-CSRF", app.csrfToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		assertCloudHTTPError(t, resp.StatusCode, raw, http.StatusBadRequest, "bad_json")
	})
	t.Run("login required is 409", func(t *testing.T) {
		app, srv := cloudNewTestApp(t, CloudOptions{Runner: newRunner(`{"error":"login_required","message":"generic"}`, 1)})
		c := newTestClient(t, srv)
		c.csrf = app.csrfToken
		resp, raw := c.request(http.MethodPost, "/api/v1/cloud-devices/delete", map[string]any{"id": "dev-b", "version": "v1", "confirmed": true}, nil)
		assertCloudHTTPError(t, resp.StatusCode, raw, http.StatusConflict, "login_required")
	})
	t.Run("directory changed is 409", func(t *testing.T) {
		app, srv := cloudNewTestApp(t, CloudOptions{Runner: newRunner(`{"error":"directory_changed","message":"generic"}`, 1)})
		c := newTestClient(t, srv)
		c.csrf = app.csrfToken
		resp, raw := c.request(http.MethodPost, "/api/v1/cloud-devices/delete", map[string]any{"id": "dev-b", "version": "v1", "confirmed": true}, nil)
		assertCloudHTTPError(t, resp.StatusCode, raw, http.StatusConflict, "directory_changed")
	})
	t.Run("cloud failure is 502 with standard envelope", func(t *testing.T) {
		app, srv := cloudNewTestApp(t, CloudOptions{Runner: newRunner(`{"error":"cloud_failed","message":"云端操作未完成，请刷新目录或重新扫码登录后重试。"}`, 1)})
		c := newTestClient(t, srv)
		c.csrf = app.csrfToken
		resp, raw := c.request(http.MethodPost, "/api/v1/cloud-devices/delete", map[string]any{"id": "dev-b", "version": "v1", "confirmed": true}, nil)
		assertCloudHTTPError(t, resp.StatusCode, raw, http.StatusBadGateway, "cloud_failed")
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		if m["code"] != "cloud_failed" || m["message"] == "" {
			t.Errorf("legacy-compatible top-level code/message missing: %s", raw)
		}
	})
	t.Run("timeout is 504", func(t *testing.T) {
		runner := func(ctx context.Context, inv CloudInvocation, stdin []byte) (CloudProcessResult, error) {
			<-ctx.Done()
			return CloudProcessResult{ExitCode: -1}, ctx.Err()
		}
		app, srv := cloudNewTestApp(t, CloudOptions{Runner: runner, DeleteTimeout: 40 * time.Millisecond})
		c := newTestClient(t, srv)
		c.csrf = app.csrfToken
		resp, raw := c.request(http.MethodPost, "/api/v1/cloud-devices/delete", map[string]any{"id": "dev-b", "version": "v1", "confirmed": true}, nil)
		assertCloudHTTPError(t, resp.StatusCode, raw, http.StatusGatewayTimeout, "timeout")
	})
	t.Run("nil cloud manager is 503", func(t *testing.T) {
		app, srv := cloudNewTestApp(t, CloudOptions{})
		app.cloud = nil
		c := newTestClient(t, srv)
		resp, raw := c.request(http.MethodGet, "/api/v1/cloud-devices", nil, nil)
		assertCloudHTTPError(t, resp.StatusCode, raw, http.StatusServiceUnavailable, "protocol_unavailable")
	})
	t.Run("protocol unavailable is 503 for delete", func(t *testing.T) {
		app, srv := cloudNewTestApp(t, CloudOptions{})
		app.cloud = nil
		c := newTestClient(t, srv)
		c.csrf = app.csrfToken
		resp, raw := c.request(http.MethodPost, "/api/v1/cloud-devices/delete", map[string]any{"id": "dev-b", "version": "v1", "confirmed": true}, nil)
		assertCloudHTTPError(t, resp.StatusCode, raw, http.StatusServiceUnavailable, "protocol_unavailable")
	})
}

func assertCloudHTTPError(t *testing.T, gotStatus int, raw []byte, wantStatus int, wantCode string) {
	t.Helper()
	if gotStatus != wantStatus {
		t.Errorf("status=%d, want %d; body=%s", gotStatus, wantStatus, raw)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("error body is not JSON: %v (%s)", err, raw)
	}
	if m["code"] != wantCode {
		t.Errorf("top-level code=%v, want %q; body=%s", m["code"], wantCode, raw)
	}
	if m["message"] == "" || m["message"] == nil {
		t.Errorf("top-level message missing: %s", raw)
	}
	errObj, _ := m["error"].(map[string]any)
	if errObj == nil || errObj["code"] != wantCode || errObj["message"] == "" {
		t.Errorf("error object shape wrong: %v", m["error"])
	}
}

func TestCloudRouteDispatch(t *testing.T) {
	app, _ := cloudNewTestApp(t, CloudOptions{Runner: func(ctx context.Context, inv CloudInvocation, stdin []byte) (CloudProcessResult, error) {
		return CloudProcessResult{Stdout: cloudListJSON}, nil
	}})
	// Unknown subpaths must not be claimed and must not write a response.
	for _, sub := range []string{"cloud-devices/extra", "cloud-devices/delete/extra", "cloud", ""} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/"+sub, nil)
		if app.routeCloud(rec, req, sub) {
			t.Errorf("routeCloud claimed unknown subpath %q", sub)
		}
		if rec.Body.Len() != 0 || rec.Code != http.StatusOK {
			t.Errorf("routeCloud wrote response for unknown %q: code=%d body=%q", sub, rec.Code, rec.Body.String())
		}
	}
	// Trailing slashes on known routes are accepted after trimming.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/cloud-devices/", nil)
	claimed := app.routeCloud(rec, req, "/cloud-devices/")
	if !claimed || rec.Code != http.StatusOK {
		t.Errorf("trailing-slash list route: claimed=%v code=%d body=%s", claimed, rec.Code, rec.Body.String())
	}
	// Wrong method: 405 with Allow header, no runner call.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/cloud-devices", strings.NewReader(`{}`))
	if !app.routeCloud(rec, req, "cloud-devices") {
		t.Fatal("routeCloud did not claim POST cloud-devices")
	}
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodGet {
		t.Errorf("POST list: code=%d Allow=%q", rec.Code, rec.Header().Get("Allow"))
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/cloud-devices/delete", nil)
	if !app.routeCloud(rec, req, "cloud-devices/delete") {
		t.Fatal("routeCloud did not claim DELETE cloud-devices/delete")
	}
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodPost {
		t.Errorf("DELETE delete: code=%d Allow=%q", rec.Code, rec.Header().Get("Allow"))
	}
}
