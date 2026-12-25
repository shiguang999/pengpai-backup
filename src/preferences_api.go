package main

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// --- response shapes --------------------------------------------------------

// preferencesView is the payload of GET /api/v1/preferences and of a successful
// PUT /api/v1/device/name.
type preferencesView struct {
	DisplayName        string         `json:"displayName"`
	DefaultDisplayName string         `json:"defaultDisplayName"`
	ComputerName       string         `json:"computerName"`
	BackupRoot         string         `json:"backupRoot"`        // desired configured root
	BackupRootCurrent  string         `json:"backupRootCurrent"` // active Storage root ("" if unavailable)
	DefaultBackupRoot  string         `json:"defaultBackupRoot"`
	CustomBackupRoot   bool           `json:"customBackupRoot"`
	WebService         webServiceView `json:"webService"`
	Desktop            bool           `json:"desktop"`
	RestartRequired    bool           `json:"restartRequired"`
	BackupRootWarning  string         `json:"backupRootWarning,omitempty"`
}

// backupLocationView is one entry of GET /api/v1/backup-locations.
type backupLocationView struct {
	ID        string `json:"id"`
	Path      string `json:"path"`
	Label     string `json:"label"`
	CreatedAt int64  `json:"createdAt"`
	Current   bool   `json:"current"` // equals the desired backup root
	Active    bool   `json:"active"`  // equals the root currently serving storage
	IsDefault bool   `json:"isDefault"`
	Exists    bool   `json:"exists"`
}

// backupLocationsView is the payload of GET /api/v1/backup-locations.
type backupLocationsView struct {
	Current         string               `json:"current"` // desired configured root
	CurrentActive   string               `json:"currentActive"`
	Default         string               `json:"default"`
	Desired         string               `json:"desired"` // alias of current
	RestartRequired bool                 `json:"restartRequired"`
	Locations       []backupLocationView `json:"locations"`
}

type backupLocationAddResponse struct {
	OK               bool               `json:"ok"`
	RestartRequired  bool               `json:"restartRequired"`
	RestartScheduled bool               `json:"restartScheduled"`
	Migrated         *migrationResult   `json:"migrated,omitempty"`
	Location         backupLocationView `json:"location"`
	Warning          string             `json:"warning,omitempty"`
	backupLocationsView
}

type backupLocationDeleteResponse struct {
	OK           bool   `json:"ok"`
	DeletedFiles bool   `json:"deletedFiles"`
	Path         string `json:"path"`
	Files        int64  `json:"files"`
	Bytes        int64  `json:"bytes"`
	Removed      bool   `json:"removed"`
	Missing      bool   `json:"missing,omitempty"`
	backupLocationsView
}

// --- App helpers ------------------------------------------------------------

// defaultBackupRootPath is the default BASE backup folder: the share dir. The
// canonical platform roots live below it (pengpaiback / apple). The legacy
// <shareDir>\Backup path is only used by startup upgrade resolution.
func (a *App) defaultBackupRootPath() string {
	share := a.cfg.ShareDir
	if strings.TrimSpace(share) == "" {
		share = filepath.Join(a.cfg.DataDir, "share")
	}
	return filepath.Clean(share)
}

// desiredBackupRootPath is the configured BASE folder that becomes active on
// the next start: desktop.backupRoot from ui-settings.json reinterpreted as a
// base (native.7 child roots map to their parent), or the default when unset.
func (a *App) desiredBackupRootPath() string {
	if p := strings.TrimSpace(a.settings.BackupRoot()); p != "" {
		return basePathForStoredLocation(p, a.cfg.ShareDir)
	}
	return a.defaultBackupRootPath()
}

// activeBackupRootPath is the base folder storage currently serves (it only
// changes on restart after a backup-location switch).
func (a *App) activeBackupRootPath() string {
	if a.storage == nil {
		return ""
	}
	return a.storage.BaseRoot()
}

func (a *App) restartRequiredNow() bool {
	return !sameBackupPath(a.desiredBackupRootPath(), a.activeBackupRootPath())
}

