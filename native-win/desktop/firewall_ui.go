//go:build windows

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// ---------------------------------------------------------------------------
// UI-side firewall flow: startup prompt, tray action, result dialogs.

// firewallStatusLine is shown as a disabled header line in the tray menu.
func (a *App) firewallStatusLine() string {
	if a.opts.noFirewall {
		return "手机连接（防火墙）：已跳过"
	}
	if a.firewallBusy {
		return "手机连接（防火墙）：正在配置…"
	}
	if a.firewallVerified {
		return "手机连接（防火墙）：已允许"
	}
	return "手机连接（防火墙）：未配置"
}

// firewallStartupDecision is the pure startup-skip rule: the prompt may be
// skipped only when a read-only query actually found all three rules matching
// the current install.  A consent cache is never sufficient on its own —
// rules can be removed or changed between launches, so every startup
// re-detects the real firewall state first.
func firewallStartupDecision(detected bool, rules []firewallVerifiedRule, plan firewallPlan) bool {
	return detected && verifyFirewallRules(plan, rules) == nil
}

// maybePromptFirewall runs once per launch when the backend first becomes
// ready.  On EVERY launch it first performs a read-only check of the actual
// inbound firewall rules for the current exe paths/ports (no elevation).
// Only when that query proves all three rules still exist and match does it
// silently continue (refreshing the consent cache).  If the rules are
// missing, changed, removed, or cannot be verified, the user is asked again
// regardless of any cached consent.  The consent file is an audit record,
// never a reason to skip the live check.
func (a *App) maybePromptFirewall() {
	if a.opts.noFirewall || a.firewallPrompted || a.quitting {
		return
	}
	a.firewallPrompted = true
	a.firewallVerified = false
	plan := a.firewallPlan
	a.logf("firewall: startup read-only check of actual inbound rules (consent cache is not trusted for skipping)")
	go func() {
		rules, found := detectExistingFirewallRules(plan)
		a.postUI(func() {
			if a.quitting {
				return
			}
			if firewallStartupDecision(found, rules, plan) {
				a.firewallVerified = true
				if err := writeFirewallConsent(plan, rules); err != nil {
					a.logf("firewall: actual rules verified (%d) but refreshing consent cache failed: %v", len(rules), err)
				} else {
					a.logf("firewall: actual rules verified (%d) for current exe paths/ports; consent cache refreshed, no prompt", len(rules))
				}
				return
			}
			a.firewallVerified = false
			a.logf("firewall: actual rules missing/changed/removed or not verifiable; showing prompt")
			if !a.firewallDialogShown {
				a.promptFirewall(false)
			}
		})
	}()
}

// onFirewallMenu is the tray action "允许手机连接（防火墙）…".  It is always
// available and re-runs the prompt even when consent already exists.
func (a *App) onFirewallMenu() {
	if a.quitting {
		return
	}
	a.logf("firewall: tray menu action selected")
	a.promptFirewall(true)
}

func (a *App) promptFirewall(manual bool) {
	if a.quitting {
		return
	}
	if a.firewallBusy {
		messageBox(a.mainHwnd, "正在等待管理员授权或应用防火墙规则，请稍候。", "澎湃备份 - 允许手机连接",
			mbOK|mbIconInformation|mbSetForeground|mbTopMost)
		return
	}
	if missing := a.firewallPlan.missingPrograms(); len(missing) > 0 {
		a.firewallDialogShown = true
		a.logf("firewall: missing program(s), cannot configure: %v", missing)
		text := "未找到以下程序，无法配置手机连接的防火墙规则：\n\n"
		for _, m := range missing {
			text += "  • " + m + "\n"
		}
		text += "\n请确认澎湃备份安装完整（pengpai-smbd.exe 与 runtime\\python.exe 应与本程序位于同一目录）。\n" +
			"本机管理功能不受影响，但手机可能无法发现或连接本机。"
		messageBox(a.mainHwnd, text, "澎湃备份 - 允许手机连接", mbOK|mbIconWarning|mbSetForeground|mbTopMost)
		return
	}

	// Wording only: a.firewallVerified reflects the most recent live
	// detection/apply result, never the mere presence of a consent file.
	already := a.firewallVerified
	a.firewallDialogShown = true
	a.logf("firewall: showing Chinese Yes/No prompt (manual=%v alreadyVerified=%v)", manual, already)
	r := messageBox(a.mainHwnd, firewallPromptText(a.firewallPlan, already), "澎湃备份 - 允许手机连接",
		mbYesNo|mbIconInformation|mbSetForeground|mbTopMost)
	if r != idYes {
		a.logf("firewall: user declined the prompt; continuing without firewall changes (asked again next launch)")
		a.notify("未添加防火墙规则", "手机可能无法发现或连接本机。可稍后从托盘菜单“允许手机连接（防火墙）…”重试。", niifWarning)
		return
	}
	a.startFirewallApply()
}

