package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	bridgeScriptName = "ui_bridge.py"
	maxStderrTail    = 80
)

// SessionConfig captures everything needed to locate and launch ui_bridge.py.
type SessionConfig struct {
	Python         string // explicit --python value (may be a bare command name)
	ProtocolDir    string // explicit --protocol-dir value
	DataDir        string // protocol state root passed as --root
	PydepsDirs     []string
	PublicRootFile string
	ExtraArgs      []string
	ExeDir         string // optional override (tests); default = directory of executable
	Cwd            string // optional override (tests); default = process cwd
}

// ProtocolInfo is safe runtime information about the Python bridge. It never
// contains secrets or argument values beyond what the operator configured.
type ProtocolInfo struct {
	Available    bool     `json:"available"`
	Python       string   `json:"python,omitempty"`
	PythonSource string   `json:"pythonSource,omitempty"`
	Embedded     bool     `json:"embeddedPython,omitempty"`
	ProtocolDir  string   `json:"protocolDir,omitempty"`
	Script       string   `json:"script,omitempty"`
	DataDir      string   `json:"dataDir"`
	Pydeps       []string `json:"pydeps,omitempty"`
	PublicRoot   string   `json:"publicRoot,omitempty"` // file path, or "environment"
	ExtraArgs    []string `json:"extraArgs,omitempty"`
	Missing      string   `json:"missing,omitempty"`
	Warnings     []string `json:"warnings,omitempty"`
}

func (p ProtocolInfo) unavailableMessage() string {
	var parts []string
	if p.Python == "" {
		parts = append(parts, "未找到可用的 Python 3 运行时（可用 --python 指定，或打包 <exe目录>\\runtime\\python.exe）")
	}
	if p.Script == "" {
		parts = append(parts, "未找到协议脚本 ui_bridge.py（可用 --protocol-dir 指定）")
	}
	if len(parts) == 0 {
		return "协议运行时不可用"
	}
	return "协议运行时不可用：" + strings.Join(parts, "；")
}

// SessionView is the JSON payload of GET /api/v1/session and SSE events.
type SessionView struct {
	SessionState
	Protocol ProtocolInfo `json:"protocol"`
}

// StartError distinguishes API-relevant start failures by code.
type StartError struct {
	Code    string
	Message string
	Err     error
}

func (e *StartError) Error() string { return e.Message }
func (e *StartError) Unwrap() error { return e.Err }

// SessionManager owns the lifecycle of the single ui_bridge.py child process
// and the reduced session state. Readers/wait goroutines update state under mu;
// start/stop/logout are serialized by opMu.
type SessionManager struct {
	opMu sync.Mutex

	mu       sync.Mutex
	cfg      SessionConfig
	log      *AppLog
	st       SessionState
	info     ProtocolInfo
	cmd      *exec.Cmd
	stdin    *os.File
	gen      uint64
	waitDone chan struct{}
	subs     map[chan struct{}]struct{}
}

func NewSessionManager(cfg SessionConfig, log *AppLog) *SessionManager {
	if cfg.ExeDir == "" {
		if exe, err := os.Executable(); err == nil {
			cfg.ExeDir = filepath.Dir(exe)
		}
	}
	if cfg.Cwd == "" {
		if cwd, err := os.Getwd(); err == nil {
			cfg.Cwd = cwd
		}
	}
	m := &SessionManager{cfg: cfg, log: log, st: newSessionState(), subs: map[chan struct{}]struct{}{}}
	m.info = discoverProtocol(cfg)
	return m
}

func (m *SessionManager) logf(format string, args ...any) {
	if m != nil && m.log != nil {
		m.log.Infof(format, args...)
	}
}

