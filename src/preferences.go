package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// Desktop preference files live next to settings.json in the data directory.
// ui-settings.json is also read by the Python protocol (ui_bridge.py
// --settings-file): the "settings" section is the protocol's storage identity
// and directed-discovery document, while "desktop" holds native-only
// preferences. Unknown top-level/settings/desktop fields are preserved.
const (
	uiSettingsFileName       = "ui-settings.json"
	desktopRuntimeFileName   = "desktop-runtime.json"
	desktopRestartSignalName = "desktop-restart.signal"
	desktopQuitSignalName    = "desktop-quit.signal"

	fallbackDisplayName      = "Windows电脑"
	maxDisplayNameRunes      = 32
	maxLocationLabelRunes    = 60
	defaultLocationLabel     = "默认备份目录"
	currentLocationLabel     = "当前备份目录"
	activeLocationLabel      = "正在使用的备份目录"
	restartExitCode          = 75
	desktopWatchInterval     = 250 * time.Millisecond
	protocolSettingsFileName = uiSettingsFileName
)

// desktopLocation is one saved backup directory entry in ui-settings.json.
type desktopLocation struct {
	ID        string `json:"id"`
	Path      string `json:"path"`
	Label     string `json:"label"`
	CreatedAt int64  `json:"createdAt"`
}

// --- display name -----------------------------------------------------------

// computerName returns os.Hostname() (trimmed). It is informational; the
// display-name helpers below make a safe default from it.
func computerName() string {
	h, err := os.Hostname()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(h)
}

// sanitizeDefaultDisplayName turns a host name into a valid device label:
// control characters are dropped, runs of spaces collapsed, the value is
// trimmed and limited to 32 runes, with "Windows电脑" as the final fallback.
func sanitizeDefaultDisplayName(host string) string {
	var b strings.Builder
	n := 0
	lastSpace := false
	for _, r := range strings.TrimSpace(host) {
		if unicode.IsControl(r) {
			continue
		}
		if unicode.IsSpace(r) {
			if n == 0 || lastSpace {
				continue
			}
			lastSpace = true
			b.WriteRune(' ')
			n++
		} else {
			lastSpace = false
			b.WriteRune(r)
			n++
		}
		if n >= maxDisplayNameRunes {
			break
		}
	}
	out := strings.TrimSpace(b.String())
	if out == "" {
		return fallbackDisplayName
	}
	return out
}

// hostDisplayName is the default device name for a fresh ui-settings.json.
func hostDisplayName() string { return sanitizeDefaultDisplayName(computerName()) }

// validateDisplayName validates a user-supplied device name: it is trimmed and
// must then be 1..32 Unicode runes without control characters.
func validateDisplayName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", errors.New("设备名称不能为空")
	}
	if !utf8.ValidString(name) {
		return "", errors.New("设备名称不是有效的 UTF-8 文本")
	}
	if utf8.RuneCountInString(name) > maxDisplayNameRunes {
		return "", fmt.Errorf("设备名称不能超过 %d 个字符", maxDisplayNameRunes)
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", errors.New("设备名称不能包含控制字符")
		}
	}
	return name, nil
}

// --- path helpers -----------------------------------------------------------

// normalizeBackupRootPath validates an absolute base backup folder candidate:
// absolute, no ".." segments, control characters or NUL, and never a
// drive/volume/filesystem root itself. One-level bases such as E:\Pengpai are
// valid: the canonical platform roots are <base>\pengpaiback and <base>\apple,
// so the SMB helper's served parent (<base>) is never a drive root.
func normalizeBackupRootPath(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", errors.New("请提供备份目录的绝对路径")
	}
	if len(p) > 2048 {
		return "", errors.New("路径过长")
	}
	for _, r := range p {
		if r == 0 || unicode.IsControl(r) {
			return "", errors.New("路径包含非法控制字符")
		}
	}
	for _, seg := range strings.FieldsFunc(p, func(r rune) bool { return r == '\\' || r == '/' }) {
		if seg == ".." {
			return "", errors.New("路径不能包含 .. 片段")
		}
	}
	if !filepath.IsAbs(p) {
		return "", errors.New("必须使用绝对路径")
	}
	clean := filepath.Clean(p)
	if clean == "." || clean == string(filepath.Separator) {
		return "", errors.New("路径不合法")
	}
	// Windows paths need an explicit drive/UNC volume and a non-empty path
	// below it (C:\ and \\server\share are roots). Unix absolute paths have no
	// VolumeName, so only the filesystem root "/" is rejected above.
	if runtime.GOOS == "windows" {
		vol := filepath.VolumeName(clean)
		rest := strings.TrimPrefix(clean, vol)
		rest = strings.TrimLeft(rest, `\/`)
		if vol == "" || rest == "" {
			return "", errors.New("不能选择磁盘或共享的根目录")
		}
		if strings.HasSuffix(rest, ":") {
			return "", errors.New("不能选择磁盘根目录")
		}
	}
	return clean, nil
}