func (a *App) startFirewallApply() {
	if a.firewallBusy {
		return
	}
	a.firewallBusy = true
	owner := a.mainHwnd
	plan := a.firewallPlan
	a.logf("firewall: user chose Yes; launching elevated PowerShell for %d rules", len(plan.Rules))
	go func() {
		rules, err := applyFirewallRules(owner, plan, nil)
		a.postUI(func() { a.onFirewallApplied(rules, err) })
	}()
}

// onFirewallApplied shows the final outcome.  The app always keeps running.
func (a *App) onFirewallApplied(rules []firewallVerifiedRule, err error) {
	a.firewallBusy = false
	if a.quitting {
		return
	}
	if err != nil {
		a.firewallVerified = false
		a.logf("firewall: apply failed/cancelled: %v", err)
		messageBox(a.mainHwnd, firewallFailureText(err), "澎湃备份 - 允许手机连接",
			mbOK|mbIconWarning|mbSetForeground|mbTopMost)
		return
	}
	a.firewallVerified = true
	a.logf("firewall: rules created and verified (%d): %s", len(rules), formatVerifiedRules(rules))
	messageBox(a.mainHwnd, firewallSuccessText(rules), "澎湃备份 - 允许手机连接",
		mbOK|mbIconInformation|mbSetForeground|mbTopMost)
	a.notify("防火墙规则已就绪", "手机现在可以发现并连接本机进行备份。", niifInfo)
}

func formatVerifiedRules(rules []firewallVerifiedRule) string {
	parts := make([]string, 0, len(rules))
	for _, r := range rules {
		parts = append(parts, fmt.Sprintf("%s %s %s", r.Name, r.Protocol, r.LocalPort))
	}
	return strings.Join(parts, "; ")
}

// ---------------------------------------------------------------------------
// Read-only detection of already existing matching rules (no elevation).

// buildFirewallDetectScript builds a read-only PowerShell script that writes
// the same result JSON shape as the apply script.  It never changes anything.
func buildFirewallDetectScript(plan firewallPlan, resultPath string) string {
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
		fmt.Fprintf(&b, "    @{ Name = %s; Program = %s; Protocol = %s; LocalPort = %s }%s\n",
			psQuote(r.Name), psQuote(r.Program), psQuote(r.Protocol), psQuote(r.LocalPort), comma)
	}
	b.WriteString("  )\n")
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
	b.WriteString("    if (($enabled -notmatch '^(True|1)$') -or ($direction -ne 'Inbound') -or ($action -ne 'Allow') -or ($profile -ne 'Any') -or ($app.Program -ine $d.Program) -or ($protocol -ine $d.Protocol) -or ($ports -notcontains $d.LocalPort)) { throw ('规则不匹配: ' + $d.Name) }\n")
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
	b.WriteString("exit 0\n")
	return b.String()
}

// detectExistingFirewallRules queries the three rules without elevation and
// returns them if every rule exists and matches the plan.  Any error simply
// means "not detected" and leads to the normal prompt.
func detectExistingFirewallRules(plan firewallPlan) ([]firewallVerifiedRule, bool) {
	resultPath := filepath.Join(plan.DataDir, "firewall-detect-result.json")
	_ = os.Remove(resultPath)
	defer os.Remove(resultPath)

	script := buildFirewallDetectScript(plan, resultPath)
	params := "-NoProfile -NonInteractive -ExecutionPolicy Bypass -WindowStyle Hidden -EncodedCommand " + encodePowerShell(script)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, systemPowerShellPath(), splitParams(params)...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	_ = cmd.Run()
	if ctx.Err() != nil {
		return nil, false
	}
	res, err := readFirewallApplyResult(resultPath)
	if err != nil || !res.OK {
		return nil, false
	}
	if err := verifyFirewallRules(plan, res.Rules); err != nil {
		return nil, false
	}
	return res.Rules, true
}

// splitParams splits the fixed parameter string built by
// firewallScriptForPlan/buildFirewallDetectScript.  Tokens contain no spaces.
func splitParams(params string) []string {
	return strings.Fields(params)
}
