package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testBridgeScript = `import base64, json, os, sys, time
def emit(event, **kw):
    print(json.dumps({"event": event, **kw}, ensure_ascii=False), flush=True)
first = sys.stdin.readline()
if "--logout" in sys.argv:
    sys.stderr.write("fake bridge: one-shot logout token=logoutsecret99\n"); sys.stderr.flush()
    emit("unbound")
    emit("closed")
    sys.exit(0)
emit("connecting", name="Unit NAS", host="127.0.0.1",
     fpk=os.environ.get("GUICANG_FPK_INSTALLATION", ""),
     publicRoot=os.environ.get("PENGPAI_PUBLIC_ROOT", ""),
     pythonPath=os.environ.get("PYTHONPATH", ""),
     firstLine=first.strip())
if "--resume-only" in sys.argv:
    emit("login_required")
    emit("closed")
    sys.exit(0)
emit("qr", image=base64.b64encode(b"FAKEPNG").decode(), expiresAt=int(time.time()) + 60)
sys.stderr.write("fake bridge: stderr token=unitsecret77 ready\n"); sys.stderr.flush()
for line in sys.stdin:
    try:
        action = json.loads(line).get("action")
    except Exception:
        continue
    if action in ("stop", "shutdown"):
        emit("closed")
        break
`

