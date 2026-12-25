package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const maxBodyBytes = 1 << 20

func (a *App) allow(w http.ResponseWriter, r *http.Request, methods ...string) bool {
	for _, m := range methods {
		if r.Method == m {
			return true
		}
	}
	w.Header().Set("Allow", strings.Join(methods, ", "))
	a.writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "不支持的请求方法")
	return false
}

// decodeJSON reads an optional JSON body (max 1 MiB). A zero status means OK.
func decodeJSON(r *http.Request, dst any) (status int, code, message string) {
	if r.Body == nil {
		return 0, "", ""
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil {
		return http.StatusBadRequest, "bad_request", "读取请求体失败"
	}
	if len(data) > maxBodyBytes {
		return http.StatusRequestEntityTooLarge, "body_too_large", "请求体过大"
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return 0, "", ""
	}
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if ct != "" && !strings.HasPrefix(ct, "application/json") {
		return http.StatusUnsupportedMediaType, "unsupported_media_type", "请求体必须使用 application/json"
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if err := dec.Decode(dst); err != nil {
		return http.StatusBadRequest, "bad_json", "请求体不是有效的 JSON"
	}
	return 0, "", ""
}

func (a *App) storageErrStatus(err error) (int, string, string) {
	switch {
	case errors.Is(err, ErrNoSelection):
		return http.StatusConflict, "no_storage_selected", "尚未选择备份目录，请先在“存储”中选择或新建备份目录"
	case errors.Is(err, ErrUnsafePath):
		return http.StatusBadRequest, "unsafe_path", "路径包含符号链接/重解析点或指向不安全位置，已拒绝访问"
	case errors.Is(err, ErrInvalidPath):
		return http.StatusBadRequest, "invalid_path", "路径不合法：" + err.Error()
	case errors.Is(err, ErrNotFound), os.IsNotExist(err):
		return http.StatusNotFound, "not_found", "路径或记录不存在"
	default:
		return http.StatusInternalServerError, "storage_error", err.Error()
	}
}

func (a *App) routeAPI(w http.ResponseWriter, r *http.Request, sub string) {
	sub = strings.Trim(sub, "/")
	if a.routePreferencesAPI(w, r, sub) {
		return
	}
	if a.routeAutomation(w, r, sub) {
		return
	}
	if a.routeCloud(w, r, sub) {
		return
	}
	if a.routeRestore(w, r, sub) {
		return
	}
	if a.routeApple(w, r, sub) {
		return
	}
	switch sub {
	case "health":
		a.handleHealth(w, r)
	case "capabilities":
		a.handleCapabilities(w, r)
	case "storage":
		if !a.allow(w, r, http.MethodGet) {
			return
		}
		a.writeJSON(w, http.StatusOK, a.storage.View())
	case "storage/select":
		if !a.allow(w, r, http.MethodPost) || !a.checkWrite(w, r) {
			return
		}
		a.handleStorageSelect(w, r)
	case "devices":
		if !a.allow(w, r, http.MethodGet) {
			return
		}
		a.writeJSON(w, http.StatusOK, a.storage.DevicesView())
	case "records":
		if !a.allow(w, r, http.MethodGet) {
			return
		}
		a.handleRecords(w, r)
	case "records/delete":
		if !a.allow(w, r, http.MethodPost) || !a.checkWrite(w, r) {
			return
		}
		a.handleRecordsDelete(w, r)
	case "trash":
		if !a.allow(w, r, http.MethodGet) {
			return
		}
		a.writeJSON(w, http.StatusOK, a.storage.ListTrash())
	case "trash/restore":
		if !a.allow(w, r, http.MethodPost) || !a.checkWrite(w, r) {
			return
		}
		a.handleTrashRestore(w, r)
	case "trash/purge":
		if !a.allow(w, r, http.MethodPost) || !a.checkWrite(w, r) {
			return
		}
		a.handleTrashPurge(w, r)
	case "files":
		if !a.allow(w, r, http.MethodGet) {
			return
		}
		a.handleFiles(w, r)
	case "files/download":
		if !a.allow(w, r, http.MethodGet) {
			return
		}
		a.handleDownload(w, r)
	case "session":
		if !a.allow(w, r, http.MethodGet) {
			return
		}
		a.writeJSON(w, http.StatusOK, a.session.Snapshot())
	case "session/start":
		if !a.allow(w, r, http.MethodPost) || !a.checkWrite(w, r) {
			return
		}
		a.handleSessionStart(w, r)
	case "session/stop":
		if !a.allow(w, r, http.MethodPost) || !a.checkWrite(w, r) {
			return
		}
		a.handleSessionStop(w, r)
	case "session/logout":
		if !a.allow(w, r, http.MethodPost) || !a.checkWrite(w, r) {
			return
		}
		a.handleSessionLogout(w, r)
	case "network/diagnostics":
		a.handleNetworkDiagnostics(w, r)
	case "events":
		a.handleEvents(w, r)
	case "logs":
		if !a.allow(w, r, http.MethodGet) {
			return
		}
		a.handleLogs(w, r)
	default:
		a.writeError(w, http.StatusNotFound, "not_found", "未知的 API 路径：/api/v1/"+sub)
	}
}

func (a *App) handleHealth(w http.ResponseWriter, r *http.Request) {
	if !a.allow(w, r, http.MethodGet, http.MethodHead) {
		return
	}
	rel := a.storage.SelectedRel()
	exists := false
	if rel != "" {
		if _, err := a.storage.SelectedRoot(); err == nil {
			exists = true
		}
	}
	snap := a.session.Snapshot()
	a.writeJSON(w, http.StatusOK, map[string]any{
		"status":        "ok",
		"name":          appName,
		"version":       appVersion,
		"upstream":      upstreamVer,
		"goVersion":     runtime.Version(),
		"os":            runtime.GOOS,
		"arch":          runtime.GOARCH,
		"pid":           os.Getpid(),
		"time":          ts(time.Now()),
		"uptimeSeconds": int64(time.Since(a.started).Seconds()),
		"listen":        a.listen,
		"web":           map[string]any{"mode": a.webMode},
		"storage": map[string]any{
			"shareDir": a.storage.ShareDir(), "selected": rel, "selectedPath": a.storage.SelectedPath(), "selectedExists": exists,
			"basePath": a.storage.BaseRoot(), "xiaomiRoot": a.storage.EffectiveLayout().XiaomiRoot, "appleRoot": a.storage.EffectiveLayout().AppleRoot,
		},
		"protocol": map[string]any{
			"available": snap.Protocol.Available, "running": snap.Running, "state": snap.State,
			"exitCode": snap.ExitCode, "exitedAt": snap.ExitedAt, "error": snap.Error,
			"recovery": snap.Recovery, "targetHosts": a.session.DiscoveryPlan().Hosts,
		},
		"smb":        a.smb.Info(),
		"desktop":    a.cfg.Desktop,
		"webService": a.webServiceView(),
	})
}

func (a *App) handleCapabilities(w http.ResponseWriter, r *http.Request) {
	if !a.allow(w, r, http.MethodGet) {
		return
	}
	token := ""
	if a.cfg.CSRF {
		token = a.csrfToken
	}
	a.writeJSON(w, http.StatusOK, map[string]any{
		"name":            appName,
		"version":         appVersion,
		"upstreamVersion": upstreamVer,
		"apiVersion":      "v1",
		"platform":        runtime.GOOS,
		"arch":            runtime.GOARCH,
		"appBase":         appPrefix,
		"apiBase":         "/api/v1",
		"web":             map[string]any{"mode": a.webMode, "dir": a.webDir},
		"auth": map[string]any{
			"accessTokenRequired": a.cfg.AccessToken != "",
			"csrfRequired":        a.cfg.CSRF,
			"csrfHeader":          "X-Guicang-CSRF",
			"requestHeader":       "X-Guicang-Request",
			"csrfToken":           token,
			"note":                "写操作需要 X-Guicang-Request: 1 与 X-Guicang-CSRF（页面 meta 或本字段提供）；GET 不需要。",
		},
		"features": map[string]any{
			"storage":             true,
			"storageSelect":       true,
			"devices":             true,
			"records":             true,
			"fileBrowser":         true,
			"download":            true,
			"trash":               true,
			"trashRestore":        true,
			"permanentDelete":     true,
			"protocolSession":     true,
			"sse":                 true,
			"logs":                true,
			"accessToken":         true,
			"smbHelperFound":      a.smbHelper,
			"smbRunning":          a.smb.Ready(),
			"retention":           a.automation != nil,
			"autoCleanup":         a.automation != nil,
			"tasks":               a.automation != nil,
			"cloudDevices":        a.cloud != nil,
			"crossDeviceRestore":  a.restore != nil,
			"desktop":             a.cfg.Desktop,
			"preferences":         true,
			"deviceNameEditable":  true,
			"backupLocations":     true,
			"webService":          true,
			"networkDiagnostics":  true,
			"autoRecovery":        true,
			"appleBackup":         true,
			"platforms":           true,
			"unifiedBackupLayout": true,
		},
		"smb": a.smb.Info(),
		"endpoints": []string{
			"GET /healthz", "GET /api/v1/health", "GET /api/v1/capabilities",
			"GET /api/v1/storage", "POST /api/v1/storage/select",
			"GET /api/v1/storage/layout",
			"GET /api/v1/devices", "GET /api/v1/records", "POST /api/v1/records/delete",
			"GET /api/v1/trash", "POST /api/v1/trash/restore", "POST /api/v1/trash/purge",
			"GET /api/v1/files?path=.", "GET /api/v1/files/download?path=...",
			"GET /api/v1/session", "POST /api/v1/session/start", "POST /api/v1/session/stop", "POST /api/v1/session/logout",
			"GET /api/v1/events", "GET /api/v1/logs?source=backend|protocol&lines=200",
			"GET /api/v1/network/diagnostics",
			"GET/PUT /api/v1/settings", "GET /api/v1/automation",
			"GET /api/v1/cleanup/preview", "POST /api/v1/cleanup",
			"GET /api/v1/tasks", "DELETE /api/v1/tasks/{id}", "POST /api/v1/tasks/{id}/{action}",
			"GET /api/v1/cloud-devices", "POST /api/v1/cloud-devices/delete",
			"GET /api/v1/restore-shares", "POST /api/v1/restore-shares", "DELETE /api/v1/restore-shares/{device}",
			"GET /api/v1/preferences", "PUT /api/v1/device/name",
			"GET /api/v1/backup-locations", "POST /api/v1/backup-locations",
			"POST /api/v1/backup-locations/pick-folder", "DELETE /api/v1/backup-locations/{id}",
			"GET /api/v1/web-service", "PUT /api/v1/web-service",
			"GET /api/v1/platforms",
			"GET /api/v1/apple/status", "GET /api/v1/apple/backups",
			"POST /api/v1/apple/devices/{udid}/backup",
		},
		"protocol": a.session.ProtocolInfo(),
		"notes": []string{
			"手机备份的完整链路（SMB/DFS/账号绑定）由独立协议运行时会话负责；本后端管理本机存储、文件、回收站与协议进程状态。",
			"未选择/未安装协议运行时时，服务仍可正常启动并提供存储管理。",
		},
	})
}

func (a *App) handleStorageSelect(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Rel    string `json:"rel"`
		Path   string `json:"path"`
		Create bool   `json:"create"`
	}
	if st, code, msg := decodeJSON(r, &req); st != 0 {
		a.writeError(w, st, code, msg)
		return
	}
	input := req.Rel
	if strings.TrimSpace(req.Path) != "" {
		input = req.Path
	}
	view, err := a.storage.Select(input, req.Create)
	if err != nil {
		st, code, msg := a.storageErrStatus(err)
		a.writeError(w, st, code, msg)
		return
	}
	a.writeJSON(w, http.StatusOK, view)
}

func (a *App) handleRecords(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	device := strings.TrimSpace(q.Get("device"))
	kind := strings.TrimSpace(q.Get("kind"))
	status := strings.TrimSpace(q.Get("status"))
	if kind != "" && kind != "all" && kind != "app" {
		a.writeError(w, http.StatusBadRequest, "invalid_filter", "kind 只能是 all 或 app")
		return
	}
	if status != "" && status != "complete" && status != "incomplete" {
		a.writeError(w, http.StatusBadRequest, "invalid_filter", "status 只能是 complete 或 incomplete")
		return
	}
	view := a.storage.RecordsView(device, kind, status)
	a.writeJSON(w, http.StatusOK, view)
}

func (a *App) handleRecordsDelete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs     []string `json:"ids"`
		Mode    string   `json:"mode"`
		Confirm string   `json:"confirm"`
	}
	if st, code, msg := decodeJSON(r, &req); st != 0 {
		a.writeError(w, st, code, msg)
		return
	}
	if len(req.IDs) == 0 {
		a.writeError(w, http.StatusBadRequest, "missing_ids", "请提供要删除的记录 ids")
		return
	}
	if len(req.IDs) > 100 {
		a.writeError(w, http.StatusBadRequest, "too_many_ids", "一次最多删除 100 条记录")
		return
	}
	if req.Mode != "trash" && req.Mode != "permanent" {
		a.writeError(w, http.StatusBadRequest, "invalid_mode", "mode 必须是 trash 或 permanent")
		return
	}
	if req.Mode == "permanent" && req.Confirm != "PERMANENT" {
		a.writeError(w, http.StatusBadRequest, "confirm_required", "永久删除需要显式确认：confirm 必须为 PERMANENT")
		return
	}
	var (
		results []DeleteResult
		err     error
	)
	if req.Mode == "trash" {
		results, err = a.storage.TrashRecords(req.IDs)
	} else {
		results, err = a.storage.PermanentDeleteRecords(req.IDs)
	}
	if err != nil {
		st, code, msg := a.storageErrStatus(err)
		a.writeError(w, st, code, msg)
		return
	}
	ok, failed := countResults(results)
	a.writeJSON(w, http.StatusOK, map[string]any{
		"mode": req.Mode, "results": results, "deleted": ok, "succeeded": ok, "failed": failed, "ok": failed == 0,
	})
}