// isVolumeRootPath reports whether p is a drive, UNC share or filesystem root
// itself (C:\, \\server\share, /). A backup root whose parent is such a root is
// rejected because the SMB helper would have to export that root.
func isVolumeRootPath(p string) bool {
	clean := filepath.Clean(p)
	if clean == "." {
		return true
	}
	if runtime.GOOS == "windows" {
		vol := filepath.VolumeName(clean)
		if vol == "" {
			return false
		}
		rest := strings.TrimLeft(strings.TrimPrefix(clean, vol), `\/`)
		return rest == ""
	}
	return clean == string(filepath.Separator)
}

// canonicalPath resolves links/short names when the path exists; otherwise it
// returns the cleaned lexical path.
func canonicalPath(p string) string {
	if strings.TrimSpace(p) == "" {
		return ""
	}
	c := filepath.Clean(p)
	if e, err := filepath.EvalSymlinks(c); err == nil {
		c = filepath.Clean(e)
	}
	return c
}

func foldPath(p string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(p)
	}
	return p
}

// sameBackupPath compares two backup-directory paths canonically (resolving
// links/short names when they exist and folding case on Windows).
func sameBackupPath(a, b string) bool {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return false
	}
	return foldPath(canonicalPath(a)) == foldPath(canonicalPath(b))
}

