package main

// Xiaomi cloud-device directory management for the native Windows backend.
//
// Each List/Delete call launches the existing one-shot protocol helper
// (native-win/protocol/cloud_devices.py) with a single JSON request line. The
// helper owns all credential handling, token refresh, directory hashing and
// remote deletion. This file only validates API input, serialises operations,
// bounds process I/O and maps the helper's structured errors to typed API
// errors. No password, token, cookie or authorization blob is read, logged or
// returned here.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	cloudDevicesScriptName = "cloud_devices.py"

	// DefaultCloudTimeout bounds one List or Delete operation (including the
	// remote directory refresh done by the Python helper).
	DefaultCloudTimeout = 60 * time.Second

	maxCloudStdout      = 1 << 20  // 1 MiB
	maxCloudStderr      = 64 << 10 // 64 KiB
	maxCloudDeviceIDLen = 128
	maxCloudDeviceCount = 2000
	maxCloudVersionLen  = 1024
	maxCloudNameRunes   = 256
	maxCloudStateRunes  = 64
	maxCloudMessageLen  = 300 // runes returned in an API error message

	// cloudKillGrace is how long Wait waits for a killed child to release its
	// pipes before Go closes them. The child is a short-lived one-shot helper.
	cloudKillGrace = 3 * time.Second
)

// CloudDevice is the safe, public view of one cloud directory entry. The
// Python helper only ever sends these four fields; anything else is ignored.
type CloudDevice struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	State   string `json:"state"`
	Current bool   `json:"current"`
}

// CloudList is the response of GET /api/v1/cloud-devices and of a successful
// POST /api/v1/cloud-devices/delete. Version is always a string: it is the
// opaque directory hash that must be echoed back unchanged when deleting.
// RefreshedAt is the backend Unix time (seconds) at which the directory was
// received from the helper.
type CloudList struct {
	Version     string        `json:"version"`
	Devices     []CloudDevice `json:"devices"`
	RefreshedAt int64         `json:"refreshedAt,omitempty"`
}

// CloudError is a typed cloud-operation failure. Code is the stable machine
// code returned by the API; HTTPStatus is the status the handler should use.
// Err is an optional wrapped cause for logs (never serialised).
type CloudError struct {
	Code       string `json:"code"`
	Message    string `json:"message"`
	HTTPStatus int    `json:"-"`
	Err        error  `json:"-"`
}

func (e *CloudError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	return e.Code
}