func (a *App) preferencesView() preferencesView {
	host := computerName()
	desired := a.desiredBackupRootPath()
	active := a.activeBackupRootPath()
	def := a.defaultBackupRootPath()
	ws := webServiceView{}
	if a.web != nil {
		ws = a.web.View()
	}
	name := a.settings.DisplayName()
	if _, err := validateDisplayName(name); err != nil {
		name = sanitizeDefaultDisplayName(host)
	}
	return preferencesView{
		DisplayName:        name,
		DefaultDisplayName: sanitizeDefaultDisplayName(host),
		ComputerName:       host,
		BackupRoot:         desired,
		BackupRootCurrent:  active,
		DefaultBackupRoot:  def,
		CustomBackupRoot:   !sameBackupPath(desired, def),
		WebService:         ws,
		Desktop:            a.cfg.Desktop,
		RestartRequired:    !sameBackupPath(desired, active),
		BackupRootWarning:  a.backupRootWarning,
	}
}

// ensureSavedLocations makes sure the default and desired roots are always
// present in the saved locations list.
func (a *App) ensureSavedLocations() {
	if a.settings == nil {
		return
	}
	def := a.defaultBackupRootPath()
	desired := a.desiredBackupRootPath()
	add := func(p, label string) {
		if strings.TrimSpace(p) == "" {
			return
		}
		if _, _, err := a.settings.AddLocation(p, "", label); err != nil && a.log != nil {
			a.log.Warnf("preferences: cannot save protected location %q: %v", p, err)
		}
	}
	add(def, defaultLocationLabel)
	if sameBackupPath(desired, def) {
		return
	}
	add(desired, currentLocationLabel)
}

// backupLocationsView builds the union of saved entries plus the always-present
// default, desired/current and active roots.
func (a *App) backupLocationsView() backupLocationsView {
	desired := a.desiredBackupRootPath()
	active := a.activeBackupRootPath()
	def := a.defaultBackupRootPath()
	saved := a.settings.Locations()
	entries := make([]desktopLocation, 0, len(saved)+3)
	seen := map[string]bool{}
	add := func(loc desktopLocation) {
		if strings.TrimSpace(loc.Path) == "" {
			return
		}
		if loc.ID == "" {
			loc.ID = locationID(loc.Path)
		}
		if seen[loc.ID] {
			return
		}
		seen[loc.ID] = true
		entries = append(entries, loc)
	}
	for _, loc := range saved {
		// Reinterpret persisted paths as base folders (native.7 saved the Xiaomi
		// child root); duplicates that collapse onto the same base are dropped.
		base := basePathForStoredLocation(loc.Path, a.cfg.ShareDir)
		if base == "" {
			continue
		}
		loc.Path = base
		loc.ID = locationID(base)
		add(loc)
	}
	add(desktopLocation{ID: locationID(def), Path: def, Label: defaultLocationLabel})
	if !sameBackupPath(desired, def) {
		add(desktopLocation{ID: locationID(desired), Path: desired, Label: currentLocationLabel})
	}
	if active != "" {
		add(desktopLocation{ID: locationID(active), Path: active, Label: activeLocationLabel})
	}
	type weighted struct {
		v      backupLocationView
		weight int
	}
	items := make([]weighted, 0, len(entries))
	for _, e := range entries {
		isDefault := sameBackupPath(e.Path, def)
		isCurrent := sameBackupPath(e.Path, desired)
		isActive := active != "" && sameBackupPath(e.Path, active)
		label := e.Label
		if label == "" {
			switch {
			case isDefault:
				label = defaultLocationLabel
			case isCurrent:
				label = currentLocationLabel
			default:
				label = filepath.Base(filepath.Clean(e.Path))
			}
		}
		w := 3
		switch {
		case isDefault:
			w = 0
		case isCurrent:
			w = 1
		case isActive:
			w = 2
		}
		items = append(items, weighted{v: backupLocationView{
			ID:        e.ID,
			Path:      filepath.Clean(e.Path),
			Label:     label,
			CreatedAt: e.CreatedAt,
			Current:   isCurrent,
			Active:    isActive,
			IsDefault: isDefault,
			Exists:    plainDirExists(e.Path),
		}, weight: w})
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].weight != items[j].weight {
			return items[i].weight < items[j].weight
		}
		if items[i].v.CreatedAt != items[j].v.CreatedAt {
			return items[i].v.CreatedAt < items[j].v.CreatedAt
		}
		return strings.ToLower(items[i].v.Path) < strings.ToLower(items[j].v.Path)
	})
	out := make([]backupLocationView, 0, len(items))
	for _, it := range items {
		out = append(out, it.v)
	}
	return backupLocationsView{
		Current:         desired,
		CurrentActive:   active,
		Default:         def,
		Desired:         desired,
		RestartRequired: !sameBackupPath(desired, active),
		Locations:       out,
	}
}