// isSameOrAncestorPath reports whether target equals other or is a lexical
// ancestor of it (after canonicalisation when the paths exist).
func isSameOrAncestorPath(target, other string) bool {
	ct, co := foldPath(canonicalPath(target)), foldPath(canonicalPath(other))
	if ct == "" || co == "" {
		return false
	}
	if ct == co {
		return true
	}
	rel, err := filepath.Rel(ct, co)
	if err != nil || filepath.IsAbs(rel) {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

// locationID is the stable public id of a backup directory: the first 12 hex
// characters of sha256 over the folded, cleaned absolute path.
func locationID(path string) string {
	sum := sha256.Sum256([]byte(foldPath(filepath.Clean(strings.TrimSpace(path)))))
	return hex.EncodeToString(sum[:])[:12]
}

// plainDirExists reports whether path is an existing plain directory (not a
// symlink, junction or any other reparse point).
func plainDirExists(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir() && !isLinkOrReparse(info)
}

// ensureBackupDir creates dir when missing and validates that the result is a
// plain directory. It never follows a final symlink/junction.
func ensureBackupDir(dir string) error {
	info, err := os.Lstat(dir)
	switch {
	case err == nil:
		if isLinkOrReparse(info) {
			return fmt.Errorf("%w: 目标目录是链接或重解析点", ErrUnsafePath)
		}
		if !info.IsDir() {
			return fmt.Errorf("%w: 目标路径已存在但不是文件夹", ErrInvalidPath)
		}
		return nil
	case os.IsNotExist(err):
		if mkerr := os.MkdirAll(dir, 0o755); mkerr != nil {
			return fmt.Errorf("创建备份目录失败：%w", mkerr)
		}
		info, err = os.Lstat(dir)
		if err != nil {
			return err
		}
		if isLinkOrReparse(info) || !info.IsDir() {
			return fmt.Errorf("%w: 目标不是可用的普通文件夹", ErrUnsafePath)
		}
		return nil
	default:
		return err
	}
}

// normalizeLocationLabel validates an optional user label for a saved backup
// directory. Empty means "use the default label".
func normalizeLocationLabel(raw string) (string, error) {
	label := strings.TrimSpace(raw)
	if label == "" {
		return "", nil
	}
	if utf8.RuneCountInString(label) > maxLocationLabelRunes {
		return "", fmt.Errorf("备注名称不能超过 %d 个字符", maxLocationLabelRunes)
	}
	for _, r := range label {
		if unicode.IsControl(r) {
			return "", errors.New("备注名称不能包含控制字符")
		}
	}
	return label, nil
}

// --- ui-settings.json model -------------------------------------------------

// settingsSection is the protocol-compatible "settings" object. Unknown keys
// (broadcastTargets and any future fields) are kept verbatim.
type settingsSection struct {
	DisplayName string
	extra       map[string]json.RawMessage
}

func (s *settingsSection) UnmarshalJSON(b []byte) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	s.extra = map[string]json.RawMessage{}
	s.DisplayName = ""
	for k, v := range m {
		if k == "displayName" {
			var name string
			if err := json.Unmarshal(v, &name); err == nil {
				s.DisplayName = name
			}
			continue
		}
		s.extra[k] = v
	}
	return nil
}

func (s settingsSection) MarshalJSON() ([]byte, error) {
	m := make(map[string]json.RawMessage, len(s.extra)+1)
	for k, v := range s.extra {
		m[k] = v
	}
	name, err := json.Marshal(s.DisplayName)
	if err != nil {
		return nil, err
	}
	m["displayName"] = name
	return json.Marshal(m)
}

// desktopSection is the native-only "desktop" object in ui-settings.json.
type desktopSection struct {
	BackupRoot string
	WebEnabled bool
	Locations  []desktopLocation
	extra      map[string]json.RawMessage
}

func (d *desktopSection) UnmarshalJSON(b []byte) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	d.extra = map[string]json.RawMessage{}
	d.BackupRoot = ""
	d.WebEnabled = false
	d.Locations = nil
	for k, v := range m {
		switch k {
		case "backupRoot":
			var s string
			if err := json.Unmarshal(v, &s); err == nil {
				d.BackupRoot = s
			}
		case "webEnabled":
			var web bool
			if err := json.Unmarshal(v, &web); err == nil {
				d.WebEnabled = web
			}
		case "locations":
			var locs []desktopLocation
			if err := json.Unmarshal(v, &locs); err == nil {
				d.Locations = locs
			}
		default:
			d.extra[k] = v
		}
	}
	return nil
}

func (d desktopSection) MarshalJSON() ([]byte, error) {
	m := make(map[string]json.RawMessage, len(d.extra)+3)
	for k, v := range d.extra {
		m[k] = v
	}
	root, err := json.Marshal(d.BackupRoot)
	if err != nil {
		return nil, err
	}
	m["backupRoot"] = root
	web, err := json.Marshal(d.WebEnabled)
	if err != nil {
		return nil, err
	}
	m["webEnabled"] = web
	locs := d.Locations
	if locs == nil {
		locs = []desktopLocation{}
	}
	lb, err := json.Marshal(locs)
	if err != nil {
		return nil, err
	}
	m["locations"] = lb
	return json.Marshal(m)
}

// uiSettingsFile is the whole ui-settings.json document.
type uiSettingsFile struct {
	Settings                   settingsSection
	DefaultStorageNameMigrated bool
	Desktop                    desktopSection
	extra                      map[string]json.RawMessage
}

func (f *uiSettingsFile) UnmarshalJSON(b []byte) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	f.extra = map[string]json.RawMessage{}
	f.Settings = settingsSection{}
	f.Desktop = desktopSection{}
	f.DefaultStorageNameMigrated = false
	for k, v := range m {
		switch k {
		case "settings":
			if err := json.Unmarshal(v, &f.Settings); err != nil {
				return fmt.Errorf("settings: %w", err)
			}
		case "defaultStorageNameMigrated":
			var migrated bool
			if err := json.Unmarshal(v, &migrated); err != nil {
				return fmt.Errorf("defaultStorageNameMigrated: %w", err)
			}
			f.DefaultStorageNameMigrated = migrated
		case "desktop":
			if err := json.Unmarshal(v, &f.Desktop); err != nil {
				return fmt.Errorf("desktop: %w", err)
			}
		default:
			f.extra[k] = v
		}
	}
	return nil
}

