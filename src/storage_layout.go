package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// Unified backup layout (native.8):
//
//	<base>\pengpaiback\                    Xiaomi canonical protocol storage root
//	<base>\pengpaiback\.guicang-devices\   canonical per-device dirs (unchanged)
//	<base>\pengpaiback\<DeviceName>\       friendly directory alias -> canonical device dir
//	<base>\apple\                          Apple canonical iOS backup root (idevicebackup2)
//	<base>\apple\<UDID>\                   canonical iOS backup dirs (unchanged)
//	<base>\apple\<DeviceName>\             friendly directory alias -> canonical UDID dir
//
// The aliases are directory junctions on Windows and symlinks elsewhere. They are
// never scanned by backup discovery and never followed by walking code.
const xiaomiPlatformDirName = "pengpaiback"

// backupLayout is the resolved on-disk layout derived from one configured base.
type backupLayout struct {
	BaseRoot         string
	XiaomiRoot       string
	AppleRoot        string
	LegacyXiaomiRoot bool   // XiaomiRoot is not <base>\pengpaiback (legacy custom root kept in place)
	MigrateAppleFrom string // old native.7 <xiaomiRoot>\apple directory, if it may contain backups
	Warnings         []string
}

// filepathCleanAbs returns an absolute cleaned path (best effort).
func filepathCleanAbs(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		return filepath.Clean(a)
	}
	return filepath.Clean(p)
}

func newBackupLayout(base, xiaomi, apple string, legacy bool, warnings ...string) backupLayout {
	l := backupLayout{
		BaseRoot:         filepath.Clean(base),
		XiaomiRoot:       filepath.Clean(xiaomi),
		AppleRoot:        filepath.Clean(apple),
		LegacyXiaomiRoot: legacy,
	}
	l.Warnings = append(l.Warnings, warnings...)
	return l
}

// deriveBackupLayout maps a saved/selected backup path onto the unified layout.
// Accepted inputs:
//   - a base folder (new semantics): <base>\pengpaiback and <base>\apple are used;
//   - an existing canonical Xiaomi root <base>\pengpaiback (native.7 saved value):
//     its base is the parent, so existing Xiaomi data stays exactly where it is;
//   - an Apple root <base>\apple: its base is the parent;
//   - any existing directory that directly contains .guicang-devices (legacy
//     custom root): kept in place as the legacy Xiaomi root under a base with the
//     same path; <base>\apple is used for Apple. Nothing is moved or deleted.
func deriveBackupLayout(root string) (backupLayout, error) {
	clean, err := normalizeBackupRootPath(root)
	if err != nil {
		return backupLayout{}, err
	}
	parent := filepath.Dir(clean)
	parentUsable := !isVolumeRootPath(parent)
	name := strings.ToLower(filepath.Base(clean))
	if name == appleDirName && parentUsable {
		return newBackupLayout(parent, filepath.Join(parent, xiaomiPlatformDirName), clean, false), nil
	}
	if name == xiaomiPlatformDirName && parentUsable {
		l := newBackupLayout(parent, clean, filepath.Join(parent, appleDirName), false)
		l.MigrateAppleFrom = filepath.Join(clean, appleDirName)
		return l, nil
	}
	if hasDevices(clean) {
		// Legacy root: old protocol storage directly under a user folder. Keep it
		// as the Xiaomi root (no silent rename/move); Apple uses sibling <base>\apple.
		return newBackupLayout(clean, clean, filepath.Join(clean, appleDirName), true,
			fmt.Sprintf("备份目录 %q 是旧版布局（直接包含 %s），已保留为 Xiaomi 兼容根目录；如需标准布局请选择新的备份基础目录", clean, devicesDirName)), nil
	}
	return newBackupLayout(clean, filepath.Join(clean, xiaomiPlatformDirName), filepath.Join(clean, appleDirName), false), nil
}

