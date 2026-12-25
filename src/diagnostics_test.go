package main

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func TestSessionReducerStructuredDiagnostics(t *testing.T) {
	base := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	st := newSessionState()
	beginRun(&st, base, "login")
	applyEvent(&st, "connecting", nil, base.Add(time.Second))

	// 1.1.45 error event: structured detail object, status, nested errno.
	applyEvent(&st, "error", map[string]any{
		"code": "network_error",
		"detail": map[string]any{
			"type": "OSError", "text": "network_unreachable", "errno": float64(10051),
			"stack": "native_udp_server_py_1", "token": "faultsecret", "password": "hunter2",
		},
		"status": float64(502),
	}, base.Add(2*time.Second))
	if st.Error == nil || st.Error.Code != "network_error" {
		t.Fatalf("error not recorded: %+v", st.Error)
	}
	detail, ok := st.Error.Detail.(map[string]any)
	if !ok {
		t.Fatalf("structured detail not preserved: %#v", st.Error.Detail)
	}
	if detail["type"] != "OSError" || detail["text"] != "network_unreachable" || detail["stack"] != "native_udp_server_py_1" {
		t.Errorf("structured detail fields wrong: %#v", detail)
	}
	if detail["token"] != "[redacted]" || detail["password"] != "[redacted]" {
		t.Errorf("structured detail secrets not redacted: %#v", detail)
	}
	if e, ok := st.Error.Errno.(float64); !ok || e != 10051 {
		t.Errorf("nested detail.errno not surfaced as Error.Errno: %#v", st.Error.Errno)
	}
	if s, ok := st.Error.Status.(float64); !ok || s != 502 {
		t.Errorf("error status not preserved: %#v", st.Error.Status)
	}

	// Top-level errno wins over the nested value (legacy bridges may send both).
	st2 := newSessionState()
	beginRun(&st2, base, "login")
	applyEvent(&st2, "error", map[string]any{"code": "network_error", "message": "token=msgsecret boom", "detail": "plain string token=strsecret", "errno": float64(10060)}, base.Add(time.Second))
	if st2.Error == nil || st2.Error.Errno != float64(10060) {
		t.Fatalf("top-level errno wrong: %+v", st2.Error)
	}
	if s, ok := st2.Error.Detail.(string); !ok || !strings.Contains(s, "[redacted]") || strings.Contains(s, "strsecret") {
		t.Errorf("legacy string detail not sanitized: %#v", st2.Error.Detail)
	}
	if strings.Contains(st2.Error.Message, "msgsecret") || !strings.Contains(st2.Error.Message, "[redacted]") {
		t.Errorf("error message not sanitized: %q", st2.Error.Message)
	}

	// diagnostic_error events accumulate in a bounded, sanitized faults ring.
	for i := 1; i <= 25; i++ {
		applyEvent(&st, "diagnostic_error", map[string]any{
			"code":   "fault-" + itoa(i),
			"detail": map[string]any{"exit": float64(i), "token": "diagsecret" + itoa(i)},
		}, base.Add(time.Duration(10+i)*time.Second))
	}
	if len(st.Faults) != maxDiagnosticFaults {
		t.Fatalf("faults len=%d, want bounded %d", len(st.Faults), maxDiagnosticFaults)
	}
	if st.Faults[len(st.Faults)-1].Code != "fault-25" || st.Faults[0].Code != "fault-6" {
		t.Errorf("faults ring window wrong: first=%q last=%q", st.Faults[0].Code, st.Faults[len(st.Faults)-1].Code)
	}
	fd, _ := st.Faults[len(st.Faults)-1].Detail.(map[string]any)
	if fd["token"] != "[redacted]" || fd["exit"] != float64(25) {
		t.Errorf("fault detail not sanitized/preserved: %#v", fd)
	}

	// storage_trace events keep a separate bounded sanitized ring.
	for i := 1; i <= 25; i++ {
		applyEvent(&st, "storage_trace", map[string]any{"trace": map[string]any{
			"seq": float64(i), "stage": "dfs_requested", "attempt": float64(i),
			"device": "a1b2c3d4e5f6", "password": "tracehunter",
		}}, base.Add(time.Duration(40+i)*time.Second))
	}
	if len(st.StorageTraces) != maxStorageTraces {
		t.Fatalf("storage traces len=%d, want bounded %d", len(st.StorageTraces), maxStorageTraces)
	}
	lastTrace := st.StorageTraces[len(st.StorageTraces)-1].Trace
	if lastTrace["stage"] != "dfs_requested" || lastTrace["password"] != "[redacted]" || lastTrace["device"] != "a1b2c3d4e5f6" {
		t.Errorf("storage trace not sanitized/preserved: %#v", lastTrace)
	}

	// Both event kinds stay in the general event ring too.
	seenDiag, seenTrace := false, false
	for _, ev := range st.Events {
		switch ev.Event {
		case "diagnostic_error":
			seenDiag = true
		case "storage_trace":
			seenTrace = true
		}
	}
	if !seenDiag || !seenTrace {
		t.Errorf("diagnostic events missing from session event ring: diag=%v trace=%v", seenDiag, seenTrace)
	}

	// 1.1.45 status events carry the device computerIds list at the top level
	// alongside the phone map; the sanitized status payload keeps both.
	applyEvent(&st, "status", map[string]any{
		"phone":       map[string]any{"state": "waiting", "computerIds": []any{"old-cached"}},
		"computerIds": []any{"a1b2c3d4e5f6", "b2c3d4e5f6a1"},
	}, base.Add(70*time.Second))
	if st.Phone == nil {
		t.Fatalf("status payload dropped")
	}
	ids, ok := st.Phone["computerIds"].([]any)
	if !ok || len(ids) != 2 || ids[0] != "a1b2c3d4e5f6" {
		t.Errorf("status computerIds not preserved in session.phone: %#v", st.Phone)
	}
	phone, _ := st.Phone["phone"].(map[string]any)
	if phone == nil || phone["state"] != "waiting" {
		t.Errorf("status phone map not preserved: %#v", st.Phone)
	}

	// cloneState copies the new slices independently.
	clone := cloneState(st)
	clone.Faults[0].Code = "changed"
	clone.StorageTraces[0].Trace = map[string]any{"stage": "changed"}
	if st.Faults[0].Code == "changed" || st.StorageTraces[0].Trace["stage"] == "changed" {
		t.Errorf("clone shares faults/storageTraces slices with original")
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func TestStructuredFaultEventsReachSessionAPILogsAndDiagnostics(t *testing.T) {
	lister := func() ([]LANAddress, error) {
		return []LANAddress{
			{Interface: "Ethernet", Index: 5, IP: "192.168.40.5", PrefixLength: 24, CIDR: "192.168.40.5/24", RFC1918: true},
			{Interface: "WLAN", Index: 14, IP: "10.0.0.7", PrefixLength: 24, CIDR: "10.0.0.7/24", RFC1918: true},
		}, nil
	}
	h := newRecoveryHarness(t, "diagnostics_145", []time.Duration{30 * time.Millisecond}, 10*time.Minute, lister)
	if err := h.m.Start(false); err != nil {
		t.Fatalf("Start: %v", err)
	}
	snap := waitForSessionView(t, h.m, "1.1.45 diagnostic events reduced", 15*time.Second, func(v SessionView) bool {
		return !v.Running && v.Error != nil && v.Error.Code == "network_error"
	})
	// Structured error detail + nested errno + top-level status.
	detail, ok := snap.Error.Detail.(map[string]any)
	if !ok || detail["type"] != "OSError" || detail["text"] != "network_unreachable" {
		t.Errorf("error detail not structured in snapshot: %#v", snap.Error.Detail)
	}
	if e, ok := snap.Error.Errno.(float64); !ok || e != 10051 {
		t.Errorf("errno missing: %#v", snap.Error.Errno)
	}
	if s, ok := snap.Error.Status.(float64); !ok || s != 502 {
		t.Errorf("status missing: %#v", snap.Error.Status)
	}
	if len(snap.Faults) != 1 || snap.Faults[0].Code != "listener_exit" {
		t.Fatalf("diagnostic_error faults missing in snapshot: %+v", snap.Faults)
	}
	fd, _ := snap.Faults[0].Detail.(map[string]any)
	if fd["exit"] != float64(1) || fd["token"] != "[redacted]" {
		t.Errorf("fault detail wrong/sanitized: %#v", fd)
	}
	if len(snap.StorageTraces) != 1 || snap.StorageTraces[0].Trace["stage"] != "dfs_requested" {
		t.Fatalf("storage_trace missing in snapshot: %+v", snap.StorageTraces)
	}
	if snap.StorageTraces[0].Trace["password"] != "[redacted]" {
		t.Errorf("storage trace secret not redacted: %#v", snap.StorageTraces[0].Trace)
	}
	// Not authorized: no automatic retry and no secret in the JSON snapshot.
	if snap.Recovery.RestartCount != 0 || snap.Recovery.GaveUp {
		t.Errorf("unexpected recovery after never-authorized diagnostic run: %+v", snap.Recovery)
	}
	rawSnap, _ := json.Marshal(snap)
	for _, secret := range []string{"diagsecret", "tracehunter", "faultsecret"} {
		if strings.Contains(string(rawSnap), secret) {
			t.Errorf("session snapshot leaked %q: %s", secret, rawSnap)
		}
	}
	// Backend log: sanitized diagnostic_error/storage_trace/error lines.
	rawLog, err := os.ReadFile(h.logPath)
	if err != nil {
		t.Fatal(err)
	}
	logText := string(rawLog)
	for _, want := range []string{
		`protocol event=diagnostic_error state=starting code="listener_exit"`,
		`protocol event=storage_trace state=starting trace=`,
		`"stage":"dfs_requested"`,
		`protocol event=error state=error code="network_error"`,
		`"type":"OSError"`,
		`errno=10051`,
		`status=502`,
	} {
		if !strings.Contains(logText, want) {
			t.Errorf("backend log missing %q\n--- log ---\n%s", want, logText)
		}
	}
	for _, secret := range []string{"diagsecret", "tracehunter", "faultsecret"} {
		if strings.Contains(logText, secret) {
			t.Errorf("backend log leaked %q:\n%s", secret, logText)
		}
	}
	if !strings.Contains(logText, "[redacted]") {
		t.Errorf("backend log missing redaction marker:\n%s", logText)
	}

	// API: diagnostics view carries interfaces/hosts, target hosts, protocol
	// error/recovery/faults/traces, and SMB/backup-root projections.
	app, srv, _ := newTestServer(t, nil)
	app.session = h.m
	app.smb = newSMBRuntime(app.cfg, nil)
	c := newTestClient(t, srv)
	status, view, _ := c.json(http.MethodGet, "/api/v1/network/diagnostics", nil)
	if status != http.StatusOK {
		t.Fatalf("diagnostics status=%d body=%v", status, view)
	}
	hosts, _ := view["hosts"].([]any)
	if len(hosts) != 2 || hosts[0] != "192.168.40.5" || hosts[1] != "10.0.0.7" {
		t.Errorf("diagnostics hosts=%v", view["hosts"])
	}
	if _, ok := view["interfaces"].([]any); !ok {
		t.Errorf("diagnostics interfaces missing: %v", view["interfaces"])
	}
	disc, _ := view["discovery"].(map[string]any)
	if disc["mode"] != "auto" || disc["source"] != "interfaces" {
		t.Errorf("diagnostics discovery=%v", disc)
	}
	proto, _ := view["protocol"].(map[string]any)
	if proto == nil {
		t.Fatalf("diagnostics protocol missing: %v", view)
	}
	if proto["state"] != StateExited || proto["running"] != false {
		t.Errorf("diagnostics protocol state=%v running=%v", proto["state"], proto["running"])
	}
	terr, _ := proto["error"].(map[string]any)
	if terr["code"] != "network_error" {
		t.Errorf("diagnostics protocol error=%v", proto["error"])
	}
	tdetail, _ := terr["detail"].(map[string]any)
	if tdetail["type"] != "OSError" || tdetail["token"] != "[redacted]" {
		t.Errorf("diagnostics protocol error.detail=%v", terr["detail"])
	}
	thosts, _ := proto["targetHosts"].([]any)
	if len(thosts) != 2 || thosts[0] != "192.168.40.5" {
		t.Errorf("diagnostics targetHosts=%v", proto["targetHosts"])
	}
	rec, _ := proto["recovery"].(map[string]any)
	if rec == nil || rec["maxRestarts"] != float64(1) {
		t.Errorf("diagnostics recovery=%v", proto["recovery"])
	}
	faults, _ := proto["faults"].([]any)
	traces, _ := proto["storageTraces"].([]any)
	if len(faults) != 1 || len(traces) != 1 {
		t.Errorf("diagnostics faults=%v traces=%v", proto["faults"], proto["storageTraces"])
	}
	smb, _ := view["smb"].(map[string]any)
	if smb == nil {
		t.Errorf("diagnostics smb missing: %v", view["smb"])
	} else if _, ok := smb["root"]; !ok {
		t.Errorf("diagnostics smb.root missing: %v", smb)
	}
	fw, _ := view["firewall"].(map[string]any)
	if fw == nil || fw["checked"] != false {
		t.Errorf("diagnostics firewall should be honest about not being checked: %v", view["firewall"])
	}
	rawView, _ := json.Marshal(view)
	for _, secret := range []string{"diagsecret", "tracehunter", "faultsecret"} {
		if strings.Contains(string(rawView), secret) {
			t.Errorf("diagnostics API leaked %q", secret)
		}
	}

	// Capabilities advertise the new endpoint/feature.
	cStatus, caps, _ := c.json(http.MethodGet, "/api/v1/capabilities", nil)
	if cStatus != http.StatusOK {
		t.Fatalf("capabilities status=%d", cStatus)
	}
	eps, _ := caps["endpoints"].([]any)
	found := false
	for _, ep := range eps {
		if s, _ := ep.(string); s == "GET /api/v1/network/diagnostics" {
			found = true
		}
	}
	if !found {
		t.Errorf("capabilities endpoints missing network diagnostics: %v", eps)
	}
	features, _ := caps["features"].(map[string]any)
	if features["networkDiagnostics"] != true || features["autoRecovery"] != true {
		t.Errorf("capabilities features missing new flags: %v", features)
	}
}