func (f uiSettingsFile) MarshalJSON() ([]byte, error) {
	m := make(map[string]json.RawMessage, len(f.extra)+3)
	for k, v := range f.extra {
		m[k] = v
	}
	sb, err := json.Marshal(f.Settings)
	if err != nil {
		return nil, err
	}
	m["settings"] = sb
	db, err := json.Marshal(f.Desktop)
	if err != nil {
		return nil, err
	}
	m["desktop"] = db
	mb, err := json.Marshal(f.DefaultStorageNameMigrated)
	if err != nil {
		return nil, err
	}
	m["defaultStorageNameMigrated"] = mb
	return json.Marshal(m)
}

func cloneUISettingsFile(f uiSettingsFile) uiSettingsFile {
	out := f
	out.extra = make(map[string]json.RawMessage, len(f.extra))
	for k, v := range f.extra {
		out.extra[k] = v
	}
	out.Settings.extra = make(map[string]json.RawMessage, len(f.Settings.extra))
	for k, v := range f.Settings.extra {
		out.Settings.extra[k] = v
	}
	out.Desktop.extra = make(map[string]json.RawMessage, len(f.Desktop.extra))
	for k, v := range f.Desktop.extra {
		out.Desktop.extra[k] = v
	}
	out.Desktop.Locations = append([]desktopLocation{}, f.Desktop.Locations...)
	return out
}

func newDefaultUISettingsFile() uiSettingsFile {
	return uiSettingsFile{
		Settings: settingsSection{
			DisplayName: hostDisplayName(),
			// The protocol's discovery_targets.py reads settings.broadcastTargets.
			extra: map[string]json.RawMessage{"broadcastTargets": json.RawMessage("[]")},
		},
		DefaultStorageNameMigrated: true,
		Desktop: desktopSection{
			WebEnabled: false,
			Locations:  []desktopLocation{},
			extra:      map[string]json.RawMessage{},
		},
		extra: map[string]json.RawMessage{},
	}
}

// writeFileAtomicMtime is writeFileAtomic plus a guarantee that the file's
// mtime_ns changes even on filesystems with coarse timestamps. The Python
// protocol caches storage_name() by (st_mtime_ns, st_size), so a same-size
// rename within one timestamp tick would otherwise be missed.
func writeFileAtomicMtime(path string, data []byte, perm os.FileMode) error {
	var prevNano int64
	if info, err := os.Stat(path); err == nil {
		prevNano = info.ModTime().UnixNano()
	}
	if err := writeFileAtomic(path, data, perm); err != nil {
		return err
	}
	if prevNano != 0 {
		if info, err := os.Stat(path); err == nil && info.ModTime().UnixNano() == prevNano {
			fixed := time.Unix(0, prevNano+int64(time.Millisecond))
			if now := time.Now(); now.After(fixed) {
				fixed = now
			}
			if cerr := os.Chtimes(path, fixed, fixed); cerr != nil {
				return fmt.Errorf("更新文件修改时间失败：%w", cerr)
			}
		}
	}
	return nil
}

// uiSettingsStore serialises reads/writes of ui-settings.json. Mutations are
// atomic (temp file + rename) and are rolled back in memory on write failure.
type uiSettingsStore struct {
	mu       sync.Mutex
	path     string
	log      *AppLog
	file     uiSettingsFile
	volatile bool // true: in-memory only (data dir unusable); never written
}