func (e *CloudError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// cloudHTTPStatus maps any error returned by the cloud API to its HTTP status.
// A nil error maps to 200; a *CloudError with a valid status uses that status;
// anything else is an upstream/cloud failure (502).
func cloudHTTPStatus(err error) int {
	if err == nil {
		return http.StatusOK
	}
	var ce *CloudError
	if errors.As(err, &ce) && ce != nil && ce.HTTPStatus >= 400 && ce.HTTPStatus <= 599 {
		return ce.HTTPStatus
	}
	return http.StatusBadGateway
}

func cloudErrorf(status int, code, message string) *CloudError {
	return &CloudError{Code: code, Message: message, HTTPStatus: status}
}

func newCloudUnavailableError() *CloudError {
	return cloudErrorf(http.StatusServiceUnavailable, "protocol_unavailable",
		"云端设备管理不可用：未找到可用的协议运行时（需要 Python 3 与 cloud_devices.py）")
}

func cloudInvalidRequest(message string) *CloudError {
	return cloudErrorf(http.StatusBadRequest, "invalid_request", message)
}

func cloudTimeoutError(action string) *CloudError {
	message := "云端操作超时，请稍后刷新设备目录重试"
	if action == "delete" {
		message = "删除云设备超时，结果尚未确认；请刷新设备目录确认后再重试"
	}
	return cloudErrorf(http.StatusGatewayTimeout, "timeout", message)
}

func cloudContextError(ctxErr error, action string) *CloudError {
	if errors.Is(ctxErr, context.DeadlineExceeded) {
		return cloudTimeoutError(action)
	}
	return cloudErrorf(http.StatusRequestTimeout, "canceled", "云端操作已取消")
}

// cloudErrorSpec describes how a helper error code is surfaced. The friendly
// messages are deliberately generic and never include helper stderr, paths,
// credentials or account data.
type cloudErrorSpec struct {
	code    string
	message string
	status  int
}

var cloudErrorSpecs = map[string]cloudErrorSpec{
	// Expected account/directory states.
	"login_required": {code: "login_required", status: http.StatusConflict,
		message: "需要重新扫码登录小米账号后才能管理云端设备"},
	"confirmation_required": {code: "confirmation_required", status: http.StatusBadRequest,
		message: "删除云设备需要显式确认：confirmed 必须为 true"},
	"invalid_request": {code: "invalid_request", status: http.StatusBadRequest,
		message: "云端请求参数不合法，请刷新设备目录后重试"},
	"directory_changed": {code: "directory_changed", status: http.StatusConflict,
		message: "云端设备目录已变化，请刷新设备目录后重试"},
	"device_not_removable": {code: "device_not_removable", status: http.StatusConflict,
		message: "该设备不可移除（可能是当前设备或已不在目录中），请刷新设备目录后重试"},
	"directory_failed": {code: "directory_failed", status: http.StatusBadGateway,
		message: "获取云端设备目录失败，请稍后重试"},
	"directory_incomplete": {code: "directory_incomplete", status: http.StatusBadGateway,
		message: "云端设备目录不完整，请稍后重试"},
	"deletion_failed": {code: "deletion_failed", status: http.StatusBadGateway,
		message: "删除云设备失败，请刷新设备目录后重试"},
	"deletion_unconfirmed": {code: "deletion_unconfirmed", status: http.StatusBadGateway,
		message: "删除后未能确认设备已从云端移除，请刷新设备目录确认"},

	// Protocol preflight/runtime states. Missing or mismatched local identity
	// means the user has to log in again from the app's point of view.
	"identity_missing": {code: "login_required", status: http.StatusConflict,
		message: "本机尚未登录小米账号或登录信息缺失，请重新扫码登录"},
	"account_mismatch": {code: "login_required", status: http.StatusConflict,
		message: "本机登录信息与当前账号不一致，请重新扫码登录"},
	"runtime_unavailable": {code: "protocol_unavailable", status: http.StatusServiceUnavailable,
		message: "云端设备管理不可用：协议运行时不可用"},

	// Generic helper failures. The helper's top-level "message" (when present)
	// is a user-facing Chinese sentence and is passed through for these.
	"cloud_failed": {code: "cloud_failed", status: http.StatusBadGateway,
		message: "云端操作失败，请稍后重试"},
	"timeout": {code: "timeout", status: http.StatusGatewayTimeout,
		message: "云端操作超时，请稍后刷新设备目录重试"},
}

const cloudDefaultFailureMessage = "云端操作失败，请稍后重试"

// cloudTruncateRunes returns at most maxRunes runes without adding an ellipsis.
func cloudTruncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes])
}

// cloudSafeMessage normalises text that is allowed into an API error message:
// control characters are removed, common secret shapes redacted and length
// bounded. It is applied to the helper's top-level message/error text only;
// stderr and raw stdout are never returned to the client.
func cloudSafeMessage(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			b.WriteByte(' ')
		case r < 0x20 || r == 0x7f:
			// drop other control characters
		default:
			b.WriteRune(r)
		}
	}
	s = strings.Join(strings.Fields(b.String()), " ")
	s = redactSecrets(s)
	s = cloudTruncateRunes(s, maxCloudMessageLen)
	return strings.TrimSpace(s)
}

// cloudCleanText keeps cloud-provided display text (device name/state) safe in
// JSON and logs: Unicode is preserved, control characters become spaces and
// excessive length is bounded. ID/version/current are never rewritten here.
func cloudCleanText(s string, maxRunes int) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			b.WriteByte(' ')
		} else {
			b.WriteRune(r)
		}
	}
	out := strings.TrimSpace(b.String())
	return cloudTruncateRunes(out, maxRunes)
}

// cloudErrorMessage translates one helper error code (or a legacy
// free-form error string) into a typed error. topMessage is the helper's
// optional top-level "message" field.
func cloudErrorMessage(code, topMessage string) *CloudError {
	rawCode := strings.TrimSpace(code)
	key := strings.ToLower(rawCode)
	detail := cloudSafeMessage(topMessage)
	if spec, ok := cloudErrorSpecs[key]; ok {
		msg := spec.message
		if key == "cloud_failed" || key == "timeout" {
			if detail != "" {
				msg = detail
			}
		}
		return &CloudError{Code: spec.code, Message: msg, HTTPStatus: spec.status}
	}
	// Unknown machine code: prefer the helper's user-facing message. If there
	// is none, only pass free-form text through; bare internal identifiers are
	// replaced by a generic message.
	msg := detail
	if msg == "" {
		if rawCode != "" && (strings.ContainsAny(rawCode, " \t") || !isCloudASCIIIdentifier(rawCode)) {
			msg = cloudSafeMessage(rawCode)
		}
	}
	if msg == "" {
		msg = cloudDefaultFailureMessage
	}
	return &CloudError{Code: "cloud_failed", Message: msg, HTTPStatus: http.StatusBadGateway}
}