func countResults(results []DeleteResult) (ok, failed int) {
	for _, r := range results {
		if r.OK {
			ok++
		} else {
			failed++
		}
	}
	return
}

func (a *App) handleTrashRestore(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs []string `json:"ids"`
	}
	if st, code, msg := decodeJSON(r, &req); st != 0 {
		a.writeError(w, st, code, msg)
		return
	}
	if len(req.IDs) == 0 || len(req.IDs) > 100 {
		a.writeError(w, http.StatusBadRequest, "invalid_ids", "请提供 1–100 个回收站条目 id")
		return
	}
	results, err := a.storage.RestoreTrash(req.IDs)
	if err != nil {
		st, code, msg := a.storageErrStatus(err)
		a.writeError(w, st, code, msg)
		return
	}
	ok, failed := countResults(results)
	a.writeJSON(w, http.StatusOK, map[string]any{"action": "restore", "results": results, "succeeded": ok, "failed": failed, "ok": failed == 0})
}

func (a *App) handleTrashPurge(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs     []string `json:"ids"`
		Confirm string   `json:"confirm"`
	}
	if st, code, msg := decodeJSON(r, &req); st != 0 {
		a.writeError(w, st, code, msg)
		return
	}
	if len(req.IDs) == 0 || len(req.IDs) > 100 {
		a.writeError(w, http.StatusBadRequest, "invalid_ids", "请提供 1–100 个回收站条目 id")
		return
	}
	if req.Confirm != "PERMANENT" {
		a.writeError(w, http.StatusBadRequest, "confirm_required", "彻底清除回收站条目需要显式确认：confirm 必须为 PERMANENT")
		return
	}
	results, err := a.storage.PurgeTrash(req.IDs)
	if err != nil {
		st, code, msg := a.storageErrStatus(err)
		a.writeError(w, st, code, msg)
		return
	}
	ok, failed := countResults(results)
	a.writeJSON(w, http.StatusOK, map[string]any{"action": "purge", "results": results, "succeeded": ok, "failed": failed, "ok": failed == 0})
}

