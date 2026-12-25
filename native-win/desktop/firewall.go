//go:build windows

// Firewall consent flow for phone connections.
//
// A phone on the same LAN talks to three inbound endpoints on this PC:
//
//	pengpai-smbd.exe            TCP 1445    SMB backup writes
//	runtime\python.exe          UDP 49520   KCP data transport
//	runtime\python.exe          UDP 5353    mDNS discovery
//
// The optional web service on 127.0.0.1:8080 is loopback only and needs no
// firewall rule.  Windows only lets an elevated process add rules, so the
// shell explains the change in a Chinese Yes/No message box and, on Yes, runs
// a single elevated PowerShell (-EncodedCommand) that replaces and verifies
// the three rules.  The user approves the UAC prompt themselves.  A consent
// file is written only after the elevated script verified all three rules.

package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	firewallConsentFileName = "firewall-consent.json"
	firewallResultFileName  = "firewall-apply-result.json"
	firewallConsentVersion  = 1
	firewallApplyTimeout    = 5 * time.Minute

	firewallPortSMB  = "1445"
	firewallPortKCP  = "49520"
	firewallPortMDNS = "5353"
	firewallRuleSMB  = "Pengpai-Phone-SMB-TCP-1445"
	firewallRuleKCP  = "Pengpai-Phone-Python-UDP-49520"
	firewallRuleMDNS = "Pengpai-Phone-Python-UDP-5353"
)

// firewallRule is one inbound allow rule the shell asks Windows to create.
type firewallRule struct {
	Name        string
	DisplayName string
	Program     string
	Protocol    string
	LocalPort   string
	Description string
}

// firewallPlan is the complete, deterministic set of rules for this install.
type firewallPlan struct {
	ExeDir  string
	DataDir string
	Rules   []firewallRule
}

func buildFirewallPlan(exeDir, dataDir string) firewallPlan {
	exeDir = filepath.Clean(exeDir)
	return firewallPlan{
		ExeDir:  exeDir,
		DataDir: filepath.Clean(dataDir),
		Rules: []firewallRule{
			{
				Name:        firewallRuleSMB,
				DisplayName: "澎湃备份 - 手机备份 (SMB TCP 1445)",
				Program:     filepath.Join(exeDir, "pengpai-smbd.exe"),
				Protocol:    "TCP",
				LocalPort:   firewallPortSMB,
				Description: "允许同一局域网内的手机通过 SMB 写入澎湃备份。由澎湃备份桌面版经用户确认创建。",
			},
			{
				Name:        firewallRuleKCP,
				DisplayName: "澎湃备份 - 手机传输 (KCP UDP 49520)",
				Program:     filepath.Join(exeDir, "runtime", "python.exe"),
				Protocol:    "UDP",
				LocalPort:   firewallPortKCP,
				Description: "允许同一局域网内的手机通过 KCP 与本机传输备份数据。由澎湃备份桌面版经用户确认创建。",
			},
			{
				Name:        firewallRuleMDNS,
				DisplayName: "澎湃备份 - 手机发现 (mDNS UDP 5353)",
				Program:     filepath.Join(exeDir, "runtime", "python.exe"),
				Protocol:    "UDP",
				LocalPort:   firewallPortMDNS,
				Description: "允许同一局域网内的手机通过 mDNS 发现本机澎湃备份服务。由澎湃备份桌面版经用户确认创建。",
			},
		},
	}
}

// missingPrograms lists rule programs that do not exist on disk.  Creating a
// firewall rule for a missing program would either fail or silently never
// match, so the shell warns instead of elevating in that case.
func (p firewallPlan) missingPrograms() []string {
	seen := map[string]bool{}
	var missing []string
	for _, r := range p.Rules {
		if seen[r.Program] {
			continue
		}
		seen[r.Program] = true
		if st, err := os.Stat(r.Program); err != nil || st.IsDir() {
			missing = append(missing, r.Program)
		}
	}
	return missing
}

// firewallVerifiedRule is the JSON shape written by the elevated script and
// persisted in firewall-consent.json.
type firewallVerifiedRule struct {
	Name      string `json:"name"`
	Program   string `json:"program"`
	Protocol  string `json:"protocol"`
	LocalPort string `json:"localPort"`
}

type firewallApplyResult struct {
	OK    bool                   `json:"ok"`
	Error string                 `json:"error"`
	Rules []firewallVerifiedRule `json:"rules"`
	At    string                 `json:"at"`
}