func (a *App) savedLocationByID(id string) (desktopLocation, bool) {
	for _, loc := range a.settings.Locations() {
		base := basePathForStoredLocation(loc.Path, a.cfg.ShareDir)
		if locationID(base) == id {
			loc.Path = base
			loc.ID = id
			return loc, true
		}
	}
	return desktopLocation{}, false
}

// migrationSource is the tree copied by "migrate": the root storage is actually
// serving, or the desired root when nothing is active yet.
func (a *App) migrationSource() string {
	if active := a.activeBackupRootPath(); active != "" && plainDirExists(active) {
		return active
	}
	if desired := a.desiredBackupRootPath(); desired != "" && plainDirExists(desired) {
		return desired
	}
	return ""
}

// migrationWouldCopy reports whether "migrate":true would actually copy a tree:
// a usable source exists, differs from the target and is not nested with it.
func (a *App) migrationWouldCopy(target string) bool {
	source := a.migrationSource()
	if source == "" || sameBackupPath(source, target) {
		return false
	}
	return !isSameOrAncestorPath(source, target) && !isSameOrAncestorPath(target, source)
}

// migrateBackupsToTarget implements "migrate" for the unified layout: the
// canonical Xiaomi tree is copied into <target>\pengpaiback and the canonical
// Apple tree into <target>\apple. The source is never modified or removed.
// Owned friendly-alias links are skipped (they are recreated at the target on
// restart) so junction/symlink targets are not duplicated. Unknown links still
// make the migration fail safely.
func (a *App) migrateBackupsToTarget(target string) (*migrationResult, error) {
	source := a.migrationSource()
	if source == "" {
		return &migrationResult{Source: "", Target: target, Verified: true}, nil
	}
	if sameBackupPath(source, target) {
		return nil, nil
	}
	var srcLayout backupLayout
	if a.storage != nil && sameBackupPath(a.storage.BaseRoot(), source) {
		srcLayout = a.storage.EffectiveLayout()
	} else {
		l, derr := deriveBackupLayout(source)
		if derr != nil {
			return nil, derr
		}
		if sameBackupPath(source, a.defaultBackupRootPath()) && hasDevices(filepath.Join(source, "Backup")) {
			l = layoutForUpgradeDefault(source)
		}
		srcLayout = l
	}
	dstLayout, derr := deriveBackupLayout(target)
	if derr != nil {
		return nil, derr
	}
	res := &migrationResult{Source: source, Target: target, Verified: true}
	add := func(r *migrationResult) {
		if r == nil {
			return
		}
		res.Files += r.Files
		res.Dirs += r.Dirs
		res.Bytes += r.Bytes
	}
	// Xiaomi canonical tree -> <target>\pengpaiback.
	if info, lerr := os.Lstat(srcLayout.XiaomiRoot); lerr == nil && info.IsDir() && !isLinkOrReparse(info) {
		if merr := os.MkdirAll(dstLayout.XiaomiRoot, 0o755); merr != nil {
			return nil, fmt.Errorf("创建目标 Xiaomi 目录失败：%w", merr)
		}
		devicesArea := filepath.Join(srcLayout.XiaomiRoot, devicesDirName)
		r, merr := migrateBackupTreeSkipping(srcLayout.XiaomiRoot, dstLayout.XiaomiRoot, func(name string, info os.FileInfo) bool {
			p := filepath.Join(srcLayout.XiaomiRoot, name)
			if isLinkOrReparse(info) {
				if t, ok := readAliasTarget(p); ok && isOwnedAliasTarget(t, devicesArea, nil) {
					return true // friendly alias link: recreated on restart
				}
			}
			// Legacy base where Apple lived inside <xiaomiRoot>\apple: that tree
			// is migrated separately to <target>\apple, never nested under pengpaiback.
			if name == appleDirName && sameBackupPath(srcLayout.AppleRoot, filepath.Join(srcLayout.XiaomiRoot, appleDirName)) && !sameBackupPath(srcLayout.AppleRoot, dstLayout.AppleRoot) {
				return true
			}
			return false
		})
		if merr != nil {
			return nil, merr
		}
		add(r)
	}
	// Apple canonical tree -> <target>\apple.
	if srcLayout.AppleRoot != "" && !sameBackupPath(srcLayout.AppleRoot, dstLayout.AppleRoot) {
		if info, lerr := os.Lstat(srcLayout.AppleRoot); lerr == nil && info.IsDir() && !isLinkOrReparse(info) {
			if merr := os.MkdirAll(dstLayout.AppleRoot, 0o755); merr != nil {
				return nil, fmt.Errorf("创建目标 Apple 目录失败：%w", merr)
			}
			r, merr := migrateBackupTreeSkipping(srcLayout.AppleRoot, dstLayout.AppleRoot, func(name string, info os.FileInfo) bool {
				if !isLinkOrReparse(info) {
					return false
				}
				t, ok := readAliasTarget(filepath.Join(srcLayout.AppleRoot, name))
				if !ok {
					return false
				}
				rel, rerr := filepath.Rel(srcLayout.AppleRoot, t)
				return rerr == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) &&
					!strings.ContainsRune(rel, filepath.Separator) && validAppleUDID(rel)
			})
			if merr != nil {
				return nil, merr
			}
			add(r)
		}
	}
	// Make sure the target base exposes the full unified layout.
	_, _ = ensureLayoutDirs(dstLayout)
	return res, nil
}

