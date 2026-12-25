package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	devicesDirName = ".guicang-devices"
	trashDirName   = ".guicang-trash"
	maxCandidates  = 200
	maxScanDirs    = 4000
	candidateDepth = 5
)

var (
	ErrNoSelection = errors.New("no backup directory is selected")
)

// Candidate is a directory under the share root that can be selected as the
// backup directory. Rel is slash-separated relative to the share root; "."
// means the share root itself.
type Candidate struct {
	Rel        string `json:"rel"`
	Name       string `json:"name"`
	AbsPath    string `json:"absPath"`
	HasDevices bool   `json:"hasDevices"`
	Selected   bool   `json:"selected"`
}

// StorageView is the payload of GET /api/v1/storage.
type StorageView struct {
	ShareDir       string      `json:"shareDir"`
	Selected       string      `json:"selected"`
	SelectedPath   string      `json:"selectedPath"`
	SelectedExists bool        `json:"selectedExists"`
	BasePath       string      `json:"basePath,omitempty"`
	XiaomiRoot     string      `json:"xiaomiRoot,omitempty"`
	AppleRoot      string      `json:"appleRoot,omitempty"`
	Candidates     []Candidate `json:"candidates"`
	Capacity       DiskUsage   `json:"capacity"`
	Writable       bool        `json:"writable"`
	Warnings       []string    `json:"warnings,omitempty"`
	GeneratedAt    string      `json:"generatedAt"`
}

type persistedSettings struct {
	SelectedRel string `json:"selectedRel"`
}

// Storage owns the share-root selection and persists it in
// <data-dir>\settings.json. Mutating filesystem operations are serialized by
// opsMu; state reads take mu.RLock.
type Storage struct {
	mu           sync.RWMutex
	opsMu        sync.Mutex
	dataDir      string
	shareDir     string
	shareReal    string
	settingsPath string
	selectedRel  string
	log          *AppLog

	// Managed mode (desktop backup-location configuration): shareDir is the
	// parent of the configured Xiaomi root and the selection is forced to its
	// basename. Generic candidate discovery and arbitrary Select() are disabled
	// so Storage.SelectedRoot() always matches the Xiaomi root / the SMB root.
	managed   bool
	forcedRel string

	// Unified layout (managed mode): base root plus the Xiaomi protocol root and
	// the Apple iOS backup root. nil for legacy unmanaged storage.
	layout        *backupLayout
	aliasMu       sync.Mutex
	aliasWarnings []string
}

// NewStorage opens the legacy, unmanaged storage rooted at shareDir (keep
// existing behaviour for tests and CLI use).
func NewStorage(dataDir, shareDir string, log *AppLog) (*Storage, error) {
	return newStorage(dataDir, shareDir, "", log)
}

// NewStorageForBackupRoot opens managed storage for a configured base path
// (native.7 saved child roots such as <base>\pengpaiback are reinterpreted as
// their base, so existing Xiaomi backups stay exactly where they are). It
// creates the base/platform directories and exposes Xiaomi/Apple root accessors.
func NewStorageForBackupRoot(dataDir, backupRoot string, log *AppLog) (*Storage, error) {
	layout, err := deriveBackupLayout(backupRoot)
	if err != nil {
		return nil, err
	}
	layout = migrateLegacyAppleRoot(layout, log)
	return NewStorageWithLayout(dataDir, layout, log)
}

// NewStorageWithLayout builds managed storage from an already resolved unified
// layout. Startup uses this so upgrade mappings (old default <share>\Backup
// kept as a legacy Xiaomi root, Apple migration notes) are preserved instead of
// being re-derived from the base path alone.
func NewStorageWithLayout(dataDir string, layout backupLayout, log *AppLog) (*Storage, error) {
	s, err := newStorageForLayout(dataDir, layout, log)
	if err != nil {
		return nil, err
	}
	ferr, warnings := ensureLayoutDirs(*s.layout)
	if ferr != nil {
		return nil, ferr
	}
	s.mu.Lock()
	s.layout.Warnings = append(s.layout.Warnings, warnings...)
	s.mu.Unlock()
	return s, nil
}