// isCloudASCIIIdentifier reports whether s looks like a machine code such as
// "directory_failed" rather than a human-readable sentence.
func isCloudASCIIIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.' {
			continue
		}
		return false
	}
	return true
}

// cloudWireResponse is the raw helper reply. Using RawMessage lets us validate
// the exact shape and tolerate helpers that add informational fields.
type cloudWireResponse struct {
	Error   json.RawMessage `json:"error"`
	Message string          `json:"message"`
	Version string          `json:"version"`
	Devices json.RawMessage `json:"devices"`
}

func cloudRawPresent(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "null"
}

// cloudParseErrorValue decodes the helper's "error" field, which is normally a
// string code ({"error":"login_required","message":"..."}) but may also be an
// object ({"error":{"code":"...","message":"..."}}) or a legacy free-form
// message. It returns nil when no error is present.
func cloudParseErrorValue(raw json.RawMessage, topMessage string) *CloudError {
	if !cloudRawPresent(raw) {
		return nil
	}
	var code string
	if err := json.Unmarshal(raw, &code); err == nil {
		// A legacy helper may put the whole human message in "error".
		return cloudErrorMessage(code, topMessage)
	}
	var obj struct {
		Code    string `json:"code"`
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &obj); err == nil {
		code := obj.Code
		if code == "" {
			code = obj.Error
		}
		msg := obj.Message
		if msg == "" {
			msg = topMessage
		}
		return cloudErrorMessage(code, msg)
	}
	// Unexpected error value type (number/bool/array): fail closed.
	return &CloudError{Code: "cloud_failed", Message: cloudDefaultFailureMessage, HTTPStatus: http.StatusBadGateway}
}

// cloudFindJSONObject extracts the helper's JSON object from stdout. The
// contract is one JSON line; for robustness we also accept pretty-printed
// output or leading/trailing non-JSON noise by locating the last/first
// parseable object line. We never interpret non-JSON stdout as data.
func cloudFindJSONObject(stdout string) (map[string]json.RawMessage, bool) {
	trimmed := strings.TrimSpace(strings.TrimPrefix(stdout, "\ufeff"))
	if trimmed == "" {
		return nil, false
	}
	parse := func(s string) (map[string]json.RawMessage, bool) {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal([]byte(s), &obj); err != nil || obj == nil {
			return nil, false
		}
		return obj, true
	}
	if obj, ok := parse(trimmed); ok {
		return obj, true
	}
	lines := strings.Split(strings.ReplaceAll(trimmed, "\r\n", "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(line, "{") || !strings.HasSuffix(line, "}") {
			continue
		}
		if obj, ok := parse(line); ok {
			return obj, true
		}
	}
	return nil, false
}

func cloudValidDeviceID(id string) bool {
	if len(id) < 1 || len(id) > maxCloudDeviceIDLen {
		return false
	}
	for _, r := range id {
		// Protocol directory IDs are printable ASCII without whitespace.
		if r < 0x21 || r > 0x7e {
			return false
		}
	}
	return true
}