// backupActivityBlocking reports whether changing the backup location now could
// disrupt a live transfer: a running protocol session or an active restore share.
func (a *App) backupActivityBlocking() (bool, string) {
	if a.session != nil {
		if snap := a.session.Snapshot(); snap.Running {
			return true, "协议会话正在运行，可能仍在接收手机备份；请先停止会话，再更改备份位置"
		}
	}
	if a.restore != nil && a.restore.Active() != nil {
		return true, "跨设备还原共享正在使用当前备份目录；请先结束还原共享，再更改备份位置"
	}
	return false, ""
}

// validateBackupTarget validates a user-chosen backup root.
func (a *App) validateBackupTarget(raw string) (string, error) {
	clean, err := normalizeBackupRootPath(raw)
	if err != nil {
		return "", err
	}
	// Paths are base folders. A native.7 child root (<base>\pengpaiback or
	// <base>\apple) or the old default <share>\Backup is reinterpreted as its
	// base so the UI never stores a platform child as the configured base.
	base := basePathForStoredLocation(clean, a.cfg.ShareDir)
	if base == "" {
		base = clean
	}
	if err := validateBackupTargetAgainst(base, a.cfg.DataDir, a.cfg.ProtocolDataDir); err != nil {
		return "", err
	}
	return base, nil
}

func backupPathErrStatus(err error) (int, string, string) {
	switch {
	case errors.Is(err, ErrUnsafePath):
		return http.StatusBadRequest, "unsafe_path", err.Error()
	case errors.Is(err, ErrInvalidPath):
		return http.StatusBadRequest, "invalid_path", err.Error()
	default:
		return http.StatusInternalServerError, "backup_path_failed", err.Error()
	}
}

func boolQuery(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true", "1", "yes", "on":
		return true
	default:
		return false
	}
}

// --- routing ----------------------------------------------------------------

// routePreferencesAPI handles /api/v1/preferences, /device/name,
// /backup-locations..., /web-service. It reports whether the path was handled.
func (a *App) routePreferencesAPI(w http.ResponseWriter, r *http.Request, sub string) bool {
	switch sub {
	case "preferences":
		if !a.allow(w, r, http.MethodGet) {
			return true
		}
		a.writeJSON(w, http.StatusOK, a.preferencesView())
		return true
	case "device/name":
		if !a.allow(w, r, http.MethodPut) || !a.checkWrite(w, r) {
			return true
		}
		a.handleDeviceNamePut(w, r)
		return true
	case "backup-locations":
		switch r.Method {
		case http.MethodGet:
			a.writeJSON(w, http.StatusOK, a.backupLocationsView())
		case http.MethodPost:
			if !a.checkWrite(w, r) {
				return true
			}
			a.handleBackupLocationAdd(w, r)
		default:
			a.allow(w, r, http.MethodGet, http.MethodPost)
		}
		return true
	case "storage/layout":
		a.handleStorageLayout(w, r)
		return true
	case "backup-locations/pick-folder":
		if !a.allow(w, r, http.MethodPost) || !a.checkWrite(w, r) {
			return true
		}
		a.handleBackupPickFolder(w, r)
		return true
	case "web-service":
		switch r.Method {
		case http.MethodGet:
			a.writeJSON(w, http.StatusOK, a.webServiceView())
		case http.MethodPut:
			if !a.checkWrite(w, r) {
				return true
			}
			a.handleWebServicePut(w, r)
		default:
			a.allow(w, r, http.MethodGet, http.MethodPut)
		}
		return true
	}
	if strings.HasPrefix(sub, "backup-locations/") {
		rest := strings.TrimPrefix(sub, "backup-locations/")
		if rest == "" || strings.Contains(rest, "/") {
			a.writeError(w, http.StatusNotFound, "not_found", "未知的 API 路径：/api/v1/"+sub)
			return true
		}
		if !a.allow(w, r, http.MethodDelete) || !a.checkWrite(w, r) {
			return true
		}
		a.handleBackupLocationDelete(w, r, rest)
		return true
	}
	return false
}

