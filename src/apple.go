package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Apple (iPhone / iPad) USB backup adapter.
//
// Clean-room design: the Go backend only orchestrates the unmodified upstream
// libimobiledevice command-line tools (idevice_id, ideviceinfo,
// idevicebackup2) if the operator installed them. No third-party binaries are
// bundled, downloaded at runtime, or vendored into the repository, and no
// closed-source fnOS code is used. The tools write Apple's standard backup
// directory layout (Manifest.db, Manifest.plist, Status.plist, Info.plist) to
// <selected backup root>/apple/<UDID>/.
//
// MVP scope: USB devices only, incremental or full backups, unencrypted/new
// backups only, no restore, no deletion, no content browsing (Manifest.db is
// never opened), no Wi-Fi/RSD. Encrypted backups are reported honestly as
// requiring a password and are not attempted.

const (
	appleDirName              = "apple"
	appleKindIOSBackup        = "ios-backup"
	appleBackupIDPrefix       = "apple-"
	appleTaskIDPrefix         = "apple-backup-"
	applePlatformID           = "apple"
	applePlatformXiaomiID     = "xiaomi"
	applePlatformHarmonyID    = "harmony"
	appleDefaultMaxConcurrent = 2
	appleMaxConcurrentCap     = 8
	// `idevice_id -l` takes about five seconds to fail when the Apple device
	// service (usbmuxd / Apple Mobile Device Service) is absent; 8s leaves room
	// to capture its real "Unable to retrieve device list!" error instead of
	// misreporting a timeout.
	appleDefaultListTimeout   = 8 * time.Second
	appleDefaultInfoTimeout   = 4 * time.Second
	appleDefaultBackupTimeout = 6 * time.Hour
	appleOutputTailLines      = 12
	appleInstallDocsURL       = "https://libimobiledevice.org/"
	appleStatusReady          = "ready"
	appleStatusToolsMissing   = "tools_missing"
	appleStatusDriverMissing  = "driver_missing"
)

// Required files of a complete standard iOS backup directory. Manifest.db is
// the SQLite content index (never parsed by this MVP), Manifest.plist carries
// backup metadata, Status.plist marks SnapshotState=finished, Info.plist
// carries device metadata and is required by idevicebackup2 for a restore.
var appleRequiredBackupFiles = []string{"Manifest.db", "Manifest.plist", "Status.plist", "Info.plist"}

const appleToolsInstallHint = "未找到 Apple 备份工具。本程序不在 Git 仓库提交这些二进制（许可证与体积原因），运行时也不会联网下载。可运行源码仓库的 build/fetch-apple-tools.ps1 获取固定版本/SHA 的上游 libimobiledevice Windows 工具到 apple-kit/bin，或手工安装上游构建/系统包，把 idevice_id、ideviceinfo、idevicebackup2 放到 <程序目录>/apple-kit/bin（或 apple-kit），或设置 PENGPAI_APPLE_TOOLS_DIR 指向包含它们的目录；也可以用 PENGPAI_APPLE_IDEVICE_ID / PENGPAI_APPLE_IDEVICEINFO / PENGPAI_APPLE_IDEVICEBACKUP2 单独指定。Windows 还需要 Apple 设备驱动（Apple Mobile Device Support / iTunes / Apple Devices）；Linux 需要 usbmuxd 与 udev 规则。详见 docs/APPLE-BACKUP-SETUP.md。"

const appleDriverInstallHint = "已找到 Apple 备份工具，但无法连接设备服务（usbmuxd / Apple Mobile Device Service）。Windows 请安装并启动 Apple Mobile Device Service（随 iTunes / Apple Devices 安装，或安装 Apple Mobile Device Support）；Linux 请安装并运行 usbmuxd 并配置 udev 规则。之后重新连接并解锁 iPhone/iPad，并在设备上选择“信任此电脑”。"

const appleNeedsPasswordHint = "该设备的备份需要密码，或已启用加密备份。当前版本不支持加密备份 / 密码输入，请在 iPhone 上关闭备份加密（设置 → 通用 → 传输或还原 iPhone → 本机备份加密）后重试。"

// AppleTools describes where the three upstream tools were resolved from.
// Missing is always a non-nil JSON array. Dir is the directory of the first
// resolved tool (or the configured tools dir when none was found). The paths
// are local executable paths for diagnostics; nothing here is sent off-machine.
type AppleTools struct {
	Dir            string   `json:"dir"`
	IDeviceID      string   `json:"ideviceId"`
	IDeviceInfo    string   `json:"ideviceInfo"`
	IDeviceBackup2 string   `json:"ideviceBackup2"`
	Found          bool     `json:"found"`
	Missing        []string `json:"missing"`
}