// OpenUISettings loads <dataDir>\ui-settings.json, creating it with hostname
// defaults on first run. A corrupt file is renamed aside (never silently
// overwritten) and defaults are created anew.
func OpenUISettings(dataDir string, log *AppLog) (*uiSettingsStore, error) {
	dir := filepath.Clean(dataDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	s := &uiSettingsStore{path: filepath.Join(dir, uiSettingsFileName), log: log}
	data, err := os.ReadFile(s.path)
	switch {
	case err == nil:
		var f uiSettingsFile
		if jerr := json.Unmarshal(data, &f); jerr != nil {
			backup := s.path + ".corrupt-" + fmt.Sprint(time.Now().UnixNano())
			if rerr := os.Rename(s.path, backup); rerr != nil {
				return nil, fmt.Errorf("ui-settings.json 无法解析（%v），且无法备份损坏文件：%w", jerr, rerr)
			}
			if log != nil {
				log.Warnf("preferences: ui-settings.json is unreadable (%v); kept as %q and created defaults", jerr, backup)
			}
			f = newDefaultUISettingsFile()
			s.file = f
			if werr := s.persist(s.file); werr != nil {
				return nil, werr
			}
			return s, nil
		}
		s.file = f
		changed := s.normalizeLoaded()
		if changed {
			if werr := s.persist(s.file); werr != nil {
				if log != nil {
					log.Warnf("preferences: cannot rewrite normalized ui-settings.json: %v", werr)
				}
			}
		}
		return s, nil
	case os.IsNotExist(err):
		s.file = newDefaultUISettingsFile()
		if werr := s.persist(s.file); werr != nil {
			return nil, werr
		}
		if log != nil {
			log.Infof("preferences: created %s with displayName=%q", s.path, s.file.Settings.DisplayName)
		}
		return s, nil
	default:
		return nil, err
	}
}

// newVolatileUISettings returns an in-memory store used only when the data dir
// is unusable at startup. It lets the rest of the app start; writes succeed in
// memory but are not persisted.
func newVolatileUISettings() *uiSettingsStore {
	return &uiSettingsStore{file: newDefaultUISettingsFile(), volatile: true}
}

// normalizeLoaded fixes up an existing document in memory: a missing/invalid
// displayName becomes the hostname default, the protocol's legacy-name
// migration flag is enabled, and location entries get stable ids. It reports
// whether the document should be rewritten.
func (s *uiSettingsStore) normalizeLoaded() bool {
	changed := false
	name, err := validateDisplayName(s.file.Settings.DisplayName)
	if err != nil {
		s.file.Settings.DisplayName = hostDisplayName()
		changed = true
	} else if name != s.file.Settings.DisplayName {
		s.file.Settings.DisplayName = name
		changed = true
	}
	if !s.file.DefaultStorageNameMigrated {
		s.file.DefaultStorageNameMigrated = true
		changed = true
	}
	if s.file.Settings.extra == nil {
		s.file.Settings.extra = map[string]json.RawMessage{}
	}
	if _, ok := s.file.Settings.extra["broadcastTargets"]; !ok {
		s.file.Settings.extra["broadcastTargets"] = json.RawMessage("[]")
		changed = true
	}
	if s.file.Desktop.Locations == nil {
		s.file.Desktop.Locations = []desktopLocation{}
	}
	seen := map[string]bool{}
	kept := make([]desktopLocation, 0, len(s.file.Desktop.Locations))
	for _, loc := range s.file.Desktop.Locations {
		loc.Path = strings.TrimSpace(loc.Path)
		if loc.Path == "" {
			changed = true
			continue
		}
		if loc.ID == "" {
			loc.ID = locationID(loc.Path)
			changed = true
		}
		if seen[loc.ID] {
			changed = true
			continue
		}
		seen[loc.ID] = true
		kept = append(kept, loc)
	}
	if len(kept) != len(s.file.Desktop.Locations) {
		s.file.Desktop.Locations = kept
	}
	return changed
}

// persist writes f atomically; callers hold mu (or are still constructing s).
func (s *uiSettingsStore) persist(f uiSettingsFile) error {
	if s.volatile || s.path == "" {
		return nil
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomicMtime(s.path, append(data, '\n'), 0o644)
}

func (s *uiSettingsStore) logf(format string, args ...any) {
	if s != nil && s.log != nil {
		s.log.Infof(format, args...)
	}
}

// mutate applies fn to a clone; the clone is persisted and becomes current
// only when both fn and the write succeed. fn reports whether anything changed.
func (s *uiSettingsStore) mutate(fn func(f *uiSettingsFile) (bool, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := cloneUISettingsFile(s.file)
	changed, err := fn(&next)
	if err != nil || !changed {
		return err
	}
	if err := s.persist(next); err != nil {
		return fmt.Errorf("写入 %s 失败：%w", uiSettingsFileName, err)
	}
	s.file = next
	return nil
}

func (s *uiSettingsStore) DisplayName() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.file.Settings.DisplayName
}

// SetDisplayName persists a validated device name. The running protocol
// re-reads --settings-file when its (mtime_ns, size) signature changes.
func (s *uiSettingsStore) SetDisplayName(name string) error {
	return s.mutate(func(f *uiSettingsFile) (bool, error) {
		if f.Settings.DisplayName == name {
			return false, nil
		}
		f.Settings.DisplayName = name
		return true, nil
	})
}

func (s *uiSettingsStore) BackupRoot() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.file.Desktop.BackupRoot
}

func (s *uiSettingsStore) SetBackupRoot(root string) error {
	return s.mutate(func(f *uiSettingsFile) (bool, error) {
		if f.Desktop.BackupRoot == root {
			return false, nil
		}
		f.Desktop.BackupRoot = root
		return true, nil
	})
}

func (s *uiSettingsStore) WebEnabled() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.file.Desktop.WebEnabled
}

