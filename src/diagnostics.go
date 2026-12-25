package main

import (
	"net/http"
	"runtime"
	"time"
)

// protocolDiagnosticsView is the read-only protocol slice returned by
// GET /api/v1/network/diagnostics. It intentionally carries no credentials or
// command-line argument values beyond the already-public target host list.
type protocolDiagnosticsView struct {
	Available     bool                 `json:"available"`
	Running       bool                 `json:"running"`
	State         string               `json:"state"`
	Mode          string               `json:"mode,omitempty"`
	PID           int                  `json:"pid,omitempty"`
	ExitCode      *int                 `json:"exitCode,omitempty"`
	ExitedAt      string               `json:"exitedAt,omitempty"`
	StopReason    string               `json:"stopReason,omitempty"`
	Error         *ErrorState          `json:"error,omitempty"`
	Recovery      RecoveryView         `json:"recovery"`
	Faults        []DiagnosticRecord   `json:"faults,omitempty"`
	StorageTraces []StorageTraceRecord `json:"storageTraces,omitempty"`
	TargetHosts   []string             `json:"targetHosts"`
	HostSource    string               `json:"hostSource,omitempty"`
	Discovery     hostDiscoveryPlan    `json:"discovery"`
	StderrTail    []string             `json:"stderrTail,omitempty"`
}

// backupRootDiagnostics reports the managed backup root state relevant to the
// SMB helper (which serves the parent of this root).
type backupRootDiagnostics struct {
	Active  string `json:"active"`
	Desired string `json:"desired"`
	Default string `json:"default"`
	Warning string `json:"warning,omitempty"`
}

// firewallDiagnostics is honest about the backend's knowledge: it does not
// inspect Windows firewall rules (that needs elevation and lives in the desktop
// shell). The note tells an operator what to check.
type firewallDiagnostics struct {
	Checked bool   `json:"checked"`
	Note    string `json:"note"`
}

type networkDiagnosticsView struct {
	Time            string                  `json:"time"`
	OS              string                  `json:"os"`
	Interfaces      []LANAddress            `json:"interfaces"`
	InterfacesError string                  `json:"interfacesError,omitempty"`
	Hosts           []string                `json:"hosts"`
	Discovery       hostDiscoveryPlan       `json:"discovery"`
	Protocol        protocolDiagnosticsView `json:"protocol"`
	SMB             SMBInfo                 `json:"smb"`
	BackupRoot      backupRootDiagnostics   `json:"backupRoot"`
	Firewall        firewallDiagnostics     `json:"firewall"`
	Notes           []string                `json:"notes"`
}

func emptyIfNil(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

func (a *App) handleNetworkDiagnostics(w http.ResponseWriter, r *http.Request) {
	if !a.allow(w, r, http.MethodGet) {
		return
	}
	addrs, ierr := a.session.LANAddresses()
	if addrs == nil {
		addrs = []LANAddress{}
	}
	hosts := make([]string, 0, len(addrs))
	for _, addr := range addrs {
		if addr.IP != "" {
			hosts = append(hosts, addr.IP)
		}
	}
	snap := a.session.Snapshot()
	plan := a.session.DiscoveryPlan()
	plan.Hosts = emptyIfNil(plan.Hosts)
	proto := protocolDiagnosticsView{
		Available:     snap.Protocol.Available,
		Running:       snap.Running,
		State:         snap.State,
		Mode:          snap.Mode,
		PID:           snap.PID,
		ExitCode:      snap.ExitCode,
		ExitedAt:      snap.ExitedAt,
		StopReason:    snap.StopReason,
		Error:         snap.Error,
		Recovery:      snap.Recovery,
		Faults:        append([]DiagnosticRecord(nil), snap.Faults...),
		StorageTraces: append([]StorageTraceRecord(nil), snap.StorageTraces...),
		TargetHosts:   append([]string(nil), plan.Hosts...),
		HostSource:    plan.Source,
		Discovery:     plan,
	}
	if proto.TargetHosts == nil {
		proto.TargetHosts = []string{}
	}
	// The session's stderr tail is already sanitized/truncated; expose only a
	// bounded recent slice to keep the diagnostics payload small.
	tail := snap.StderrTail
	if len(tail) > 20 {
		tail = tail[len(tail)-20:]
	}
	proto.StderrTail = append([]string(nil), tail...)

	view := networkDiagnosticsView{
		Time:            ts(time.Now()),
		OS:              runtime.GOOS,
		Interfaces:      addrs,
		InterfacesError: "",
		Hosts:           hosts,
		Discovery:       plan,
		Protocol:        proto,
		SMB:             a.smb.Info(),
		BackupRoot: backupRootDiagnostics{
			Active:  a.activeBackupRootPath(),
			Desired: a.desiredBackupRootPath(),
			Default: a.defaultBackupRootPath(),
			Warning: a.backupRootWarning,
		},
		Firewall: firewallDiagnostics{
			Checked: false,
			Note:    "Go 后端不检查 Windows 防火墙实际生效规则。请在桌面端点击“允许手机连接（防火墙）”或以管理员身份核对 Pengpai-Phone-* 入站规则：UDP 5353、UDP 49520（runtime\\python.exe）与 TCP 1445（pengpai-smbd.exe）；firewall-consent.json 只是同意缓存，不代表规则有效。",
		},
		Notes: []string{
			"protocolHosts 是传给 ui_bridge.py --hosts 的目标地址；第一个地址也是当前发布首选地址。",
			"自动恢复仅在会话曾经授权成功后、非用户停止/登出/login_required/expired 的异常退出时触发；每次尝试重新枚举网卡。",
			"SMB helper 服务备份根目录的父目录；备份位置至少需要两级目录（例如 E:\\Pengpai\\pengpaiback），不能直接放在盘符根下一层。",
		},
	}
	if ierr != nil {
		view.InterfacesError = ierr.Error()
	}
	a.writeJSON(w, http.StatusOK, view)
}