// newStorageForLayout builds managed storage around a derived layout. The
// storage share root is the parent of the Xiaomi root and the forced selection
// is its basename, preserving the existing protocol/SMB root semantics.
func newStorageForLayout(dataDir string, layout backupLayout, log *AppLog) (*Storage, error) {
	absData, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	absBase, err := filepath.Abs(layout.BaseRoot)
	if err != nil {
		return nil, err
	}
	absXiaomi, err := filepath.Abs(layout.XiaomiRoot)
	if err != nil {
		return nil, err
	}
	absApple, err := filepath.Abs(layout.AppleRoot)
	if err != nil {
		return nil, err
	}
	layout.BaseRoot, layout.XiaomiRoot, layout.AppleRoot = filepath.Clean(absBase), filepath.Clean(absXiaomi), filepath.Clean(absApple)
	shareDir := filepath.Dir(layout.XiaomiRoot)
	forcedRel := filepath.Base(layout.XiaomiRoot)
	if forcedRel == "" || forcedRel == "." || forcedRel == string(filepath.Separator) {
		return nil, fmt.Errorf("invalid backup root %q", layout.XiaomiRoot)
	}
	if err := os.MkdirAll(absData, 0o755); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	if err := os.MkdirAll(shareDir, 0o755); err != nil {
		return nil, fmt.Errorf("create backup base dir: %w", err)
	}
	realShare, err := filepath.EvalSymlinks(shareDir)
	if err != nil {
		return nil, fmt.Errorf("resolve backup base dir: %w", err)
	}
	s := &Storage{
		dataDir:      filepath.Clean(absData),
		shareDir:     filepath.Clean(shareDir),
		shareReal:    filepath.Clean(realShare),
		settingsPath: filepath.Join(absData, "settings.json"),
		log:          log,
		managed:      true,
		forcedRel:    forcedRel,
		layout:       &layout,
	}
	s.loadSelection()
	return s, nil
}

func newStorage(dataDir, shareDir, forcedRel string, log *AppLog) (*Storage, error) {
	absData, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	absShare, err := filepath.Abs(shareDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(absData, 0o755); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	if err := os.MkdirAll(absShare, 0o755); err != nil {
		return nil, fmt.Errorf("create share dir: %w", err)
	}
	realShare, err := filepath.EvalSymlinks(absShare)
	if err != nil {
		return nil, fmt.Errorf("resolve share dir: %w", err)
	}
	s := &Storage{
		dataDir:      filepath.Clean(absData),
		shareDir:     filepath.Clean(absShare),
		shareReal:    filepath.Clean(realShare),
		settingsPath: filepath.Join(absData, "settings.json"),
		log:          log,
		managed:      forcedRel != "",
		forcedRel:    forcedRel,
	}
	s.loadSelection()
	return s, nil
}

func (s *Storage) logf(format string, args ...any) {
	if s != nil && s.log != nil {
		s.log.Infof(format, args...)
	}
}

func (s *Storage) loadSelection() {
	// Configured backup root: force the selection to its basename. A
	// persisted settings.json selection (e.g. an old "Backup" rel) must never
	// override the configured root.
	if s.managed && s.forcedRel != "" {
		if clean, err := cleanRelPath(s.forcedRel, false); err == nil {
			s.selectedRel = clean
			if serr := s.saveSettings(); serr != nil {
				s.logf("settings: failed to persist forced backup selection: %v", serr)
			}
			return
		}
	}
	var saved persistedSettings
	if data, err := os.ReadFile(s.settingsPath); err == nil {
		if jerr := json.Unmarshal(data, &saved); jerr != nil {
			s.logf("settings: ignoring unreadable settings.json: %v", jerr)
		}
	}
	if saved.SelectedRel != "" {
		clean, err := cleanRelPath(saved.SelectedRel, true)
		if err == nil {
			if info, serr := os.Lstat(s.lexical(clean)); serr == nil && info.IsDir() && !isLinkOrReparse(info) {
				s.selectedRel = clean
				return
			}
		}
		s.logf("settings: saved backup directory %q is no longer usable; re-selecting", saved.SelectedRel)
	}
	// Fresh install: auto-select share root if it already has a backup layout,
	// or the only candidate that does.
	if hasDevices(s.shareReal) {
		s.selectedRel = "."
		_ = s.saveSettings()
		return
	}
	cands, _ := discoverCandidates(s.shareReal)
	var withDevices []Candidate
	for _, c := range cands {
		if c.HasDevices {
			withDevices = append(withDevices, c)
		}
	}
	if len(withDevices) == 1 {
		s.selectedRel = withDevices[0].Rel
		_ = s.saveSettings()
		s.logf("settings: auto-selected backup directory %q", s.selectedRel)
	}
}

func (s *Storage) saveSettings() error {
	data, err := json.MarshalIndent(persistedSettings{SelectedRel: s.selectedRel}, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(s.settingsPath, append(data, '\n'), 0o644)
}

// lexical maps a clean relative path to an absolute path under the resolved
// share root without touching the filesystem.
func (s *Storage) lexical(clean string) string {
	if clean == "." || clean == "" {
		return s.shareReal
	}
	return filepath.Join(s.shareReal, filepath.FromSlash(clean))
}

// hasDevices reports whether dir contains a plain .guicang-devices folder.
func hasDevices(dir string) bool {
	info, err := os.Lstat(filepath.Join(dir, devicesDirName))
	return err == nil && info.IsDir() && !isLinkOrReparse(info)
}

// ShareDir returns the configured absolute share root. In managed unified mode
// this is the configured base backup folder; unmanaged storage keeps its
// original share root.
func (s *Storage) ShareDir() string {
	if s.layout != nil {
		return s.layout.BaseRoot
	}
	return s.shareDir
}

// BaseRoot returns the configured base backup folder ("" when unmanaged and
// nothing is selected).
func (s *Storage) BaseRoot() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.layout != nil {
		return s.layout.BaseRoot
	}
	if s.selectedRel == "" {
		return ""
	}
	return s.lexical(s.selectedRel)
}

// XiaomiRoot returns the canonical Xiaomi protocol storage root
// (<base>\pengpaiback for the unified layout, or the legacy root in place).
func (s *Storage) XiaomiRoot() (string, error) {
	s.mu.RLock()
	layout := s.layout
	s.mu.RUnlock()
	if layout != nil {
		return layout.XiaomiRoot, nil
	}
	return s.SelectedRoot()
}

// AppleRoot returns the canonical Apple iOS backup root. Managed unified
// storage uses <base>\apple; legacy unmanaged storage keeps <selected>\apple.
// The Apple root itself is not required to exist yet.
func (s *Storage) AppleRoot() (string, error) {
	s.mu.RLock()
	layout := s.layout
	s.mu.RUnlock()
	if layout != nil {
		if info, err := os.Lstat(layout.BaseRoot); err != nil || !info.IsDir() || isLinkOrReparse(info) {
			return "", fmt.Errorf("%w: backup base directory is missing", ErrNotFound)
		}
		return layout.AppleRoot, nil
	}
	root, err := s.SelectedRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, appleDirName), nil
}