func (m *SessionManager) warnf(format string, args ...any) {
	if m != nil && m.log != nil {
		m.log.Warnf(format, args...)
	}
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// resolvePython resolves an explicit --python value: a path (absolute or with a
// separator) or a bare command name looked up on PATH.
func resolvePython(value string) (string, bool) {
	v := strings.TrimSpace(value)
	if v == "" {
		return "", false
	}
	if filepath.IsAbs(v) || strings.ContainsAny(v, `/\`) {
		abs, err := filepath.Abs(v)
		if err != nil {
			return "", false
		}
		if fileExists(abs) {
			return filepath.Clean(abs), true
		}
		return "", false
	}
	if p, err := exec.LookPath(v); err == nil {
		if abs, aerr := filepath.Abs(p); aerr == nil {
			return filepath.Clean(abs), true
		}
		return p, true
	}
	return "", false
}

// findPython applies the discovery order:
//  1. explicit --python / PENGPAI_PYTHON
//  2. bundled <exe>\runtime\python.exe (preferred; also <exe>\python.exe etc.)
//  3. PATH "python", then "python3"
func findPython(cfg SessionConfig) (path, source string) {
	if strings.TrimSpace(cfg.Python) != "" {
		if p, ok := resolvePython(cfg.Python); ok {
			return p, "configured"
		}
		return "", "configured"
	}
	exeDir := cfg.ExeDir
	cwd := cfg.Cwd
	candidates := []string{
		filepath.Join(exeDir, "runtime", "python.exe"),
		filepath.Join(exeDir, "python.exe"),
		filepath.Join(exeDir, "python", "python.exe"),
		filepath.Join(exeDir, "..", "runtime", "python.exe"),
		filepath.Join(exeDir, "..", "python.exe"),
		filepath.Join(exeDir, "..", "python", "python.exe"),
		filepath.Join(cwd, "runtime", "python.exe"),
	}
	for _, c := range candidates {
		if fileExists(c) {
			return filepath.Clean(c), "bundled"
		}
	}
	for _, name := range []string{"python", "python3"} {
		if p, err := exec.LookPath(name); err == nil {
			if abs, aerr := filepath.Abs(p); aerr == nil {
				return filepath.Clean(abs), "PATH"
			}
			return p, "PATH"
		}
	}
	return "", ""
}

func hasPthFile(pythonPath string) bool {
	dir := filepath.Dir(pythonPath)
	matches, _ := filepath.Glob(filepath.Join(dir, "python*._pth"))
	return len(matches) > 0
}

func findProtocolDir(cfg SessionConfig) string {
	if strings.TrimSpace(cfg.ProtocolDir) != "" {
		return filepath.Clean(cfg.ProtocolDir)
	}
	exeDir, cwd := cfg.ExeDir, cfg.Cwd
	candidates := []string{
		filepath.Join(exeDir, "protocol"),
		filepath.Join(exeDir, "..", "protocol"),
		filepath.Join(exeDir, "resources", "protocol"),
		filepath.Join(exeDir, "..", "native-win", "protocol"),
		filepath.Join(exeDir, "..", "..", "native-win", "protocol"),
		filepath.Join(cwd, "protocol"),
		filepath.Join(cwd, "native-win", "protocol"),
	}
	for _, c := range candidates {
		if fileExists(filepath.Join(c, bridgeScriptName)) {
			return filepath.Clean(c)
		}
	}
	return ""
}

func dedupeExistingDirs(paths []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			continue
		}
		abs = filepath.Clean(abs)
		key := strings.ToLower(abs)
		if seen[key] || !dirExists(abs) {
			continue
		}
		seen[key] = true
		out = append(out, abs)
	}
	return out
}

func findPydeps(cfg SessionConfig) []string {
	exeDir, cwd := cfg.ExeDir, cfg.Cwd
	cands := append([]string{}, cfg.PydepsDirs...)
	cands = append(cands,
		filepath.Join(exeDir, "pydeps"),
		filepath.Join(exeDir, "..", "pydeps"),
		filepath.Join(exeDir, "runtime", "pydeps"),
		filepath.Join(exeDir, "..", "runtime", "pydeps"),
		filepath.Join(exeDir, "Lib", "site-packages"),
		filepath.Join(exeDir, "site-packages"),
		filepath.Join(exeDir, "runtime", "Lib", "site-packages"),
		filepath.Join(exeDir, "..", "Lib", "site-packages"),
		filepath.Join(cwd, "work", "pydeps"),
		filepath.Join(cwd, "pydeps"),
		filepath.Join(exeDir, "..", "..", "work", "pydeps"),
		filepath.Join(cfg.DataDir, "pydeps"),
	)
	return dedupeExistingDirs(cands)
}

func findPublicRoot(cfg SessionConfig, protocolDir string) (location string, warnings []string) {
	if strings.TrimSpace(cfg.PublicRootFile) != "" {
		if fileExists(cfg.PublicRootFile) {
			return cfg.PublicRootFile, nil
		}
		warnings = append(warnings, "--public-root 指向的文件不存在: "+cfg.PublicRootFile)
		return cfg.PublicRootFile, warnings
	}
	// Inherited PENGPAI_PUBLIC_ROOT wins when no explicit file was given.
	if strings.TrimSpace(os.Getenv("PENGPAI_PUBLIC_ROOT")) != "" {
		return "environment", nil
	}
	cands := []string{}
	if protocolDir != "" {
		cands = append(cands,
			filepath.Join(protocolDir, "public-root.json"),
			filepath.Join(protocolDir, "..", "public-root.json"),
		)
	}
	cands = append(cands,
		filepath.Join(cfg.ExeDir, "public-root.json"),
		filepath.Join(cfg.ExeDir, "..", "public-root.json"),
		filepath.Join(cfg.DataDir, "public-root.json"),
	)
	for _, c := range cands {
		if fileExists(c) {
			return filepath.Clean(c), nil
		}
	}
	warnings = append(warnings, "未找到 public-root.json；PENGPAI_PUBLIC_ROOT 未注入（协议可能报 missing_trusted_root）")
	return "", warnings
}

// discoverProtocol performs read-only discovery. It is called at startup, on
// every Start and by /capabilities and /health, so the app works even if the
// Python runtime is added after the backend was started.
func discoverProtocol(cfg SessionConfig) ProtocolInfo {
	info := ProtocolInfo{
		DataDir:   cfg.DataDir,
		ExtraArgs: append([]string(nil), cfg.ExtraArgs...),
		Pydeps:    []string{},
		Warnings:  []string{},
	}
	py, source := findPython(cfg)
	info.Python = py
	info.PythonSource = source
	if py != "" {
		info.Embedded = hasPthFile(py)
	}
	if cfg.Python != "" && py == "" {
		info.Warnings = append(info.Warnings, "指定的 Python 不存在或不在 PATH 中: "+cfg.Python)
	}
	pdir := findProtocolDir(cfg)
	info.ProtocolDir = pdir
	if pdir != "" {
		script := filepath.Join(pdir, bridgeScriptName)
		if fileExists(script) {
			info.Script = script
		}
	}
	info.Pydeps = findPydeps(cfg)
	loc, pWarn := findPublicRoot(cfg, pdir)
	info.PublicRoot = loc
	info.Warnings = append(info.Warnings, pWarn...)
	switch {
	case info.Python == "" && info.Script == "":
		info.Missing = "python+protocol"
	case info.Python == "":
		info.Missing = "python"
	case info.Script == "":
		info.Missing = "protocol"
	}
	info.Available = info.Python != "" && info.Script != ""
	return info
}

// buildBridgeArgs builds the interpreter + script command line. Embedded and
// system Pythons are both launched the same way: no -I/-IS isolation, the
// bundled runtime's ._pth already includes ..\protocol and its site-packages.
func buildBridgeArgs(info ProtocolInfo, resumeOnly, logout bool) []string {
	args := []string{"-B", "-u", "-X", "utf8", info.Script, "--root", info.DataDir}
	if resumeOnly {
		args = append(args, "--resume-only")
	}
	if logout {
		args = append(args, "--logout")
	}
	args = append(args, info.ExtraArgs...)
	return args
}

func mergeEnv(base []string, overrides map[string]string) []string {
	out := make([]string, 0, len(base)+len(overrides))
	seen := map[string]bool{}
	for _, kv := range base {
		i := strings.IndexByte(kv, '=')
		if i <= 0 {
			continue
		}
		key := kv[:i]
		upper := strings.ToUpper(key)
		if _, ok := overrides[upper]; ok {
			continue
		}
		if seen[upper] {
			continue
		}
		seen[upper] = true
		out = append(out, kv)
	}
	keys := make([]string, 0, len(overrides))
	for k := range overrides {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out = append(out, k+"="+overrides[k])
	}
	return out
}

// buildProtocolEnv returns the child environment. It injects:
//   - GUICANG_FPK_INSTALLATION=1, PYTHONUTF8=1, PYTHONIOENCODING=utf-8, PYTHONUNBUFFERED=1
//   - PYTHONPATH = protocol dir + discovered pydeps + inherited PYTHONPATH
//   - PENGPAI_PUBLIC_ROOT = contents of public-root.json (unless inherited env is used)
func buildProtocolEnv(info ProtocolInfo) (env []string, warnings []string) {
	overrides := map[string]string{
		"GUICANG_FPK_INSTALLATION": "1",
		"PYTHONUTF8":               "1",
		"PYTHONIOENCODING":         "utf-8",
		"PYTHONUNBUFFERED":         "1",
	}
	paths := []string{}
	if info.ProtocolDir != "" {
		paths = append(paths, info.ProtocolDir)
	}
	paths = append(paths, info.Pydeps...)
	if inherited := os.Getenv("PYTHONPATH"); inherited != "" {
		paths = append(paths, strings.Split(inherited, string(os.PathListSeparator))...)
	}
	seen := map[string]bool{}
	unique := make([]string, 0, len(paths))
	for _, p := range paths {
		if p == "" || seen[strings.ToLower(p)] {
			continue
		}
		seen[strings.ToLower(p)] = true
		unique = append(unique, p)
	}
	overrides["PYTHONPATH"] = strings.Join(unique, string(os.PathListSeparator))

	switch {
	case info.PublicRoot == "" || info.PublicRoot == "environment":
		// Inherited PENGPAI_PUBLIC_ROOT (if any) passes through mergeEnv.
	case info.PublicRoot != "":
		data, err := os.ReadFile(info.PublicRoot)
		if err != nil {
			warnings = append(warnings, "无法读取 public-root.json: "+err.Error())
			break
		}
		trimmed := strings.TrimSpace(string(data))
		if trimmed == "" {
			warnings = append(warnings, "public-root.json 为空")
			break
		}
		if !json.Valid([]byte(trimmed)) {
			warnings = append(warnings, "public-root.json 不是有效 JSON")
			break
		}
		overrides["PENGPAI_PUBLIC_ROOT"] = trimmed
	}
	return mergeEnv(os.Environ(), overrides), warnings
}

// RefreshProtocol re-runs discovery and caches the result. Handy if the
// operator installs the runtime while the backend is already running.
func (m *SessionManager) RefreshProtocol() ProtocolInfo {
	info := discoverProtocol(m.cfg)
	m.mu.Lock()
	m.info = info
	m.mu.Unlock()
	return info
}

// ProtocolInfo returns freshly discovered runtime information.
func (m *SessionManager) ProtocolInfo() ProtocolInfo {
	info := discoverProtocol(m.cfg)
	m.mu.Lock()
	m.info = info
	m.mu.Unlock()
	return info
}

// Snapshot returns a race-free copy of the session state plus protocol info.
func (m *SessionManager) Snapshot() SessionView {
	m.mu.Lock()
	defer m.mu.Unlock()
	return SessionView{SessionState: cloneState(m.st), Protocol: m.info}
}

func (m *SessionManager) notifyLocked() {
	for ch := range m.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// Subscribe registers an SSE listener. The buffered(1) channel coalesces
// rapid updates; callers should always send a fresh Snapshot after waking.
func (m *SessionManager) Subscribe() (SessionView, chan struct{}, func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ch := make(chan struct{}, 1)
	if m.subs == nil {
		m.subs = map[chan struct{}]struct{}{}
	}
	m.subs[ch] = struct{}{}
	snap := SessionView{SessionState: cloneState(m.st), Protocol: m.info}
	cancel := func() {
		m.mu.Lock()
		delete(m.subs, ch)
		m.mu.Unlock()
	}
	return snap, ch, cancel
}

// Start launches ui_bridge.py in login or resume-only mode. It never blocks on
// the child and never requires stdin to be closed: the bridge's first stdin
// line is "{}" and the pipe stays open for stop/shutdown actions.
func (m *SessionManager) Start(resumeOnly bool) error {
	m.opMu.Lock()
	defer m.opMu.Unlock()

	m.mu.Lock()
	if m.st.Running || m.cmd != nil {
		m.mu.Unlock()
		return &StartError{Code: "session_running", Message: "小米会话已在运行，请先停止当前会话"}
	}
	info := discoverProtocol(m.cfg)
	env, envWarnings := buildProtocolEnv(info)
	info.Warnings = append(info.Warnings, envWarnings...)
	m.info = info
	if !info.Available {
		msg := info.unavailableMessage()
		m.mu.Unlock()
		return &StartError{Code: "protocol_unavailable", Message: msg}
	}
	if err := os.MkdirAll(info.DataDir, 0o755); err != nil {
		m.mu.Unlock()
		return &StartError{Code: "spawn_failed", Message: "无法创建协议数据目录：" + err.Error(), Err: err}
	}
	for _, w := range info.Warnings {
		m.logf("protocol warning: %s", w)
	}
	mode := "login"
	if resumeOnly {
		mode = "resume"
	}
	cmd := exec.Command(info.Python, buildBridgeArgs(info, resumeOnly, false)...)
	cmd.Dir = info.DataDir
	cmd.Env = env
	configureCommand(cmd)

	// Use our own pipes so the parent controls exactly when writers close and
	// can drain every final event before applying the exit state.
	inR, inW, err := os.Pipe()
	if err != nil {
		m.mu.Unlock()
		return &StartError{Code: "spawn_failed", Message: "创建 stdin 管道失败：" + err.Error(), Err: err}
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		m.mu.Unlock()
		return &StartError{Code: "spawn_failed", Message: "创建 stdout 管道失败：" + err.Error(), Err: err}
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		outR.Close()
		outW.Close()
		m.mu.Unlock()
		return &StartError{Code: "spawn_failed", Message: "创建 stderr 管道失败：" + err.Error(), Err: err}
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = inR, outW, errW
	now := time.Now()
	beginRun(&m.st, now, mode)
	if err := cmd.Start(); err != nil {
		inR.Close()
		inW.Close()
		outR.Close()
		outW.Close()
		errR.Close()
		errW.Close()
		m.st.Running = false
		m.st.State = StateError
		m.st.Error = &ErrorState{Code: "spawn_failed", Message: "无法启动协议进程：" + err.Error(), At: ts(now)}
		m.st.UpdatedAt = ts(now)
		m.notifyLocked()
		m.mu.Unlock()
		m.warnf("protocol: spawn failed: %v", err)
		return &StartError{Code: "spawn_failed", Message: m.st.Error.Message, Err: err}
	}
	inR.Close()
	outW.Close()
	errW.Close()

	m.cmd = cmd
	m.stdin = inW
	m.st.PID = cmd.Process.Pid
	m.gen++
	gen := m.gen
	wd := make(chan struct{})
	m.waitDone = wd
	outDone := make(chan struct{})
	errDone := make(chan struct{})
	go m.readStdout(gen, outR, outDone)
	go m.readStderr(gen, errR, errDone)
	go m.waitProcess(gen, cmd, inW, outDone, errDone, wd)

	// Original contract: the first stdin line must be exactly "{}" and the pipe
	// must stay open for {"action":"stop"} / {"action":"shutdown"}.
	if _, werr := io.WriteString(inW, "{}\n"); werr != nil {
		m.logf("protocol: stdin handshake write failed: %v", werr)
	}
	m.notifyLocked()
	pid := m.st.PID
	m.mu.Unlock()
	m.logf("protocol: started pid=%d mode=%s python=%s protocolDir=%s root=%s", pid, mode, info.Python, info.ProtocolDir, info.DataDir)
	return nil
}

func (m *SessionManager) readStdout(gen uint64, r *os.File, done chan<- struct{}) {
	defer close(done)
	defer r.Close()
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var ev map[string]any
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			m.noteProtocolLine(gen, "stdout", line)
			continue
		}
		name, _ := ev["event"].(string)
		if name == "" {
			m.noteProtocolLine(gen, "stdout", line)
			continue
		}
		delete(ev, "event")
		m.applyProtocolEvent(gen, name, ev)
	}
	if err := sc.Err(); err != nil {
		m.noteProtocolLine(gen, "stdout", "read error or oversized line: "+err.Error())
	}
}

func (m *SessionManager) readStderr(gen uint64, r *os.File, done chan<- struct{}) {
	defer close(done)
	defer r.Close()
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		m.addStderrLine(gen, sc.Text())
	}
	if err := sc.Err(); err != nil {
		m.addStderrLine(gen, "stderr read error or oversized line: "+err.Error())
	}
}

var quietEvents = map[string]bool{"status": true, "discovery_status": true, "network": true, "connection_diagnostics": true, "account_candidate": true, "storage_scope": true}

func (m *SessionManager) applyProtocolEvent(gen uint64, name string, data map[string]any) {
	now := time.Now()
	m.mu.Lock()
	if gen != m.gen {
		m.mu.Unlock()
		return
	}
	applyEvent(&m.st, name, data, now)
	state := m.st.State
	m.notifyLocked()
	m.mu.Unlock()
	if !quietEvents[name] {
		m.logf("protocol event=%s state=%s", name, state)
	}
}

func trimTail(lines []string, max int) []string {
	if len(lines) <= max {
		return lines
	}
	return append([]string(nil), lines[len(lines)-max:]...)
}

func (m *SessionManager) addStderrLine(gen uint64, raw string) {
	line := trimStderrLine(raw)
	if line == "" {
		return
	}
	m.mu.Lock()
	if gen != m.gen {
		m.mu.Unlock()
		return
	}
	m.st.StderrTail = append(m.st.StderrTail, line)
	m.st.StderrTail = trimTail(m.st.StderrTail, maxStderrTail)
	m.st.UpdatedAt = ts(time.Now())
	m.notifyLocked()
	m.mu.Unlock()
	m.logf("bridge stderr: %s", truncateRunes(line, 300))
}

func (m *SessionManager) noteProtocolLine(gen uint64, stream, raw string) {
	line := trimStderrLine("[" + stream + "] " + raw)
	if line == "" {
		return
	}
	m.mu.Lock()
	if gen != m.gen {
		m.mu.Unlock()
		return
	}
	m.st.StderrTail = append(m.st.StderrTail, line)
	m.st.StderrTail = trimTail(m.st.StderrTail, maxStderrTail)
	m.st.UpdatedAt = ts(time.Now())
	m.notifyLocked()
	m.mu.Unlock()
	m.logf("protocol %s: %s", stream, truncateRunes(line, 260))
}

func (m *SessionManager) waitProcess(gen uint64, cmd *exec.Cmd, stdin *os.File, outDone, errDone <-chan struct{}, done chan struct{}) {
	err := cmd.Wait()
	// Give the stdout/stderr readers a brief window to drain final events
	// before the exit state is applied (readers are not guaranteed to win the race).
	drain := time.NewTimer(800 * time.Millisecond)
	o, e := outDone, errDone
	for o != nil || e != nil {
		select {
		case <-o:
			o = nil
		case <-e:
			e = nil
		case <-drain.C:
			o, e = nil, nil
		}
	}
	drain.Stop()
	if stdin != nil {
		_ = stdin.Close()
	}
	code := 0
	if cmd.ProcessState != nil {
		code = cmd.ProcessState.ExitCode()
	}
	if err != nil && code == 0 {
		code = -1
	}
	now := time.Now()
	m.mu.Lock()
	if gen != m.gen {
		m.mu.Unlock()
		return
	}
	applyExit(&m.st, code, now)
	m.stdin = nil
	m.cmd = nil
	m.notifyLocked()
	state := m.st.State
	reason := m.st.StopReason
	if done != nil {
		close(done)
	}
	m.mu.Unlock()
	m.logf("protocol: process exited code=%d state=%s stopReason=%q", code, state, reason)
}

// Stop asks the bridge to shut down without unbinding the account ("shutdown"),
// waits up to timeout for a graceful exit, then kills the process tree.
func (m *SessionManager) Stop(logout bool, timeout time.Duration) SessionState {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	return m.stop(logout, timeout)
}

func (m *SessionManager) stop(logout bool, timeout time.Duration) SessionState {
	m.mu.Lock()
	if !m.st.Running || m.cmd == nil {
		m.mu.Unlock()
		return m.Snapshot().SessionState
	}
	markStopping(&m.st, time.Now(), logout)
	action := "shutdown"
	if logout {
		action = "stop"
	}
	if m.stdin != nil {
		if _, err := io.WriteString(m.stdin, `{"action":"`+action+`"}`+"\n"); err != nil {
			m.logf("protocol: failed to send %s action: %v", action, err)
		}
	}
	wd := m.waitDone
	cmd := m.cmd
	pid := m.st.PID
	m.notifyLocked()
	m.mu.Unlock()

	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	if wd != nil {
		timer := time.NewTimer(timeout)
		select {
		case <-wd:
			timer.Stop()
		case <-timer.C:
			m.logf("protocol: pid=%d did not exit within %s; terminating process tree", pid, timeout)
			terminateProcessTree(cmd, pid)
			select {
			case <-wd:
			case <-time.After(3 * time.Second):
				m.logf("protocol: pid=%d still not reaped after kill", pid)
			}
		}
	}
	return m.Snapshot().SessionState
}

// Logout stops a running bridge with the "stop" action (logout + unbind), or
// runs a one-shot `ui_bridge.py --logout` when no session is running.
func (m *SessionManager) Logout(timeout time.Duration) (SessionState, error) {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	m.mu.Lock()
	running := m.st.Running && m.cmd != nil
	m.mu.Unlock()
	if running {
		snap := m.stop(true, timeout)
		var err error
		if snap.State == StateError && snap.Error != nil {
			err = &StartError{Code: snap.Error.Code, Message: snap.Error.Message}
		}
		return snap, err
	}
	return m.logoutOneShot(timeout)
}

type limitedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.buf.Len() < b.limit {
		rem := b.limit - b.buf.Len()
		if len(p) > rem {
			_, _ = b.buf.Write(p[:rem])
			b.truncated = true
		} else {
			_, _ = b.buf.Write(p)
		}
	} else {
		b.truncated = true
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string { return b.buf.String() }

type parsedBridgeEvent struct {
	name string
	data map[string]any
}

func parseBridgeEvents(s string) []parsedBridgeEvent {
	var out []parsedBridgeEvent
	for _, line := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var ev map[string]any
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue
		}
		name, _ := ev["event"].(string)
		if name == "" {
			continue
		}
		delete(ev, "event")
		out = append(out, parsedBridgeEvent{name: name, data: ev})
	}
	return out
}

// logoutOneShot runs `ui_bridge.py --logout` for the not-running case. It reads
// one "{}" line from stdin (kept open until exit) and inspects emitted events
// and the exit code for success.
func (m *SessionManager) logoutOneShot(timeout time.Duration) (SessionState, error) {
	m.mu.Lock()
	info := discoverProtocol(m.cfg)
	m.info = info
	if !info.Available {
		m.mu.Unlock()
		return m.Snapshot().SessionState, &StartError{Code: "protocol_unavailable", Message: info.unavailableMessage()}
	}
	if err := os.MkdirAll(info.DataDir, 0o755); err != nil {
		m.mu.Unlock()
		return m.Snapshot().SessionState, &StartError{Code: "spawn_failed", Message: "无法创建协议数据目录：" + err.Error(), Err: err}
	}
	env, envWarnings := buildProtocolEnv(info)
	info.Warnings = append(info.Warnings, envWarnings...)
	cmd := exec.Command(info.Python, buildBridgeArgs(info, false, true)...)
	cmd.Dir = info.DataDir
	cmd.Env = env
	configureCommand(cmd)
	inR, inW, perr := os.Pipe()
	if perr != nil {
		m.mu.Unlock()
		return m.Snapshot().SessionState, &StartError{Code: "spawn_failed", Message: "创建 stdin 管道失败：" + perr.Error(), Err: perr}
	}
	outBuf := &limitedBuffer{limit: 2 << 20}
	errBuf := &limitedBuffer{limit: 256 << 10}
	cmd.Stdin = inR
	cmd.Stdout = outBuf
	cmd.Stderr = errBuf
	m.mu.Unlock()

	if timeout <= 0 {
		timeout = 8 * time.Second
	}
	startErr := cmd.Start()
	_ = inR.Close()
	if startErr != nil {
		_ = inW.Close()
		now := time.Now()
		m.mu.Lock()
		m.st.State = StateError
		m.st.Error = &ErrorState{Code: "spawn_failed", Message: "无法启动退出登录进程：" + startErr.Error(), At: ts(now)}
		m.st.UpdatedAt = ts(now)
		m.notifyLocked()
		m.mu.Unlock()
		return m.Snapshot().SessionState, &StartError{Code: "spawn_failed", Message: "无法启动退出登录进程：" + startErr.Error(), Err: startErr}
	}
	_, _ = io.WriteString(inW, "{}\n") // keep stdin open until the process exits
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	var waitErr error
	timedOut := false
	select {
	case waitErr = <-waitCh:
	case <-time.After(timeout):
		timedOut = true
		terminateProcessTree(cmd, cmd.Process.Pid)
		select {
		case waitErr = <-waitCh:
		case <-time.After(3 * time.Second):
		}
	}
	_ = inW.Close()
	code := 0
	if cmd.ProcessState != nil {
		code = cmd.ProcessState.ExitCode()
	}
	if waitErr != nil && code == 0 {
		code = -1
	}
	events := parseBridgeEvents(outBuf.String())
	bridgeErr, sawUnbound, sawClosed := "", false, false
	for _, ev := range events {
		switch ev.name {
		case "error":
			if bridgeErr == "" {
				bridgeErr, _ = ev.data["code"].(string)
			}
		case "unbound":
			sawUnbound = true
		case "closed":
			sawClosed = true
		}
	}
	var stderrLines []string
	for _, raw := range strings.Split(strings.ReplaceAll(errBuf.String(), "\r\n", "\n"), "\n") {
		if s := trimStderrLine(raw); s != "" {
			stderrLines = append(stderrLines, s)
		}
	}
	now := time.Now()
	m.mu.Lock()
	m.st.StderrTail = trimTail(append(m.st.StderrTail, stderrLines...), maxStderrTail)
	var failErr error
	switch {
	case timedOut:
		m.st.State = StateError
		m.st.Error = &ErrorState{Code: "logout_timeout", Message: "退出登录超时，已终止协议进程", At: ts(now)}
		m.st.Running = false
	case bridgeErr != "":
		m.st.State = StateError
		m.st.Error = &ErrorState{Code: "logout_failed", Message: "退出登录失败：" + bridgeErr, At: ts(now)}
		m.st.Running = false
	case code != 0:
		m.st.State = StateError
		m.st.Error = &ErrorState{Code: "logout_failed", Message: fmt.Sprintf("退出登录进程退出码 %d", code), At: ts(now)}
		m.st.Running = false
	default:
		markLoggedOut(&m.st, now)
	}
	m.st.UpdatedAt = ts(now)
	m.notifyLocked()
	if m.st.State == StateError && m.st.Error != nil {
		failErr = &StartError{Code: m.st.Error.Code, Message: m.st.Error.Message}
	}
	snap := cloneState(m.st)
	m.mu.Unlock()
	m.logf("protocol: one-shot logout finished code=%d timedOut=%v error=%q", code, timedOut, bridgeErr)
	_ = sawUnbound
	_ = sawClosed
	return snap, failErr
}

// Shutdown is called during process shutdown: stop the child gracefully and
// force-kill the tree if it does not exit in time.
func (m *SessionManager) Shutdown(timeout time.Duration) {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	m.mu.Lock()
	running := m.st.Running && m.cmd != nil
	m.mu.Unlock()
	if running {
		_ = m.stop(false, timeout)
	}
}

var _ = errors.Is