func cloudValidVersion(version string) bool {
	if strings.TrimSpace(version) == "" || len(version) > maxCloudVersionLen {
		return false
	}
	for _, r := range version {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// cloudInvalidResponse is the only error produced for helper output that does
// not match the documented shape. Details go to the backend log, not the API.
func cloudInvalidResponse(detail string) *CloudError {
	return &CloudError{Code: "cloud_failed", Message: "云端返回数据格式不正确，请稍后重试",
		HTTPStatus: http.StatusBadGateway, Err: errors.New(detail)}
}

// CloudInvocation is everything the backend passes to a cloud helper process.
// It is exported so tests (and, if ever needed, an alternate runner) can
// inspect or replace the subprocess without duplicating discovery logic.
type CloudInvocation struct {
	Python string
	Args   []string
	Env    []string
	Dir    string
}

// CloudProcessResult is the bounded outcome of one helper process. ExitCode is
// the process exit status (0 on success); a non-zero exit with a JSON error
// object is the helper's normal failure path.
type CloudProcessResult struct {
	Stdout          string
	Stderr          string
	ExitCode        int
	StdoutTruncated bool
	StderrTruncated bool
}

// CloudRunFunc runs one helper process. The default implementation starts a
// real Python child; tests inject a fake to exercise serialisation, limits and
// error mapping without Python or the cloud.
type CloudRunFunc func(ctx context.Context, inv CloudInvocation, stdin []byte) (CloudProcessResult, error)

// CloudOptions customises a CloudManager. The zero value uses the production
// runner, 60-second timeouts and the real clock.
type CloudOptions struct {
	Runner        CloudRunFunc
	ListTimeout   time.Duration
	DeleteTimeout time.Duration
	Now           func() time.Time
}

// CloudManager owns cloud-device operations. It is safe for concurrent use:
// opMu serialises List and Delete so at most one helper (and therefore one
// cloud request) runs at a time. It never depends on a running ui_bridge
// session and never reads account credentials itself.
type CloudManager struct {
	sess *SessionManager
	log  *AppLog

	opMu sync.Mutex

	runner        CloudRunFunc
	listTimeout   time.Duration
	deleteTimeout time.Duration
	now           func() time.Time
}

// NewCloudManager creates the production manager backed by the session
// manager's discovered Python/protocol runtime.
func NewCloudManager(sess *SessionManager, log *AppLog) *CloudManager {
	return NewCloudManagerWithOptions(sess, log, CloudOptions{})
}

// NewCloudManagerWithOptions is NewCloudManager with injectable runner,
// timeouts and clock. Non-positive timeouts fall back to DefaultCloudTimeout.
func NewCloudManagerWithOptions(sess *SessionManager, log *AppLog, opts CloudOptions) *CloudManager {
	m := &CloudManager{
		sess:          sess,
		log:           log,
		runner:        opts.Runner,
		listTimeout:   opts.ListTimeout,
		deleteTimeout: opts.DeleteTimeout,
		now:           opts.Now,
	}
	if m.runner == nil {
		m.runner = runCloudCommand
	}
	if m.listTimeout <= 0 {
		m.listTimeout = DefaultCloudTimeout
	}
	if m.deleteTimeout <= 0 {
		m.deleteTimeout = DefaultCloudTimeout
	}
	if m.now == nil {
		m.now = time.Now
	}
	return m
}

func (m *CloudManager) logf(format string, args ...any) {
	if m != nil && m.log != nil {
		m.log.Infof(format, args...)
	}
}

func (m *CloudManager) warnf(format string, args ...any) {
	if m != nil && m.log != nil {
		m.log.Warnf(format, args...)
	}
}

// cloudBoundedBuffer keeps at most limit bytes and remembers whether more was
// written. Write always reports full success so a verbose child is never
// blocked or broken by the parent's capture limit; the caller decides whether
// truncation is an error.
type cloudBoundedBuffer struct {
	buf      []byte
	limit    int
	overflow bool
}

func (b *cloudBoundedBuffer) Write(p []byte) (int, error) {
	if b.limit > 0 && len(b.buf) < b.limit {
		room := b.limit - len(b.buf)
		if len(p) > room {
			b.buf = append(b.buf, p[:room]...)
			b.overflow = true
		} else {
			b.buf = append(b.buf, p...)
		}
	} else if len(p) > 0 {
		b.overflow = true
	}
	return len(p), nil
}

func (b *cloudBoundedBuffer) String() string { return string(b.buf) }

// runCloudCommand is the production CloudRunFunc. It hides the console window,
// puts the helper in its own process group (configureCommand) and, on context
// cancellation/timeout, terminates the whole process tree before reaping it.
func runCloudCommand(ctx context.Context, inv CloudInvocation, stdin []byte) (CloudProcessResult, error) {
	cmd := exec.CommandContext(ctx, inv.Python, inv.Args...)
	cmd.Dir = inv.Dir
	cmd.Env = inv.Env
	cmd.Stdin = bytes.NewReader(stdin)
	stdout := &cloudBoundedBuffer{limit: maxCloudStdout}
	stderr := &cloudBoundedBuffer{limit: maxCloudStderr}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	configureCommand(cmd)
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		terminateProcessTree(cmd, cmd.Process.Pid)
		return nil
	}
	cmd.WaitDelay = cloudKillGrace

	err := cmd.Run()
	res := CloudProcessResult{
		Stdout:          stdout.String(),
		Stderr:          stderr.String(),
		StdoutTruncated: stdout.overflow,
		StderrTruncated: stderr.overflow,
	}
	if cmd.ProcessState != nil {
		// A normal non-zero exit (the helper's structured error path) is data,
		// not a runner error; the manager inspects stdout and the exit code.
		res.ExitCode = cmd.ProcessState.ExitCode()
		return res, nil
	}
	// Start failed, or Wait could not reap the process.
	res.ExitCode = -1
	if err == nil {
		err = errors.New("cloud helper process did not start")
	}
	return res, err
}

// invocation discovers the Python runtime and builds the one-shot helper
// command. It intentionally does not require ui_bridge.py to be running; only
// the installed runtime files are needed. The helper receives the same
// protocol environment as the bridge (GUICANG_FPK_INSTALLATION, PYTHONUTF8,
// PYTHONIOENCODING, PYTHONUNBUFFERED, PYTHONPATH and PENGPAI_PUBLIC_ROOT).
func (m *CloudManager) invocation() (CloudInvocation, *CloudError) {
	if m == nil || m.sess == nil {
		return CloudInvocation{}, newCloudUnavailableError()
	}
	info := m.sess.ProtocolInfo()
	if strings.TrimSpace(info.Python) == "" || strings.TrimSpace(info.ProtocolDir) == "" || strings.TrimSpace(info.DataDir) == "" {
		return CloudInvocation{}, newCloudUnavailableError()
	}
	script := filepath.Join(info.ProtocolDir, cloudDevicesScriptName)
	if !fileExists(script) {
		return CloudInvocation{}, cloudErrorf(http.StatusServiceUnavailable, "protocol_unavailable",
			"云端设备管理不可用：协议运行时缺少 cloud_devices.py")
	}
	env, envWarnings := buildProtocolEnv(info)
	for _, w := range envWarnings {
		m.warnf("cloud: protocol environment warning: %s", w)
	}
	// Run inside the (existing) protocol data directory when possible, like
	// the bridge does. If it does not exist yet, start in the protocol dir so
	// the helper can still report a structured login/identity error.
	dir := info.DataDir
	if !dirExists(dir) {
		dir = info.ProtocolDir
	}
	return CloudInvocation{
		Python: info.Python,
		Args:   []string{"-B", "-u", "-X", "utf8", script, info.DataDir},
		Env:    env,
		Dir:    dir,
	}, nil
}

func cloudEncodeRequest(v any) ([]byte, *CloudError) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, &CloudError{Code: "cloud_failed", Message: "无法构造云端请求", HTTPStatus: http.StatusBadGateway, Err: err}
	}
	return append(data, '\n'), nil
}

