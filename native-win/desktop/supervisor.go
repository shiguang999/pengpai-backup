//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	defaultReadyTimeout    = 15 * time.Second
	defaultQuitTimeout     = 10 * time.Second
	defaultRestartTimeout  = 10 * time.Second
	defaultPollInterval    = 300 * time.Millisecond
	defaultRuntimeRefresh  = 1 * time.Second
	defaultStableAfter     = 60 * time.Second
	killConfirmTimeout     = 3 * time.Second
	maxConsecutiveRestarts = 5
	createNoWindow         = 0x08000000
	backendExitRestart     = 75
)

// SupervisorConfig configures the backend supervisor.  Zero values are
// replaced with the documented defaults.
type SupervisorConfig struct {
	DataDir     string
	BackendPath string
	// Emit receives every lifecycle state change.  It is called from the
	// supervisor goroutine and must not block (the app marshals to the UI
	// thread with postUI).
	Emit   func(BackendStatus)
	Logger *log.Logger

	ReadyTimeout   time.Duration
	QuitTimeout    time.Duration
	RestartTimeout time.Duration
	PollInterval   time.Duration
	RuntimeRefresh time.Duration
	StableAfter    time.Duration
}

// backendProcess is one spawned pengpai-win.exe child.
type backendProcess struct {
	cmd  *exec.Cmd
	pid  int
	wait chan error
	out  *os.File
}

// backendArgs returns the fixed command line the shell passes to the backend.
// The data directory is always passed explicitly so the runtime/signal files
// live exactly where the shell looks for them.
func backendArgs(dataDir string) []string {
	return []string{"--desktop", "--listen", "127.0.0.1:0", "--no-browser", "--data-dir", dataDir}
}

// startBackendProcess starts the adjacent backend without a console window.
// The child's stdout/stderr are captured to <dataDir>/desktop-backend.out.log
// for diagnostics.  The caller owns job-object assignment.
func startBackendProcess(backend, dataDir string) (*backendProcess, error) {
	outPath := filepath.Join(dataDir, "desktop-backend.out.log")
	out, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, fmt.Errorf("打开后台日志失败: %w", err)
	}
	cmd := exec.Command(backend, backendArgs(dataDir)...)
	cmd.Dir = filepath.Dir(backend)
	cmd.Stdout = out
	cmd.Stderr = out
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	if err := cmd.Start(); err != nil {
		_ = out.Close()
		return nil, fmt.Errorf("启动后台服务失败: %w", err)
	}
	p := &backendProcess{cmd: cmd, pid: cmd.Process.Pid, wait: make(chan error, 1), out: out}
	go func() {
		err := cmd.Wait()
		_ = out.Close()
		p.wait <- err
	}()
	return p, nil
}

