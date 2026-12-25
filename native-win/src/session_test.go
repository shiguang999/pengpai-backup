package main

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func qrImage() string { return base64.StdEncoding.EncodeToString([]byte("fake-png-bytes")) }

func eventAt(st *SessionState, event string, data map[string]any, at time.Time) {
	applyEvent(st, event, data, at)
}

func TestSessionReducerHappyPath(t *testing.T) {
	base := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	st := newSessionState()
	beginRun(&st, base, "login")
	if st.State != StateStarting || !st.Running || st.StartedAt == "" || st.Mode != "login" {
		t.Fatalf("beginRun wrong: %+v", st)
	}
	eventAt(&st, "connecting", map[string]any{"name": "NAS", "host": "127.0.0.1"}, base.Add(time.Second))
	if st.State != StateConnecting {
		t.Fatalf("state=%q, want connecting", st.State)
	}

	eventAt(&st, "qr", map[string]any{"image": qrImage(), "expiresAt": float64(1700000000)}, base.Add(2*time.Second))
	if st.State != StateAwaitingScan || st.QR == nil || st.QR.Image != qrImage() || st.QR.ExpiresAt != 1700000000 {
		t.Fatalf("qr state wrong: %+v qr=%+v", st, st.QR)
	}
	if st.QR.DataURL != "data:image/png;base64,"+qrImage() {
		t.Errorf("qr data URL wrong: %q", st.QR.DataURL)
	}
	var qrRecord *EventRecord
	for i := range st.Events {
		if st.Events[i].Event == "qr" {
			qrRecord = &st.Events[i]
		}
	}
	if qrRecord == nil {
		t.Fatal("qr event not recorded")
	}
	if _, has := qrRecord.Data["image"]; has {
		t.Errorf("qr event history must not contain the raw image")
	}
	if got, _ := qrRecord.Data["imageBytes"].(int); got != len(qrImage()) {
		t.Errorf("qr event imageBytes=%v, want %d", qrRecord.Data["imageBytes"], len(qrImage()))
	}

	eventAt(&st, "authorizing", map[string]any{"phase": "signing_in"}, base.Add(3*time.Second))
	if st.State != StateAuthorizing || st.Phase != "signing_in" || st.QR != nil {
		t.Fatalf("authorizing state wrong: %+v", st)
	}
	eventAt(&st, "authorized", map[string]any{"expiresAt": float64(1800000000), "idLastFour": "8869"}, base.Add(4*time.Second))
	if st.State != StateAuthorized || st.Authorized == nil || st.Authorized.ExpiresAt != 1800000000 || st.Authorized.IDLastFour != "8869" || st.QR != nil {
		t.Fatalf("authorized state wrong: %+v authorized=%+v", st, st.Authorized)
	}
	if st.Error != nil || st.Phase != "" {
		t.Errorf("error/phase should be cleared after authorized: %+v", st)
	}
	eventAt(&st, "published", map[string]any{"name": "NAS", "dfsReady": true}, base.Add(5*time.Second))
	if st.State != StatePublished || st.Published == nil || st.Published.Name != "NAS" || !st.Published.DFSReady {
		t.Fatalf("published state wrong: %+v published=%+v", st, st.Published)
	}
	if st.Seq != 5 || len(st.Events) != 5 || st.LastEventAt == "" || st.UpdatedAt == "" {
		t.Errorf("event bookkeeping wrong: seq=%d events=%d", st.Seq, len(st.Events))
	}
	if got := []string{st.Events[0].Event, st.Events[1].Event, st.Events[2].Event, st.Events[3].Event, st.Events[4].Event}; strings.Join(got, ",") != "connecting,qr,authorizing,authorized,published" {
		t.Errorf("event order=%v", got)
	}
	// Unknown events are recorded but never change the state.
	eventAt(&st, "mystery_event", map[string]any{"x": 1}, base.Add(6*time.Second))
	if st.State != StatePublished || st.Seq != 6 || st.Events[5].Event != "mystery_event" {
		t.Errorf("unknown event handling wrong: state=%s seq=%d", st.State, st.Seq)
	}
}