var appleToolKeys = []string{"idevice_id", "ideviceinfo", "idevicebackup2"}

// AppleConnectedDevice is one device currently visible over USB.
type AppleConnectedDevice struct {
	UDID           string `json:"udid"`
	Name           string `json:"name"`
	ProductType    string `json:"productType"`
	ProductVersion string `json:"productVersion"`
	Connection     string `json:"connection"`
	Connected      bool   `json:"connected"`
}

// AppleBackup describes one standard iOS backup directory found under
// <backupRoot>/apple/<UDID>/. No absolute path is exposed. Encrypted reflects
// metadata found in XML plists (false when unknown); content browsing is not
// available in the MVP, only file counts/sizes.
type AppleBackup struct {
	ID             string `json:"id"`
	UDID           string `json:"udid"`
	DeviceName     string `json:"deviceName"`
	ProductType    string `json:"productType"`
	ProductVersion string `json:"productVersion"`
	CreatedAt      int64  `json:"createdAt"`
	Bytes          int64  `json:"bytes"`
	Files          int    `json:"files"`
	Complete       bool   `json:"complete"`
	Encrypted      bool   `json:"encrypted"`
	Kind           string `json:"kind"`
	LastBackupDate string `json:"lastBackupDate,omitempty"`
	SnapshotState  string `json:"snapshotState,omitempty"`
}

// AppleDevice aggregates a USB-connected and/or offline (backed-up) device.
type AppleDevice struct {
	UDID           string        `json:"udid"`
	Name           string        `json:"name"`
	ProductType    string        `json:"productType"`
	ProductVersion string        `json:"productVersion"`
	Connected      bool          `json:"connected"`
	Connection     string        `json:"connection,omitempty"`
	BackupCount    int           `json:"backupCount"`
	TotalBytes     int64         `json:"totalBytes"`
	LastBackupAt   int64         `json:"lastBackupAt"`
	Backups        []AppleBackup `json:"backups"`
}

// AppleStatus is the payload of GET /api/v1/apple/status (and /backups).
type AppleStatus struct {
	Available    bool                   `json:"available"`
	Status       string                 `json:"status"`
	ToolsFound   bool                   `json:"toolsFound"`
	ToolsMissing bool                   `json:"toolsMissing"`
	Tools        AppleTools             `json:"tools"`
	DriverError  string                 `json:"driverError,omitempty"`
	BackupRoot   string                 `json:"backupRoot"`
	Connected    []AppleConnectedDevice `json:"connected"`
	Devices      []AppleDevice          `json:"devices"`
	Backups      []AppleBackup          `json:"backups"`
	Message      string                 `json:"message"`
	InstallHint  string                 `json:"installHint,omitempty"`
	InstallDocs  string                 `json:"installDocs,omitempty"`
}

// AppleError is an error with an HTTP status and stable machine code for the
// API layer.
type AppleError struct {
	Status  int
	Code    string
	Message string
	Extra   map[string]any
}

func (e *AppleError) Error() string { return e.Code + ": " + e.Message }

func newAppleError(status int, code, message string) *AppleError {
	return &AppleError{Status: status, Code: code, Message: message}
}

// AppleManager owns tool discovery, backup directory scanning and in-flight
// backup processes. It is created by main and stored on App (tests can inject a
// manager with a fake runner).
type AppleManager struct {
	storage *Storage
	log     *AppLog

	// Injection seams; production values are set by NewAppleManager.
	getenv   func(string) string
	lookPath func(string) (string, error)
	goos     string
	exeDir   string
	cwd      string
	runner   AppleRunner
	now      func() time.Time

	listTimeout   time.Duration
	infoTimeout   time.Duration
	backupTimeout time.Duration
	maxConcurrent int

	mu         sync.Mutex
	automation *Automation
	jobs       map[string]*appleJob
	baseCtx    context.Context
	cancel     context.CancelFunc
	wg         sync.WaitGroup
	closed     bool
}

type appleJob struct {
	udid       string
	full       bool
	startedAt  time.Time
	taskID     string
	deviceName string
}

