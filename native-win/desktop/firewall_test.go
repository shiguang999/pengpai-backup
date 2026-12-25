//go:build windows

package main

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"
)

func verifiedRulesFor(plan firewallPlan) []firewallVerifiedRule {
	out := make([]firewallVerifiedRule, 0, len(plan.Rules))
	for _, r := range plan.Rules {
		out = append(out, firewallVerifiedRule{Name: r.Name, Program: r.Program, Protocol: r.Protocol, LocalPort: r.LocalPort})
	}
	return out
}

func TestBuildFirewallPlan(t *testing.T) {
	exeDir := `C:\Apps\Pengpai`
	plan := buildFirewallPlan(exeDir, `C:\Data\Pengpai`)
	if len(plan.Rules) != 3 {
		t.Fatalf("plan has %d rules, want 3", len(plan.Rules))
	}
	type want struct {
		name, program, protocol, port string
	}
	wants := []want{
		{firewallRuleSMB, filepath.Join(exeDir, "pengpai-smbd.exe"), "TCP", "1445"},
		{firewallRuleKCP, filepath.Join(exeDir, "runtime", "python.exe"), "UDP", "49520"},
		{firewallRuleMDNS, filepath.Join(exeDir, "runtime", "python.exe"), "UDP", "5353"},
	}
	for i, w := range wants {
		got := plan.Rules[i]
		if got.Name != w.name || got.Program != w.program || got.Protocol != w.protocol || got.LocalPort != w.port {
			t.Errorf("rule[%d] = %+v, want %+v", i, got, w)
		}
		if got.DisplayName == "" || got.Description == "" {
			t.Errorf("rule[%d] is missing a display name or description", i)
		}
	}
	// The web service on 8080 is loopback-only and must never be added here.
	for _, r := range plan.Rules {
		if r.LocalPort == "8080" {
			t.Errorf("plan must not include the loopback web port: %+v", r)
		}
	}
}

func TestFirewallPlanMissingPrograms(t *testing.T) {
	dir := t.TempDir()
	plan := buildFirewallPlan(dir, filepath.Join(dir, "data"))
	if got := plan.missingPrograms(); len(got) != 2 {
		t.Fatalf("missingPrograms = %v, want 2 unique paths", got)
	}
	if err := os.MkdirAll(filepath.Join(dir, "runtime"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"pengpai-smbd.exe", filepath.Join("runtime", "python.exe")} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := plan.missingPrograms(); len(got) != 0 {
		t.Fatalf("missingPrograms = %v, want none after creating files", got)
	}
}

// TestFirewallApplyScriptDryRun is the pure command-builder test: it inspects
// the generated PowerShell without ever executing it or touching the firewall.
func TestFirewallApplyScriptDryRun(t *testing.T) {
	dir := t.TempDir()
	exeDir := filepath.Join(dir, "Program Files", "O'Brien", "Pengpai")
	dataDir := filepath.Join(dir, "data")
	plan := buildFirewallPlan(exeDir, dataDir)
	resultPath := filepath.Join(dataDir, "O'Brien-result.json")

	script, encoded, params := firewallScriptForPlan(plan, resultPath)

	for _, needle := range []string{
		"$ErrorActionPreference = 'Stop'",
		"Remove-NetFirewallRule -Name $d.Name -ErrorAction SilentlyContinue",
		"New-NetFirewallRule -Name $d.Name -DisplayName $d.DisplayName -Direction Inbound -Action Allow -Profile Any -Program $d.Program -Protocol $d.Protocol -LocalPort $d.LocalPort -Enabled True -Description $d.Description -ErrorAction Stop",
		"Get-NetFirewallRule -Name $d.Name",
		"Get-NetFirewallApplicationFilter",
		"Get-NetFirewallPortFilter",
		"规则校验失败",
		"$result.ok = $true",
	} {
		if !strings.Contains(script, needle) {
			t.Errorf("apply script is missing %q", needle)
		}
	}
	// Remove must come before New so existing rules are replaced.
	if strings.Index(script, "Remove-NetFirewallRule") > strings.Index(script, "New-NetFirewallRule") {
		t.Error("Remove-NetFirewallRule must precede New-NetFirewallRule")
	}
	for _, r := range plan.Rules {
		if !strings.Contains(script, "Name = "+psQuote(r.Name)) {
			t.Errorf("apply script is missing rule name %q", r.Name)
		}
		if !strings.Contains(script, "Program = "+psQuote(r.Program)) {
			t.Errorf("apply script is missing program %q", r.Program)
		}
		if !strings.Contains(script, "Protocol = "+psQuote(r.Protocol)) || !strings.Contains(script, "LocalPort = "+psQuote(r.LocalPort)) {
			t.Errorf("apply script is missing protocol/port for %s", r.Name)
		}
	}
	// A single quote in a path must be doubled inside the PowerShell literal.
	if !strings.Contains(script, "O''Brien") {
		t.Error("single quotes were not escaped in the generated PowerShell")
	}
	if !strings.Contains(script, psQuote(resultPath)) {
		t.Error("result path is not embedded as a PowerShell literal")
	}

	// The encoded command must decode back to exactly the script.
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatalf("encoded command is not base64: %v", err)
	}
	if len(raw)%2 != 0 {
		t.Fatalf("encoded command has odd byte length %d", len(raw))
	}
	u := make([]uint16, len(raw)/2)
	for i := range u {
		u[i] = uint16(raw[2*i]) | uint16(raw[2*i+1])<<8
	}
	if decoded := string(utf16.Decode(u)); decoded != script {
		t.Error("encoded command does not decode to the generated script")
	}
	if !strings.HasPrefix(params, "-NoProfile -NonInteractive -ExecutionPolicy Bypass -WindowStyle Hidden -EncodedCommand ") {
		t.Errorf("unexpected parameters prefix: %q", params)
	}
	if !strings.HasSuffix(params, encoded) {
		t.Error("parameters do not end with the encoded command")
	}
	if strings.ContainsAny(encoded, " \t\r\n") {
		t.Error("encoded command must be a single token")
	}
}