type firewallConsent struct {
	Version    int                    `json:"version"`
	VerifiedAt string                 `json:"verifiedAt"`
	ExeDir     string                 `json:"exeDir"`
	Rules      []firewallVerifiedRule `json:"rules"`
}

// psQuote renders s as a PowerShell single-quoted literal.
func psQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// psBool is not needed: scripts use literal $true/$false.

// buildFirewallApplyScript returns the PowerShell script executed elevated.
// It removes any previous rules with the same names, creates the three
// inbound allow rules, re-reads them and fails unless direction, action,
// profile, enabled state, program, protocol and local port all match.
func buildFirewallApplyScript(plan firewallPlan, resultPath string) string {
	var b strings.Builder
	b.WriteString("$ErrorActionPreference = 'Stop'\n")
	b.WriteString("$ProgressPreference = 'SilentlyContinue'\n")
	b.WriteString("$result = @{ ok = $false; error = ''; rules = @(); at = (Get-Date).ToString('o') }\n")
	b.WriteString("try {\n")
	b.WriteString("  $defs = @(\n")
	for i, r := range plan.Rules {
		comma := ","
		if i == len(plan.Rules)-1 {
			comma = ""
		}
		fmt.Fprintf(&b, "    @{ Name = %s; DisplayName = %s; Program = %s; Protocol = %s; LocalPort = %s; Description = %s }%s\n",
			psQuote(r.Name), psQuote(r.DisplayName), psQuote(r.Program), psQuote(r.Protocol), psQuote(r.LocalPort), psQuote(r.Description), comma)
	}
	b.WriteString("  )\n")
	b.WriteString("  foreach ($d in $defs) {\n")
	b.WriteString("    Remove-NetFirewallRule -Name $d.Name -ErrorAction SilentlyContinue\n")
	b.WriteString("    New-NetFirewallRule -Name $d.Name -DisplayName $d.DisplayName -Direction Inbound -Action Allow -Profile Any -Program $d.Program -Protocol $d.Protocol -LocalPort $d.LocalPort -Enabled True -Description $d.Description -ErrorAction Stop | Out-Null\n")
	b.WriteString("  }\n")
	b.WriteString("  $verified = @()\n")
	b.WriteString("  foreach ($d in $defs) {\n")
	b.WriteString("    $r = Get-NetFirewallRule -Name $d.Name -ErrorAction Stop\n")
	b.WriteString("    $app = $r | Get-NetFirewallApplicationFilter -ErrorAction Stop\n")
	b.WriteString("    $port = $r | Get-NetFirewallPortFilter -ErrorAction Stop\n")
	b.WriteString("    $enabled = [string]$r.Enabled\n")
	b.WriteString("    $direction = [string]$r.Direction\n")
	b.WriteString("    $action = [string]$r.Action\n")
	b.WriteString("    $profile = [string]$r.Profile\n")
	b.WriteString("    $protocol = [string]$port.Protocol\n")
	b.WriteString("    $ports = @($port.LocalPort)\n")
	b.WriteString("    if (($enabled -notmatch '^(True|1)$') -or ($direction -ne 'Inbound') -or ($action -ne 'Allow') -or ($profile -ne 'Any') -or ($app.Program -ine $d.Program) -or ($protocol -ine $d.Protocol) -or ($ports -notcontains $d.LocalPort)) { throw ('规则校验失败: ' + $d.Name) }\n")
	b.WriteString("    $verified += @{ name = $d.Name; program = [string]$app.Program; protocol = $protocol; localPort = [string]$d.LocalPort }\n")
	b.WriteString("  }\n")
	b.WriteString("  $result.rules = @($verified)\n")
	b.WriteString("  $result.ok = $true\n")
	b.WriteString("} catch {\n")
	b.WriteString("  $result.error = [string]$_.Exception.Message\n")
	b.WriteString("  $result.ok = $false\n")
	b.WriteString("}\n")
	b.WriteString("$json = $result | ConvertTo-Json -Depth 6\n")
	fmt.Fprintf(&b, "[System.IO.File]::WriteAllText(%s, $json, (New-Object System.Text.UTF8Encoding($false)))\n", psQuote(resultPath))
	b.WriteString("if (-not $result.ok) { exit 1 }\n")
	b.WriteString("exit 0\n")
	return b.String()
}

