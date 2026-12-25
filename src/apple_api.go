package main

import (
	"errors"
	"net/http"
	"strings"
)

// applePlatformView is one entry of GET /api/v1/platforms. Capabilities are
// static statements about the implementation; the status field tells the UI
// whether Apple backups can run right now (tools + device service available).
type applePlatformView struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Status       string          `json:"status"`
	Capabilities map[string]bool `json:"capabilities"`
	Summary      string          `json:"summary"`
	Detail       string          `json:"detail,omitempty"`
}

func xiaomiPlatformStatus(protocolAvailable, smbHelper bool) (status, summary, detail string) {
	if protocolAvailable && smbHelper {
		return "ready", "工具已就绪：小米协议运行时与 SMB 助手可用", ""
	}
	missing := make([]string, 0, 2)
	if !protocolAvailable {
		missing = append(missing, "Python 协议运行时不可用")
	}
	if !smbHelper {
		missing = append(missing, "SMB 助手缺失")
	}
	return "not_ready", "未就绪：" + strings.Join(missing, "；"), "请检查程序目录下的 runtime、protocol 与 pengpai-smbd.exe 是否完整，或查看运行日志。"
}

func (a *App) xiaomiPlatformStatus() (status, summary, detail string) {
	protocolAvailable := a != nil && a.session != nil && a.session.ProtocolInfo().Available
	return xiaomiPlatformStatus(protocolAvailable, a != nil && a.smbHelper)
}

func appendApplePlatforms(dst []applePlatformView, m *AppleManager, xiaomiStatus, xiaomiSummary, xiaomiDetail string) []applePlatformView {
	xiaomi := applePlatformView{
		ID:     applePlatformXiaomiID,
		Name:   "小米",
		Status: xiaomiStatus,
		Capabilities: map[string]bool{
			"backup": true, "restore": true, "multipleDevices": true, "contentBrowse": true,
		},
		Summary: xiaomiSummary,
		Detail:  xiaomiDetail,
	}
	harmony := applePlatformView{
		ID:     applePlatformHarmonyID,
		Name:   "鸿蒙",
		Status: "evaluation",
		Capabilities: map[string]bool{
			"backup": false, "fileImport": false, "fullBackup": false,
		},
		Summary: "规划：先照片/文件导入；系统全量备份需评估",
	}

	apple := applePlatformView{
		ID:   applePlatformID,
		Name: "Apple iPhone / iPad",
		// backup:true means the implementation exists when tools are present;
		// the UI must use status (ready / tools_missing / driver_missing) to
		// decide whether the action can run. Encrypted backups, restore and
		// content browsing are explicitly out of scope for the MVP.
		Capabilities: map[string]bool{
			"backup": true, "multipleDevices": true,
			"restore": false, "contentBrowse": false, "encryptedBackup": false,
		},
	}
	tools, _, _, _, driverOK, driverErr := m.probeTools()
	switch {
	case !tools.Found:
		apple.Status = appleStatusToolsMissing
		apple.Summary = "未找到 Apple 备份工具：需安装上游 libimobiledevice 与 Apple 设备驱动，暂不可备份"
		apple.Detail = appleToolsInstallHint
	case !driverOK:
		apple.Status = appleStatusDriverMissing
		apple.Summary = "已找到 Apple 备份工具，但 Apple 设备服务（usbmuxd / Apple Mobile Device Service）不可用，暂不可备份"
		apple.Detail = appleDriverInstallHint
		if driverErr != "" {
			apple.Detail += "（" + driverErr + "）"
		}
	default:
		apple.Status = appleStatusReady
		apple.Summary = "已就绪：支持 USB 多台 iPhone/iPad 的增量/完整备份；不含加密备份、恢复与内容浏览"
		apple.Detail = "上游 libimobiledevice（idevice_id / ideviceinfo / idevicebackup2）+ Apple 设备驱动；备份保存到所选备份目录的 apple/<UDID>/ 下。"
	}
	return append(dst, xiaomi, apple, harmony)
}

// routeApple handles GET /api/v1/platforms and /api/v1/apple/* below the API
// prefix. It returns true when it recognised the subpath (including error
// responses) and false so the generic router can produce its own 404.
func (a *App) routeApple(w http.ResponseWriter, r *http.Request, sub string) bool {
	sub = strings.Trim(sub, "/")
	if sub == "platforms" {
		if !a.allow(w, r, http.MethodGet) {
			return true
		}
		xStatus, xSummary, xDetail := a.xiaomiPlatformStatus()
		views := appendApplePlatforms(make([]applePlatformView, 0, 3), a.appleManager(), xStatus, xSummary, xDetail)
		a.writeJSON(w, http.StatusOK, map[string]any{"platforms": views})
		return true
	}
	if sub != "apple" && !strings.HasPrefix(sub, "apple/") {
		return false
	}
	parts := strings.Split(sub, "/")
	switch {
	case len(parts) == 2 && (parts[1] == "status" || parts[1] == "backups" || parts[1] == "devices"):
		if !a.allow(w, r, http.MethodGet) {
			return true
		}
		a.writeJSON(w, http.StatusOK, a.appleManager().Status())
		return true
	case len(parts) == 4 && parts[1] == "devices" && parts[2] != "" && parts[3] == "backup":
		if !a.allow(w, r, http.MethodPost) {
			return true
		}
		if !a.checkWrite(w, r) {
			return true
		}
		a.handleAppleBackupStart(w, r, parts[2])
		return true
	default:
		a.writeError(w, http.StatusNotFound, "not_found", "未知的 API 路径：/api/v1/"+sub)
		return true
	}
}

// handleAppleBackupStart implements POST /api/v1/apple/devices/{udid}/backup.
// The optional JSON body is {"full":true|false}; omitting it means incremental.
func (a *App) handleAppleBackupStart(w http.ResponseWriter, r *http.Request, udid string) {
	var req struct {
		Full bool `json:"full"`
	}
	if st, code, msg := decodeJSON(r, &req); st != 0 {
		a.writeError(w, st, code, msg)
		return
	}
	task, err := a.appleManager().StartBackup(udid, req.Full)
	if err != nil {
		var ae *AppleError
		if errors.As(err, &ae) {
			body := map[string]any{
				"error":   map[string]any{"code": ae.Code, "message": ae.Message},
				"code":    ae.Code,
				"message": ae.Message,
			}
			for k, v := range ae.Extra {
				body[k] = v
			}
			a.writeJSON(w, ae.Status, body)
			return
		}
		a.writeError(w, http.StatusInternalServerError, "apple_backup_failed", err.Error())
		return
	}
	mode := "incremental"
	if req.Full {
		mode = "full"
	}
	a.writeJSON(w, http.StatusAccepted, map[string]any{
		"ok": true, "task": task, "full": req.Full, "mode": mode,
	})
}