func TestFirewallDetectScriptIsReadOnly(t *testing.T) {
	plan := buildFirewallPlan(`C:\Apps\Pengpai`, `C:\Data\Pengpai`)
	resultPath := filepath.Join(`C:\Data\Pengpai`, "detect.json")
	script := buildFirewallDetectScript(plan, resultPath)
	if strings.Contains(script, "New-NetFirewallRule") || strings.Contains(script, "Remove-NetFirewallRule") {
		t.Fatal("detect script must not create or remove firewall rules")
	}
	for _, needle := range []string{"Get-NetFirewallRule", "Get-NetFirewallApplicationFilter", "Get-NetFirewallPortFilter", psQuote(resultPath)} {
		if !strings.Contains(script, needle) {
			t.Errorf("detect script is missing %q", needle)
		}
	}
}

func TestFirewallConsentRoundTrip(t *testing.T) {
	dir := t.TempDir()
	plan := buildFirewallPlan(filepath.Join(dir, "app"), dir)
	if _, ok := readFirewallConsent(plan); ok {
		t.Fatal("consent must be invalid when the file does not exist")
	}
	rules := verifiedRulesFor(plan)
	if err := writeFirewallConsent(plan, rules); err != nil {
		t.Fatalf("writeFirewallConsent: %v", err)
	}
	c, ok := readFirewallConsent(plan)
	if !ok {
		t.Fatal("consent written from verified rules must validate")
	}
	if c.Version != firewallConsentVersion || c.VerifiedAt == "" || len(c.Rules) != 3 {
		t.Fatalf("unexpected consent: %+v", c)
	}

	// A different install (exe dir changed) invalidates the consent.
	moved := buildFirewallPlan(filepath.Join(dir, "elsewhere"), dir)
	if _, ok := readFirewallConsent(moved); ok {
		t.Fatal("consent must be invalid after the install directory changes")
	}

	// BOM-prefixed JSON (as written by Windows PowerShell) is accepted.
	path := firewallConsentPath(dir)
	raw, _ := os.ReadFile(path)
	if err := os.WriteFile(path, append([]byte{0xEF, 0xBB, 0xBF}, raw...), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := readFirewallConsent(plan); !ok {
		t.Fatal("BOM-prefixed consent must be accepted")
	}

	// Tampered/incomplete consent is rejected.
	var tampered firewallConsent
	_ = json.Unmarshal(raw, &tampered)
	tampered.Version = 2
	bad, _ := json.Marshal(tampered)
	_ = os.WriteFile(path, bad, 0o644)
	if _, ok := readFirewallConsent(plan); ok {
		t.Fatal("consent with an unknown version must be rejected")
	}
	tampered.Version = firewallConsentVersion
	tampered.Rules = tampered.Rules[:2]
	bad, _ = json.Marshal(tampered)
	_ = os.WriteFile(path, bad, 0o644)
	if _, ok := readFirewallConsent(plan); ok {
		t.Fatal("consent with a missing rule must be rejected")
	}
	_ = os.WriteFile(path, []byte("{not json"), 0o644)
	if _, ok := readFirewallConsent(plan); ok {
		t.Fatal("malformed consent JSON must be rejected")
	}
}

func TestVerifyFirewallRules(t *testing.T) {
	plan := buildFirewallPlan(`C:\Apps\Pengpai`, `C:\Data\Pengpai`)
	rules := verifiedRulesFor(plan)
	if err := verifyFirewallRules(plan, rules); err != nil {
		t.Fatalf("verifyFirewallRules rejected matching rules: %v", err)
	}
	// Case-insensitive comparison for paths, protocol and name.
	alt := append([]firewallVerifiedRule(nil), rules...)
	alt[0].Program = `c:\apps\pengpai\PENGPAI-SMBD.EXE`
	alt[1].Protocol = "udp"
	if err := verifyFirewallRules(plan, alt); err != nil {
		t.Fatalf("verifyFirewallRules should be case-insensitive: %v", err)
	}
	if err := verifyFirewallRules(plan, rules[:2]); err == nil {
		t.Fatal("verifyFirewallRules accepted a missing rule")
	}
	wrongPort := append([]firewallVerifiedRule(nil), rules...)
	wrongPort[2].LocalPort = "5354"
	if err := verifyFirewallRules(plan, wrongPort); err == nil {
		t.Fatal("verifyFirewallRules accepted a wrong UDP port")
	}
	wrongProgram := append([]firewallVerifiedRule(nil), rules...)
	wrongProgram[0].Program = `C:\Other\pengpai-smbd.exe`
	if err := verifyFirewallRules(plan, wrongProgram); err == nil {
		t.Fatal("verifyFirewallRules accepted a different program path")
	}
}

func TestReadFirewallApplyResult(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "result.json")

	arrayDoc := `{"ok":true,"error":"","at":"2026-01-01T00:00:00Z","rules":[{"name":"a","program":"C:\\x.exe","protocol":"TCP","localPort":"1445"},{"name":"b","program":"C:\\y.exe","protocol":"UDP","localPort":"49520"}]}`
	if err := os.WriteFile(path, append([]byte{0xEF, 0xBB, 0xBF}, []byte(arrayDoc)...), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := readFirewallApplyResult(path)
	if err != nil || !res.OK || len(res.Rules) != 2 || res.Rules[0].Program != `C:\x.exe` {
		t.Fatalf("unexpected array result: %+v err=%v", res, err)
	}

	singleDoc := `{"ok":true,"rules":{"name":"a","program":"C:\\x.exe","protocol":"TCP","localPort":"1445"}}`
	_ = os.WriteFile(path, []byte(singleDoc), 0o644)
	res, err = readFirewallApplyResult(path)
	if err != nil || len(res.Rules) != 1 || res.Rules[0].Name != "a" {
		t.Fatalf("unexpected single-object result: %+v err=%v", res, err)
	}

	_ = os.WriteFile(path, []byte(`{"ok":false,"error":"boom"}`), 0o644)
	res, err = readFirewallApplyResult(path)
	if err != nil || res.OK || res.Error != "boom" {
		t.Fatalf("unexpected failure result: %+v err=%v", res, err)
	}

	_ = os.WriteFile(path, []byte("not json"), 0o644)
	if _, err := readFirewallApplyResult(path); err == nil {
		t.Fatal("malformed result JSON must fail")
	}
	if _, err := readFirewallApplyResult(filepath.Join(dir, "missing.json")); err == nil {
		t.Fatal("missing result file must fail")
	}
}

func TestPSQuote(t *testing.T) {
	if got, want := psQuote(`C:\O'Brien\it's.exe`), `'C:\O''Brien\it''s.exe'`; got != want {
		t.Fatalf("psQuote = %q, want %q", got, want)
	}
}

func TestFirewallPromptText(t *testing.T) {
	plan := buildFirewallPlan(`C:\Apps\Pengpai`, `C:\Data\Pengpai`)
	text := firewallPromptText(plan, false)
	for _, needle := range []string{
		"是否允许手机连接澎湃备份",
		"UAC",
		"pengpai-smbd.exe",
		"python.exe",
		"TCP 1445",
		"UDP 49520",
		"UDP 5353",
		"选择“否”",
		"手机可能无法发现或连接本机",
	} {
		if !strings.Contains(text, needle) {
			t.Errorf("prompt text is missing %q", needle)
		}
	}
	if strings.Contains(text, "8080") {
		t.Error("prompt text must not mention a firewall rule for the loopback web port")
	}
	again := firewallPromptText(plan, true)
	if !strings.Contains(again, "重新创建/修复") {
		t.Error("already-verified prompt should offer to recreate/repair the rules")
	}
}

// TestFirewallStartupDecisionIgnoresConsentCache encodes the user's
// clarification: every startup must verify the REAL rules; a valid
// firewall-consent.json must never be enough to skip the prompt when the
// actual rules are missing, changed or removed.
func TestFirewallStartupDecisionIgnoresConsentCache(t *testing.T) {
	dir := t.TempDir()
	plan := buildFirewallPlan(filepath.Join(dir, "app"), dir)
	rules := verifiedRulesFor(plan)

	// A valid consent cache exists (as if rules were granted on a previous
	// launch), but the live read-only query finds nothing.
	if err := writeFirewallConsent(plan, rules); err != nil {
		t.Fatalf("writeFirewallConsent: %v", err)
	}
	if _, ok := readFirewallConsent(plan); !ok {
		t.Fatal("precondition: consent cache should validate")
	}
	if firewallStartupDecision(false, nil, plan) {
		t.Fatal("valid consent cache alone must never skip the startup check when actual rules are missing")
	}

	// Rules exist but one was removed / changed / has the wrong port or path.
	if firewallStartupDecision(true, rules[:2], plan) {
		t.Fatal("incomplete actual rules must not skip the prompt")
	}
	wrongPort := append([]firewallVerifiedRule(nil), rules...)
	wrongPort[2].LocalPort = "5354"
	if firewallStartupDecision(true, wrongPort, plan) {
		t.Fatal("actual rules with a changed port must not skip the prompt")
	}
	wrongPath := append([]firewallVerifiedRule(nil), rules...)
	wrongPath[0].Program = `C:\Moved\pengpai-smbd.exe`
	if firewallStartupDecision(true, wrongPath, plan) {
		t.Fatal("actual rules for a different exe path must not skip the prompt")
	}
	wrongProtocol := append([]firewallVerifiedRule(nil), rules...)
	wrongProtocol[1].Protocol = "TCP"
	if firewallStartupDecision(true, wrongProtocol, plan) {
		t.Fatal("actual rules with a changed protocol must not skip the prompt")
	}

	// Only a successful live detection of all three matching rules skips.
	if !firewallStartupDecision(true, rules, plan) {
		t.Fatal("fully matching detected rules must skip the prompt")
	}
	// Detection unavailable/failed -> must not skip (prompt again).
	if firewallStartupDecision(false, rules, plan) {
		t.Fatal("failed detection must not skip the prompt even if stale rules are passed")
	}
}
