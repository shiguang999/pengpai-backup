package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeRecoverBridge is a tiny ui_bridge.py stand-in for supervisor tests. It
// logs its argv on every launch (FAKE_ARGV_LOG), emits protocol events and, in
// "recover" mode, crashes shortly after publishing on the initial login launch
// while a resume-only relaunch stays healthy until stopped.
const fakeRecoverBridge = `import json, os, sys, time
log = os.environ.get("FAKE_ARGV_LOG")
if log:
    with open(log, "a", encoding="utf-8") as f:
        f.write(json.dumps(sys.argv[1:]) + "\n")
def emit(event, **kw):
    print(json.dumps({"event": event, **kw}), flush=True)
first = sys.stdin.readline()
mode = os.environ.get("FAKE_MODE", "recover")
if "--logout" in sys.argv:
    emit("unbound"); emit("closed"); sys.exit(0)
resume = "--resume-only" in sys.argv
if mode == "never_authorized":
    emit("error", code="network_error", message="bind failed", detail="OSError: bind failed token=topsecret77", errno=10049)
    emit("closed"); sys.exit(1)
if mode == "login_required":
    emit("authorized", expiresAt=int(time.time()) + 60)
    emit("login_required"); emit("closed"); sys.exit(0)
if mode == "diagnostics_145":
    emit("diagnostic_error", code="listener_exit", detail={"exit": 1, "token": "diagsecret"})
    emit("storage_trace", trace={"seq": 3, "stage": "dfs_requested", "service": "DistributedFile", "device": "a1b2c3d4e5f6", "password": "tracehunter"})
    emit("error", code="network_error", detail={"type": "OSError", "text": "network_unreachable", "errno": 10051, "stack": "native_udp_server_py_1", "token": "faultsecret"}, status=502)
    emit("closed"); sys.exit(1)
if mode == "crash_always" or not resume:
    emit("authorized", expiresAt=int(time.time()) + 60)
    emit("published", name="Unit NAS", dfsReady=True)
    time.sleep(0.05)
    emit("error", code="network_error", message="simulated socket failure token=supersecret88",
         detail="OSError: [WinError 10051] network is unreachable token=supersecret88", errno=10051)
    emit("closed"); sys.exit(1)
emit("authorized", expiresAt=int(time.time()) + 60)
emit("published", name="Unit NAS", dfsReady=True)
for line in sys.stdin:
    try:
        action = json.loads(line).get("action")
    except Exception:
        continue
    if action in ("stop", "shutdown"):
        emit("closed")
        break
`

type recoveryHarness struct {
	m       *SessionManager
	logPath string
	argvLog string
}