// NewAppleManager creates the manager with production seams. The backup root
// is deliberately NOT captured here: every call resolves storage.SelectedRoot()
// so changing the backup location at runtime takes effect immediately.
func NewAppleManager(storage *Storage, log *AppLog) *AppleManager {
	base, cancel := context.WithCancel(context.Background())
	m := &AppleManager{
		storage:       storage,
		log:           log,
		getenv:        os.Getenv,
		lookPath:      exec.LookPath,
		goos:          runtime.GOOS,
		now:           time.Now,
		jobs:          map[string]*appleJob{},
		listTimeout:   appleDefaultListTimeout,
		infoTimeout:   appleDefaultInfoTimeout,
		backupTimeout: appleDefaultBackupTimeout,
		baseCtx:       base,
		cancel:        cancel,
	}
	if exe, err := os.Executable(); err == nil {
		m.exeDir = filepath.Dir(exe)
	}
	if wd, err := os.Getwd(); err == nil {
		m.cwd = wd
	}
	m.maxConcurrent = appleMaxConcurrentFromEnv(m.getenv)
	return m
}

func (m *AppleManager) logf(format string, args ...any) {
	if m != nil && m.log != nil {
		m.log.Infof("apple: "+format, args...)
	}
}

func (m *AppleManager) nowTime() time.Time {
	if m != nil && m.now != nil {
		return m.now()
	}
	return time.Now()
}

// AttachAutomation lets backup jobs publish persistent tasks. Safe to call
// before or after the manager starts serving requests.
func (m *AppleManager) AttachAutomation(a *Automation) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.automation = a
	m.mu.Unlock()
}

func (m *AppleManager) automationRef() *Automation {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.automation
}

// removeJob releases a per-UDID slot. The pointer comparison makes sure a
// finishing old job can never remove a newer reservation for the same UDID
// (which is impossible while the old one is present, but keeps the invariant
// local and obvious).
func (m *AppleManager) removeJob(udid string, job *appleJob) {
	m.mu.Lock()
	if cur, ok := m.jobs[udid]; ok && cur == job {
		delete(m.jobs, udid)
	}
	m.mu.Unlock()
}

// Shutdown cancels all in-flight idevicebackup2 processes (through their
// context) and waits up to wait for them to exit and persist their task state.
// It is safe to call more than once.
func (m *AppleManager) Shutdown(wait time.Duration) {
	if m == nil {
		return
	}
	m.mu.Lock()
	if !m.closed {
		m.closed = true
		if m.cancel != nil {
			m.cancel()
		}
	}
	m.mu.Unlock()
	if wait <= 0 {
		wait = 5 * time.Second
	}
	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(wait):
		m.logf("shutdown wait timed out after %s; backup processes were signalled to stop", wait)
	}
}

// ---------------------------------------------------------------------------
// Tool discovery
// ---------------------------------------------------------------------------

func appleMaxConcurrentFromEnv(getenv func(string) string) int {
	def := appleDefaultMaxConcurrent
	if getenv == nil {
		return def
	}
	raw := strings.TrimSpace(getenv("PENGPAI_APPLE_MAX_CONCURRENT"))
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return def
	}
	if n > appleMaxConcurrentCap {
		return appleMaxConcurrentCap
	}
	return n
}

func appleToolEnv(tool string) string {
	switch tool {
	case "idevice_id":
		return "PENGPAI_APPLE_IDEVICE_ID"
	case "ideviceinfo":
		return "PENGPAI_APPLE_IDEVICEINFO"
	case "idevicebackup2":
		return "PENGPAI_APPLE_IDEVICEBACKUP2"
	}
	return ""
}

func appleToolFileName(tool, goos string) string {
	if goos == "windows" {
		return tool + ".exe"
	}
	return tool
}

// appleIsToolFile accepts a regular file that we are willing to exec directly.
// On Windows that means an .exe/.com image; on other systems it must carry an
// executable permission bit. Directories, symlinks and scripts are rejected
// (no shell is ever used to interpret them).
func appleIsToolFile(path, goos string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	if isLinkOrReparse(info) {
		return false
	}
	if goos == "windows" {
		ext := strings.ToLower(filepath.Ext(path))
		return ext == ".exe" || ext == ".com"
	}
	return info.Mode().Perm()&0o111 != 0
}

func appleToolNameVariants(value, goos string) []string {
	if goos == "windows" {
		switch strings.ToLower(filepath.Ext(value)) {
		case ".exe", ".com":
			return []string{value}
		default:
			return []string{value + ".exe", value}
		}
	}
	return []string{value}
}

func appleUniqueDirs(dirs []string) []string {
	out := make([]string, 0, len(dirs))
	seen := map[string]bool{}
	for _, d := range dirs {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		d = filepath.Clean(d)
		key := d
		if runtime.GOOS == "windows" {
			key = strings.ToLower(key)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, d)
	}
	return out
}

func (m *AppleManager) lookAppleTool(name, goos string) string {
	if m.lookPath == nil {
		return ""
	}
	p, err := m.lookPath(name)
	if err != nil || p == "" {
		return ""
	}
	if !appleIsToolFile(p, goos) {
		return ""
	}
	return p
}