// layoutForUpgradeDefault maps the old default <share>\Backup to the new default
// base <share>. Existing Xiaomi data in <share>\Backup is kept as the legacy
// Xiaomi root (never hidden); existing Apple backups in <share>\Backup\apple are
// migrated to <share>\apple. A clean <share>\Backup maps to the fresh default.
func layoutForUpgradeDefault(shareDir string) backupLayout {
	shareDir = filepath.Clean(shareDir)
	oldDefault := filepath.Join(shareDir, "Backup")
	l := newBackupLayout(shareDir, filepath.Join(shareDir, xiaomiPlatformDirName), filepath.Join(shareDir, appleDirName), false)
	if hasDevices(oldDefault) {
		l.XiaomiRoot = oldDefault
		l.LegacyXiaomiRoot = true
		l.Warnings = append(l.Warnings, fmt.Sprintf("检测到旧版默认备份目录 %q（含 %s），已保留为 Xiaomi 兼容根目录 %q；Apple 备份使用 %q", oldDefault, devicesDirName, oldDefault, l.AppleRoot))
	}
	l.MigrateAppleFrom = filepath.Join(oldDefault, appleDirName)
	return l
}

// migrateLegacyAppleRoot performs a one-time, non-destructive upgrade of the
// native.7 Apple root (<xiaomiRoot>\apple) to the sibling <base>\apple.
//   - old dir absent / empty: nothing to do;
//   - new dir absent: same-volume rename when possible, otherwise copy+verify;
//   - new dir empty: copy+verify;
//   - new dir already has content: keep it, leave the old dir untouched, warn;
//   - failure: keep using the old Apple root for this run (data visible), warn.
//
// Source data is never deleted on the copy path, and existing target files are
// never overwritten (migrateBackupTree requires an empty target).
func migrateLegacyAppleRoot(l backupLayout, log *AppLog) backupLayout {
	old := strings.TrimSpace(l.MigrateAppleFrom)
	l.MigrateAppleFrom = ""
	if old == "" || sameBackupPath(old, l.AppleRoot) {
		return l
	}
	info, err := os.Lstat(old)
	if err != nil {
		return l
	}
	if isLinkOrReparse(info) || !info.IsDir() {
		l.Warnings = append(l.Warnings, fmt.Sprintf("旧版 Apple 目录 %q 不是普通目录，已忽略迁移", old))
		return l
	}
	if !appleRootHasBackupDirs(old) {
		return l // empty / unrelated content: nothing worth migrating
	}
	warn := func(msg string) {
		l.Warnings = append(l.Warnings, msg)
		if log != nil {
			log.Warnf("layout: %s", msg)
		}
	}
	targetInfo, terr := os.Lstat(l.AppleRoot)
	switch {
	case terr == nil:
		if isLinkOrReparse(targetInfo) || !targetInfo.IsDir() {
			warn(fmt.Sprintf("旧版 Apple 备份目录 %q 未能迁移到 %q：目标不是普通目录；旧数据保留在原处", old, l.AppleRoot))
			return l
		}
		if entries, rerr := os.ReadDir(l.AppleRoot); rerr != nil || len(entries) > 0 {
			warn(fmt.Sprintf("新版 Apple 目录 %q 已有内容，未自动合并旧版目录 %q；旧备份仍保留在原处", l.AppleRoot, old))
			return l
		}
	case os.IsNotExist(terr):
		if merr := os.MkdirAll(filepath.Dir(l.AppleRoot), 0o755); merr == nil {
			if rerr := os.Rename(old, l.AppleRoot); rerr == nil {
				if log != nil {
					log.Infof("layout: migrated legacy Apple backups %q -> %q", old, l.AppleRoot)
				}
				return l
			}
		}
		if merr := os.MkdirAll(l.AppleRoot, 0o755); merr != nil {
			warn(fmt.Sprintf("旧版 Apple 备份目录 %q 未能迁移到 %q：%v；本次继续使用旧目录", old, l.AppleRoot, merr))
			l.AppleRoot = old
			return l
		}
	default:
		warn(fmt.Sprintf("旧版 Apple 备份目录 %q 未能检查新版目录 %q：%v；本次继续使用旧目录", old, l.AppleRoot, terr))
		l.AppleRoot = old
		return l
	}
	if _, cerr := migrateBackupTree(old, l.AppleRoot); cerr != nil {
		warn(fmt.Sprintf("旧版 Apple 备份目录 %q 复制到 %q 失败：%v；旧数据保留在原处，本次继续使用旧目录", old, l.AppleRoot, cerr))
		l.AppleRoot = old
		return l
	}
	if log != nil {
		log.Infof("layout: copied legacy Apple backups %q -> %q (source preserved)", old, l.AppleRoot)
	}
	return l
}