func (s *uiSettingsStore) SetWebEnabled(enabled bool) error {
	return s.mutate(func(f *uiSettingsFile) (bool, error) {
		if f.Desktop.WebEnabled == enabled {
			return false, nil
		}
		f.Desktop.WebEnabled = enabled
		return true, nil
	})
}

// Locations returns a copy of the persisted location entries.
func (s *uiSettingsStore) Locations() []desktopLocation {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]desktopLocation{}, s.file.Desktop.Locations...)
}

func findLocationIndex(f *uiSettingsFile, id string) int {
	for i := range f.Desktop.Locations {
		if f.Desktop.Locations[i].ID == id {
			return i
		}
	}
	return -1
}

// AddLocation saves path (deduplicated by stable id). A non-empty label
// updates an existing entry's label. It returns the saved entry and whether
// anything was persisted.
func (s *uiSettingsStore) AddLocation(path, label string, defaultLabel string) (desktopLocation, bool, error) {
	var out desktopLocation
	changed := false
	err := s.mutate(func(f *uiSettingsFile) (bool, error) {
		id := locationID(path)
		if idx := findLocationIndex(f, id); idx >= 0 {
			out = f.Desktop.Locations[idx]
			if label != "" && out.Label != label {
				out.Label = label
				f.Desktop.Locations[idx].Label = label
				changed = true
				return true, nil
			}
			return false, nil
		}
		lbl := label
		if lbl == "" {
			lbl = defaultLabel
		}
		if lbl == "" {
			lbl = filepath.Base(filepath.Clean(path))
		}
		out = desktopLocation{ID: id, Path: filepath.Clean(path), Label: lbl, CreatedAt: time.Now().Unix()}
		f.Desktop.Locations = append(f.Desktop.Locations, out)
		changed = true
		return true, nil
	})
	if err != nil {
		return desktopLocation{}, false, err
	}
	return out, changed, nil
}

// RemoveLocation drops a saved entry. It never touches the filesystem.
func (s *uiSettingsStore) RemoveLocation(id string) (desktopLocation, bool, error) {
	var out desktopLocation
	found := false
	err := s.mutate(func(f *uiSettingsFile) (bool, error) {
		idx := findLocationIndex(f, id)
		if idx < 0 {
			return false, nil
		}
		out = f.Desktop.Locations[idx]
		found = true
		f.Desktop.Locations = append(f.Desktop.Locations[:idx], f.Desktop.Locations[idx+1:]...)
		return true, nil
	})
	if err != nil {
		return desktopLocation{}, false, err
	}
	return out, found, nil
}

// MigrateBackupLocations rewrites every saved location path through fn,
// recomputes its stable id and drops entries that collapse onto the same base
// folder (native.7 saved both desktop.backupRoot and locations with the Xiaomi
// child root; after reinterpreting them as base folders they become duplicates).
func (s *uiSettingsStore) MigrateBackupLocations(fn func(string) string) error {
	if s == nil || fn == nil {
		return nil
	}
	return s.mutate(func(f *uiSettingsFile) (bool, error) {
		changed := false
		seen := map[string]bool{}
		out := make([]desktopLocation, 0, len(f.Desktop.Locations))
		for _, loc := range f.Desktop.Locations {
			oldPath := loc.Path
			np := strings.TrimSpace(fn(oldPath))
			if np == "" {
				np = strings.TrimSpace(oldPath)
			}
			nid := locationID(np)
			if np != oldPath {
				loc.Path = np
				changed = true
			}
			if loc.ID != nid {
				loc.ID = nid
				changed = true
			}
			if seen[nid] {
				changed = true
				continue
			}
			seen[nid] = true
			out = append(out, loc)
		}
		if changed {
			f.Desktop.Locations = out
		}
		return changed, nil
	})
}