// EffectiveLayout returns the unified layout for managed storage. Unmanaged
// storage is reported as a legacy layout rooted at the selected directory.
func (s *Storage) EffectiveLayout() backupLayout {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.layout != nil {
		l := *s.layout
		l.Warnings = append([]string{}, s.layout.Warnings...)
		return l
	}
	if s.selectedRel == "" {
		return backupLayout{}
	}
	root := s.lexical(s.selectedRel)
	return newBackupLayout(root, root, filepath.Join(root, appleDirName), true)
}

// ConfiguredRel returns the relative selection to pass to Select() so the
// configured Xiaomi root is active (managed mode only; otherwise "").
func (s *Storage) ConfiguredRel() string {
	if s.managed {
		return s.forcedRel
	}
	return ""
}

// SyncFriendlyAliases recreates/synchronises the human-readable device alias
// directories from canonical Xiaomi device dirs and Apple UDID dirs with known
// metadata. Failures are logged and surfaced through LayoutWarnings only.
func (s *Storage) SyncFriendlyAliases() {
	if s == nil {
		return
	}
	s.mu.RLock()
	layout := s.layout
	s.mu.RUnlock()
	if layout == nil {
		return
	}
	s.aliasMu.Lock()
	warnings := syncLayoutAliases(*layout)
	s.aliasMu.Unlock()
	s.mu.Lock()
	s.aliasWarnings = warnings
	s.mu.Unlock()
	for _, w := range warnings {
		s.logf("layout: %s", w)
	}
}

// LayoutWarnings returns persistent layout warnings plus the latest alias sync
// warnings.
func (s *Storage) LayoutWarnings() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := []string{}
	if s.layout != nil {
		out = append(out, s.layout.Warnings...)
	}
	out = append(out, s.aliasWarnings...)
	return out
}

// SelectedRel returns the currently persisted selection ("" if none, "." for root).
func (s *Storage) SelectedRel() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.selectedRel
}

// SelectedPath returns the lexical absolute path of the selected directory, or
// "" if nothing is selected. It may not exist on disk.
func (s *Storage) SelectedPath() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.selectedRel == "" {
		return ""
	}
	return s.lexical(s.selectedRel)
}