// appleRootHasBackupDirs reports whether dir contains at least one plain
// UDID-named directory.
func appleRootHasBackupDirs(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !validAppleUDID(e.Name()) {
			continue
		}
		info, ierr := e.Info()
		if ierr == nil && info.IsDir() && !isLinkOrReparse(info) {
			return true
		}
	}
	return false
}

// ensureLayoutDirs creates the base and platform roots so the user sees the
// unified layout immediately. Failing to create the base or Xiaomi root is
// returned as an error; Apple/.guicang-devices creation failures are warnings
// only: Xiaomi backups must keep working. In legacy layouts an empty
// <base>\pengpaiback is not created because the legacy Xiaomi root stays in use.
func ensureLayoutDirs(l backupLayout) (error, []string) {
	var warnings []string
	if err := os.MkdirAll(l.BaseRoot, 0o755); err != nil {
		return fmt.Errorf("无法创建备份基础目录 %q：%w", l.BaseRoot, err), warnings
	}
	if err := os.MkdirAll(l.XiaomiRoot, 0o755); err != nil {
		return fmt.Errorf("无法创建 Xiaomi 备份目录 %q：%w", l.XiaomiRoot, err), warnings
	}
	if err := ensureDevicesDir(l.XiaomiRoot); err != nil {
		warnings = append(warnings, fmt.Sprintf("无法创建 %s 标记目录：%v", devicesDirName, err))
	}
	if err := os.MkdirAll(l.AppleRoot, 0o755); err != nil {
		warnings = append(warnings, fmt.Sprintf("无法创建 Apple 备份目录 %q：%v", l.AppleRoot, err))
	}
	return nil, warnings
}

// ---------------------------------------------------------------------------
// Friendly directory aliases
// ---------------------------------------------------------------------------

type layoutAlias struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	Target    string `json:"target"`
	UDID      string `json:"udid,omitempty"`
	DeviceDir string `json:"deviceDir,omitempty"`
	DeviceID  string `json:"deviceId,omitempty"`
}

type layoutAliasSet struct {
	Xiaomi []layoutAlias `json:"xiaomi"`
	Apple  []layoutAlias `json:"apple"`
}

func emptyAliasSet() layoutAliasSet {
	return layoutAliasSet{Xiaomi: []layoutAlias{}, Apple: []layoutAlias{}}
}

type aliasDevice struct {
	Key       string // canonical identity (Xiaomi device dir name / Apple UDID)
	Desired   string // human-readable device name
	Canonical string // absolute canonical directory
	UDID      string // Apple UDID (empty for Xiaomi)
	DeviceDir string // Xiaomi canonical dir name (empty for Apple)
	DeviceID  string // Xiaomi 12-hex id (empty for Apple)
}

// foldAliasName normalises an existing folder name for collision checks. Windows
// treats names case-insensitively; Unix does not.
func foldAliasName(name string) string {
	if aliasNamesFoldCase() {
		return strings.ToLower(name)
	}
	return name
}