func (a *App) webServiceView() webServiceView {
	if a.web == nil {
		return webServiceView{URL: displayURL(a.cfg.WebListen)}
	}
	return a.web.View()
}

// --- handlers ---------------------------------------------------------------

func (a *App) handleDeviceNamePut(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DisplayName string `json:"displayName"`
	}
	if st, code, msg := decodeJSON(r, &req); st != 0 {
		a.writeError(w, st, code, msg)
		return
	}
	name, err := validateDisplayName(req.DisplayName)
	if err != nil {
		a.writeError(w, http.StatusBadRequest, "invalid_display_name", err.Error())
		return
	}
	if err := a.settings.SetDisplayName(name); err != nil {
		a.writeError(w, http.StatusInternalServerError, "save_failed", "保存设备名称失败："+err.Error())
		return
	}
	if a.log != nil {
		a.log.Infof("preferences: displayName set to %q (running protocol reloads %s on mtime change)", name, uiSettingsFileName)
	}
	a.writeJSON(w, http.StatusOK, a.preferencesView())
}

func (a *App) handleBackupPickFolder(w http.ResponseWriter, r *http.Request) {
	var req struct{}
	if st, code, msg := decodeJSON(r, &req); st != 0 {
		a.writeError(w, st, code, msg)
		return
	}
	if a.pickFolder == nil {
		a.writeError(w, http.StatusBadGateway, "picker_failed", "当前环境不支持打开原生文件夹选择器")
		return
	}
	p, cancelled, err := a.pickFolder()
	p = strings.TrimSpace(p)
	if err != nil {
		a.writeError(w, http.StatusBadGateway, "picker_failed", "打开选择文件夹对话框失败："+err.Error())
		return
	}
	if cancelled || p == "" {
		a.writeJSON(w, http.StatusOK, map[string]any{"cancelled": true, "path": ""})
		return
	}
	a.writeJSON(w, http.StatusOK, map[string]any{"cancelled": false, "path": filepath.Clean(p)})
}

func (a *App) handleWebServicePut(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if st, code, msg := decodeJSON(r, &req); st != 0 {
		a.writeError(w, st, code, msg)
		return
	}
	if req.Enabled == nil {
		a.writeError(w, http.StatusBadRequest, "invalid_request", "请提供 enabled（true 或 false）")
		return
	}
	if err := a.toggleWebService(*req.Enabled); err != nil {
		var be *webBindError
		switch {
		case errors.As(err, &be):
			a.writeJSON(w, http.StatusConflict, map[string]any{
				"error":      map[string]any{"code": "web_bind_failed", "message": err.Error()},
				"code":       "web_bind_failed",
				"message":    err.Error(),
				"webService": a.webServiceView(),
			})
		case errors.Is(err, ErrWebServiceUnavailable):
			a.writeError(w, http.StatusConflict, "web_service_unavailable", err.Error())
		default:
			a.writeError(w, http.StatusInternalServerError, "web_service_failed", err.Error())
		}
		return
	}
	_ = a.writeDesktopRuntime()
	a.writeJSON(w, http.StatusOK, a.webServiceView())
}