// SelectedRoot returns the real, validated root of the selected backup
// directory. It rejects a missing selection, a vanished directory and a
// selection that turned into a symlink/junction.
func (s *Storage) SelectedRoot() (string, error) {
	s.mu.RLock()
	rel := s.selectedRel
	shareReal := s.shareReal
	s.mu.RUnlock()
	if rel == "" {
		return "", ErrNoSelection
	}
	root, _, err := resolveExisting(shareReal, rel, true)
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(root)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("%w: backup directory is missing", ErrNotFound)
		}
		return "", err
	}
	if isLinkOrReparse(info) {
		return "", fmt.Errorf("%w: backup directory is a link or reparse point", ErrUnsafePath)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%w: backup directory is not a directory", ErrInvalidPath)
	}
	return root, nil
}

// discoverCandidates walks the share root (depth <= candidateDepth) and reports
// directories that contain a .guicang-devices folder. Hidden directories and
// links/reparse points are never followed.
func discoverCandidates(shareReal string) ([]Candidate, []string) {
	var out []Candidate
	var warnings []string
	if info, err := os.Lstat(filepath.Join(shareReal, devicesDirName)); err == nil && info.IsDir() && !isLinkOrReparse(info) {
		out = append(out, Candidate{Rel: ".", Name: "共享根目录", AbsPath: shareReal, HasDevices: true})
	}
	type item struct {
		abs   string
		rel   string
		depth int
	}
	var queue []item
	enqueueChildren := func(dir, rel string, depth int) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			if len(warnings) < 8 {
				warnings = append(warnings, fmt.Sprintf("无法读取目录 %s：%v", rel, err))
			}
			return
		}
		for _, e := range entries {
			name := e.Name()
			if strings.HasPrefix(name, ".") || !e.IsDir() {
				continue
			}
			info, ierr := e.Info()
			if ierr != nil || isLinkOrReparse(info) {
				continue
			}
			childRel := name
			if rel != "" {
				childRel = rel + "/" + name
			}
			queue = append(queue, item{abs: filepath.Join(dir, name), rel: childRel, depth: depth})
		}
	}
	enqueueChildren(shareReal, "", 1)
	visited := 0
	truncated := false
	for len(queue) > 0 {
		if visited >= maxScanDirs || len(out) >= maxCandidates {
			truncated = true
			break
		}
		it := queue[0]
		queue = queue[1:]
		visited++
		if hasDevices(it.abs) {
			out = append(out, Candidate{Rel: it.rel, Name: filepath.Base(it.abs), AbsPath: it.abs, HasDevices: true})
			continue // layouts are not expected to nest; stop descending
		}
		if it.depth < candidateDepth {
			enqueueChildren(it.abs, it.rel, it.depth+1)
		}
	}
	if truncated {
		warnings = append(warnings, "共享目录子目录过多或层级过深，仅显示部分候选备份目录")
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Rel < out[j].Rel })
	return out, warnings
}

// View builds the storage overview: selection, candidates, capacity and
// writability. Capacity is measured on the selected directory when it exists,
// otherwise on the share root.
func (s *Storage) View() StorageView {
	s.mu.RLock()
	rel := s.selectedRel
	shareReal := s.shareReal
	s.mu.RUnlock()

	v := StorageView{
		ShareDir:    s.ShareDir(),
		Selected:    rel,
		Warnings:    []string{},
		GeneratedAt: time.Now().Format(time.RFC3339),
	}
	eff := s.EffectiveLayout()
	if eff.BaseRoot != "" {
		v.BasePath = eff.BaseRoot
		v.XiaomiRoot = eff.XiaomiRoot
		v.AppleRoot = eff.AppleRoot
	}
	measure := shareReal
	if rel != "" {
		v.SelectedPath = s.lexical(rel)
		if root, _, err := resolveExisting(shareReal, rel, true); err == nil {
			if info, serr := os.Lstat(root); serr == nil && info.IsDir() && !isLinkOrReparse(info) {
				v.SelectedExists = true
				measure = root
			}
		}
		if !v.SelectedExists {
			v.Warnings = append(v.Warnings, "已选择的备份目录当前不存在或不可用："+v.SelectedPath)
		}
	}
	if s.managed {
		// The share root is just the parent of the configured backup root; do
		// not scan unrelated sibling folders (it may even be a drive root).
		v.Candidates = []Candidate{}
		if rel != "" {
			abs := s.lexical(rel)
			name := filepath.Base(abs)
			if rel == "." {
				name = "共享根目录"
			}
			v.Candidates = append(v.Candidates, Candidate{Rel: rel, Name: name, AbsPath: abs, HasDevices: hasDevices(abs), Selected: true})
		}
	} else {
		cands, cw := discoverCandidates(shareReal)
		v.Warnings = append(v.Warnings, cw...)
		for i := range cands {
			cands[i].Selected = rel != "" && cands[i].Rel == rel
		}
		v.Candidates = cands
		if v.Candidates == nil {
			v.Candidates = []Candidate{}
		}
	}
	v.Capacity = diskUsage(measure)
	writableBase := shareReal
	if eff.BaseRoot != "" {
		writableBase = eff.BaseRoot
	}
	v.Writable = dirWritable(writableBase)
	return v
}