// encodePowerShell turns a script into the base64 UTF-16LE payload expected by
// powershell.exe -EncodedCommand.
func encodePowerShell(script string) string {
	u := utf16.Encode([]rune(script))
	buf := make([]byte, 0, len(u)*2)
	for _, c := range u {
		buf = append(buf, byte(c), byte(c>>8))
	}
	return base64.StdEncoding.EncodeToString(buf)
}

// firewallScriptForPlan is the pure "dry-run" command builder used by tests:
// it returns the script, encoded command and parameters for a plan without
// touching the system.
func firewallScriptForPlan(plan firewallPlan, resultPath string) (script, encoded, params string) {
	script = buildFirewallApplyScript(plan, resultPath)
	encoded = encodePowerShell(script)
	params = "-NoProfile -NonInteractive -ExecutionPolicy Bypass -WindowStyle Hidden -EncodedCommand " + encoded
	return script, encoded, params
}

// stripBOM removes a UTF-8 BOM (Windows PowerShell 5.1 Set-Content writes one).
func stripBOM(b []byte) []byte {
	return bytes.TrimPrefix(b, []byte{0xEF, 0xBB, 0xBF})
}

// flexRules accepts either a JSON array or a single object (PowerShell's
// ConvertTo-Json unwraps single-element arrays in some versions).
type flexRules []firewallVerifiedRule

func (f *flexRules) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		*f = nil
		return nil
	}
	if b[0] == '[' {
		var many []firewallVerifiedRule
		if err := json.Unmarshal(b, &many); err != nil {
			return err
		}
		*f = many
		return nil
	}
	var one firewallVerifiedRule
	if err := json.Unmarshal(b, &one); err != nil {
		return err
	}
	*f = []firewallVerifiedRule{one}
	return nil
}

type firewallApplyResultWire struct {
	OK    bool      `json:"ok"`
	Error string    `json:"error"`
	Rules flexRules `json:"rules"`
	At    string    `json:"at"`
}

func readFirewallApplyResult(path string) (firewallApplyResult, error) {
	var out firewallApplyResult
	data, err := os.ReadFile(path)
	if err != nil {
		return out, err
	}
	data = bytes.TrimSpace(stripBOM(data))
	if len(data) == 0 {
		return out, errors.New("防火墙执行结果为空")
	}
	var w firewallApplyResultWire
	if err := json.Unmarshal(data, &w); err != nil {
		return out, fmt.Errorf("解析防火墙执行结果失败: %w", err)
	}
	out.OK = w.OK
	out.Error = w.Error
	out.At = w.At
	out.Rules = []firewallVerifiedRule(w.Rules)
	return out, nil
}

func sameRule(want firewallRule, got firewallVerifiedRule) bool {
	if !strings.EqualFold(want.Name, got.Name) {
		return false
	}
	if filepath.Clean(got.Program) != filepath.Clean(want.Program) && !strings.EqualFold(filepath.Clean(got.Program), filepath.Clean(want.Program)) {
		return false
	}
	if !strings.EqualFold(want.Protocol, got.Protocol) {
		return false
	}
	return strings.TrimSpace(want.LocalPort) == strings.TrimSpace(got.LocalPort)
}