func (a *App) handleBackupLocationAdd(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path     string `json:"path"`
		Label    string `json:"label"`
		Migrate  bool   `json:"migrate"`
		Activate *bool  `json:"activate"`
	}
	if st, code, msg := decodeJSON(r, &req); st != 0 {
		a.writeError(w, st, code, msg)
		return
	}
	target, verr := a.validateBackupTarget(req.Path)
	if verr != nil {
		a.writeError(w, http.StatusBadRequest, "invalid_path", verr.Error())
		return
	}
	label, lerr := normalizeLocationLabel(req.Label)
	if lerr != nil {
		a.writeError(w, http.StatusBadRequest, "invalid_label", lerr.Error())
		return
	}
	activate := req.Activate == nil || *req.Activate
	desired := a.desiredBackupRootPath()
	def := a.defaultBackupRootPath()
	sameAsDesired := sameBackupPath(target, desired)
	switching := activate && !sameAsDesired

	if switching || (req.Migrate && a.migrationWouldCopy(target)) {
		if busy, msg := a.backupActivityBlocking(); busy {
			a.writeError(w, http.StatusConflict, "backup_in_progress", msg)
			return
		}
	}
	// Pre-flight the migration before creating anything: a nested target or a
	// non-empty target is rejected without side effects (and without creating a
	// directory inside the live backup tree).
	source := ""
	if req.Migrate {
		source = a.migrationSource()
		if source != "" && !sameBackupPath(source, target) {
			if isSameOrAncestorPath(source, target) || isSameOrAncestorPath(target, source) {
				a.writeError(w, http.StatusBadRequest, "invalid_path", "目标目录不能位于当前备份目录之内，也不能包含当前备份目录")
				return
			}
			if info, lerr := os.Lstat(target); lerr == nil {
				if isLinkOrReparse(info) {
					a.writeError(w, http.StatusBadRequest, "unsafe_path", "目标目录是链接或重解析点，已拒绝迁移")
					return
				}
				if !info.IsDir() {
					a.writeError(w, http.StatusBadRequest, "invalid_path", "目标路径已存在但不是文件夹")
					return
				}
				if entries, rerr := os.ReadDir(target); rerr != nil {
					a.writeError(w, http.StatusInternalServerError, "migration_failed", "读取目标目录失败："+rerr.Error())
					return
				} else if len(entries) > 0 {
					a.writeError(w, http.StatusConflict, "target_not_empty", "目标目录不是空目录，为避免覆盖已有文件已拒绝迁移；请选择空目录，或不勾选“迁移现有备份”")
					return
				}
			} else if !os.IsNotExist(lerr) {
				a.writeError(w, http.StatusInternalServerError, "migration_failed", "检查目标目录失败："+lerr.Error())
				return
			}
		}
	}
	if err := ensureBackupDir(target); err != nil {
		st, code, msg := backupPathErrStatus(err)
		a.writeError(w, st, code, msg)
		return
	}

	var migrated *migrationResult
	if req.Migrate {
		switch {
		case source == "":
			migrated = &migrationResult{Source: "", Target: target, Verified: true}
		case sameBackupPath(source, target):
			// Switching back to the root that is already serving: nothing to copy.
			migrated = nil
		default:
			res, merr := a.migrateBackupsToTarget(target)
			if merr != nil {
				st, code := migrationErrorStatus(merr)
				a.writeError(w, st, code, merr.Error())
				return
			}
			migrated = res
		}
	}

	defaultLabel := filepath.Base(filepath.Clean(target))
	if sameBackupPath(target, def) {
		defaultLabel = defaultLocationLabel
	}
	if _, _, aerr := a.settings.AddLocation(target, label, defaultLabel); aerr != nil {
		a.writeError(w, http.StatusInternalServerError, "save_failed", "保存备份位置失败："+aerr.Error())
		return
	}

	restartScheduled := false
	warnMsg := ""
	if switching {
		if serr := a.settings.SetBackupRoot(target); serr != nil {
			a.writeError(w, http.StatusInternalServerError, "save_failed", "保存备份位置失败："+serr.Error())
			return
		}
		if a.cfg.Desktop {
			if werr := a.writeDesktopRestartSignal("backupRootChanged"); werr == nil {
				restartScheduled = true
				if a.log != nil {
					a.log.Infof("preferences: backup root changed to %q in desktop mode; restart signal written", target)
				}
			} else {
				warnMsg = "备份位置已保存，但无法写入桌面重启信号；请手动重启桌面应用使其生效"
				if a.log != nil {
					a.log.Warnf("preferences: backup root changed to %q but the restart signal could not be written: %v", target, werr)
				}
			}
		} else if a.log != nil {
			a.log.Infof("preferences: backup root changed to %q; restart required", target)
		}
	}

	view := a.backupLocationsView()
	entry := backupLocationView{
		ID:        locationID(target),
		Path:      filepath.Clean(target),
		Current:   sameBackupPath(target, view.Current),
		Active:    sameBackupPath(target, view.CurrentActive),
		IsDefault: sameBackupPath(target, view.Default),
		Exists:    plainDirExists(target),
	}
	for _, lv := range view.Locations {
		if lv.ID == entry.ID {
			entry = lv
			break
		}
	}
	resp := backupLocationAddResponse{
		OK:                  true,
		RestartRequired:     view.RestartRequired,
		RestartScheduled:    restartScheduled,
		Migrated:            migrated,
		Location:            entry,
		Warning:             warnMsg,
		backupLocationsView: view,
	}
	a.writeJSON(w, http.StatusOK, resp)
}