// parseCloudResponse validates helper output. exitFailed is true when the
// process exited non-zero or the runner itself reported an error.
func (m *CloudManager) parseCloudResponse(res CloudProcessResult, exitFailed bool) (CloudList, *CloudError) {
	if res.StdoutTruncated {
		return CloudList{}, &CloudError{Code: "cloud_failed",
			Message: "云端返回数据过大，无法处理，请稍后重试", HTTPStatus: http.StatusBadGateway}
	}
	obj, ok := cloudFindJSONObject(res.Stdout)
	if ok {
		wire := cloudWireResponse{}
		// Re-marshal the located object and decode into the typed shape so a
		// wrongly typed "version"/"devices" is a format error, not a panic or
		// silent zero value.
		rawObj, _ := json.Marshal(obj)
		if err := json.Unmarshal(rawObj, &wire); err != nil {
			return CloudList{}, cloudInvalidResponse("typed response decode failed")
		}
		if cerr := cloudParseErrorValue(wire.Error, wire.Message); cerr != nil {
			return CloudList{}, cerr
		}
		if exitFailed {
			return CloudList{}, cloudErrorf(http.StatusBadGateway, "cloud_failed",
				"云端协议进程异常退出，请稍后重试")
		}
		if strings.TrimSpace(wire.Version) == "" || !cloudValidVersion(wire.Version) {
			return CloudList{}, cloudInvalidResponse("missing or invalid version")
		}
		if !cloudRawPresent(wire.Devices) {
			return CloudList{}, cloudInvalidResponse("missing devices array")
		}
		var devices []CloudDevice
		if err := json.Unmarshal(wire.Devices, &devices); err != nil || devices == nil {
			return CloudList{}, cloudInvalidResponse("devices is not an array")
		}
		if len(devices) > maxCloudDeviceCount {
			return CloudList{}, cloudInvalidResponse("too many devices")
		}
		for i := range devices {
			d := &devices[i]
			if !cloudValidDeviceID(d.ID) {
				return CloudList{}, cloudInvalidResponse("invalid device id")
			}
			d.Name = cloudCleanText(d.Name, maxCloudNameRunes)
			d.State = cloudCleanText(d.State, maxCloudStateRunes)
		}
		return CloudList{Version: wire.Version, Devices: devices, RefreshedAt: m.now().Unix()}, nil
	}

	// No JSON object at all.
	if exitFailed {
		if res.ExitCode == -1 && strings.TrimSpace(res.Stdout) == "" {
			return CloudList{}, cloudErrorf(http.StatusBadGateway, "cloud_failed",
				"无法启动云端协议进程，请稍后重试")
		}
		return CloudList{}, cloudErrorf(http.StatusBadGateway, "cloud_failed",
			"云端协议进程异常退出，请稍后重试")
	}
	return CloudList{}, cloudInvalidResponse("stdout is not a JSON object")
}