func (a *App) handleFiles(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	if strings.TrimSpace(p) == "" {
		p = "."
	}
	listing, err := a.storage.ListFiles(p)
	if err != nil {
		st, code, msg := a.storageErrStatus(err)
		a.writeError(w, st, code, msg)
		return
	}
	a.writeJSON(w, http.StatusOK, listing)
}

func contentDisposition(name string) string {
	var b strings.Builder
	for _, r := range name {
		if r > 31 && r < 127 && r != '"' && r != '\\' && r != ';' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	ascii := b.String()
	if strings.Trim(ascii, "_") == "" {
		ascii = "download"
	}
	return fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, ascii, url.PathEscape(name))
}

func (a *App) handleDownload(w http.ResponseWriter, r *http.Request) {
	p := strings.TrimSpace(r.URL.Query().Get("path"))
	if p == "" || p == "." {
		a.writeError(w, http.StatusBadRequest, "missing_path", "请提供要下载的文件 path")
		return
	}
	f, info, name, err := a.storage.OpenFile(p)
	if err != nil {
		st, code, msg := a.storageErrStatus(err)
		a.writeError(w, st, code, msg)
		return
	}
	defer f.Close()
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", contentDisposition(name))
	h.Set("Cache-Control", "private, no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	// ServeContent handles Range and Content-Length on the already-validated handle.
	http.ServeContent(w, r, name, info.ModTime(), f)
}

func (a *App) handleSessionStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ResumeOnly bool   `json:"resumeOnly"`
		Mode       string `json:"mode"`
	}
	if st, code, msg := decodeJSON(r, &req); st != 0 {
		a.writeError(w, st, code, msg)
		return
	}
	resume := req.ResumeOnly || req.Mode == "resume"
	if err := a.session.Start(resume); err != nil {
		snap := a.session.Snapshot()
		status := http.StatusInternalServerError
		code := "start_failed"
		var se *StartError
		if errors.As(err, &se) {
			code = se.Code
			switch code {
			case "session_running":
				status = http.StatusConflict
			case "protocol_unavailable":
				status = http.StatusServiceUnavailable
			case "spawn_failed":
				status = http.StatusBadGateway
			}
		}
		a.writeJSON(w, status, map[string]any{
			"error":   map[string]any{"code": code, "message": err.Error()},
			"code":    code,
			"message": err.Error(),
			"session": snap,
		})
		return
	}
	a.writeJSON(w, http.StatusOK, a.session.Snapshot())
}