// basePathForStoredLocation maps a persisted location path onto the unified
// base backup folder. The old default <share>\Backup maps to <share>; native.7
// child roots (<base>\pengpaiback or <base>\apple) map to their parent; legacy
// custom roots with a direct .guicang-devices stay put as their own base.
func basePathForStoredLocation(p, shareDir string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if strings.TrimSpace(shareDir) != "" && sameBackupPath(p, filepath.Join(filepath.Clean(shareDir), "Backup")) {
		return filepath.Clean(shareDir)
	}
	if l, err := deriveBackupLayout(p); err == nil {
		return l.BaseRoot
	}
	if c, err := normalizeBackupRootPath(p); err == nil {
		return c
	}
	return filepath.Clean(p)
}

// --- startup backup-root resolution -----------------------------------------

// backupRootResolution is the outcome of resolving the persisted backup base
// against defaults/legacy layouts before storage/SMB are created.
type backupRootResolution struct {
	Root     string       // effective BASE backup folder for this run
	Default  string       // default base (the share dir)
	Custom   bool         // effective base differs from the default base
	Fallback bool         // saved root was unusable; the default was chosen
	Warning  string       // non-fatal warning(s) to surface
	Layout   backupLayout // effective unified layout (Xiaomi/Apple roots, legacy flags)
}

// resolveStartupBackupRoot decides cfg.BackupRoot (the unified base folder).
// Rules:
//   - no saved root: fresh default base = <shareDir>; if the old default
//     <shareDir>\Backup contains Xiaomi/Apple data it is upgraded in place
//     (legacy Xiaomi root kept, Apple backs migrated), so nothing disappears;
//   - saved root is the old default <shareDir>\Backup: same upgrade mapping;
//   - saved root is a native.7 child root <base>\pengpaiback: base = parent,
//     Xiaomi root stays exactly there; <pengpaiback>\apple is migrated to
//     <base>\apple when it contains Apple backups;
//   - other saved paths: treated as base folders (legacy roots with a direct
//     .guicang-devices are kept in place);
//   - unusable saved roots fall back clearly to the default.
func resolveStartupBackupRoot(savedRoot, defaultRoot, dataDir, protocolDir string, log *AppLog) backupRootResolution {
	legacyDefault := filepath.Clean(defaultRoot)
	defaultBase := filepath.Dir(legacyDefault)
	res := backupRootResolution{Default: defaultBase}
	note := func(warning string) {
		if warning != "" {
			res.Warning = warning
		}
		if res.Warning != "" && log != nil {
			log.Warnf("preferences: %s", res.Warning)
		}
	}
	apply := func(l backupLayout, custom bool) backupRootResolution {
		res.Custom = custom
		res.Root = l.BaseRoot
		res.Layout = l
		res.Warning = strings.Join(l.Warnings, "；")
		note("")
		return res
	}
	upgradeDefault := func(custom bool) backupRootResolution {
		l := layoutForUpgradeDefault(defaultBase)
		l = migrateLegacyAppleRoot(l, log)
		if err, warns := ensureLayoutDirs(l); err != nil {
			res.Root = l.BaseRoot
			res.Layout = l
			res.Warning = "默认备份目录无法使用：" + err.Error()
			note("")
			return res
		} else {
			l.Warnings = append(l.Warnings, warns...)
		}
		res = apply(l, custom)
		return res
	}
	fail := func(warn string) backupRootResolution {
		res.Fallback = true
		res.Warning = warn
		l := layoutForUpgradeDefault(defaultBase)
		l = migrateLegacyAppleRoot(l, log)
		if err, warns := ensureLayoutDirs(l); err != nil {
			res.Warning += "；默认备份目录无法使用：" + err.Error()
		} else {
			l.Warnings = append(l.Warnings, warns...)
		}
		res.Root = l.BaseRoot
		res.Layout = l
		res.Custom = false
		if log != nil {
			log.Warnf("preferences: %s", res.Warning)
		}
		return res
	}
	saved := strings.TrimSpace(savedRoot)
	if saved == "" {
		// Old default with real data: upgrade in place. If the new layout
		// already has data (pengpaiback) prefer it and keep the old dir as-is.
		if hasLegacyDefaultData(legacyDefault) && !plainDirExists(filepath.Join(defaultBase, xiaomiPlatformDirName)) {
			return upgradeDefault(false)
		}
		l := newBackupLayout(defaultBase, filepath.Join(defaultBase, xiaomiPlatformDirName), filepath.Join(defaultBase, appleDirName), false)
		if hasLegacyDefaultData(legacyDefault) {
			l.Warnings = append(l.Warnings, fmt.Sprintf("检测到旧版默认备份目录 %q 仍保留在磁盘上；当前使用新布局 %q", legacyDefault, defaultBase))
		}
		l = migrateLegacyAppleRoot(l, log)
		if err, warns := ensureLayoutDirs(l); err != nil {
			res.Root = l.BaseRoot
			res.Layout = l
			res.Warning = "默认备份目录无法使用：" + err.Error()
			if log != nil {
				log.Warnf("preferences: %s", res.Warning)
			}
			return res
		} else {
			l.Warnings = append(l.Warnings, warns...)
		}
		return apply(l, false)
	}
	if sameBackupPath(saved, legacyDefault) {
		return upgradeDefault(false)
	}
	clean, err := normalizeBackupRootPath(saved)
	if err != nil {
		return fail(fmt.Sprintf("已保存的备份目录 %q 不合法（%v），已回退到默认目录 %q", saved, err, defaultBase))
	}
	if terr := validateBackupTargetAgainst(clean, dataDir, protocolDir); terr != nil {
		return fail(fmt.Sprintf("已保存的备份目录 %q 不可用（%v），已回退到默认目录 %q", clean, terr, defaultBase))
	}
	l, derr := deriveBackupLayout(clean)
	if derr != nil {
		return fail(fmt.Sprintf("已保存的备份目录 %q 不可用（%v），已回退到默认目录 %q", clean, derr, defaultBase))
	}
	l = migrateLegacyAppleRoot(l, log)
	if err, warns := ensureLayoutDirs(l); err != nil {
		return fail(fmt.Sprintf("已保存的备份目录 %q 不可用（%v），已回退到默认目录 %q", clean, err, defaultBase))
	} else {
		l.Warnings = append(l.Warnings, warns...)
	}
	return apply(l, !sameBackupPath(l.BaseRoot, defaultBase))
}