func waitForSessionView(t *testing.T, m *SessionManager, desc string, timeout time.Duration, pred func(SessionView) bool) SessionView {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last SessionView
	for time.Now().Before(deadline) {
		last = m.Snapshot()
		if pred(last) {
			return last
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s; last state=%q running=%v error=%+v stderr=%v", desc, last.State, last.Running, last.Error, last.StderrTail)
	return last
}

// TestProtocolSessionLifecycle exercises the real child-process path with a tiny
// fake ui_bridge.py (system Python). It proves the stdin handshake, environment
// injection, line-delimited JSON parsing, stderr redaction and stop/logout flows.
func TestProtocolSessionLifecycle(t *testing.T) {
	py, err := exec.LookPath("python")
	if err != nil {
		t.Skip("python not available on PATH; skipping protocol integration test")
	}
	root := t.TempDir()
	protoDir := filepath.Join(root, "protocol")
	if err := os.MkdirAll(protoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(protoDir, "ui_bridge.py"), []byte(testBridgeScript), 0o644); err != nil {
		t.Fatal(err)
	}
	pubContent := `{"publicKey":"unit-test-root"}`
	if err := os.WriteFile(filepath.Join(protoDir, "public-root.json"), []byte(pubContent), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := SessionConfig{Python: py, ProtocolDir: protoDir, DataDir: filepath.Join(root, "data", "protocol"), ExeDir: root, Cwd: root}
	m := NewSessionManager(cfg, nil)
	info := m.ProtocolInfo()
	if !info.Available || info.Script == "" {
		t.Fatalf("fake protocol runtime not discovered: %+v", info)
	}

	if err := m.Start(false); err != nil {
		t.Fatalf("Start(login): %v", err)
	}
	snap := waitForSessionView(t, m, "awaiting_scan with QR", 10*time.Second, func(v SessionView) bool {
		return v.State == StateAwaitingScan && v.QR != nil
	})
	if !strings.HasPrefix(snap.QR.DataURL, "data:image/png;base64,") || snap.QR.ExpiresAt == 0 {
		t.Errorf("QR state wrong: %+v", snap.QR)
	}
	if !snap.Running || snap.PID <= 0 || snap.Mode != "login" {
		t.Errorf("running session metadata wrong: running=%v pid=%d mode=%q", snap.Running, snap.PID, snap.Mode)
	}
	var connecting map[string]any
	for _, ev := range snap.Events {
		if ev.Event == "connecting" {
			connecting = ev.Data
		}
	}
	if connecting == nil {
		t.Fatalf("connecting event not recorded: %+v", snap.Events)
	}
	if connecting["fpk"] != "1" {
		t.Errorf("GUICANG_FPK_INSTALLATION not injected: %v", connecting["fpk"])
	}
	if connecting["publicRoot"] != pubContent {
		t.Errorf("PENGPAI_PUBLIC_ROOT=%q, want %q", connecting["publicRoot"], pubContent)
	}
	if pp, _ := connecting["pythonPath"].(string); !strings.Contains(pp, protoDir) {
		t.Errorf("PYTHONPATH does not contain protocol dir: %q", pp)
	}
	if connecting["firstLine"] != "{}" {
		t.Errorf("stdin handshake first line=%q, want {}", connecting["firstLine"])
	}

	// stderr is captured asynchronously; wait briefly for the tail line.
	deadline := time.Now().Add(3 * time.Second)
	for {
		v := m.Snapshot()
		joined := strings.Join(v.StderrTail, "\n")
		if strings.Contains(joined, "fake bridge") {
			if strings.Contains(joined, "unitsecret77") {
				t.Errorf("stderr secret was not redacted: %q", joined)
			}
			if !strings.Contains(joined, "[redacted]") {
				t.Errorf("stderr redaction marker missing: %q", joined)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("stderr tail not captured: %v", v.StderrTail)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Subscribe must immediately return the current snapshot and wake on changes.
	subSnap, ch, cancel := m.Subscribe()
	if subSnap.State != StateAwaitingScan || subSnap.QR == nil {
		t.Errorf("Subscribe snapshot wrong: state=%q", subSnap.State)
	}
	// Starting a second session while running must be refused.
	if err := m.Start(false); err == nil {
		t.Errorf("Start while running should fail")
	} else if se, ok := err.(*StartError); !ok || se.Code != "session_running" {
		t.Errorf("Start while running error=%v, want StartError(session_running)", err)
	}

	// Stop without logout: "shutdown" action -> graceful exit -> stopped.
	final := m.Stop(false, 6*time.Second)
	if final.State != StateStopped || final.Running || final.StopReason != "stop" || final.ExitCode == nil || *final.ExitCode != 0 {
		t.Fatalf("stop result wrong: state=%q running=%v reason=%q exit=%v error=%+v", final.State, final.Running, final.StopReason, final.ExitCode, final.Error)
	}
	if final.QR != nil {
		t.Errorf("QR should be cleared after stop")
	}
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Errorf("subscriber was not notified of stop")
	}
	cancel()

	// Resume-only with no saved credentials -> login_required and clean exit.
	if err := m.Start(true); err != nil {
		t.Fatalf("Start(resume): %v", err)
	}
	snap = waitForSessionView(t, m, "resume-only login_required", 10*time.Second, func(v SessionView) bool {
		return v.State == StateLoginNeeded && !v.Running
	})
	if snap.Error != nil {
		t.Errorf("resume-only should not surface process_exit error: %+v", snap.Error)
	}
	if snap.ExitCode == nil || *snap.ExitCode != 0 || snap.Mode != "resume" {
		t.Errorf("resume-only exit metadata wrong: exit=%v mode=%q", snap.ExitCode, snap.Mode)
	}

	// One-shot logout when idle -> --logout with "{}" handshake -> login_required.
	logoutSnap, lerr := m.Logout(8 * time.Second)
	if lerr != nil {
		t.Fatalf("one-shot Logout: %v", lerr)
	}
	if logoutSnap.State != StateLoginNeeded || logoutSnap.Running || logoutSnap.StopReason != "logout" || logoutSnap.Error != nil {
		t.Errorf("one-shot logout state wrong: state=%q running=%v reason=%q err=%+v", logoutSnap.State, logoutSnap.Running, logoutSnap.StopReason, logoutSnap.Error)
	}
	joined := strings.Join(logoutSnap.StderrTail, "\n")
	if strings.Contains(joined, "logoutsecret99") {
		t.Errorf("one-shot logout stderr secret leaked: %q", joined)
	}

	// Shutdown when idle is a no-op and must not panic.
	m.Shutdown(time.Second)
	after := m.Snapshot()
	if after.Running || after.State != StateLoginNeeded {
		t.Errorf("state after Shutdown no-op changed: state=%q running=%v", after.State, after.Running)
	}
}