func (a *App) handleSessionStop(w http.ResponseWriter, r *http.Request) {
	var req struct{}
	if st, code, msg := decodeJSON(r, &req); st != 0 {
		a.writeError(w, st, code, msg)
		return
	}
	a.writeJSON(w, http.StatusOK, a.session.Stop(false, 5*time.Second))
}

func (a *App) handleSessionLogout(w http.ResponseWriter, r *http.Request) {
	var req struct{}
	if st, code, msg := decodeJSON(r, &req); st != 0 {
		a.writeError(w, st, code, msg)
		return
	}
	snap, err := a.session.Logout(6 * time.Second)
	if err != nil {
		status := http.StatusBadGateway
		code := "logout_failed"
		var se *StartError
		if errors.As(err, &se) {
			code = se.Code
			if code == "protocol_unavailable" {
				status = http.StatusServiceUnavailable
			}
		}
		a.writeJSON(w, status, map[string]any{
			"error":   map[string]any{"code": code, "message": err.Error()},
			"code":    code,
			"message": err.Error(),
			"session": snap,
		})
		return
	}
	a.writeJSON(w, http.StatusOK, snap)
}

func (a *App) handleLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	source := strings.TrimSpace(q.Get("source"))
	if source == "" {
		source = "backend"
	}
	lines := 200
	if raw := strings.TrimSpace(q.Get("lines")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			a.writeError(w, http.StatusBadRequest, "invalid_lines", "lines 必须是整数")
			return
		}
		lines = n
	}
	if lines < 1 {
		lines = 1
	}
	if lines > 500 {
		lines = 500
	}
	switch source {
	case "backend":
		path := a.log.Path()
		out, truncated, err := tailLogFile(path, lines)
		if err != nil && !os.IsNotExist(err) {
			a.writeError(w, http.StatusInternalServerError, "log_read_failed", "读取后端日志失败："+err.Error())
			return
		}
		if out == nil {
			out = []string{}
		}
		a.writeJSON(w, http.StatusOK, map[string]any{"source": "backend", "file": logFileName, "lines": out, "count": len(out), "truncated": truncated})
	case "protocol":
		snap := a.session.Snapshot()
		tail := snap.StderrTail
		truncated := false
		if len(tail) > lines {
			tail = tail[len(tail)-lines:]
			truncated = true
		}
		if tail == nil {
			tail = []string{}
		}
		a.writeJSON(w, http.StatusOK, map[string]any{"source": "protocol", "lines": tail, "count": len(tail), "truncated": truncated})
	default:
		a.writeError(w, http.StatusBadRequest, "invalid_source", "source 只能是 backend 或 protocol")
	}
}

// handleEvents streams the session snapshot as Server-Sent Events. The initial
// event is sent immediately; every state change triggers a fresh snapshot.
func (a *App) handleEvents(w http.ResponseWriter, r *http.Request) {
	if !a.allow(w, r, http.MethodGet) {
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		a.writeError(w, http.StatusInternalServerError, "sse_unsupported", "当前连接不支持流式响应")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache, no-transform")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")

	snap, ch, cancel := a.session.Subscribe()
	defer cancel()

	w.WriteHeader(http.StatusOK)
	if _, err := io.WriteString(w, "retry: 3000\n\n"); err != nil {
		return
	}
	fl.Flush()
	send := func(v SessionView) bool {
		data, err := json.Marshal(v)
		if err != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "event: session\ndata: %s\n\n", data); err != nil {
			return false
		}
		fl.Flush()
		return true
	}
	if !send(snap) {
		return
	}
	hb := time.NewTicker(15 * time.Second)
	defer hb.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-a.shutdownCh:
			return
		case <-hb.C:
			if _, err := io.WriteString(w, ": keep-alive\n\n"); err != nil {
				return
			}
			fl.Flush()
		case <-ch:
			if !send(a.session.Snapshot()) {
				return
			}
		}
	}
}