func TestSessionReducerLoginRequiredClosedAndCleanExit(t *testing.T) {
	base := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	st := newSessionState()
	beginRun(&st, base, "resume")
	eventAt(&st, "connecting", nil, base.Add(time.Second))
	eventAt(&st, "login_required", nil, base.Add(2*time.Second))
	if st.State != StateLoginNeeded {
		t.Fatalf("state=%q, want login_required", st.State)
	}
	eventAt(&st, "closed", nil, base.Add(3*time.Second))
	if st.State != StateLoginNeeded {
		t.Errorf("closed must preserve login_required, got %q", st.State)
	}
	applyExit(&st, 0, base.Add(4*time.Second))
	if st.State != StateLoginNeeded || st.Running || st.ExitCode == nil || *st.ExitCode != 0 {
		t.Errorf("clean exit after login_required wrong: state=%q running=%v exit=%v", st.State, st.Running, st.ExitCode)
	}
	if st.Error != nil {
		t.Errorf("clean login_required exit must not set process_exit error: %+v", st.Error)
	}
	// Events after a terminal state are ignored entirely.
	seq := st.Seq
	eventAt(&st, "qr", map[string]any{"image": qrImage(), "expiresAt": 1}, base.Add(5*time.Second))
	if st.Seq != seq || st.State != StateLoginNeeded || st.QR != nil {
		t.Errorf("late event mutated finished state: seq=%d state=%q qr=%v", st.Seq, st.State, st.QR)
	}

	// Bridge-initiated clean close: state stays closed, no error.
	st2 := newSessionState()
	beginRun(&st2, base, "login")
	eventAt(&st2, "connecting", nil, base.Add(time.Second))
	eventAt(&st2, "closed", nil, base.Add(time.Second))
	applyExit(&st2, 0, base.Add(2*time.Second))
	if st2.State != StateClosed || st2.Error != nil || st2.Running {
		t.Errorf("closed+exit0 wrong: state=%q err=%+v running=%v", st2.State, st2.Error, st2.Running)
	}

	// Exit without closed and non-zero -> exited + process_exit error.
	st3 := newSessionState()
	beginRun(&st3, base, "login")
	eventAt(&st3, "connecting", nil, base.Add(time.Second))
	applyExit(&st3, 3, base.Add(2*time.Second))
	if st3.State != StateExited || st3.Error == nil || st3.Error.Code != "process_exit" || st3.ExitCode == nil || *st3.ExitCode != 3 {
		t.Errorf("nonzero exit wrong: state=%q err=%+v exit=%v", st3.State, st3.Error, st3.ExitCode)
	}

	// Explicit bridge error survives a clean exit; closed doesn't mask it.
	st4 := newSessionState()
	beginRun(&st4, base, "login")
	eventAt(&st4, "error", map[string]any{"code": "authorization_tls"}, base.Add(time.Second))
	if st4.State != StateError || st4.Error == nil || st4.Error.Code != "authorization_tls" {
		t.Fatalf("error event wrong: %+v", st4)
	}
	eventAt(&st4, "closed", nil, base.Add(2*time.Second))
	applyExit(&st4, 0, base.Add(3*time.Second))
	if st4.State != StateError || st4.Error == nil || st4.Error.Code != "authorization_tls" {
		t.Errorf("error state overwritten on closed/exit: state=%q err=%+v", st4.State, st4.Error)
	}

	// Expired and unbound transitions clear credentials but keep their reason.
	st5 := newSessionState()
	beginRun(&st5, base, "login")
	eventAt(&st5, "authorized", map[string]any{"expiresAt": float64(10), "idLastFour": "1234"}, base.Add(time.Second))
	eventAt(&st5, "expired", nil, base.Add(2*time.Second))
	if st5.State != StateExpired || st5.Authorized != nil || st5.QR != nil {
		t.Errorf("expired state wrong: %+v", st5)
	}
	eventAt(&st5, "closed", nil, base.Add(3*time.Second))
	applyExit(&st5, 0, base.Add(4*time.Second))
	if st5.State != StateExpired {
		t.Errorf("expired should survive closed+exit0, got %q", st5.State)
	}
	st6 := newSessionState()
	beginRun(&st6, base, "login")
	eventAt(&st6, "authorized", map[string]any{"expiresAt": float64(10)}, base.Add(time.Second))
	eventAt(&st6, "unbound", nil, base.Add(2*time.Second))
	if st6.State != StateLoginNeeded || st6.Authorized != nil {
		t.Errorf("unbound state wrong: %+v", st6)
	}
}