// newRecoveryHarness writes the fake bridge and builds a SessionManager with a
// very short recovery backoff. FAKE_MODE/FAKE_ARGV_LOG/PENGPAI_PROTOCOL_HOSTS
// are set with t.Setenv so they are inherited by the child and restored later.
func newRecoveryHarness(t *testing.T, mode string, backoff []time.Duration, stableAfter time.Duration, lister func() ([]LANAddress, error)) recoveryHarness {
	t.Helper()
	py, err := exec.LookPath("python")
	if err != nil {
		t.Skip("python not available on PATH; skipping protocol supervisor test")
	}
	root := t.TempDir()
	protoDir := filepath.Join(root, "protocol")
	if err := os.MkdirAll(protoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(protoDir, "ui_bridge.py"), []byte(fakeRecoverBridge), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(protoDir, "public-root.json"), []byte(`{"publicKey":"unit-test-root"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	argvLog := filepath.Join(root, "argv.jsonl")
	t.Setenv("FAKE_MODE", mode)
	t.Setenv("FAKE_ARGV_LOG", argvLog)
	t.Setenv("PENGPAI_PROTOCOL_HOSTS", "")
	t.Setenv("PENGPAI_AUTO_RECOVERY", "1")
	logPath := filepath.Join(root, "logs", logFileName)
	log := quietLog(t, filepath.Dir(logPath))
	m := NewSessionManager(SessionConfig{
		Python: py, ProtocolDir: protoDir, DataDir: filepath.Join(root, "data", "protocol"),
		ExeDir: root, Cwd: root, DiscoverLAN: lister,
		RecoveryBackoff: backoff, RecoveryStableAfter: stableAfter,
	}, log)
	t.Cleanup(func() { m.Shutdown(2 * time.Second) })
	return recoveryHarness{m: m, logPath: logPath, argvLog: argvLog}
}

func readArgvLog(t *testing.T, path string) [][]string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var out [][]string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var argv []string
		if err := json.Unmarshal([]byte(line), &argv); err != nil {
			t.Fatalf("bad argv log line %q: %v", line, err)
		}
		out = append(out, argv)
	}
	return out
}

func argvHosts(argv []string) string {
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] == "--hosts" {
			return argv[i+1]
		}
	}
	return ""
}

func TestAutoResumeRestoresAuthorizedSessionAndRefreshesHosts(t *testing.T) {
	var calls atomic.Int32
	lister := func() ([]LANAddress, error) {
		n := calls.Add(1)
		return []LANAddress{
			{Interface: "Ethernet", Index: 5, IP: fmt.Sprintf("192.168.10.%d", n), RFC1918: true},
			{Interface: "WLAN", Index: 14, IP: "10.0.0.9", RFC1918: true},
		}, nil
	}
	// The first delay is long enough to observe the scheduled-retry snapshot;
	// later delays are short so the test finishes quickly.
	h := newRecoveryHarness(t, "recover", []time.Duration{400 * time.Millisecond, 40 * time.Millisecond, 40 * time.Millisecond}, 120*time.Millisecond, lister)
	if err := h.m.Start(false); err != nil {
		t.Fatalf("Start(login): %v", err)
	}
	// The initial login run was authorized + published, then crashed with a
	// network_error error event and exit code 1.
	snap := waitForSessionView(t, h.m, "first crash with detailed error", 15*time.Second, func(v SessionView) bool {
		return !v.Running && v.State == StateExited && v.Error != nil && v.Error.Code == "network_error"
	})
	if snap.Error.Message == "" || !strings.Contains(snap.Error.Message, "simulated socket failure") {
		t.Errorf("error message not propagated: %+v", snap.Error)
	}
	if !strings.Contains(detailText(snap.Error.Detail), "WinError 10051") {
		t.Errorf("error detail not propagated: %+v", snap.Error)
	}
	if errno, ok := snap.Error.Errno.(float64); !ok || errno != 10051 {
		t.Errorf("error errno not propagated as number: %#v", snap.Error.Errno)
	}
	if strings.Contains(snap.Error.Message+detailText(snap.Error.Detail), "supersecret88") {
		t.Errorf("error text leaked a secret: %+v", snap.Error)
	}
	if snap.Recovery.RestartCount != 1 || snap.Recovery.MaxRestarts != 3 || snap.Recovery.NextRetryAt == "" || snap.Recovery.GaveUp {
		t.Fatalf("recovery should be scheduled after crash: %+v", snap.Recovery)
	}
	// The supervisor relaunches in resume-only mode, republishes and stays up.
	resumed := waitForSessionView(t, h.m, "auto-resumed published session", 15*time.Second, func(v SessionView) bool {
		return v.Running && v.State == StatePublished && v.Mode == "resume"
	})
	if resumed.PID <= 0 || resumed.Authorized == nil {
		t.Errorf("resumed session missing pid/authorized state: pid=%d auth=%+v", resumed.PID, resumed.Authorized)
	}
	if resumed.Error != nil {
		t.Errorf("resumed session should clear old error: %+v", resumed.Error)
	}
	// After RecoveryStableAfter of published uptime the streak resets.
	stable := waitForSessionView(t, h.m, "restart counter reset after stable run", 8*time.Second, func(v SessionView) bool {
		return v.Running && v.Recovery.RestartCount == 0
	})
	if stable.Recovery.MaxRestarts != 3 || stable.Recovery.GaveUp {
		t.Errorf("recovery view after reset wrong: %+v", stable.Recovery)
	}

	// argv log: login launch first, resume-only relaunch second, with a freshly
	// enumerated --hosts value each time.
	argvs := readArgvLog(t, h.argvLog)
	if len(argvs) < 2 {
		t.Fatalf("expected at least 2 launches (manual + auto resume), got %d: %v", len(argvs), argvs)
	}
	first, second := argvs[0], argvs[1]
	if !strings.Contains(strings.Join(first, " "), "--root") || strings.Contains(strings.Join(first, " "), "--resume-only") {
		t.Errorf("first launch should be a normal login launch: %v", first)
	}
	if !strings.Contains(strings.Join(second, " "), "--resume-only") {
		t.Errorf("auto relaunch must use --resume-only: %v", second)
	}
	h1, h2 := argvHosts(first), argvHosts(second)
	if h1 == "" || h2 == "" {
		t.Fatalf("auto-discovered --hosts missing: first=%q second=%q", h1, h2)
	}
	if h1 == h2 {
		t.Errorf("--hosts was not refreshed across attempts: %q", h1)
	}
	if !strings.HasPrefix(h1, "192.168.10.") || !strings.HasSuffix(h1, ",10.0.0.9") {
		t.Errorf("--hosts value=%q does not carry the enumerated LAN list", h1)
	}

	// Backend log must contain the sanitized error detail and retry lifecycle.
	raw, err := os.ReadFile(h.logPath)
	if err != nil {
		t.Fatal(err)
	}
	logText := string(raw)
	for _, want := range []string{
		`protocol event=error state=error code="network_error"`,
		`detail=OSError: [WinError 10051]`,
		`errno=10051`,
		`auto-restart scheduled attempt=1/3`,
		`auto-restart attempt 1/3`,
		`recovery restart counter reset`,
	} {
		if !strings.Contains(logText, want) {
			t.Errorf("backend log missing %q\n--- log ---\n%s", want, logText)
		}
	}
	if strings.Contains(logText, "supersecret88") || strings.Contains(logText, "topsecret77") {
		t.Errorf("backend log leaked a protocol secret:\n%s", logText)
	}
	if !strings.Contains(logText, "[redacted]") {
		t.Errorf("backend log should show redaction marker:\n%s", logText)
	}

	// Explicit Stop must cancel any future automatic resume. The stable run
	// already reset the counter, so a regression would immediately retry after
	// the 400ms first delay and would be visible in argv.jsonl.
	before := len(readArgvLog(t, h.argvLog))
	final := h.m.Stop(false, 5*time.Second)
	if final.State != StateStopped || final.Running || final.StopReason != "stop" {
		t.Fatalf("stop result wrong: state=%q running=%v reason=%q err=%+v", final.State, final.Running, final.StopReason, final.Error)
	}
	time.Sleep(600 * time.Millisecond)
	if after := len(readArgvLog(t, h.argvLog)); after != before {
		t.Errorf("protocol was auto-restarted after explicit Stop: launches %d -> %d", before, after)
	}
	if after := h.m.Snapshot(); after.Running || after.State != StateStopped {
		t.Errorf("session changed after explicit Stop: state=%q running=%v", after.State, after.Running)
	}
}

// detailText renders ErrorState.Detail (legacy string or structured object)
// for assertions.
func detailText(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	raw, _ := json.Marshal(v)
	return string(raw)
}

func TestAutoResumeGivesUpAfterCap(t *testing.T) {
	lister := func() ([]LANAddress, error) {
		return []LANAddress{{Interface: "Ethernet", Index: 5, IP: "192.168.20.5", RFC1918: true}}, nil
	}
	h := newRecoveryHarness(t, "crash_always", []time.Duration{20 * time.Millisecond, 20 * time.Millisecond, 20 * time.Millisecond}, 10*time.Minute, lister)
	if err := h.m.Start(false); err != nil {
		t.Fatalf("Start: %v", err)
	}
	snap := waitForSessionView(t, h.m, "recovery exhausted", 20*time.Second, func(v SessionView) bool {
		return !v.Running && v.Recovery.GaveUp
	})
	if snap.Recovery.RestartCount != 3 || snap.Recovery.MaxRestarts != 3 {
		t.Errorf("restart count at give-up = %d/%d, want 3/3", snap.Recovery.RestartCount, snap.Recovery.MaxRestarts)
	}
	if snap.Recovery.NextRetryAt != "" {
		t.Errorf("no next retry should remain after giving up: %+v", snap.Recovery)
	}
	if snap.Recovery.Message == "" {
		t.Errorf("give-up must carry an actionable message")
	}
	if snap.State != StateExited || snap.Error == nil || snap.Error.Code != "network_error" {
		t.Errorf("final state should keep the last protocol error: state=%q err=%+v", snap.State, snap.Error)
	}
	// 1 manual launch + exactly 3 automatic attempts.
	argvs := readArgvLog(t, h.argvLog)
	if len(argvs) != 4 {
		t.Fatalf("launch count=%d, want 4 (1 manual + 3 retries): %v", len(argvs), argvs)
	}
	for i := 1; i < len(argvs); i++ {
		if !strings.Contains(strings.Join(argvs[i], " "), "--resume-only") {
			t.Errorf("retry %d not launched resume-only: %v", i, argvs[i])
		}
	}
	// No further attempts after giving up.
	time.Sleep(250 * time.Millisecond)
	if after := len(readArgvLog(t, h.argvLog)); after != 4 {
		t.Errorf("retries continued after give-up: launches=%d", after)
	}
	raw, err := os.ReadFile(h.logPath)
	if err != nil {
		t.Fatal(err)
	}
	logText := string(raw)
	if !strings.Contains(logText, "auto-restart gave up after 3 attempts") {
		t.Errorf("log missing give-up line:\n%s", logText)
	}
	if !strings.Contains(logText, "auto-restart attempt 3/3") || !strings.Contains(logText, "auto-restart scheduled attempt=3/3") {
		t.Errorf("log missing final attempt lines:\n%s", logText)
	}
}

func TestAutoResumeNotTriggeredForUnauthorizedOrLoginRequired(t *testing.T) {
	lister := func() ([]LANAddress, error) {
		return []LANAddress{{Interface: "Ethernet", Index: 5, IP: "192.168.30.5", RFC1918: true}}, nil
	}
	t.Run("never authorized", func(t *testing.T) {
		h := newRecoveryHarness(t, "never_authorized", []time.Duration{30 * time.Millisecond, 30 * time.Millisecond}, 10*time.Minute, lister)
		if err := h.m.Start(false); err != nil {
			t.Fatalf("Start: %v", err)
		}
		snap := waitForSessionView(t, h.m, "crash before authorization", 15*time.Second, func(v SessionView) bool {
			return !v.Running && v.Error != nil && v.Error.Code == "network_error"
		})
		if snap.Error.Errno == nil || detailText(snap.Error.Detail) == "" {
			t.Errorf("diagnostic fields missing: %+v", snap.Error)
		}
		if dt := detailText(snap.Error.Detail); strings.Contains(dt, "topsecret77") || !strings.Contains(dt, "[redacted]") {
			t.Errorf("detail not redacted: %q", dt)
		}
		time.Sleep(200 * time.Millisecond)
		if n := len(readArgvLog(t, h.argvLog)); n != 1 {
			t.Errorf("unauthorized crash was auto-restarted: launches=%d", n)
		}
		if v := h.m.Snapshot(); v.Recovery.RestartCount != 0 || v.Recovery.GaveUp {
			t.Errorf("unexpected recovery state: %+v", v.Recovery)
		}
	})
	t.Run("login_required ends retries", func(t *testing.T) {
		h := newRecoveryHarness(t, "login_required", []time.Duration{30 * time.Millisecond, 30 * time.Millisecond}, 10*time.Minute, lister)
		if err := h.m.Start(true); err != nil {
			t.Fatalf("Start(resume): %v", err)
		}
		snap := waitForSessionView(t, h.m, "login_required terminal state", 15*time.Second, func(v SessionView) bool {
			return !v.Running && v.State == StateLoginNeeded
		})
		if snap.Error != nil {
			t.Errorf("login_required should not carry an error: %+v", snap.Error)
		}
		time.Sleep(200 * time.Millisecond)
		if n := len(readArgvLog(t, h.argvLog)); n != 1 {
			t.Errorf("login_required was auto-restarted: launches=%d", n)
		}
		if v := h.m.Snapshot(); v.Recovery.RestartCount != 0 || v.Recovery.GaveUp {
			t.Errorf("unexpected recovery state: %+v", v.Recovery)
		}
	})
}

func TestSessionStartHostsPrecedence(t *testing.T) {
	unusedLister := func() ([]LANAddress, error) { return nil, fmt.Errorf("lister should not be called") }
	// (a) PENGPAI_PROTOCOL_HOSTS=off leaves the bridge's own fallback in place.
	h := newRecoveryHarness(t, "never_authorized", []time.Duration{30 * time.Millisecond}, 10*time.Minute, unusedLister)
	t.Setenv("PENGPAI_PROTOCOL_HOSTS", "off")
	if err := h.m.Start(false); err != nil {
		t.Fatalf("Start(off): %v", err)
	}
	waitForSessionView(t, h.m, "off run exited", 15*time.Second, func(v SessionView) bool { return !v.Running && v.Error != nil })
	argvs := readArgvLog(t, h.argvLog)
	if len(argvs) != 1 || strings.Contains(strings.Join(argvs[0], " "), "--hosts") {
		t.Fatalf("PENGPAI_PROTOCOL_HOSTS=off should not add --hosts: %v", argvs)
	}
	if p := h.m.DiscoveryPlan(); p.Mode != "off" || p.AddedArgs {
		t.Errorf("plan=%+v, want off without added args", p)
	}
	// (b) explicit env list is passed as one comma-separated --hosts token.
	h2 := newRecoveryHarness(t, "never_authorized", []time.Duration{30 * time.Millisecond}, 10*time.Minute, unusedLister)
	t.Setenv("PENGPAI_PROTOCOL_HOSTS", "192.0.2.10, 192.0.2.11")
	if err := h2.m.Start(false); err != nil {
		t.Fatalf("Start(env list): %v", err)
	}
	waitForSessionView(t, h2.m, "env list run exited", 15*time.Second, func(v SessionView) bool { return !v.Running && v.Error != nil })
	argvs2 := readArgvLog(t, h2.argvLog)
	if len(argvs2) != 1 || argvHosts(argvs2[0]) != "192.0.2.10,192.0.2.11" {
		t.Fatalf("env hosts not passed correctly: %v", argvs2)
	}
	if n := strings.Count(strings.Join(argvs2[0], " "), "--hosts"); n != 1 {
		t.Errorf("--hosts must appear exactly once, got %d: %v", n, argvs2[0])
	}
	// (c) explicit --hosts in ExtraArgs wins over the env list and is not duplicated.
	h3 := newRecoveryHarness(t, "never_authorized", []time.Duration{30 * time.Millisecond}, 10*time.Minute, unusedLister)
	h3.m.cfg.ExtraArgs = []string{"--hosts", "192.0.2.55"}
	t.Setenv("PENGPAI_PROTOCOL_HOSTS", "192.0.2.10,192.0.2.11")
	if err := h3.m.Start(false); err != nil {
		t.Fatalf("Start(explicit): %v", err)
	}
	waitForSessionView(t, h3.m, "explicit run exited", 15*time.Second, func(v SessionView) bool { return !v.Running && v.Error != nil })
	argvs3 := readArgvLog(t, h3.argvLog)
	if len(argvs3) != 1 || argvHosts(argvs3[0]) != "192.0.2.55" {
		t.Fatalf("explicit --hosts was overridden: %v", argvs3)
	}
	joined := strings.Join(argvs3[0], " ")
	if strings.Count(joined, "--hosts") != 1 || strings.Contains(joined, "192.0.2.10") {
		t.Errorf("explicit --hosts duplicated or env leaked in: %v", argvs3[0])
	}
	if p := h3.m.DiscoveryPlan(); p.Mode != "explicit" || p.ExplicitArg != "--hosts" || p.AddedArgs {
		t.Errorf("plan=%+v, want explicit --hosts", p)
	}
}