// apiFailure is a status/code/message triple returned by deletion guards.
type apiFailure struct {
	Status  int
	Code    string
	Message string
}

// guardDeleteLocation enforces that deleteFiles=true may only remove a plain
// saved directory that overlaps neither the active nor the default backup root
// and is not an ancestor of app/system data.
func (a *App) guardDeleteLocation(saved desktopLocation) (string, *apiFailure) {
	clean, err := normalizeBackupRootPath(saved.Path)
	if err != nil {
		return "", &apiFailure{http.StatusBadRequest, "invalid_path", "保存的备份路径不合法：" + err.Error()}
	}
	if locationID(clean) != saved.ID {
		return "", &apiFailure{http.StatusBadRequest, "invalid_path", "备份位置条目与路径不一致"}
	}
	if err := validateBackupTargetAgainst(clean, a.cfg.DataDir, a.cfg.ProtocolDataDir); err != nil {
		return "", &apiFailure{http.StatusConflict, "location_protected", "该目录受保护，已拒绝删除：" + err.Error()}
	}
	for _, root := range []string{a.defaultBackupRootPath(), a.desiredBackupRootPath(), a.activeBackupRootPath()} {
		if strings.TrimSpace(root) == "" {
			continue
		}
		if isSameOrAncestorPath(clean, root) || isSameOrAncestorPath(root, clean) {
			return "", &apiFailure{http.StatusConflict, "location_protected", "该目录与默认或当前备份目录重叠，已拒绝删除"}
		}
	}
	home, _ := os.UserHomeDir()
	for _, p := range []string{
		a.cfg.DataDir, a.cfg.ProtocolDataDir, executableDir(), home,
		os.Getenv("SystemRoot"), os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)"), os.Getenv("ProgramData"),
	} {
		if strings.TrimSpace(p) == "" {
			continue
		}
		if isSameOrAncestorPath(clean, p) {
			return "", &apiFailure{http.StatusConflict, "location_protected", "该目录包含应用或系统数据，已拒绝删除：" + p}
		}
	}
	return clean, nil
}