func TestSessionReducerStopAndLogout(t *testing.T) {
	base := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	for _, logout := range []bool{false, true} {
		st := newSessionState()
		beginRun(&st, base, "login")
		eventAt(&st, "connecting", nil, base.Add(time.Second))
		eventAt(&st, "qr", map[string]any{"image": qrImage(), "expiresAt": float64(99)}, base.Add(2*time.Second))
		markStopping(&st, base.Add(3*time.Second), logout)
		if st.State != StateStopping {
			t.Fatalf("markStopping state=%q", st.State)
		}
		wantReason := "stop"
		if logout {
			wantReason = "logout"
		}
		if st.StopReason != wantReason {
			t.Errorf("StopReason=%q, want %q", st.StopReason, wantReason)
		}
		eventAt(&st, "closed", nil, base.Add(4*time.Second))
		if st.State != StateStopping {
			t.Errorf("closed during stopping must keep stopping, got %q", st.State)
		}
		applyExit(&st, 0, base.Add(5*time.Second))
		if st.State != StateStopped || st.Running || st.StopReason != wantReason || st.QR != nil {
			t.Errorf("final stop state wrong: state=%q running=%v reason=%q", st.State, st.Running, st.StopReason)
		}
		if st.ExitCode == nil || *st.ExitCode != 0 || st.ExitedAt == "" {
			t.Errorf("exit metadata missing: %+v", st.ExitCode)
		}
		seq := st.Seq
		eventAt(&st, "published", map[string]any{"name": "x"}, base.Add(6*time.Second))
		if st.Seq != seq || st.State != StateStopped {
			t.Errorf("late event after stopped mutated state")
		}
	}

	// An error during stopping is recorded but doesn't replace the stopping flow.
	st := newSessionState()
	beginRun(&st, base, "login")
	markStopping(&st, base.Add(time.Second), true)
	eventAt(&st, "error", map[string]any{"code": "logout_failed"}, base.Add(2*time.Second))
	if st.State != StateStopping || st.Error == nil || st.Error.Code != "logout_failed" {
		t.Errorf("error during stopping wrong: state=%q err=%+v", st.State, st.Error)
	}
	applyExit(&st, 0, base.Add(3*time.Second))
	if st.State != StateStopped || st.Error == nil {
		t.Errorf("stopped after logout_failed should keep error visible: %+v", st)
	}
}

func TestSessionReducerPublicationRetryAndInfoEvents(t *testing.T) {
	base := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	st := newSessionState()
	beginRun(&st, base, "login")
	eventAt(&st, "connecting", nil, base.Add(time.Second))
	eventAt(&st, "authorized", map[string]any{"expiresAt": float64(100)}, base.Add(2*time.Second))
	eventAt(&st, "network", map[string]any{"host": "192.168.1.20"}, base.Add(3*time.Second))
	eventAt(&st, "discovery_status", map[string]any{"interfaces": 2, "listeners": 0, "advertisers": 0}, base.Add(4*time.Second))
	eventAt(&st, "status", map[string]any{"phone": map[string]any{"connected": true}}, base.Add(5*time.Second))
	if st.State != StateAuthorized {
		t.Errorf("informational events must not change state, got %q", st.State)
	}
	if st.Network["host"] != "192.168.1.20" || st.Discovery["interfaces"] == nil || st.Phone["phone"] == nil {
		t.Errorf("informational payloads not stored: network=%v discovery=%v phone=%v", st.Network, st.Discovery, st.Phone)
	}
	eventAt(&st, "publication_retry", map[string]any{"code": "discovery_timeout"}, base.Add(6*time.Second))
	if st.State != StatePublishing || st.PublicationRetry == nil || st.PublicationRetry.Count != 1 || st.PublicationRetry.Code != "discovery_timeout" {
		t.Fatalf("publication_retry state wrong: %+v retry=%+v", st, st.PublicationRetry)
	}
	eventAt(&st, "publication_retry", map[string]any{"code": "discovery_timeout"}, base.Add(7*time.Second))
	if st.PublicationRetry.Count != 2 {
		t.Errorf("retry count=%d, want 2", st.PublicationRetry.Count)
	}
	eventAt(&st, "published", map[string]any{"name": "NAS", "dfsReady": true}, base.Add(8*time.Second))
	if st.State != StatePublished || st.Published == nil || !st.Published.DFSReady || st.PublicationRetry != nil || st.Error != nil {
		t.Errorf("published after retry wrong: %+v retry=%+v", st, st.PublicationRetry)
	}
}