// resolveAppleToolOverride resolves a per-tool env override. An explicit path
// (absolute or containing a separator) must exist as-is. A bare name is looked
// up in the configured tool directories first and then on PATH; on Windows the
// ".exe" suffix is implied.
func (m *AppleManager) resolveAppleToolOverride(value string, dirs []string, goos string) string {
	if filepath.IsAbs(value) || strings.ContainsAny(value, `/\`) {
		if appleIsToolFile(value, goos) {
			return value
		}
		return ""
	}
	for _, dir := range dirs {
		for _, name := range appleToolNameVariants(value, goos) {
			cand := filepath.Join(dir, name)
			if appleIsToolFile(cand, goos) {
				return cand
			}
		}
	}
	for _, name := range appleToolNameVariants(value, goos) {
		if p := m.lookAppleTool(name, goos); p != "" {
			return p
		}
	}
	// A relative path such as "tools/idevice_id" is handled above; a bare
	// relative filename in the current directory is accepted as a last resort.
	if appleIsToolFile(value, goos) {
		return value
	}
	return ""
}

// resolveTools discovers the three tools on every call (so installing tools
// while the server is running is picked up without a restart). Candidate order:
//
//  1. PENGPAI_APPLE_TOOLS_DIR / PENGPAI_APPLE_BIN_DIR (explicit directory)
//  2. <exeDir>/apple-kit/bin, <exeDir>/apple-kit
//  3. <cwd>/apple-kit/bin, <cwd>/apple-kit
//  4. PATH
//
// PENGPAI_APPLE_IDEVICE_ID / PENGPAI_APPLE_IDEVICEINFO /
// PENGPAI_APPLE_IDEVICEBACKUP2 override one tool (absolute path or bare name).
// No network access is performed.
func (m *AppleManager) resolveTools() (AppleTools, map[string]string) {
	tools := AppleTools{Missing: []string{}}
	goos := m.goos
	if goos == "" {
		goos = runtime.GOOS
	}
	getenv := m.getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	envDir := strings.TrimSpace(getenv("PENGPAI_APPLE_TOOLS_DIR"))
	if envDir == "" {
		envDir = strings.TrimSpace(getenv("PENGPAI_APPLE_BIN_DIR"))
	}
	dirs := make([]string, 0, 6)
	if envDir != "" {
		dirs = append(dirs, envDir)
	}
	if m.exeDir != "" {
		dirs = append(dirs, filepath.Join(m.exeDir, "apple-kit", "bin"), filepath.Join(m.exeDir, "apple-kit"))
	}
	if m.cwd != "" {
		dirs = append(dirs, filepath.Join(m.cwd, "apple-kit", "bin"), filepath.Join(m.cwd, "apple-kit"))
	}
	dirs = appleUniqueDirs(dirs)

	bins := make(map[string]string, len(appleToolKeys))
	for _, key := range appleToolKeys {
		fileName := appleToolFileName(key, goos)
		found := ""
		if override := strings.TrimSpace(getenv(appleToolEnv(key))); override != "" {
			found = m.resolveAppleToolOverride(override, dirs, goos)
		} else {
			for _, dir := range dirs {
				cand := filepath.Join(dir, fileName)
				if appleIsToolFile(cand, goos) {
					found = cand
					break
				}
			}
			if found == "" {
				found = m.lookAppleTool(fileName, goos)
			}
		}
		bins[key] = found
	}
	tools.IDeviceID = bins["idevice_id"]
	tools.IDeviceInfo = bins["ideviceinfo"]
	tools.IDeviceBackup2 = bins["idevicebackup2"]
	for _, key := range appleToolKeys {
		if bins[key] == "" {
			tools.Missing = append(tools.Missing, key)
		}
	}
	tools.Found = len(tools.Missing) == 0
	for _, key := range appleToolKeys {
		if bins[key] != "" {
			tools.Dir = filepath.Dir(bins[key])
			break
		}
	}
	if tools.Dir == "" && envDir != "" {
		tools.Dir = envDir
	}
	return tools, bins
}

// probeTools resolves the tools and, when all are present, runs `idevice_id -l`
// once to learn whether the device service (usbmuxd / Apple Mobile Device
// Service) is reachable. A non-zero exit / runner error is driver_missing, not
// tools_missing and not "no devices".
func (m *AppleManager) probeTools() (tools AppleTools, bins map[string]string, runner AppleRunner, udids []string, driverOK bool, driverErr string) {
	tools, bins = m.resolveTools()
	runner = appleRunnerFor(m.runner, bins)
	if !tools.Found {
		return
	}
	udids, driverErr, driverOK = m.probeDriver(tools, runner)
	return tools, bins, runner, udids, driverOK, driverErr
}

// appleListResult is the outcome of `idevice_id -l`.
type appleListResult struct {
	UDIDs  []string
	Code   int
	Err    error
	Detail string // sanitized last output lines for error messages
}

func (m *AppleManager) listConnectedUDIDs(tools AppleTools, runner AppleRunner) appleListResult {
	res := appleListResult{UDIDs: []string{}}
	if !tools.Found || tools.IDeviceID == "" {
		res.Code = -1
		res.Err = errors.New("idevice_id 不可用")
		return res
	}
	ctx, cancel := context.WithTimeout(m.baseCtx, m.listTimeout)
	defer cancel()
	var mu sync.Mutex
	seen := map[string]bool{}
	lines := make([]string, 0, 8)
	collect := func(line string) {
		s := appleSanitizeOutputLine(line)
		if s == "" {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if len(lines) >= 8 {
			lines = lines[1:]
		}
		lines = append(lines, s)
		if validAppleUDID(s) && !seen[s] {
			seen[s] = true
			res.UDIDs = append(res.UDIDs, s)
		}
	}
	code, err := runner.Run(ctx, "idevice_id", []string{"-l"}, collect)
	res.Code = code
	res.Err = err
	if ctx.Err() != nil {
		res.Err = ctx.Err()
	}
	if code != 0 || err != nil {
		// Never mix junk output from a failed invocation into the device list.
		res.UDIDs = []string{}
		mu.Lock()
		res.Detail = appleJoinTail(lines, 300)
		mu.Unlock()
		if res.Detail == "" && err != nil {
			res.Detail = appleSanitizeOutputLine(err.Error())
		}
		return res
	}
	sort.Strings(res.UDIDs)
	return res
}

func (m *AppleManager) listErrorText(res appleListResult) string {
	switch {
	case res.Err != nil && errors.Is(res.Err, context.DeadlineExceeded):
		return fmt.Sprintf("idevice_id -l 在 %s 内没有响应（超时）；请确认 Apple 设备服务 / usbmuxd 正常运行", m.listTimeout)
	case res.Err != nil && errors.Is(res.Err, context.Canceled):
		return "idevice_id -l 已取消（服务正在关闭或操作被中止）"
	case res.Code != 0:
		detail := res.Detail
		if detail == "" {
			detail = "未返回错误详情"
		}
		return fmt.Sprintf("idevice_id -l 失败（退出码 %d）：%s", appleExitCode(res.Code), detail)
	case res.Err != nil:
		detail := res.Detail
		if detail == "" {
			detail = appleSanitizeOutputLine(res.Err.Error())
		}
		return "idevice_id -l 执行失败：" + detail
	}
	return ""
}

// appleExitCode normalizes an exit code for display. Go reports the Windows
// process exit status as an unsigned value, so idevice_id's exit(-1) arrives
// as 4294967295; present it as -1 instead of that confusing number.
func appleExitCode(code int) int {
	if code > 0x7fffffff {
		return int(int32(uint32(code)))
	}
	return code
}

func (m *AppleManager) probeDriver(tools AppleTools, runner AppleRunner) ([]string, string, bool) {
	res := m.listConnectedUDIDs(tools, runner)
	if res.Code != 0 || res.Err != nil {
		return []string{}, m.listErrorText(res), false
	}
	return res.UDIDs, "", true
}

// readDeviceInfo queries DeviceName / ProductType / ProductVersion with
// ideviceinfo, one bounded command per key. Failures leave the field empty so
// callers can fall back to the UDID / backup metadata.
func (m *AppleManager) readDeviceInfo(runner AppleRunner, udid string) (name, productType, productVersion string) {
	if runner == nil || !validAppleUDID(udid) {
		return "", "", ""
	}
	name = m.deviceInfoField(runner, udid, "DeviceName")
	productType = m.deviceInfoField(runner, udid, "ProductType")
	productVersion = m.deviceInfoField(runner, udid, "ProductVersion")
	return name, productType, productVersion
}

func (m *AppleManager) deviceInfoField(runner AppleRunner, udid, key string) string {
	ctx, cancel := context.WithTimeout(m.baseCtx, m.infoTimeout)
	defer cancel()
	var mu sync.Mutex
	val := ""
	runner.Run(ctx, "ideviceinfo", []string{"-u", udid, "-k", key}, func(line string) {
		s := appleSanitizeOutputLine(line)
		if s == "" {
			return
		}
		mu.Lock()
		if val == "" {
			val = s
		}
		mu.Unlock()
	})
	mu.Lock()
	defer mu.Unlock()
	if len(val) > 200 {
		val = truncateRunes(val, 200)
	}
	return val
}

// ---------------------------------------------------------------------------
// Status / listing
// ---------------------------------------------------------------------------

// Status builds the full Apple view. It never creates directories or files.
// Backup metadata comes from XML Info.plist/Status.plist/Manifest.plist when
// readable; binary plists are skipped and the UDID is used as the name.
func (m *AppleManager) Status() AppleStatus {
	tools, _, runner, udids, driverOK, driverErr := m.probeTools()
	st := AppleStatus{
		Status:       appleStatusToolsMissing,
		Tools:        tools,
		ToolsFound:   tools.Found,
		ToolsMissing: !tools.Found,
		DriverError:  driverErr,
		Connected:    []AppleConnectedDevice{},
		Devices:      []AppleDevice{},
		Backups:      []AppleBackup{},
		InstallDocs:  appleInstallDocsURL,
	}

	appleRoot := ""
	storageProblem := false
	if m.storage == nil {
		storageProblem = true
	} else if root, err := m.storage.AppleRoot(); err != nil {
		storageProblem = true
	} else {
		appleRoot = root
	}
	st.BackupRoot = appleRoot

	connected := make([]AppleConnectedDevice, 0)
	if tools.Found && driverOK {
		for _, udid := range udids {
			name, ptype, pver := m.readDeviceInfo(runner, udid)
			if name == "" {
				name = udid
			}
			connected = append(connected, AppleConnectedDevice{
				UDID: udid, Name: name, ProductType: ptype, ProductVersion: pver,
				Connection: "usb", Connected: true,
			})
		}
	}
	sort.Slice(connected, func(i, j int) bool { return connected[i].UDID < connected[j].UDID })
	st.Connected = connected

	st.Devices, st.Backups = appleBuildBackupViews(connected, m.scanAppleRoot(appleRoot))
	// Recreate friendly alias dirs for devices whose canonical UDID dir exists
	// and whose metadata name is now known. Best-effort: never blocks status.
	for _, d := range st.Devices {
		m.syncAppleAlias(appleRoot, d.UDID, d.Name)
	}

	switch {
	case !tools.Found:
		st.Status = appleStatusToolsMissing
		st.Available = false
		st.InstallHint = appleToolsInstallHint
		st.Message = "未找到 Apple 备份工具（" + strings.Join(tools.Missing, "、") + "），Apple 备份暂不可用。"
	case !driverOK:
		st.Status = appleStatusDriverMissing
		st.Available = false
		st.InstallHint = appleDriverInstallHint
		st.Message = "已找到 Apple 备份工具，但无法连接 Apple 设备服务（usbmuxd / Apple Mobile Device Service），Apple 备份暂不可用。"
	default:
		st.Status = appleStatusReady
		st.Available = true
		if len(connected) == 0 {
			st.Message = "Apple 备份工具已就绪，未检测到 USB 连接的 iPhone/iPad；请连接设备、解锁并信任此电脑。"
		} else {
			st.Message = fmt.Sprintf("Apple 备份工具已就绪，检测到 %d 台 USB 连接的设备。", len(connected))
		}
	}
	if storageProblem {
		st.Message += " 尚未选择可用的备份目录，无法读取或保存 Apple 备份。"
	}
	return st
}

// syncAppleAlias logs friendly-directory warnings but never fails the caller.
func (m *AppleManager) syncAppleAlias(appleRoot, udid, name string) {
	for _, w := range syncAppleDeviceAlias(appleRoot, udid, name) {
		m.logf("alias: %s", w)
	}
}

// appleBuildBackupViews groups scanned backups by device, merges live USB
// devices and adds counts / totals / last-backup timestamps. Devices are sorted
// by UDID; backups are newest first (createdAt desc, then id).
func appleBuildBackupViews(connected []AppleConnectedDevice, scanned []AppleBackup) ([]AppleDevice, []AppleBackup) {
	byUDID := map[string]*AppleDevice{}
	order := make([]string, 0, len(scanned)+len(connected))
	add := func(udid string) *AppleDevice {
		if d, ok := byUDID[udid]; ok {
			return d
		}
		d := &AppleDevice{UDID: udid, Name: udid, Backups: []AppleBackup{}}
		byUDID[udid] = d
		order = append(order, udid)
		return d
	}
	for _, b := range scanned {
		d := add(b.UDID)
		d.Backups = append(d.Backups, b)
	}
	for _, c := range connected {
		d := add(c.UDID)
		d.Connected = true
		d.Connection = "usb"
		if c.Name != "" {
			d.Name = c.Name
		}
		if c.ProductType != "" {
			d.ProductType = c.ProductType
		}
		if c.ProductVersion != "" {
			d.ProductVersion = c.ProductVersion
		}
	}
	devices := make([]AppleDevice, 0, len(order))
	for _, udid := range order {
		d := byUDID[udid]
		sort.SliceStable(d.Backups, func(i, j int) bool {
			if d.Backups[i].CreatedAt != d.Backups[j].CreatedAt {
				return d.Backups[i].CreatedAt > d.Backups[j].CreatedAt
			}
			return d.Backups[i].ID < d.Backups[j].ID
		})
		var total int64
		for _, b := range d.Backups {
			total += b.Bytes
		}
		d.BackupCount = len(d.Backups)
		d.TotalBytes = total
		if len(d.Backups) > 0 {
			d.LastBackupAt = d.Backups[0].CreatedAt
		}
		if !d.Connected {
			d.Connection = "offline"
		}
		if len(d.Backups) > 0 {
			b := d.Backups[0]
			if (d.Name == "" || d.Name == d.UDID) && b.DeviceName != "" && b.DeviceName != b.UDID {
				d.Name = b.DeviceName
			}
			if d.ProductType == "" {
				d.ProductType = b.ProductType
			}
			if d.ProductVersion == "" {
				d.ProductVersion = b.ProductVersion
			}
		}
		if d.Name == "" {
			d.Name = d.UDID
		}
		devices = append(devices, *d)
	}
	sort.Slice(devices, func(i, j int) bool { return devices[i].UDID < devices[j].UDID })
	backups := make([]AppleBackup, 0, len(scanned))
	for _, d := range devices {
		backups = append(backups, d.Backups...)
	}
	sort.SliceStable(backups, func(i, j int) bool {
		if backups[i].CreatedAt != backups[j].CreatedAt {
			return backups[i].CreatedAt > backups[j].CreatedAt
		}
		return backups[i].ID < backups[j].ID
	})
	return devices, backups
}

// scanAppleRoot scans <appleRoot>/<UDID>/ for UDID-named directories. Missing
// root means "no backups yet" (never an error). Symlinks / reparse points and
// names failing UDID validation are ignored, so nothing outside the root is
// ever followed.
func (m *AppleManager) scanAppleRoot(appleRoot string) []AppleBackup {
	out := []AppleBackup{}
	if strings.TrimSpace(appleRoot) == "" {
		return out
	}
	entries, err := os.ReadDir(appleRoot)
	if err != nil {
		if !os.IsNotExist(err) {
			m.logf("scan %s: %v", appleRoot, err)
		}
		return out
	}
	for _, e := range entries {
		udid := e.Name()
		if !validAppleUDID(udid) {
			continue
		}
		full := filepath.Join(appleRoot, udid)
		info, lerr := os.Lstat(full)
		if lerr != nil || !info.IsDir() || isLinkOrReparse(info) {
			continue
		}
		out = append(out, appleScanBackupDir(full, udid, info))
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt > out[j].CreatedAt
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// scanAppleUDIDDir scans one device directory; a missing directory yields a
// zero-value incomplete entry (no error), which is what StartBackup uses for
// its encrypted-backup pre-check.
func (m *AppleManager) scanAppleUDIDDir(appleRoot, udid string) AppleBackup {
	empty := AppleBackup{ID: appleBackupIDPrefix + udid, UDID: udid, DeviceName: udid, Kind: appleKindIOSBackup}
	if appleRoot == "" || !validAppleUDID(udid) {
		return empty
	}
	dir := filepath.Join(appleRoot, udid)
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || isLinkOrReparse(info) {
		return empty
	}
	return appleScanBackupDir(dir, udid, info)
}

// appleScanBackupDir inspects one standard iOS backup directory.
//
// "complete" means all four standard files exist as regular files AND, when
// Status.plist carries a non-empty SnapshotState, it equals "finished"
// (case-insensitive). Missing manifests, a missing Status.plist/Info.plist, or
// an unfinished snapshot are all reported as incomplete instead of being
// silently presented as a usable backup.
func appleScanBackupDir(dir, udid string, dirInfo os.FileInfo) AppleBackup {
	b := AppleBackup{
		ID:         appleBackupIDPrefix + udid,
		UDID:       udid,
		DeviceName: udid,
		Kind:       appleKindIOSBackup,
	}
	if dirInfo != nil {
		b.CreatedAt = dirInfo.ModTime().Unix()
	}
	infoPath := filepath.Join(dir, "Info.plist")
	if infoFile, ok := appleRegularFile(infoPath); ok {
		b.CreatedAt = infoFile.ModTime().Unix()
	}
	_, hasManifestDB := appleRegularFile(filepath.Join(dir, "Manifest.db"))
	_, hasManifest := appleRegularFile(filepath.Join(dir, "Manifest.plist"))
	_, hasStatus := appleRegularFile(filepath.Join(dir, "Status.plist"))
	_, hasInfo := appleRegularFile(infoPath)

	if m, ok := appleReadPlistXML(infoPath); ok {
		b.DeviceName = appleFirstNonEmpty(applePlistString(m, "Device Name"), applePlistString(m, "Display Name"), udid)
		b.ProductType = applePlistString(m, "Product Type")
		b.ProductVersion = applePlistString(m, "Product Version")
		b.LastBackupDate = applePlistString(m, "Last Backup Date")
		if applePlistBool(m, "IsEncrypted") || applePlistBool(m, "WillEncrypt") {
			b.Encrypted = true
		}
	}
	if m, ok := appleReadPlistXML(filepath.Join(dir, "Status.plist")); ok {
		b.SnapshotState = applePlistString(m, "SnapshotState")
		if applePlistBool(m, "IsEncrypted") || applePlistBool(m, "WillEncrypt") {
			b.Encrypted = true
		}
	}
	if m, ok := appleReadPlistXML(filepath.Join(dir, "Manifest.plist")); ok {
		if applePlistBool(m, "IsEncrypted") || applePlistBool(m, "WillEncrypt") {
			b.Encrypted = true
		}
	}
	b.Complete = hasManifestDB && hasManifest && hasStatus && hasInfo &&
		(b.SnapshotState == "" || strings.EqualFold(b.SnapshotState, "finished"))
	b.Bytes, b.Files = appleDirUsage(dir)
	return b
}

// appleBackupMissingParts explains why a backup directory is incomplete.
func appleBackupMissingParts(dir, snapshotState string) []string {
	missing := []string{}
	for _, name := range appleRequiredBackupFiles {
		if _, ok := appleRegularFile(filepath.Join(dir, name)); !ok {
			missing = append(missing, name)
		}
	}
	if snapshotState != "" && !strings.EqualFold(snapshotState, "finished") {
		missing = append(missing, "Status.plist SnapshotState="+snapshotState+"（需要 finished）")
	}
	return missing
}

// appleDirUsage sums regular-file sizes and counts regular files below dir.
// It never follows symlinks / reparse points and ignores directories, so hard
// links are the only possible source of double counting (Apple backups written
// by idevicebackup2 use regular files). The walk is read-only.
func appleDirUsage(dir string) (int64, int) {
	var total int64
	files := 0
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if path == dir || d == nil {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if info.Mode()&os.ModeSymlink != 0 || isLinkOrReparse(info) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if info.Mode().IsRegular() {
			total += info.Size()
			files++
		}
		return nil
	})
	return total, files
}

func appleRegularFile(path string) (os.FileInfo, bool) {
	info, err := os.Lstat(path)
	if err != nil || isLinkOrReparse(info) || !info.Mode().IsRegular() {
		return nil, false
	}
	return info, true
}

// validAppleUDID enforces [A-Za-z0-9-]{8,64}: real UDIDs are 40-char hex (older)
// or 25-char dashed forms (newer). Anything else is rejected before it can
// reach a command line or a filesystem path, which also blocks traversal,
// whitespace and shell metacharacters.
func validAppleUDID(s string) bool {
	if len(s) < 8 || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' {
			continue
		}
		return false
	}
	return true
}

func appleFirstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// appleStorageErr maps selected-root errors onto API errors without leaking
// unrelated internals.
func appleStorageErr(err error) *AppleError {
	switch {
	case errors.Is(err, ErrNoSelection):
		return newAppleError(409, "no_storage_selected", "尚未选择备份目录，请先在“存储”中选择或新建备份目录")
	case errors.Is(err, ErrUnsafePath):
		return newAppleError(400, "unsafe_path", "备份目录包含符号链接/重解析点或指向不安全位置，已拒绝访问")
	case errors.Is(err, ErrInvalidPath):
		return newAppleError(400, "invalid_path", "备份目录不合法："+err.Error())
	case errors.Is(err, ErrNotFound), os.IsNotExist(err):
		return newAppleError(409, "backup_root_missing", "已选择的备份目录不存在，请重新选择备份目录")
	default:
		return newAppleError(500, "apple_storage_error", "无法访问备份目录："+err.Error())
	}
}