// callLocked runs one helper request. The caller must hold m.opMu.
func (m *CloudManager) callLocked(ctx context.Context, action string, request any, timeout time.Duration) (CloudList, *CloudError) {
	if err := ctx.Err(); err != nil {
		return CloudList{}, cloudContextError(err, action)
	}
	inv, cerr := m.invocation()
	if cerr != nil {
		m.warnf("cloud: %s unavailable code=%s", action, cerr.Code)
		return CloudList{}, cerr
	}
	stdin, cerr := cloudEncodeRequest(request)
	if cerr != nil {
		return CloudList{}, cerr
	}
	if timeout <= 0 {
		timeout = DefaultCloudTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	start := time.Now()
	res, runErr := m.runner(runCtx, inv, stdin)
	dur := time.Since(start).Round(time.Millisecond)

	// Timeout/cancellation wins over the child's killed-process outcome. If
	// the runner already returned a complete success, honour it.
	if (runErr != nil || res.ExitCode != 0) && runCtx.Err() != nil {
		cerr := cloudContextError(runCtx.Err(), action)
		m.warnf("cloud: %s failed code=%s dur=%s", action, cerr.Code, dur)
		return CloudList{}, cerr
	}
	if runErr != nil {
		// The process may have produced a structured error before the runner
		// reported an unusual failure; parseCloudResponse gives that priority.
		if res.ExitCode == 0 {
			res.ExitCode = -1
		}
	}
	list, cerr := m.parseCloudResponse(res, runErr != nil || res.ExitCode != 0)
	if cerr != nil {
		// Stderr is only for redacted, bounded backend diagnostics; it never
		// reaches the HTTP response.
		stderrNote := ""
		if s := strings.TrimSpace(res.Stderr); s != "" {
			stderrNote = cloudTruncateRunes(redactSecrets(s), 300)
		}
		m.warnf("cloud: %s failed code=%s status=%d exit=%d dur=%s stderr=%q", action, cerr.Code, cloudHTTPStatus(cerr), res.ExitCode, dur, stderrNote)
		if cerr.Err != nil {
			m.warnf("cloud: %s failure detail: %v", action, cerr.Err)
		}
		return CloudList{}, cerr
	}
	m.logf("cloud: %s ok devices=%d dur=%s", action, len(list.Devices), dur)
	return list, nil
}

// List refreshes the account's cloud device directory. It does not require a
// running ui_bridge session and does not modify the directory.
func (m *CloudManager) List(ctx context.Context) (CloudList, error) {
	if m == nil {
		return CloudList{}, newCloudUnavailableError()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if err := ctx.Err(); err != nil {
		return CloudList{}, cloudContextError(err, "list")
	}
	list, cerr := m.callLocked(ctx, "list", struct {
		Action string `json:"action"`
	}{Action: "list"}, m.listTimeout)
	if cerr != nil {
		return CloudList{}, cerr
	}
	return list, nil
}

// Delete removes one non-current device from the cloud directory after
// explicit confirmation. id and version must be non-empty; confirmed must be
// the literal boolean true. The protocol helper re-lists the directory,
// verifies the version still matches and refuses the current device before
// issuing the remote delete. On success the post-delete directory is returned.
//
// A timeout or 502 means the remote outcome may be unknown: callers should
// List again before retrying. Delete never retries automatically.
func (m *CloudManager) Delete(ctx context.Context, id, version string, confirmed bool) (CloudList, error) {
	if m == nil {
		return CloudList{}, newCloudUnavailableError()
	}
	if !confirmed {
		return CloudList{}, cloudErrorf(http.StatusBadRequest, "confirmation_required",
			"删除云设备需要显式确认：confirmed 必须为 true")
	}
	// Preserve id/version exactly as supplied: version is the opaque directory
	// hash the frontend echoed back and must not be rewritten. Empty or
	// malformed values are rejected, never normalised.
	if strings.TrimSpace(id) == "" {
		return CloudList{}, cloudInvalidRequest("缺少要删除的设备 id")
	}
	if !cloudValidDeviceID(id) {
		return CloudList{}, cloudInvalidRequest("设备 id 不合法")
	}
	if strings.TrimSpace(version) == "" {
		return CloudList{}, cloudInvalidRequest("缺少设备目录版本 version，请先刷新设备目录")
	}
	if !cloudValidVersion(version) {
		return CloudList{}, cloudInvalidRequest("设备目录版本 version 不合法")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if err := ctx.Err(); err != nil {
		return CloudList{}, cloudContextError(err, "delete")
	}
	list, cerr := m.callLocked(ctx, "delete", struct {
		Action    string `json:"action"`
		ID        string `json:"id"`
		Version   string `json:"version"`
		Confirmed bool   `json:"confirmed"`
	}{Action: "delete", ID: id, Version: version, Confirmed: true}, m.deleteTimeout)
	if cerr != nil {
		return CloudList{}, cerr
	}
	return list, nil
}

// routeCloud dispatches the cloud-device API routes. It returns false (without
// writing anything) when sub is not a cloud route so routeAPI can fall through
// to its 404 handling. The root routeAPI wiring calls this for
// "cloud-devices" and "cloud-devices/delete".
func (a *App) routeCloud(w http.ResponseWriter, r *http.Request, sub string) bool {
	sub = strings.Trim(sub, "/")
	switch sub {
	case "cloud-devices":
		if !a.allow(w, r, http.MethodGet) {
			return true
		}
		a.handleCloudList(w, r)
		return true
	case "cloud-devices/delete":
		if !a.allow(w, r, http.MethodPost) {
			return true
		}
		if !a.checkWrite(w, r) {
			return true
		}
		a.handleCloudDelete(w, r)
		return true
	default:
		return false
	}
}

func (a *App) handleCloudList(w http.ResponseWriter, r *http.Request) {
	list, err := a.cloud.List(r.Context())
	if err != nil {
		a.writeCloudError(w, err)
		return
	}
	a.writeJSON(w, http.StatusOK, list)
}

func (a *App) handleCloudDelete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID        string `json:"id"`
		Version   string `json:"version"`
		Confirmed bool   `json:"confirmed"`
	}
	if st, code, msg := decodeJSON(r, &req); st != 0 {
		a.writeError(w, st, code, msg)
		return
	}
	list, err := a.cloud.Delete(r.Context(), req.ID, req.Version, req.Confirmed)
	if err != nil {
		a.writeCloudError(w, err)
		return
	}
	a.writeJSON(w, http.StatusOK, list)
}

// writeCloudError renders a cloud failure using the backend's standard error
// envelope: {"error":{"code","message"},"code","message"}.
func (a *App) writeCloudError(w http.ResponseWriter, err error) {
	var ce *CloudError
	if !errors.As(err, &ce) || ce == nil {
		ce = &CloudError{Code: "cloud_failed", Message: cloudDefaultFailureMessage, HTTPStatus: http.StatusBadGateway}
	}
	status := cloudHTTPStatus(ce)
	code := strings.TrimSpace(ce.Code)
	if code == "" {
		code = "cloud_failed"
	}
	msg := cloudSafeMessage(ce.Message)
	if msg == "" {
		msg = cloudDefaultFailureMessage
	}
	a.writeError(w, status, code, msg)
}