func dirWritable(dir string) bool {
	f, err := os.CreateTemp(dir, ".pengpai-write-test-*")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}

// Select validates and persists a backup directory under the share root. input
// may be a relative path ("backups", "miuybackup/storage/account/backups") or
// an absolute path inside the share root. With create=true missing directories
// are created together with an empty .guicang-devices folder.
func (s *Storage) Select(input string, create bool) (StorageView, error) {
	s.opsMu.Lock()
	defer s.opsMu.Unlock()

	s.mu.RLock()
	shareReal := s.shareReal
	s.mu.RUnlock()

	raw := strings.TrimSpace(input)
	if raw == "" {
		return StorageView{}, fmt.Errorf("%w: 请选择备份目录", ErrInvalidPath)
	}
	rel := ""
	if filepath.IsAbs(raw) {
		abs := filepath.Clean(raw)
		r, err := filepath.Rel(shareReal, abs)
		if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) || filepath.IsAbs(r) {
			return StorageView{}, fmt.Errorf("%w: 目录必须位于共享根目录之下", ErrInvalidPath)
		}
		rel = filepath.ToSlash(r)
	} else {
		rel = strings.ReplaceAll(raw, "\\", "/")
	}
	clean, err := cleanRelPath(rel, true)
	if err != nil {
		return StorageView{}, err
	}
	if s.managed && clean != s.forcedRel {
		return StorageView{}, fmt.Errorf("%w: 备份目录由“备份位置”设置管理，请通过 /api/v1/backup-locations 更改（重启后生效）", ErrInvalidPath)
	}
	if clean == "." && create {
		return StorageView{}, fmt.Errorf("%w: 不能新建共享根目录", ErrInvalidPath)
	}

	parts := []string{}
	if clean != "." {
		parts = strings.Split(clean, "/")
	}
	cur := shareReal
	for i, seg := range parts {
		cur = filepath.Join(cur, seg)
		info, lerr := os.Lstat(cur)
		switch {
		case lerr == nil:
			if isLinkOrReparse(info) {
				return StorageView{}, fmt.Errorf("%w: %s", ErrUnsafePath, strings.Join(parts[:i+1], "/"))
			}
			if !info.IsDir() {
				return StorageView{}, fmt.Errorf("%w: %s 不是目录", ErrInvalidPath, strings.Join(parts[:i+1], "/"))
			}
		case os.IsNotExist(lerr):
			if !create {
				return StorageView{}, fmt.Errorf("%w: 备份目录不存在：%s", ErrNotFound, clean)
			}
			if mkerr := os.MkdirAll(cur, 0o755); mkerr != nil {
				return StorageView{}, fmt.Errorf("创建目录失败：%w", mkerr)
			}
		default:
			return StorageView{}, lerr
		}
	}
	// Final validation (also covers clean == ".").
	root, _, err := resolveExisting(shareReal, clean, true)
	if err != nil {
		return StorageView{}, err
	}
	info, err := os.Lstat(root)
	if err != nil {
		return StorageView{}, err
	}
	if isLinkOrReparse(info) || !info.IsDir() {
		return StorageView{}, fmt.Errorf("%w: 目标不是可用的目录", ErrUnsafePath)
	}
	if create {
		if err := ensureDevicesDir(root); err != nil {
			return StorageView{}, err
		}
	}

	s.mu.Lock()
	s.selectedRel = clean
	err = s.saveSettings()
	s.mu.Unlock()
	if err != nil {
		s.logf("settings: failed to persist selection: %v", err)
	}
	s.logf("storage: selected backup directory rel=%q", clean)
	return s.View(), nil
}

// ensureDevicesDir creates <root>\.guicang-devices safely (no reparse points).
func ensureDevicesDir(root string) error {
	dir := filepath.Join(root, devicesDirName)
	info, err := os.Lstat(dir)
	if err == nil {
		if isLinkOrReparse(info) || !info.IsDir() {
			return fmt.Errorf("%w: %s", ErrUnsafePath, devicesDirName)
		}
		return nil
	}
	if !os.IsNotExist(err) {
		return err
	}
	if err := os.Mkdir(dir, 0o755); err != nil && !os.IsExist(err) {
		return fmt.Errorf("create %s: %w", devicesDirName, err)
	}
	return nil
}