// verifyFirewallRules reports whether the verified rules cover every planned
// rule (same name, program, protocol and local port).
func verifyFirewallRules(plan firewallPlan, got []firewallVerifiedRule) error {
	for _, want := range plan.Rules {
		found := false
		for _, g := range got {
			if sameRule(want, g) {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("缺少或未通过校验的防火墙规则: %s", want.Name)
		}
	}
	return nil
}

func firewallConsentPath(dataDir string) string {
	return filepath.Join(dataDir, firewallConsentFileName)
}

func firewallResultPath(dataDir string) string {
	return filepath.Join(dataDir, firewallResultFileName)
}

// readFirewallConsent loads and validates firewall-consent.json against the
// current install (paths, ports and protocol).  Any mismatch invalidates the
// consent so the user is asked again.
func readFirewallConsent(plan firewallPlan) (firewallConsent, bool) {
	var c firewallConsent
	data, err := os.ReadFile(firewallConsentPath(plan.DataDir))
	if err != nil {
		return c, false
	}
	data = bytes.TrimSpace(stripBOM(data))
	if len(data) == 0 {
		return c, false
	}
	if err := json.Unmarshal(data, &c); err != nil {
		return c, false
	}
	if c.Version != firewallConsentVersion {
		return c, false
	}
	if err := verifyFirewallRules(plan, c.Rules); err != nil {
		return c, false
	}
	return c, true
}

// writeFirewallConsent persists consent only after verified rules exist.
func writeFirewallConsent(plan firewallPlan, rules []firewallVerifiedRule) error {
	c := firewallConsent{
		Version:    firewallConsentVersion,
		VerifiedAt: time.Now().Format(time.RFC3339),
		ExeDir:     plan.ExeDir,
		Rules:      rules,
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	path := firewallConsentPath(plan.DataDir)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// ---------------------------------------------------------------------------
// Elevated execution (ShellExecuteEx "runas").  Only ever called after the
// user answered Yes in the native prompt; tests never invoke this.

var (
	procShellExecuteExW     = modShell32.NewProc("ShellExecuteExW")
	procWaitForSingleObject = modKernel32.NewProc("WaitForSingleObject")
	procGetExitCodeProcess  = modKernel32.NewProc("GetExitCodeProcess")
	procCoInitializeEx      = windows.NewLazySystemDLL("ole32.dll").NewProc("CoInitializeEx")
	procCoUninitialize      = windows.NewLazySystemDLL("ole32.dll").NewProc("CoUninitialize")
)

// SHELLEXECUTEINFOW mirrors the 64-bit Win32 layout.
type SHELLEXECUTEINFOW struct {
	CbSize       uint32
	FMask        uint32
	Hwnd         windows.HWND
	LpVerb       *uint16
	LpFile       *uint16
	LpParameters *uint16
	LpDirectory  *uint16
	NShow        int32
	HInstApp     windows.Handle
	LpIDList     uintptr
	LpClass      *uint16
	HkeyClass    windows.Handle
	DwHotKey     uint32
	HIcon        windows.Handle
	HProcess     windows.Handle
}

const (
	seeMaskNoCloseProcess = 0x00000040
	seeMaskNoAsync        = 0x00000100
	errorCancelled        = 1223 // ERROR_CANCELLED from the UAC prompt
)

func systemPowerShellPath() string {
	root := os.Getenv("SystemRoot")
	if root == "" {
		root = `C:\Windows`
	}
	p := filepath.Join(root, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	if _, err := os.Stat(p); err == nil {
		return p
	}
	return "powershell.exe"
}

// shellExecuteRunasWait starts powershell.exe elevated for the given encoded
// parameters and waits for it to exit.  It returns the process exit code.
// ERROR_CANCELLED (the user declined the UAC prompt) is reported clearly.
func shellExecuteRunasWait(owner windows.HWND, params string, timeout time.Duration) (int, error) {
	// ShellExecuteEx may use COM; initialise an STA on this worker thread.
	hr, _, _ := procCoInitializeEx.Call(0, 2 /* COINIT_APARTMENTTHREADED */)
	if hr == 0 || hr == 1 { // S_OK or S_FALSE
		defer procCoUninitialize.Call()
	}

	sei := SHELLEXECUTEINFOW{
		CbSize:       uint32(unsafe.Sizeof(SHELLEXECUTEINFOW{})),
		FMask:        seeMaskNoCloseProcess | seeMaskNoAsync,
		Hwnd:         owner,
		LpVerb:       u16("runas"),
		LpFile:       u16(systemPowerShellPath()),
		LpParameters: u16(params),
		NShow:        swHide,
	}
	r, _, err := procShellExecuteExW.Call(uintptr(unsafe.Pointer(&sei)))
	if r == 0 {
		if isErrno(err, errorCancelled) || errors.Is(err, syscall.Errno(errorCancelled)) {
			return -1, errors.New("已取消管理员授权（UAC），未创建防火墙规则")
		}
		return -1, fmt.Errorf("无法启动管理员 PowerShell（ShellExecuteEx runas）: %v", err)
	}
	if sei.HProcess == 0 {
		return -1, errors.New("提权进程已启动，但未取得进程句柄，无法确认防火墙规则是否生效")
	}
	defer windows.CloseHandle(sei.HProcess)

	waitMS := uint32(timeout.Milliseconds())
	if timeout <= 0 || waitMS == 0 {
		waitMS = 0xFFFFFFFF
	}
	wr, _, _ := procWaitForSingleObject.Call(uintptr(sei.HProcess), uintptr(waitMS))
	if wr == 258 { // WAIT_TIMEOUT
		return -1, fmt.Errorf("等待管理员应用防火墙规则超时（%s）", timeout)
	}
	if wr != 0 {
		return -1, fmt.Errorf("等待管理员进程失败（WaitForSingleObject=%d）", wr)
	}
	var code uint32
	procGetExitCodeProcess.Call(uintptr(sei.HProcess), uintptr(unsafe.Pointer(&code)))
	return int(code), nil
}

func isErrno(err error, want syscall.Errno) bool {
	var e syscall.Errno
	return errors.As(err, &e) && e == want
}

// applyFirewallRules prompts-independent part: build the script, run it
// elevated, wait, parse/verify the result and persist consent on success.
// The caller (a goroutine) shows the outcome via the UI queue.
func applyFirewallRules(owner windows.HWND, plan firewallPlan, progress func(string)) ([]firewallVerifiedRule, error) {
	resultPath := firewallResultPath(plan.DataDir)
	_ = os.Remove(resultPath)
	script, _, params := firewallScriptForPlan(plan, resultPath)
	_ = script
	if progress != nil {
		progress("正在等待管理员授权并添加防火墙规则…")
	}
	code, err := shellExecuteRunasWait(owner, params, firewallApplyTimeout)
	if err != nil {
		return nil, err
	}
	res, rerr := readFirewallApplyResult(resultPath)
	if rerr != nil {
		if code != 0 {
			return nil, fmt.Errorf("管理员 PowerShell 退出码 %d，且未写出结果文件（%v）", code, rerr)
		}
		return nil, fmt.Errorf("读取防火墙执行结果失败: %w", rerr)
	}
	if code != 0 || !res.OK {
		msg := strings.TrimSpace(res.Error)
		if msg == "" {
			msg = fmt.Sprintf("管理员 PowerShell 退出码 %d", code)
		}
		return nil, errors.New(msg)
	}
	if err := verifyFirewallRules(plan, res.Rules); err != nil {
		return nil, err
	}
	if err := writeFirewallConsent(plan, res.Rules); err != nil {
		return nil, fmt.Errorf("防火墙规则已创建，但保存授权记录失败: %w", err)
	}
	_ = os.Remove(resultPath)
	return res.Rules, nil
}

// firewallPromptText explains, in Chinese, exactly which inbound rules will be
// created and why.  alreadyVerified changes the wording for the tray action.
func firewallPromptText(plan firewallPlan, alreadyVerified bool) string {
	var b strings.Builder
	if alreadyVerified {
		b.WriteString("手机连接所需的防火墙规则已经配置。\n\n是否重新创建/修复以下入站允许规则？\n\n")
	} else {
		b.WriteString("是否允许手机连接澎湃备份？\n\n")
		b.WriteString("手机与电脑连接同一局域网进行备份时，需要通过 Windows 防火墙访问本机。\n\n")
		b.WriteString("将添加入站允许规则（仅限以下程序与端口）：\n")
	}
	for _, r := range plan.Rules {
		label := "SMB 备份写入"
		switch r.LocalPort {
		case firewallPortSMB:
			label = "SMB 备份写入"
		case firewallPortKCP:
			label = "KCP 数据传输"
		case firewallPortMDNS:
			label = "mDNS 设备发现"
		}
		fmt.Fprintf(&b, "  • %s：%s %s（%s）\n", filepath.Base(r.Program), r.Protocol, r.LocalPort, label)
	}
	b.WriteString("\n选择“是”后，Windows 会弹出管理员授权（UAC）。同意后会创建上述三条规则（若已存在则替换）。\n")
	b.WriteString("选择“否”仍可正常使用本机管理界面，但手机可能无法发现或连接本机；下次启动会再次询问。\n\n")
	b.WriteString("是否现在添加这些防火墙规则？")
	return b.String()
}

func firewallSuccessText(rules []firewallVerifiedRule) string {
	var b strings.Builder
	b.WriteString("防火墙规则已添加并验证：\n\n")
	for _, r := range rules {
		fmt.Fprintf(&b, "  • %s：%s %s\n", filepath.Base(r.Program), r.Protocol, r.LocalPort)
	}
	b.WriteString("\n请确保手机与电脑连接在同一局域网，然后在手机端重新搜索/连接本机。")
	return b.String()
}

func firewallFailureText(err error) string {
	return "未能添加防火墙规则。\n\n" + err.Error() +
		"\n\n本机管理功能不受影响；手机可能无法发现或连接本机。\n" +
		"可稍后从托盘菜单“允许手机连接（防火墙）…”重试，或手动检查 Windows 防火墙设置。"
}