func exitCodeOf(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

// killTree force-terminates a process tree with taskkill.exe, exactly as the
// contract requires for a backend that ignores the graceful signal.
func killTree(pid int) error {
	if pid <= 0 {
		return nil
	}
	exe := filepath.Join(os.Getenv("SystemRoot"), "System32", "taskkill.exe")
	if _, err := os.Stat(exe); err != nil {
		exe = "taskkill.exe"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "/PID", strconv.Itoa(pid), "/T", "/F")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("taskkill /PID %d: %v: %s", pid, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// ---------------------------------------------------------------------------
// Job object: if the shell dies for any reason (including Task Manager), the
// kernel closes the job handle and terminates the backend and its helpers.

func createKillOnCloseJob() windows.Handle {
	h, _, _ := procCreateJobObjectW.Call(0, 0)
	if h == 0 {
		return 0
	}
	var info jobObjectExtendedLimitInformation
	info.BasicLimitInformation.LimitFlags = jobObjectLimitKillOnJobClose
	r, _, _ := procSetInformationJobObject.Call(h, jobObjectExtendedLimitInformationClass, uintptr(unsafe.Pointer(&info)), unsafe.Sizeof(info))
	if r == 0 {
		procCloseHandle.Call(h)
		return 0
	}
	return windows.Handle(h)
}

func assignProcessToJob(job windows.Handle, pid int) error {
	if job == 0 {
		return errors.New("no job object")
	}
	const access = 0x0100 | 0x0001 | 0x1000 // SET_QUOTA | TERMINATE | QUERY_LIMITED_INFORMATION
	ph, err := windows.OpenProcess(access, false, uint32(pid))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(ph)
	r, _, e := procAssignProcessToJobObject.Call(uintptr(job), uintptr(ph))
	if r == 0 {
		return e
	}
	return nil
}

func closeJob(job windows.Handle) {
	if job != 0 {
		procCloseHandle.Call(uintptr(job))
	}
}

// ---------------------------------------------------------------------------
// Supervisor state machine.

const (
	cmdRestart = iota
	cmdQuit
)

type supCommand struct {
	kind  int
	reply chan error
}

// Supervisor owns the single backend child and drives restart/quit flows.
type Supervisor struct {
	cfg  SupervisorConfig
	cmds chan supCommand
	done chan struct{}

	job   windows.Handle
	child *backendProcess

	phase               BackendPhase
	pid                 int
	runtime             RuntimeInfo
	hasRuntime          bool
	message             string
	exitCode            int
	lastRuntimeRead     time.Time
	startedAt           time.Time
	readyAt             time.Time
	deadline            time.Time
	killDeadline        time.Time
	afterExit           string // "quit" | "restart" | ""
	autoRetries         int
	consecutiveRestarts int
	failureNote         string
	stopping            bool
	quitReply           chan error
	lastRuntimeErrLog   time.Time
}

func NewSupervisor(cfg SupervisorConfig) *Supervisor {
	if cfg.ReadyTimeout <= 0 {
		cfg.ReadyTimeout = defaultReadyTimeout
	}
	if cfg.QuitTimeout <= 0 {
		cfg.QuitTimeout = defaultQuitTimeout
	}
	if cfg.RestartTimeout <= 0 {
		cfg.RestartTimeout = defaultRestartTimeout
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = defaultPollInterval
	}
	if cfg.RuntimeRefresh <= 0 {
		cfg.RuntimeRefresh = defaultRuntimeRefresh
	}
	if cfg.StableAfter <= 0 {
		cfg.StableAfter = defaultStableAfter
	}
	return &Supervisor{cfg: cfg, cmds: make(chan supCommand, 16), done: make(chan struct{})}
}

func (s *Supervisor) runtimePath() string { return filepath.Join(s.cfg.DataDir, runtimeFileName) }
func (s *Supervisor) quitPath() string    { return filepath.Join(s.cfg.DataDir, quitSignalName) }
func (s *Supervisor) restartPath() string { return filepath.Join(s.cfg.DataDir, restartSignalName) }

func (s *Supervisor) logf(format string, args ...any) {
	if s.cfg.Logger != nil {
		s.cfg.Logger.Printf(format, args...)
		return
	}
	log.Printf(format, args...)
}

func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

// cleanupSignals removes both control-signal files.  It is always called
// before a child is spawned so a stale signal can never cause an immediate
// exit/restart loop.
func (s *Supervisor) cleanupSignals() {
	_ = os.Remove(s.quitPath())
	_ = os.Remove(s.restartPath())
}

func writeSignal(path string) error {
	return os.WriteFile(path, []byte("1\n"), 0o644)
}

func (s *Supervisor) emit() {
	if s.cfg.Emit == nil {
		return
	}
	s.cfg.Emit(BackendStatus{
		Phase:      s.phase,
		PID:        s.pid,
		Runtime:    s.runtime,
		HasRuntime: s.hasRuntime,
		Message:    s.message,
		ExitCode:   s.exitCode,
		At:         time.Now(),
	})
}

// Start launches the supervisor goroutine.  It must be called once.
func (s *Supervisor) Start() { go s.run() }

// Restart asks the supervisor to restart the backend (tray menu action).
// The request never blocks the UI thread.
func (s *Supervisor) Restart() {
	select {
	case s.cmds <- supCommand{kind: cmdRestart}:
	default:
		s.logf("restart command dropped: supervisor queue is full")
	}
}

// Shutdown performs the graceful quit handshake and waits for the supervisor
// to finish.  It may be called from the UI thread; the UI queue is not needed
// for the supervisor to complete.
func (s *Supervisor) Shutdown() error {
	reply := make(chan error, 1)
	select {
	case s.cmds <- supCommand{kind: cmdQuit, reply: reply}:
	case <-s.done:
		return nil
	case <-time.After(2 * time.Second):
		return errors.New("后台服务管理队列繁忙，无法发送退出请求")
	}
	limit := s.cfg.QuitTimeout + killConfirmTimeout + 3*time.Second
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case err := <-reply:
		return err
	case <-s.done:
		select {
		case err := <-reply:
			return err
		default:
			return nil
		}
	case <-timer.C:
		return fmt.Errorf("等待后台服务退出超时（%s）", limit)
	}
}

func (s *Supervisor) run() {
	defer close(s.done)
	s.job = createKillOnCloseJob()
	if s.job != 0 {
		defer closeJob(s.job)
	} else {
		s.logf("warning: could not create job object; backend will not be auto-killed if the shell is force-terminated")
	}
	s.cleanupSignals()
	_ = os.Remove(s.runtimePath())
	s.startChild("正在启动后台服务…")

	ticker := time.NewTicker(s.cfg.PollInterval)
	defer ticker.Stop()
	for {
		var waitCh chan error
		if s.child != nil {
			waitCh = s.child.wait
		}
		select {
		case c := <-s.cmds:
			switch c.kind {
			case cmdQuit:
				if s.handleQuit(c.reply) {
					return
				}
			case cmdRestart:
				s.handleRestartCommand()
			}
		case err := <-waitCh:
			s.handleChildExit(err)
			if s.phase == PhaseStopped {
				return
			}
		case <-ticker.C:
			s.tick()
			if s.phase == PhaseStopped {
				return
			}
		}
	}
}

// startChild spawns a new backend instance.  Any previous child must already
// have exited (enforced by the state machine).
func (s *Supervisor) startChild(msg string) {
	s.cleanupSignals()
	s.runtime = RuntimeInfo{}
	s.hasRuntime = false
	s.exitCode = 0
	s.message = msg
	s.afterExit = ""
	s.deadline = time.Time{}
	s.killDeadline = time.Time{}
	s.failureNote = ""
	s.lastRuntimeRead = time.Time{}
	s.readyAt = time.Time{}
	s.phase = PhaseStarting
	s.pid = 0

	proc, err := startBackendProcess(s.cfg.BackendPath, s.cfg.DataDir)
	if err != nil {
		s.logf("start backend: %v", err)
		s.child = nil
		s.phase = PhaseCrashed
		s.exitCode = -1
		s.message = err.Error()
		s.emit()
		return
	}
	s.child = proc
	s.pid = proc.pid
	s.startedAt = time.Now()
	if s.job != 0 {
		if err := assignProcessToJob(s.job, proc.pid); err != nil {
			s.logf("warning: could not assign backend pid=%d to job object: %v", proc.pid, err)
		}
	}
	s.logf("backend started pid=%d backend=%q args=%q", proc.pid, s.cfg.BackendPath, backendArgs(s.cfg.DataDir))
	s.emit()
}

func (s *Supervisor) markRunning(r RuntimeInfo) {
	s.runtime = r
	s.hasRuntime = true
	s.phase = PhaseRunning
	s.readyAt = time.Now()
	s.lastRuntimeRead = s.readyAt
	s.consecutiveRestarts = 0
	s.message = ""
	s.exitCode = 0
	s.deadline = time.Time{}
	s.logf("backend ready pid=%d port=%d url=%s webEnabled=%v webListening=%v webUrl=%q",
		s.pid, r.Port, r.URL, r.WebEnabled, r.WebListening, r.WebURL)
	s.emit()
}

func (s *Supervisor) refreshRuntime() {
	r, ok := runtimeForPID(s.runtimePath(), s.pid)
	if !ok {
		return
	}
	if !isLoopbackURL(r.URL) {
		if time.Since(s.lastRuntimeErrLog) > 10*time.Second {
			s.lastRuntimeErrLog = time.Now()
			s.logf("ignoring runtime file with non-loopback url %q", r.URL)
		}
		return
	}
	if s.hasRuntime && r.same(s.runtime) {
		return
	}
	s.runtime = r
	s.hasRuntime = true
	s.logf("runtime updated pid=%d webEnabled=%v webListening=%v webUrl=%q", r.PID, r.WebEnabled, r.WebListening, r.WebURL)
	s.emit()
}

// failStartup force-kills a backend that did not become ready (or returned an
// unusable URL); the exit handler then applies the auto-retry policy.
func (s *Supervisor) failStartup(note string) {
	s.failureNote = note
	s.logf("backend startup failure: %s", note)
	if s.child != nil {
		if err := killTree(s.pid); err != nil {
			s.logf("taskkill during startup failure: %v", err)
		}
	}
	s.deadline = time.Time{}
	s.killDeadline = time.Now().Add(killConfirmTimeout)
}

func (s *Supervisor) tick() {
	now := time.Now()

	// A kill was issued and the wait goroutine still has not reported exit.
	if !s.killDeadline.IsZero() {
		if now.Before(s.killDeadline) {
			return
		}
		s.killDeadline = time.Time{}
		s.logf("backend pid=%d did not report exit after taskkill; continuing with cleanup", s.pid)
		proc := s.child
		s.child = nil
		s.finishChildExit(proc, errors.New("exit not observed after taskkill"))
		return
	}

	if s.stopping {
		if s.child != nil && !s.deadline.IsZero() && !now.Before(s.deadline) {
			s.logf("backend pid=%d did not exit after quit signal; killing process tree", s.pid)
			if err := killTree(s.pid); err != nil {
				s.logf("taskkill during quit: %v", err)
			}
			s.deadline = time.Time{}
			s.killDeadline = now.Add(killConfirmTimeout)
		}
		return
	}

	switch s.phase {
	case PhaseStarting:
		if s.child == nil {
			return
		}
		if r, ok := runtimeForPID(s.runtimePath(), s.pid); ok {
			if !isLoopbackURL(r.URL) {
				s.failStartup("后台服务返回的管理地址不是本机回环地址，已拒绝加载")
				return
			}
			s.markRunning(r)
			return
		}
		if now.Sub(s.startedAt) >= s.cfg.ReadyTimeout {
			s.failStartup(fmt.Sprintf("后台服务在 %s 内未就绪", s.cfg.ReadyTimeout))
		}
	case PhaseRunning:
		if now.Sub(s.lastRuntimeRead) >= s.cfg.RuntimeRefresh {
			s.lastRuntimeRead = now
			s.refreshRuntime()
		}
		if fileExists(s.restartPath()) {
			s.beginRestart("后台服务请求重启（备份位置已更改）")
			return
		}
		if s.autoRetries > 0 && !s.readyAt.IsZero() && now.Sub(s.readyAt) >= s.cfg.StableAfter {
			s.autoRetries = 0
			s.logf("backend stable for %s; auto-retry budget reset", s.cfg.StableAfter)
		}
	case PhaseRestarting:
		if s.child == nil {
			return
		}
		if !s.deadline.IsZero() && !now.Before(s.deadline) {
			s.logf("backend pid=%d did not exit after restart signal; killing process tree", s.pid)
			if err := killTree(s.pid); err != nil {
				s.logf("taskkill during restart: %v", err)
			}
			s.deadline = time.Time{}
			s.killDeadline = now.Add(killConfirmTimeout)
		}
	}
}

// beginRestart transitions a running/starting backend into the restart flow.
func (s *Supervisor) beginRestart(reason string) {
	if s.stopping {
		return
	}
	if s.child == nil {
		s.autoRetries = 0
		s.consecutiveRestarts = 0
		s.failureNote = ""
		s.logf("restart requested (%s); starting backend", reason)
		s.startChild("正在重启后台服务…")
		return
	}
	if s.phase == PhaseRestarting {
		return
	}
	if err := writeSignal(s.restartPath()); err != nil {
		s.logf("write restart signal: %v (will force-kill after timeout)", err)
	}
	s.afterExit = "restart"
	s.phase = PhaseRestarting
	s.hasRuntime = false
	s.runtime = RuntimeInfo{}
	s.message = reason
	s.deadline = time.Now().Add(s.cfg.RestartTimeout)
	s.logf("restart requested (%s); wrote %s pid=%d", reason, s.restartPath(), s.pid)
	s.emit()
}

func (s *Supervisor) handleRestartCommand() {
	if s.stopping {
		return
	}
	switch s.phase {
	case PhaseRestarting:
		return
	case PhaseCrashed:
		s.autoRetries = 0
		s.consecutiveRestarts = 0
		s.failureNote = ""
		s.logf("manual restart of stopped backend")
		s.startChild("正在重启后台服务…")
	default:
		s.beginRestart("用户请求重启后台服务")
	}
}

// handleChildExit is called when the wait goroutine reports the child exited.
func (s *Supervisor) handleChildExit(err error) {
	proc := s.child
	s.child = nil
	s.finishChildExit(proc, err)
}

func (s *Supervisor) finishChildExit(proc *backendProcess, err error) {
	if proc == nil {
		return
	}
	code := exitCodeOf(err)
	s.logf("backend pid=%d exited code=%d (%v)", proc.pid, code, err)
	s.exitCode = code
	s.deadline = time.Time{}
	s.killDeadline = time.Time{}

	if s.afterExit == "quit" {
		s.finishQuit(nil)
		return
	}
	if s.afterExit == "restart" {
		s.finishRestart(code)
		return
	}
	if code == backendExitRestart || fileExists(s.restartPath()) {
		s.finishRestart(code)
		return
	}
	s.handleUnexpectedExit(code)
}

// finishRestart removes the restart signal and spawns the replacement child.
func (s *Supervisor) finishRestart(code int) {
	s.cleanupSignals()
	s.hasRuntime = false
	s.runtime = RuntimeInfo{}
	s.pid = 0
	if s.consecutiveRestarts >= maxConsecutiveRestarts {
		s.phase = PhaseCrashed
		s.message = fmt.Sprintf("后台服务连续请求重启（%d 次），已停止自动重启", s.consecutiveRestarts)
		s.logf("%s", s.message)
		s.emit()
		return
	}
	s.consecutiveRestarts++
	s.autoRetries = 0
	s.logf("restarting backend after exit code %d (consecutive restarts=%d)", code, s.consecutiveRestarts)
	s.startChild("正在重启后台服务…")
}

func (s *Supervisor) handleUnexpectedExit(code int) {
	note := s.failureNote
	s.failureNote = ""
	s.cleanupSignals()
	s.hasRuntime = false
	s.runtime = RuntimeInfo{}
	s.pid = 0

	if s.autoRetries == 0 {
		s.autoRetries = 1
		s.consecutiveRestarts = 0
		msg := "后台服务意外退出，正在自动重试…"
		if note != "" {
			msg = note + "；正在自动重试…"
		}
		s.logf("unexpected backend exit code=%d note=%q; auto-retrying once", code, note)
		s.startChild(msg)
		return
	}

	s.phase = PhaseCrashed
	if code >= 0 {
		s.message = fmt.Sprintf("后台服务意外退出（退出码 %d）", code)
	} else {
		s.message = "后台服务意外退出"
	}
	if note != "" {
		s.message = note
	}
	s.logf("backend stopped: %s", s.message)
	s.emit()
}

// handleQuit handles a quit command.  It returns true when the supervisor is
// finished and the run loop should exit.
func (s *Supervisor) handleQuit(reply chan error) bool {
	if s.stopping {
		return false
	}
	s.stopping = true
	s.quitReply = reply
	s.afterExit = "quit"
	if s.child == nil {
		s.finishQuit(nil)
		return true
	}
	if err := writeSignal(s.quitPath()); err != nil {
		s.logf("write quit signal: %v", err)
	}
	s.logf("quit requested; wrote %s pid=%d", s.quitPath(), s.pid)
	s.deadline = time.Now().Add(s.cfg.QuitTimeout)
	return false
}

func (s *Supervisor) finishQuit(err error) {
	s.cleanupSignals()
	_ = os.Remove(s.runtimePath())
	s.phase = PhaseStopped
	s.hasRuntime = false
	s.runtime = RuntimeInfo{}
	s.pid = 0
	s.message = "后台服务已退出"
	s.logf("supervisor stopped (%v)", err)
	if s.quitReply != nil {
		select {
		case s.quitReply <- err:
		default:
		}
		s.quitReply = nil
	}
	s.emit()
}

// ---------------------------------------------------------------------------
// Process helpers shared with --smoke-test.

// startProcessInJob spawns the backend and puts it in a kill-on-close job.  The
// returned cleanup closes the job (killing anything left in it).
func startProcessInJob(backend, dataDir string) (*backendProcess, windows.Handle, error) {
	job := createKillOnCloseJob()
	proc, err := startBackendProcess(backend, dataDir)
	if err != nil {
		closeJob(job)
		return nil, 0, err
	}
	if job != 0 {
		if aerr := assignProcessToJob(job, proc.pid); aerr != nil {
			// Not fatal: taskkill remains as the fallback.
			_ = aerr
		}
	}
	return proc, job, nil
}

// ensure sync is referenced (kept for future locking helpers).
var _ = sync.Once{}