// hasLegacyDefaultData reports whether the old default <share>\Backup holds
// Xiaomi backups (.guicang-devices) or Apple backups (Backup\apple\<UDID>).
func hasLegacyDefaultData(legacyDefault string) bool {
	return hasDevices(legacyDefault) || appleRootHasBackupDirs(filepath.Join(legacyDefault, appleDirName))
}

// validateBackupTargetAgainst rejects directories that are unsafe to use as a
// backup root: the app data dir or its ancestors, the executable dir, the
// user's home, the protocol data dir, and Windows system directories.
func validateBackupTargetAgainst(target, dataDir, protocolDir string) error {
	if target == "" {
		return errors.New("空路径")
	}
	home, _ := os.UserHomeDir()
	exeDir := ""
	if exe, err := os.Executable(); err == nil {
		exeDir = filepath.Dir(exe)
	}
	for _, p := range []string{
		dataDir, exeDir, home,
		os.Getenv("SystemRoot"), os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)"), os.Getenv("ProgramData"),
	} {
		if strings.TrimSpace(p) == "" {
			continue
		}
		if isSameOrAncestorPath(target, p) {
			return fmt.Errorf("不能选择包含应用或系统数据的目录（%s）", p)
		}
	}
	ct := foldPath(canonicalPath(target))
	for _, p := range []string{protocolDir, os.Getenv("SystemRoot")} {
		if strings.TrimSpace(p) == "" {
			continue
		}
		cp := foldPath(canonicalPath(p))
		if cp == "" {
			continue
		}
		if ct == cp || strings.HasPrefix(ct, cp+string(filepath.Separator)) {
			return errors.New("备份目录不能位于协议数据目录或 Windows 系统目录之内")
		}
	}
	return nil
}