func TestCloneStateNonNilSlicesAndIndependence(t *testing.T) {
	st := newSessionState()
	clone := cloneState(st)
	if clone.Events == nil || clone.StderrTail == nil {
		t.Fatalf("empty slices must be non-nil: events=%v stderr=%v", clone.Events, clone.StderrTail)
	}
	raw, err := json.Marshal(SessionView{SessionState: clone, Protocol: ProtocolInfo{DataDir: "/x"}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	s := string(raw)
	if !strings.Contains(s, `"events":[]`) || !strings.Contains(s, `"stderrTail":[]`) {
		t.Errorf("session JSON should contain empty arrays, got: %s", s)
	}

	// Mutating the clone must not affect the original (pointers and slices copied).
	st.State = StateAwaitingScan
	st.QR = &QRState{Image: "abc", ExpiresAt: 5}
	st.Events = append(st.Events, EventRecord{Seq: 1, Event: "qr"})
	st.StderrTail = append(st.StderrTail, "line")
	c := cloneState(st)
	c.QR.ExpiresAt = 999
	c.Events[0].Event = "changed"
	c.StderrTail[0] = "changed"
	if st.QR.ExpiresAt != 5 || st.Events[0].Event != "qr" || st.StderrTail[0] != "line" {
		t.Errorf("clone shares mutable state with the original")
	}
}

func TestSanitizeEventData(t *testing.T) {
	data := map[string]any{
		"token":         "tok-abc",
		"refresh_token": "rt-abc",
		"password":      "hunter2",
		"nested": map[string]any{
			"password": "inner", "secret": "s", "cookie": "c", "ok": "value",
		},
		"accountKey":  "hash-not-secret",
		"idLastFour":  "8869",
		"dfsReady":    true,
		"note":        "Authorization: Bearer abc.def token=leaked",
		"long":        strings.Repeat("x", 900),
		"image":       "QUJD",
		"list":        []any{"a", map[string]any{"access_token": "at"}},
		"qrImageData": "ignored",
	}
	out := sanitizeEventData("status", data)
	if out["token"] != "[redacted]" || out["refresh_token"] != "[redacted]" || out["password"] != "[redacted]" {
		t.Errorf("top-level secrets not redacted: %v", out)
	}
	nested, _ := out["nested"].(map[string]any)
	if nested["password"] != "[redacted]" || nested["secret"] != "[redacted]" || nested["cookie"] != "[redacted]" || nested["ok"] != "value" {
		t.Errorf("nested secrets wrong: %v", nested)
	}
	if out["accountKey"] != "hash-not-secret" || out["idLastFour"] != "8869" || out["dfsReady"] != true {
		t.Errorf("harmless fields must not be redacted: %v", out)
	}
	note, _ := out["note"].(string)
	if strings.Contains(note, "abc.def") || strings.Contains(note, "leaked") {
		t.Errorf("string secret not redacted: %q", note)
	}
	if l, _ := out["long"].(string); len(l) > 820 {
		t.Errorf("long value not truncated: len=%d", len(l))
	}
	if out["image"] != "QUJD" {
		t.Errorf("image should only be special-cased for qr events: %v", out["image"])
	}
	qrOut := sanitizeEventData("qr", map[string]any{"image": "QUJD", "expiresAt": 123})
	if _, has := qrOut["image"]; has {
		t.Errorf("qr image must be stripped from event history: %v", qrOut)
	}
	if qrOut["imageBytes"] != 4 || qrOut["expiresAt"] != 123 {
		t.Errorf("qr replacement fields wrong: %v", qrOut)
	}
	if sanitizeEventData("status", nil) != nil {
		t.Errorf("nil data should stay nil")
	}
}

func TestBuildBridgeArgsAndEnv(t *testing.T) {
	root := t.TempDir()
	protoDir := filepath.Join(root, "protocol")
	pydeps := filepath.Join(root, "pydeps")
	for _, d := range []string{protoDir, pydeps, filepath.Join(root, "data")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	pub := filepath.Join(root, "public-root.json")
	pubContent := `{"publicKey":"MFkw-test"}`
	if err := os.WriteFile(pub, []byte(pubContent+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	info := ProtocolInfo{
		Python: "python", ProtocolDir: protoDir, Script: filepath.Join(protoDir, "ui_bridge.py"),
		DataDir: filepath.Join(root, "data"), Pydeps: []string{pydeps}, PublicRoot: pub,
		ExtraArgs: []string{"--settings-file", `C:\My Data\state.json`},
	}
	args := buildBridgeArgs(info, false, false)
	want := []string{"-B", "-u", "-X", "utf8", info.Script, "--root", info.DataDir, "--settings-file", `C:\My Data\state.json`}
	if strings.Join(args, "\x00") != strings.Join(want, "\x00") {
		t.Errorf("login args=%q, want %q", args, want)
	}
	resume := buildBridgeArgs(info, true, false)
	if strings.Join(resume[len(resume)-3:], " ") != "--resume-only --settings-file C:\\My Data\\state.json" {
		t.Errorf("resume args tail wrong: %q", resume)
	}
	logout := buildBridgeArgs(info, false, true)
	if logout[len(logout)-3] != "--logout" {
		t.Errorf("logout flag missing: %q", logout)
	}

	t.Setenv("PENGPAI_PUBLIC_ROOT", "")
	t.Setenv("PYTHONPATH", "")
	env, warnings := buildProtocolEnv(info)
	if len(warnings) != 0 {
		t.Errorf("unexpected env warnings: %v", warnings)
	}
	envMap := map[string]string{}
	for _, kv := range env {
		if i := strings.IndexByte(kv, '='); i > 0 {
			envMap[kv[:i]] = kv[i+1:]
		}
	}
	for k, want := range map[string]string{"GUICANG_FPK_INSTALLATION": "1", "PYTHONUTF8": "1", "PYTHONIOENCODING": "utf-8", "PENGPAI_PUBLIC_ROOT": pubContent} {
		if envMap[k] != want {
			t.Errorf("env %s=%q, want %q", k, envMap[k], want)
		}
	}
	pp := envMap["PYTHONPATH"]
	if !strings.Contains(pp, protoDir) || !strings.Contains(pp, pydeps) {
		t.Errorf("PYTHONPATH=%q should contain protocol dir and pydeps", pp)
	}

	// Inherited PENGPAI_PUBLIC_ROOT is passed through when no file is resolved.
	t.Setenv("PENGPAI_PUBLIC_ROOT", `{"inherited":true}`)
	info2 := info
	info2.PublicRoot = "environment"
	env2, _ := buildProtocolEnv(info2)
	found := false
	for _, kv := range env2 {
		if kv == `PENGPAI_PUBLIC_ROOT={"inherited":true}` {
			found = true
		}
	}
	if !found {
		t.Errorf("inherited PENGPAI_PUBLIC_ROOT not passed through")
	}
	// An explicit file overrides the inherited env.
	env3, _ := buildProtocolEnv(info)
	override := false
	for _, kv := range env3 {
		if kv == "PENGPAI_PUBLIC_ROOT="+pubContent {
			override = true
		}
		if strings.HasPrefix(kv, "PENGPAI_PUBLIC_ROOT=") && kv != "PENGPAI_PUBLIC_ROOT="+pubContent {
			t.Errorf("explicit public-root file did not override inherited env: %q", kv)
		}
	}
	if !override {
		t.Errorf("explicit public-root value missing from env")
	}
	// Missing file yields a warning but does not break env construction.
	info4 := info
	info4.PublicRoot = filepath.Join(root, "missing.json")
	_, w4 := buildProtocolEnv(info4)
	if len(w4) == 0 {
		t.Errorf("missing public-root file should warn")
	}
}

func TestProtocolDiscoveryWithoutRuntime(t *testing.T) {
	empty := t.TempDir()
	info := discoverProtocol(SessionConfig{
		Python: "definitely-not-a-real-python-binary-xyz", ProtocolDir: filepath.Join(empty, "protocol"),
		DataDir: filepath.Join(empty, "protocol-data"), ExeDir: empty, Cwd: empty,
	})
	if info.Available {
		t.Errorf("protocol should not be available: %+v", info)
	}
	if info.Python != "" || info.Script != "" || info.Missing == "" {
		t.Errorf("missing fields populated wrongly: %+v", info)
	}
	if !strings.Contains(info.unavailableMessage(), "Python") || !strings.Contains(info.unavailableMessage(), "ui_bridge.py") {
		t.Errorf("unavailableMessage should name both missing pieces: %q", info.unavailableMessage())
	}
	// A bundle-style layout is discovered automatically.
	appDir := t.TempDir()
	proto := filepath.Join(appDir, "protocol")
	if err := os.MkdirAll(proto, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proto, "ui_bridge.py"), []byte("pass\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pub := filepath.Join(proto, "public-root.json")
	if err := os.WriteFile(pub, []byte(`{"publicKey":"x"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	info2 := discoverProtocol(SessionConfig{Python: os.Args[0], ProtocolDir: proto, DataDir: filepath.Join(appDir, "data"), ExeDir: appDir, Cwd: appDir})
	if info2.Script != filepath.Join(proto, "ui_bridge.py") || info2.PublicRoot == "" {
		t.Errorf("explicit protocol dir not resolved: %+v", info2)
	}
}