// sanitizeAliasFolderName turns a device name into one safe Windows/Unix folder
// name: invalid Windows characters and control characters become '_', trailing
// dots/spaces are trimmed, reserved device names are prefixed, and the result is
// bounded so a deterministic " (n)" suffix always fits.
func sanitizeAliasFolderName(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		switch {
		case r < 0x20 || r == 0x7f:
			continue
		case strings.ContainsRune(`<>:"/\|?*`, r):
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	out := strings.TrimSpace(b.String())
	out = strings.TrimRight(out, ". ")
	if out == "" || out == "." || out == ".." {
		return ""
	}
	upper := strings.ToUpper(out)
	base := upper
	if i := strings.IndexByte(upper, '.'); i >= 0 {
		base = upper[:i]
	}
	switch base {
	case "CON", "PRN", "AUX", "NUL", "COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		out = "_" + out
	}
	out = strings.TrimRight(out, ". ")
	if out == "" || out == "." || out == ".." {
		return ""
	}
	if r := []rune(out); len(r) > 64 {
		out = strings.TrimRight(string(r[:64]), ". ")
	}
	return out
}

// normalizeAliasTarget converts whatever Readlink returned (Windows junction
// targets use \??\ or \\?\Global\ prefixes) into a clean absolute path.
func normalizeAliasTarget(link, raw string) string {
	t := strings.TrimSpace(raw)
	if t == "" {
		return ""
	}
	lower := strings.ToLower(t)
	for _, prefix := range []string{`\\?\global\`, `\??\global\`, `\\?\`, `\??\`} {
		if strings.HasPrefix(lower, prefix) {
			t = t[len(prefix):]
			lower = strings.ToLower(t)
			break
		}
	}
	if strings.HasPrefix(strings.ToLower(t), `unc\`) {
		t = `\\` + t[4:]
	}
	t = filepath.FromSlash(t)
	if !filepath.IsAbs(t) {
		t = filepath.Join(filepath.Dir(link), t)
	}
	return filepath.Clean(t)
}

func sameAliasTarget(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return foldPath(canonicalPath(a)) == foldPath(canonicalPath(b))
}

// listXiaomiAliasDevices returns canonical Xiaomi device directories under
// <xiaomiRoot>\.guicang-devices. Only plain directories with a parseable
// "<label>--<12hex>" (or bare id) name are included; links are ignored.
func listXiaomiAliasDevices(xiaomiRoot string) []aliasDevice {
	devicesRoot := filepath.Join(xiaomiRoot, devicesDirName)
	entries, err := os.ReadDir(devicesRoot)
	if err != nil {
		return nil
	}
	out := make([]aliasDevice, 0, len(entries))
	for _, e := range entries {
		name := e.Name()
		label, id, ok := parseDeviceDir(name)
		if !ok {
			continue
		}
		info, ierr := e.Info()
		if ierr != nil || !info.IsDir() || isLinkOrReparse(info) {
			continue
		}
		desired := label
		if desired == "" {
			desired = id
		}
		out = append(out, aliasDevice{
			Key: name, Desired: desired, Canonical: filepath.Join(devicesRoot, name), DeviceDir: name, DeviceID: id,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// listAppleAliasDevices returns canonical Apple UDID directories that have
// readable XML Info.plist metadata with a human device name.
func listAppleAliasDevices(appleRoot string) []aliasDevice {
	entries, err := os.ReadDir(appleRoot)
	if err != nil {
		return nil
	}
	out := make([]aliasDevice, 0, len(entries))
	for _, e := range entries {
		udid := e.Name()
		if !validAppleUDID(udid) {
			continue
		}
		info, ierr := e.Info()
		if ierr != nil || !info.IsDir() || isLinkOrReparse(info) {
			continue
		}
		dir := filepath.Join(appleRoot, udid)
		name := ""
		if m, ok := appleReadPlistXML(filepath.Join(dir, "Info.plist")); ok {
			name = strings.TrimSpace(appleFirstNonEmpty(applePlistString(m, "Device Name"), applePlistString(m, "Display Name")))
		}
		if name == "" || name == udid {
			continue // no friendly name known yet: alias is created later from live metadata
		}
		out = append(out, aliasDevice{Key: udid, Desired: name, Canonical: dir, UDID: udid})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// syncPlatformAliases reconciles friendly aliases under platformRoot for the
// given canonical devices. Existing owned aliases (links pointing at a canonical
// device dir) are kept by name; existing real directories/files, links to
// anywhere else, canonical device dirs and reserved names are never touched —
// a deterministic " (2)", " (3)" … suffix is chosen instead. Stale owned links
// whose canonical target no longer exists are removed (the link only, never the
// target). Failures are returned as warnings and never abort the caller.
func syncPlatformAliases(platformRoot string, devices []aliasDevice, ownedTarget func(string) bool) []string {
	var warnings []string
	info, err := os.Lstat(platformRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return warnings
		}
		return []string{fmt.Sprintf("无法检查设备目录 %q：%v", platformRoot, err)}
	}
	if isLinkOrReparse(info) || !info.IsDir() {
		return []string{fmt.Sprintf("设备目录 %q 不是普通目录，已跳过友好目录同步", platformRoot)}
	}
	entries, err := os.ReadDir(platformRoot)
	if err != nil {
		return []string{fmt.Sprintf("无法列出设备目录 %q：%v", platformRoot, err)}
	}
	byTarget := map[string]string{} // folded canonical path -> alias key
	canonicalByKey := map[string]string{}
	for _, d := range devices {
		if d.Canonical != "" && d.Key != "" {
			byTarget[foldPath(canonicalPath(d.Canonical))] = d.Key
			canonicalByKey[d.Key] = d.Canonical
		}
	}
	reserved := map[string]bool{}
	owned := map[string]string{} // key -> existing owned alias name
	type existingLink struct{ name, target string }
	var links []existingLink
	for _, e := range entries {
		name := e.Name()
		reserved[foldAliasName(name)] = true
		p := filepath.Join(platformRoot, name)
		li, lerr := os.Lstat(p)
		if lerr != nil || !isLinkOrReparse(li) {
			continue
		}
		target, ok := readAliasTarget(p)
		if !ok || target == "" {
			continue
		}
		links = append(links, existingLink{name: name, target: target})
		if key, ok := byTarget[foldPath(canonicalPath(target))]; ok {
			if cur, exists := owned[key]; !exists || strings.ToLower(name) < strings.ToLower(cur) {
				owned[key] = name
			}
		}
	}
	for _, d := range devices {
		if d.Key == "" || d.Canonical == "" {
			continue
		}
		if existing, ok := owned[d.Key]; ok && existing != "" {
			continue // already has a friendly alias pointing at its canonical dir
		}
		base := sanitizeAliasFolderName(d.Desired)
		if base == "" {
			base = "Device"
		}
		// An Apple alias named exactly like the canonical UDID would be useless
		// (and collide with the canonical dir itself).
		if d.UDID != "" && strings.EqualFold(base, d.UDID) {
			continue
		}
		if _, lerr := os.Lstat(d.Canonical); lerr != nil {
			continue
		}
		chosen := ""
		for n := 1; n <= 100; n++ {
			cand := base
			if n > 1 {
				cand = fmt.Sprintf("%s (%d)", base, n)
			}
			if reserved[foldAliasName(cand)] {
				continue
			}
			if _, lerr := os.Lstat(filepath.Join(platformRoot, cand)); lerr == nil {
				reserved[foldAliasName(cand)] = true
				continue
			}
			chosen = cand
			break
		}
		if chosen == "" {
			warnings = append(warnings, fmt.Sprintf("无法为设备 %q 找到可用的友好目录名（候选已用尽）", d.Desired))
			continue
		}
		link := filepath.Join(platformRoot, chosen)
		reserved[foldAliasName(chosen)] = true
		if cerr := createAliasLink(link, d.Canonical); cerr != nil {
			warnings = append(warnings, fmt.Sprintf("创建友好目录 %q -> %q 失败：%v（已跳过，不影响备份）", link, d.Canonical, cerr))
			continue
		}
		owned[d.Key] = chosen
	}
	// Remove stale owned links only (target under our canonical area, target
	// gone, device no longer known). Never follow or delete the target.
	for _, l := range links {
		if _, known := byTarget[foldPath(canonicalPath(l.target))]; known {
			continue
		}
		if !isOwnedAliasTarget(l.target, platformRoot, ownedTarget) {
			continue
		}
		if _, serr := os.Lstat(l.target); serr == nil || !os.IsNotExist(serr) {
			continue
		}
		p := filepath.Join(platformRoot, l.name)
		if rerr := os.Remove(p); rerr != nil {
			warnings = append(warnings, fmt.Sprintf("无法移除失效的友好目录链接 %q：%v", p, rerr))
		}
	}
	return warnings
}

// isOwnedAliasTarget reports whether an alias target lies in the canonical
// device area of this platform root (so a dangling link can be treated as ours).
func isOwnedAliasTarget(target, platformRoot string, extra func(string) bool) bool {
	t := foldPath(filepath.Clean(target))
	p := foldPath(filepath.Clean(platformRoot))
	if t == "" || p == "" {
		return false
	}
	if extra != nil {
		return extra(target)
	}
	return t == p || strings.HasPrefix(t, p+string(filepath.Separator))
}

// syncLayoutAliases recreates Xiaomi aliases from canonical device directories
// and Apple aliases from canonical UDID dirs whose Info.plist names are known.
func syncLayoutAliases(l backupLayout) []string {
	var warnings []string
	xiaomiDevices := listXiaomiAliasDevices(l.XiaomiRoot)
	if len(xiaomiDevices) > 0 {
		devicesArea := filepath.Join(l.XiaomiRoot, devicesDirName)
		warnings = append(warnings, syncPlatformAliases(l.XiaomiRoot, xiaomiDevices, func(target string) bool {
			return isOwnedAliasTarget(target, devicesArea, nil)
		})...)
	}
	appleDevices := listAppleAliasDevices(l.AppleRoot)
	if len(appleDevices) > 0 {
		warnings = append(warnings, syncPlatformAliases(l.AppleRoot, appleDevices, func(target string) bool {
			rel, err := filepath.Rel(l.AppleRoot, target)
			if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return false
			}
			return !strings.ContainsRune(rel, filepath.Separator) && validAppleUDID(rel)
		})...)
	}
	return warnings
}

// syncAppleDeviceAlias is the narrow hook used by the Apple manager once a
// device's canonical UDID directory and metadata name are known.
func syncAppleDeviceAlias(appleRoot, udid, name string) []string {
	udid = strings.TrimSpace(udid)
	name = strings.TrimSpace(name)
	if appleRoot == "" || !validAppleUDID(udid) || name == "" || name == udid {
		return nil
	}
	canonical := filepath.Join(appleRoot, udid)
	info, err := os.Lstat(canonical)
	if err != nil || !info.IsDir() || isLinkOrReparse(info) {
		return nil // Apple only gets an alias once the canonical backup dir exists
	}
	return syncPlatformAliases(appleRoot, []aliasDevice{{Key: udid, Desired: name, Canonical: canonical, UDID: udid}}, func(target string) bool {
		rel, rerr := filepath.Rel(appleRoot, target)
		if rerr != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return false
		}
		return !strings.ContainsRune(rel, filepath.Separator) && validAppleUDID(rel)
	})
}

// collectLayoutAliases lists the friendly aliases that currently exist as links
// under the platform roots and point at a canonical device dir.
func collectLayoutAliases(l backupLayout) layoutAliasSet {
	set := emptyAliasSet()
	collect := func(platformRoot string, xiaomi bool) []layoutAlias {
		out := []layoutAlias{}
		entries, err := os.ReadDir(platformRoot)
		if err != nil {
			return out
		}
		for _, e := range entries {
			name := e.Name()
			p := filepath.Join(platformRoot, name)
			li, lerr := os.Lstat(p)
			if lerr != nil || !isLinkOrReparse(li) {
				continue
			}
			target, ok := readAliasTarget(p)
			if !ok || target == "" {
				continue
			}
			if xiaomi {
				devicesArea := filepath.Join(platformRoot, devicesDirName)
				rel, rerr := filepath.Rel(devicesArea, target)
				if rerr != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
					continue
				}
				parts := strings.Split(rel, string(filepath.Separator))
				if len(parts) != 1 {
					continue
				}
				label, id, pok := parseDeviceDir(parts[0])
				if !pok {
					continue
				}
				canonical := filepath.Join(devicesArea, parts[0])
				ci, cerr := os.Lstat(canonical)
				if cerr != nil || !ci.IsDir() || isLinkOrReparse(ci) {
					continue
				}
				_ = label
				out = append(out, layoutAlias{
					Name: name, Path: p,
					Target:    filepath.Join(devicesDirName, parts[0]),
					DeviceDir: parts[0], DeviceID: id,
				})
			} else {
				rel, rerr := filepath.Rel(platformRoot, target)
				if rerr != nil || rel == "." || rel == ".." || strings.ContainsRune(rel, filepath.Separator) || !validAppleUDID(rel) {
					continue
				}
				canonical := filepath.Join(platformRoot, rel)
				ci, cerr := os.Lstat(canonical)
				if cerr != nil || !ci.IsDir() || isLinkOrReparse(ci) {
					continue
				}
				out = append(out, layoutAlias{Name: name, Path: p, UDID: rel, Target: canonical})
			}
		}
		sort.SliceStable(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
		return out
	}
	set.Xiaomi = collect(l.XiaomiRoot, true)
	set.Apple = collect(l.AppleRoot, false)
	return set
}

// aliasNamesFoldCase reports whether alias folder names compare case-insensitively.
func aliasNamesFoldCase() bool { return runtime.GOOS == "windows" }