func (a *App) handleBackupLocationDelete(w http.ResponseWriter, r *http.Request, id string) {
	q := r.URL.Query()
	deleteFiles := boolQuery(q.Get("deleteFiles"))
	confirm := boolQuery(q.Get("confirm"))

	view := a.backupLocationsView()
	var entry *backupLocationView
	for i := range view.Locations {
		if view.Locations[i].ID == id {
			e := view.Locations[i]
			entry = &e
			break
		}
	}
	if entry == nil {
		a.writeError(w, http.StatusNotFound, "location_not_found", "未找到该备份位置")
		return
	}
	if entry.IsDefault || entry.Current || entry.Active {
		a.writeError(w, http.StatusConflict, "location_protected", "默认备份目录或当前正在使用的备份目录不能移除或删除；请先切换到其他目录，重启后再操作")
		return
	}
	saved, ok := a.savedLocationByID(id)
	if !ok {
		a.writeError(w, http.StatusConflict, "location_protected", "该备份位置条目受保护，不能移除")
		return
	}
	if !deleteFiles {
		if _, _, err := a.settings.RemoveLocation(id); err != nil {
			a.writeError(w, http.StatusInternalServerError, "save_failed", "移除备份位置失败："+err.Error())
			return
		}
		if a.log != nil {
			a.log.Infof("preferences: removed saved backup location %q from the list (files untouched)", saved.Path)
		}
		a.writeJSON(w, http.StatusOK, backupLocationDeleteResponse{
			OK:                  true,
			DeletedFiles:        false,
			Path:                filepath.Clean(saved.Path),
			Removed:             true,
			backupLocationsView: a.backupLocationsView(),
		})
		return
	}
	if !confirm {
		a.writeError(w, http.StatusBadRequest, "confirm_required", "删除备份文件夹需要显式确认：deleteFiles=true 时必须同时提供 confirm=true")
		return
	}
	target, fail := a.guardDeleteLocation(saved)
	if fail != nil {
		a.writeError(w, fail.Status, fail.Code, fail.Message)
		return
	}
	info, lerr := os.Lstat(target)
	if lerr != nil {
		if os.IsNotExist(lerr) {
			if _, _, err := a.settings.RemoveLocation(id); err != nil {
				a.writeError(w, http.StatusInternalServerError, "save_failed", "移除备份位置失败："+err.Error())
				return
			}
			a.writeJSON(w, http.StatusOK, backupLocationDeleteResponse{
				OK:                  true,
				DeletedFiles:        false,
				Missing:             true,
				Path:                target,
				Removed:             true,
				backupLocationsView: a.backupLocationsView(),
			})
			return
		}
		a.writeError(w, http.StatusInternalServerError, "delete_failed", "检查备份文件夹失败："+lerr.Error())
		return
	}
	if isLinkOrReparse(info) || !info.IsDir() {
		a.writeError(w, http.StatusConflict, "unsafe_path", "目标不是普通文件夹（疑似链接、重解析点或文件），已拒绝递归删除")
		return
	}
	files, bytes, derr := deleteTreeCounted(target)
	if derr != nil {
		a.writeError(w, http.StatusInternalServerError, "delete_failed", fmt.Sprintf("删除备份文件夹失败（已删除 %d 个文件 / %d 字节）：%v", files, bytes, derr))
		return
	}
	if _, _, err := a.settings.RemoveLocation(id); err != nil {
		a.writeError(w, http.StatusInternalServerError, "save_failed", "文件夹已删除，但从列表移除条目失败："+err.Error())
		return
	}
	if a.log != nil {
		a.log.Infof("preferences: deleted backup folder %q recursively (%d files, %d bytes); source list entry removed", target, files, bytes)
	}
	a.writeJSON(w, http.StatusOK, backupLocationDeleteResponse{
		OK:                  true,
		DeletedFiles:        true,
		Path:                target,
		Files:               files,
		Bytes:               bytes,
		Removed:             true,
		backupLocationsView: a.backupLocationsView(),
	})
}

// deleteTreeCounted recursively deletes a plain directory, removing links or
// reparse points themselves without following them, and returns the number of
// files and total bytes removed.
func deleteTreeCounted(path string) (files, bytes int64, err error) {
	info, lerr := os.Lstat(path)
	if lerr != nil {
		if os.IsNotExist(lerr) {
			return 0, 0, nil
		}
		return 0, 0, lerr
	}
	if isLinkOrReparse(info) || !info.IsDir() {
		return 0, 0, fmt.Errorf("%w: %s", ErrUnsafePath, path)
	}
	entries, rerr := os.ReadDir(path)
	if rerr != nil {
		return 0, 0, rerr
	}
	remove := func(p string) error {
		if err := os.Remove(p); err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			// A read-only attribute blocks os.Remove on Windows; clear it once.
			_ = os.Chmod(p, 0o700)
			if err2 := os.Remove(p); err2 != nil && !os.IsNotExist(err2) {
				return err
			}
		}
		return nil
	}
	for _, e := range entries {
		child := filepath.Join(path, e.Name())
		ci, ierr := os.Lstat(child)
		if ierr != nil {
			if os.IsNotExist(ierr) {
				continue
			}
			return files, bytes, ierr
		}
		if ci.IsDir() && !isLinkOrReparse(ci) {
			f, b, derr := deleteTreeCounted(child)
			files += f
			bytes += b
			if derr != nil {
				return files, bytes, derr
			}
			continue
		}
		if rerr := remove(child); rerr != nil {
			return files, bytes, rerr
		}
		files++
		if ci.Mode().IsRegular() {
			bytes += ci.Size()
		}
	}
	if rerr := remove(path); rerr != nil {
		return files, bytes, rerr
	}
	return files, bytes, nil
}
