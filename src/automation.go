package main

// automation.go implements the retention policy ("自动保留"), automatic
// cleanup and the persistent task history for the native Windows backend.
//
// Design summary (see work/automation-notes.md for the full API contract):
//   - <data-dir>\automation.json stores the retention settings plus the last
//     cleanup status. It is written atomically via writeFileAtomic.
//   - <data-dir>\tasks.json stores the bounded task history together with the
//     set of dismissed backup records (so deleting a task from history does not
//     cause the next reconcile to recreate it while the record is unchanged).
//   - Retention is evaluated independently per (device directory, backup kind).
//     Only records carrying the "end" marker (Record.Complete) are candidates;
//     the newest N complete records are kept and older complete records are
//     moved to the existing recycle bin via Storage.TrashRecords. Nothing is
//     ever permanently deleted here.
//   - Cleanup runs are serialized by opsMu. The scheduler started by Start()
//     reconciles tasks and checks whether an automatic run is due (local
//     HH:MM, at most once per local calendar day, catch-up allowed on the same
//     day). Automatic cleanup is off by default.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	automationFileName             = "automation.json"
	automationTasksFileName        = "tasks.json"
	automationDefaultRetention     = 7
	automationDefaultCleanupTime   = "03:30"
	automationMaxRetention         = 100
	automationMaxTasks             = 500
	automationDefaultInterval      = 25 * time.Second
	automationTasksFileVersion     = 1
	automationTaskSummaryMaxRunes  = 500
	automationTaskErrorMaxRunes    = 1000
	automationTaskTitleMaxRunes    = 200
	automationTaskKindMaxLen       = 32
	automationTaskStateMaxLen      = 32
	automationTaskIDMaxLen         = 80
	automationDateLayout           = "2006-01-02"
	automationCleanupTaskTitle     = "清理旧备份"
	automationDismissWildcard      = "*"
	automationMaxResultsPerCleanup = 2000
)

// Sentinel errors returned by the Automation service. HTTP handlers map them
// onto the error codes documented in work/automation-notes.md.
var (
	ErrInvalidSettings = errors.New("设置不合法")
	ErrTaskNotFound    = errors.New("任务不存在")
	ErrTaskNotTerminal = errors.New("任务尚未结束")
	ErrTaskUnsupported = errors.New("任务不支持该操作")
	ErrTaskState       = errors.New("任务当前状态不允许该操作")
	ErrTaskExists      = errors.New("任务已存在")
	ErrInvalidTask     = errors.New("任务不合法")
)

// Task state names (kept as plain strings for JSON compatibility with the
// original UI and the restore/cloud managers).
const (
	automationStateWaitingPhone = "waiting_phone"
	automationStatePhoneStarted = "phone_started"
	automationStateReceiving    = "receiving"
	automationStateVerifying    = "verifying"
	automationStateStaging      = "staging"
	automationStateRunning      = "running"
	automationStatePaused       = "paused"
	automationStateCompleted    = "completed"
	automationStatePartial      = "partial"
	automationStateFailed       = "failed"
	automationStateCancelled    = "cancelled"
	automationStateSkipped      = "skipped"
)

// SettingsView is the JSON payload of GET /api/v1/settings (and the GET
// /api/v1/automation alias) and of PUT /api/v1/settings.
type SettingsView struct {
	Retention          int    `json:"retention"`
	AutoCleanup        bool   `json:"autoCleanup"`
	CleanupTime        string `json:"cleanupTime"`
	Notify             bool   `json:"notify"`
	NextCleanupAt      *int64 `json:"nextCleanupAt,omitempty"`
	LastCleanupAt      int64  `json:"lastCleanupAt,omitempty"`
	LastCleanupSummary string `json:"lastCleanupSummary,omitempty"`
	LastCleanupState   string `json:"lastCleanupState,omitempty"`
	LastAutoRunDate    string `json:"lastAutoRunDate,omitempty"`
	ServerTime         int64  `json:"serverTime"`
}

// SettingsPatch is the body accepted by PUT /api/v1/settings. Every field is
// optional; omitted (or null) fields keep their current value. Retention also
// accepts the strings "all" and numeric strings such as "7".
type SettingsPatch struct {
	Retention   json.RawMessage `json:"retention"`
	AutoCleanup *bool           `json:"autoCleanup"`
	CleanupTime *string         `json:"cleanupTime"`
	Notify      *bool           `json:"notify"`
}

// CleanupCandidate describes one record that retention would move to trash.
type CleanupCandidate struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	DeviceID        string `json:"deviceId"`
	DeviceName      string `json:"deviceName"`
	DeviceDirectory string `json:"deviceDirectory"`
	Kind            string `json:"kind"`
	KindLabel       string `json:"kindLabel,omitempty"`
	CreatedAt       int64  `json:"createdAt"`
	SizeBytes       int64  `json:"sizeBytes"`
	FileCount       int    `json:"fileCount,omitempty"`
	RelPath         string `json:"relPath,omitempty"`
}

// CleanupGroup reports the retention accounting for one device+kind pair.
type CleanupGroup struct {
	DeviceID        string `json:"deviceId,omitempty"`
	DeviceName      string `json:"deviceName,omitempty"`
	DeviceDirectory string `json:"deviceDirectory"`
	Kind            string `json:"kind"`
	KindLabel       string `json:"kindLabel,omitempty"`
	Total           int    `json:"total"`
	Complete        int    `json:"complete"`
	Incomplete      int    `json:"incomplete"`
	Kept            int    `json:"kept"`
	Eligible        int    `json:"eligible"`
	EligibleBytes   int64  `json:"eligibleBytes"`
}

// CleanupPreview is the payload of GET /api/v1/cleanup/preview. It never
// modifies anything on disk.
type CleanupPreview struct {
	Retention       int                `json:"retention"`
	GeneratedAt     int64              `json:"generatedAt"`
	Selected        string             `json:"selected"`
	EligibleRecords []CleanupCandidate `json:"eligibleRecords"`
	EligibleCount   int                `json:"eligibleCount"`
	EligibleBytes   int64              `json:"eligibleBytes"`
	Groups          []CleanupGroup     `json:"groups"`
	Warnings        []string           `json:"warnings"`
}

// CleanupItemResult is the per-record outcome of a cleanup run.
type CleanupItemResult struct {
	ID         string `json:"id"`
	Name       string `json:"name,omitempty"`
	DeviceID   string `json:"deviceId,omitempty"`
	DeviceName string `json:"deviceName,omitempty"`
	Kind       string `json:"kind,omitempty"`
	SizeBytes  int64  `json:"sizeBytes"`
	OK         bool   `json:"ok"`
	TrashID    string `json:"trashId,omitempty"`
	Error      string `json:"error,omitempty"`
}

// CleanupResult is returned by RunCleanup and POST /api/v1/cleanup and is also
// embedded in the "result" field of a retry task-action response.
type CleanupResult struct {
	OK            bool                `json:"ok"`
	TaskID        string              `json:"taskId"`
	State         string              `json:"state"`
	Trigger       string              `json:"trigger"`
	Retention     int                 `json:"retention"`
	EligibleCount int                 `json:"eligibleCount"`
	Moved         int                 `json:"moved"`
	Failed        int                 `json:"failed"`
	PlannedBytes  int64               `json:"plannedBytes"`
	MovedBytes    int64               `json:"movedBytes"`
	Results       []CleanupItemResult `json:"results"`
	Summary       string              `json:"summary"`
	Error         string              `json:"error,omitempty"`
	StartedAt     int64               `json:"startedAt"`
	CompletedAt   int64               `json:"completedAt"`
	Warnings      []string            `json:"warnings"`
}

// Task is one entry of the persistent task history. Field names and units
// follow the original UI: timestamps and sizes are numbers, timestamps are Unix
// seconds.
type Task struct {
	ID            string              `json:"id"`
	Kind          string              `json:"kind"`
	State         string              `json:"state"`
	Source        string              `json:"source,omitempty"`
	Title         string              `json:"title,omitempty"`
	DeviceID      string              `json:"deviceId,omitempty"`
	RecordID      string              `json:"recordId,omitempty"`
	CreatedAt     int64               `json:"createdAt"`
	UpdatedAt     int64               `json:"updatedAt"`
	CompletedAt   int64               `json:"completedAt,omitempty"`
	Bytes         int64               `json:"bytes"`
	TotalBytes    int64               `json:"totalBytes"`
	Percent       int                 `json:"percent"`
	Speed         int64               `json:"speed,omitempty"`
	PreviousState string              `json:"previousState,omitempty"`
	Error         string              `json:"error,omitempty"`
	Summary       string              `json:"summary,omitempty"`
	Results       []CleanupItemResult `json:"results,omitempty"`
}

// TasksView is the payload of GET /api/v1/tasks.
type TasksView struct {
	Tasks      []Task         `json:"tasks"`
	Counts     map[string]int `json:"counts"`
	ServerTime int64          `json:"serverTime"`
}

// automationState is the in-memory form of automation.json.
type automationState struct {
	Retention          int
	AutoCleanup        bool
	CleanupTime        string
	Notify             bool
	LastAutoRunDate    string
	LastCleanupAt      int64
	LastCleanupSummary string
	LastCleanupState   string
}

// automationFile is the on-disk form. Pointers let a missing field fall back to
// its default instead of the Go zero value (notably notify, whose default is
// true).
type automationFile struct {
	Retention          *int    `json:"retention,omitempty"`
	AutoCleanup        *bool   `json:"autoCleanup,omitempty"`
	CleanupTime        *string `json:"cleanupTime,omitempty"`
	Notify             *bool   `json:"notify,omitempty"`
	LastAutoRunDate    string  `json:"lastAutoRunDate,omitempty"`
	LastCleanupAt      int64   `json:"lastCleanupAt,omitempty"`
	LastCleanupSummary string  `json:"lastCleanupSummary,omitempty"`
	LastCleanupState   string  `json:"lastCleanupState,omitempty"`
}

// automationTasksFile is the on-disk form of tasks.json. DismissedRecords maps
// a record id to either the record signature at deletion time
// ("complete:sizeBytes:fileCount") or "*" (never recreate: history was trimmed).
type automationTasksFile struct {
	Version          int               `json:"version"`
	Tasks            []Task            `json:"tasks"`
	DismissedRecords map[string]string `json:"dismissedRecords,omitempty"`
}

// Automation owns retention settings, cleanup runs and task history.
type Automation struct {
	mu    sync.Mutex // protects state, tasks, dismissed and the Start/Stop fields
	opsMu sync.Mutex // serializes cleanup runs (manual, automatic and retry)

	storage      *Storage
	dataDir      string
	settingsPath string
	tasksPath    string
	log          *AppLog

	state     automationState
	tasks     []Task
	dismissed map[string]string

	now      func() time.Time
	interval time.Duration

	running bool
	stopCh  chan struct{}
	doneCh  chan struct{}

	// beforeTrashHook is a test-only seam invoked after the running task has
	// been persisted and immediately before Storage.TrashRecords is called. It
	// lets tests deterministically simulate cancellation during a run, a
	// disappeared record (partial) or an unreachable root (failed).
	beforeTrashHook func(taskID string, ids []string)
}

// NewAutomation loads <dataDir>\automation.json and <dataDir>\tasks.json (or
// their defaults when absent) and returns a service that is not yet started.
// The caller is expected to assign it to App.automation, call Start and defer
// Stop (Close is an alias).
func NewAutomation(storage *Storage, dataDir string, log *AppLog) (*Automation, error) {
	if storage == nil {
		return nil, errors.New("automation: storage is required")
	}
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" {
		return nil, errors.New("automation: data dir is required")
	}
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, fmt.Errorf("automation: resolve data dir: %w", err)
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return nil, fmt.Errorf("automation: create data dir: %w", err)
	}
	a := &Automation{
		storage:      storage,
		dataDir:      filepath.Clean(abs),
		settingsPath: filepath.Join(abs, automationFileName),
		tasksPath:    filepath.Join(abs, automationTasksFileName),
		log:          log,
		now:          time.Now,
		interval:     automationDefaultInterval,
		dismissed:    map[string]string{},
		state: automationState{
			Retention:   automationDefaultRetention,
			AutoCleanup: false,
			CleanupTime: automationDefaultCleanupTime,
			Notify:      true,
		},
	}
	a.loadSettings()
	a.loadTasks()
	return a, nil
}

func (a *Automation) clock() time.Time {
	if a != nil && a.now != nil {
		return a.now()
	}
	return time.Now()
}

func (a *Automation) logf(format string, args ...any) {
	if a != nil && a.log != nil {
		a.log.Infof(format, args...)
	}
}

func (a *Automation) warnf(format string, args ...any) {
	if a != nil && a.log != nil {
		a.log.Warnf(format, args...)
	}
}

// ---------------------------------------------------------------------------
// Settings: validation, persistence, view, update
// ---------------------------------------------------------------------------

func automationParseCleanupTime(s string) (hour, minute int, ok bool) {
	if len(s) != 5 || s[2] != ':' {
		return 0, 0, false
	}
	digits := func(b byte) (int, bool) { return int(b - '0'), b >= '0' && b <= '9' }
	h1, ok1 := digits(s[0])
	h2, ok2 := digits(s[1])
	m1, ok3 := digits(s[3])
	m2, ok4 := digits(s[4])
	if !ok1 || !ok2 || !ok3 || !ok4 {
		return 0, 0, false
	}
	hour = h1*10 + h2
	minute = m1*10 + m2
	if hour > 23 || minute > 59 {
		return 0, 0, false
	}
	return hour, minute, true
}

func automationValidateRetention(n int) error {
	if n == 0 || (n >= 1 && n <= automationMaxRetention) {
		return nil
	}
	return fmt.Errorf("%w：retention 必须是 0（保留全部）或 1–100 之间的整数", ErrInvalidSettings)
}

func automationValidateCleanupTime(s string) error {
	if _, _, ok := automationParseCleanupTime(s); !ok {
		return fmt.Errorf("%w：cleanupTime 必须是 HH:MM 格式的本地时间（00:00–23:59）", ErrInvalidSettings)
	}
	return nil
}

// automationParseRetentionRaw accepts a JSON number or a string ("all", "0",
// "7"). It is used for both PUT /api/v1/settings and lenient persisted files.
func automationParseRetentionRaw(raw json.RawMessage) (int, error) {
	bad := fmt.Errorf("%w：retention 必须是 0（保留全部）或 1–100 之间的整数", ErrInvalidSettings)
	s := strings.TrimSpace(string(raw))
	if s == "" {
		return 0, bad
	}
	if strings.HasPrefix(s, `"`) {
		var str string
		if err := json.Unmarshal(raw, &str); err != nil {
			return 0, bad
		}
		str = strings.ToLower(strings.TrimSpace(str))
		if str == "all" {
			return 0, nil
		}
		n, err := strconv.Atoi(str)
		if err != nil {
			return 0, bad
		}
		if err := automationValidateRetention(n); err != nil {
			return 0, err
		}
		return n, nil
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err != nil {
		return 0, bad
	}
	if math.IsNaN(f) || math.IsInf(f, 0) || f != math.Trunc(f) || f < 0 || f > automationMaxRetention {
		return 0, bad
	}
	return int(f), nil
}

func (a *Automation) loadSettings() {
	data, err := os.ReadFile(a.settingsPath)
	if err != nil {
		if !os.IsNotExist(err) {
			a.warnf("automation: cannot read %s: %v (using defaults)", automationFileName, err)
		}
		return
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return
	}
	var f automationFile
	if jerr := json.Unmarshal(data, &f); jerr != nil {
		a.warnf("automation: ignoring unreadable %s: %v (using defaults)", automationFileName, jerr)
		return
	}
	if f.Retention != nil {
		if verr := automationValidateRetention(*f.Retention); verr == nil {
			a.state.Retention = *f.Retention
		} else {
			a.warnf("automation: ignoring invalid persisted retention %d", *f.Retention)
		}
	}
	if f.AutoCleanup != nil {
		a.state.AutoCleanup = *f.AutoCleanup
	}
	if f.CleanupTime != nil {
		if verr := automationValidateCleanupTime(*f.CleanupTime); verr == nil {
			a.state.CleanupTime = *f.CleanupTime
		} else {
			a.warnf("automation: ignoring invalid persisted cleanupTime %q", *f.CleanupTime)
		}
	}
	if f.Notify != nil {
		a.state.Notify = *f.Notify
	}
	if d := strings.TrimSpace(f.LastAutoRunDate); d != "" {
		if _, perr := time.ParseInLocation(automationDateLayout, d, time.Local); perr == nil {
			a.state.LastAutoRunDate = d
		}
	}
	if f.LastCleanupAt > 0 {
		a.state.LastCleanupAt = f.LastCleanupAt
	}
	a.state.LastCleanupSummary = truncateRunes(strings.TrimSpace(f.LastCleanupSummary), automationTaskSummaryMaxRunes)
	switch f.LastCleanupState {
	case automationStateCompleted, automationStatePartial, automationStateFailed, automationStateCancelled, automationStateSkipped:
		a.state.LastCleanupState = f.LastCleanupState
	}
}

// persistSettingsLocked writes automation.json atomically. The caller holds mu.
func (a *Automation) persistSettingsLocked() error {
	ret := a.state.Retention
	auto := a.state.AutoCleanup
	ct := a.state.CleanupTime
	notify := a.state.Notify
	f := automationFile{
		Retention:          &ret,
		AutoCleanup:        &auto,
		CleanupTime:        &ct,
		Notify:             &notify,
		LastAutoRunDate:    a.state.LastAutoRunDate,
		LastCleanupAt:      a.state.LastCleanupAt,
		LastCleanupSummary: a.state.LastCleanupSummary,
		LastCleanupState:   a.state.LastCleanupState,
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(a.settingsPath, append(data, '\n'), 0o644)
}

// Settings returns the current settings/status view.
func (a *Automation) Settings() SettingsView {
	if a == nil {
		return SettingsView{}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.settingsViewLocked(a.clock())
}

func (a *Automation) settingsViewLocked(now time.Time) SettingsView {
	v := SettingsView{
		Retention:          a.state.Retention,
		AutoCleanup:        a.state.AutoCleanup,
		CleanupTime:        a.state.CleanupTime,
		Notify:             a.state.Notify,
		LastCleanupAt:      a.state.LastCleanupAt,
		LastCleanupSummary: a.state.LastCleanupSummary,
		LastCleanupState:   a.state.LastCleanupState,
		LastAutoRunDate:    a.state.LastAutoRunDate,
		ServerTime:         now.Unix(),
	}
	if t, ok := automationNextCleanupAt(now, a.state); ok {
		u := t.Unix()
		v.NextCleanupAt = &u
	}
	return v
}

// UpdateSettings applies a partial patch, validates everything before changing
// anything, persists atomically and returns the resulting view. Passing null or
// omitting a field leaves it unchanged.
func (a *Automation) UpdateSettings(p SettingsPatch) (SettingsView, error) {
	if a == nil {
		return SettingsView{}, errors.New("automation is not available")
	}
	a.mu.Lock()
	defer a.mu.Unlock()

	next := a.state
	if raw := bytes.TrimSpace(p.Retention); len(raw) > 0 && string(raw) != "null" {
		n, err := automationParseRetentionRaw(raw)
		if err != nil {
			return SettingsView{}, err
		}
		next.Retention = n
	}
	if p.AutoCleanup != nil {
		next.AutoCleanup = *p.AutoCleanup
	}
	if p.CleanupTime != nil {
		s := strings.TrimSpace(*p.CleanupTime)
		if err := automationValidateCleanupTime(s); err != nil {
			return SettingsView{}, err
		}
		next.CleanupTime = s
	}
	if p.Notify != nil {
		next.Notify = *p.Notify
	}
	if err := automationValidateRetention(next.Retention); err != nil {
		return SettingsView{}, err
	}

	prev := a.state
	a.state = next
	if err := a.persistSettingsLocked(); err != nil {
		a.state = prev
		return SettingsView{}, fmt.Errorf("保存设置失败：%w", err)
	}
	a.logf("automation: settings updated retention=%d autoCleanup=%v cleanupTime=%s notify=%v", next.Retention, next.AutoCleanup, next.CleanupTime, next.Notify)
	return a.settingsViewLocked(a.clock()), nil
}

// automationNextCleanupAt computes the next scheduled automatic cleanup. The
// second result is false when automatic cleanup is disabled or retention is 0
// (nothing would ever be eligible). When today's run is due but has not run
// yet (catch-up pending) it returns now, which is the moment the scheduler will
// act on its next tick.
func automationNextCleanupAt(now time.Time, st automationState) (time.Time, bool) {
	if !st.AutoCleanup || st.Retention <= 0 {
		return time.Time{}, false
	}
	now = now.In(time.Local)
	hour, minute, ok := automationParseCleanupTime(st.CleanupTime)
	if !ok {
		hour, minute = 3, 30
	}
	sched := time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, time.Local)
	if st.LastAutoRunDate == now.Format(automationDateLayout) {
		return sched.AddDate(0, 0, 1), true
	}
	if now.Before(sched) {
		return sched, true
	}
	return now, true
}

// automationAutoCleanupDue reports whether an automatic cleanup should run at
// now: enabled, retention > 0, local time is at/after cleanupTime, and no
// automatic run has been recorded for today's local date. Because the date
// check is "not today", a scheduled time missed earlier today is caught up
// once on the next scheduler tick; after that run lastAutoRunDate blocks
// repeats for the rest of the day.
func automationAutoCleanupDue(now time.Time, st automationState) bool {
	if !st.AutoCleanup || st.Retention <= 0 {
		return false
	}
	now = now.In(time.Local)
	if st.LastAutoRunDate == now.Format(automationDateLayout) {
		return false
	}
	hour, minute, ok := automationParseCleanupTime(st.CleanupTime)
	if !ok {
		hour, minute = 3, 30
	}
	sched := time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, time.Local)
	return !now.Before(sched)
}

// ---------------------------------------------------------------------------
// Retention planning / preview
// ---------------------------------------------------------------------------

func automationRecordTime(rec Record) time.Time {
	if rec.CreatedAt != "" {
		if t, err := time.Parse(time.RFC3339, rec.CreatedAt); err == nil {
			return t
		}
		if t, err := time.Parse(time.RFC3339Nano, rec.CreatedAt); err == nil {
			return t
		}
	}
	if rec.Name != "" {
		if t, err := time.ParseInLocation(recordTimeLayout, rec.Name, time.Local); err == nil && t.Format(recordTimeLayout) == rec.Name {
			return t
		}
	}
	return time.Time{}
}

func automationRecordSignature(rec Record) string {
	return fmt.Sprintf("%t:%d:%d", rec.Complete, rec.SizeBytes, rec.FileCount)
}

func automationBackupTitle(rec Record) string {
	name := strings.TrimSpace(rec.DeviceName)
	if name == "" {
		name = "未知设备"
	}
	return name + " 的备份"
}

func automationCandidateFromRecord(rec Record) CleanupCandidate {
	created := int64(0)
	if t := automationRecordTime(rec); !t.IsZero() {
		created = t.Unix()
	}
	return CleanupCandidate{
		ID:              rec.ID,
		Name:            rec.Name,
		DeviceID:        rec.DeviceID,
		DeviceName:      rec.DeviceName,
		DeviceDirectory: rec.DeviceDirectory,
		Kind:            rec.Kind,
		KindLabel:       rec.KindLabel,
		CreatedAt:       created,
		SizeBytes:       rec.SizeBytes,
		FileCount:       rec.FileCount,
		RelPath:         rec.RelPath,
	}
}

// automationPlanCleanup applies the retention policy to a scan result. It is a
// pure function: no filesystem or state access.
//
// Policy: group all scanned records by (device directory, kind). Within each
// group, only complete records are ranked, newest first by CreatedAt (ties by
// name, descending, then relPath ascending). The first N are kept; the rest are
// eligible. Incomplete records never count towards N and are never eligible.
// N == 0 means "keep all". Eligible records are returned grouped by device
// directory and kind, oldest first within a group, so the oldest version is
// moved first.
func automationPlanCleanup(records []Record, retention int) (eligible []Record, groups []CleanupGroup) {
	eligible = []Record{}
	groups = []CleanupGroup{}
	if retention < 0 {
		retention = 0
	}

	type groupKey struct{ deviceDir, kind string }
	byKey := map[groupKey][]Record{}
	order := []groupKey{}
	for _, rec := range records {
		dev := rec.DeviceDirectory
		if dev == "" {
			dev = rec.DeviceID
		}
		key := groupKey{deviceDir: dev, kind: rec.Kind}
		if _, seen := byKey[key]; !seen {
			order = append(order, key)
		}
		byKey[key] = append(byKey[key], rec)
	}
	sort.SliceStable(order, func(i, j int) bool {
		if order[i].deviceDir != order[j].deviceDir {
			return order[i].deviceDir < order[j].deviceDir
		}
		return order[i].kind < order[j].kind
	})

	for _, key := range order {
		list := byKey[key]
		g := CleanupGroup{DeviceDirectory: key.deviceDir, Kind: key.kind}
		complete := make([]Record, 0, len(list))
		for _, rec := range list {
			g.Total++
			if g.DeviceID == "" {
				g.DeviceID = rec.DeviceID
			}
			if g.DeviceName == "" {
				g.DeviceName = rec.DeviceName
			}
			if g.KindLabel == "" {
				g.KindLabel = rec.KindLabel
			}
			if rec.Complete {
				g.Complete++
				complete = append(complete, rec)
			} else {
				g.Incomplete++
			}
		}
		sort.SliceStable(complete, func(i, j int) bool {
			ti, tj := automationRecordTime(complete[i]), automationRecordTime(complete[j])
			if !ti.Equal(tj) {
				return ti.After(tj)
			}
			if complete[i].Name != complete[j].Name {
				return complete[i].Name > complete[j].Name
			}
			return complete[i].RelPath < complete[j].RelPath
		})
		// retention == 0 means "keep all"; only a positive N limits the kept
		// complete records.
		keep := len(complete)
		if retention > 0 && retention < keep {
			keep = retention
		}
		g.Kept = keep
		cands := complete[keep:]
		g.Eligible = len(cands)
		for _, rec := range cands {
			g.EligibleBytes += rec.SizeBytes
			eligible = append(eligible, rec)
		}
		groups = append(groups, g)
	}

	sort.SliceStable(eligible, func(i, j int) bool {
		di, dj := eligible[i].DeviceDirectory, eligible[j].DeviceDirectory
		if di == "" {
			di = eligible[i].DeviceID
		}
		if dj == "" {
			dj = eligible[j].DeviceID
		}
		if di != dj {
			return di < dj
		}
		if eligible[i].Kind != eligible[j].Kind {
			return eligible[i].Kind < eligible[j].Kind
		}
		ti, tj := automationRecordTime(eligible[i]), automationRecordTime(eligible[j])
		if !ti.Equal(tj) {
			return ti.Before(tj)
		}
		if eligible[i].Name != eligible[j].Name {
			return eligible[i].Name < eligible[j].Name
		}
		return eligible[i].RelPath < eligible[j].RelPath
	})
	return eligible, groups
}

// Preview computes the retention preview from a fresh underlying scan. It does
// not modify records, trash, tasks or settings.
func (a *Automation) Preview() CleanupPreview {
	if a == nil || a.storage == nil {
		return CleanupPreview{EligibleRecords: []CleanupCandidate{}, Groups: []CleanupGroup{}, Warnings: []string{"automation is not available"}}
	}
	now := a.clock()
	a.mu.Lock()
	retention := a.state.Retention
	a.mu.Unlock()

	selected, _, scan := a.storage.Scan()
	eligible, groups := automationPlanCleanup(scan.Records, retention)
	p := CleanupPreview{
		Retention:       retention,
		GeneratedAt:     now.Unix(),
		Selected:        selected,
		EligibleRecords: make([]CleanupCandidate, 0, len(eligible)),
		Groups:          groups,
		Warnings:        append([]string{}, scan.Warnings...),
	}
	for _, rec := range eligible {
		c := automationCandidateFromRecord(rec)
		p.EligibleRecords = append(p.EligibleRecords, c)
		p.EligibleBytes += c.SizeBytes
	}
	p.EligibleCount = len(p.EligibleRecords)
	return p
}

// ---------------------------------------------------------------------------
// Cleanup execution
// ---------------------------------------------------------------------------

func automationErrText(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrNoSelection):
		return "尚未选择备份目录"
	case errors.Is(err, ErrUnsafePath):
		return "备份目录或记录包含不安全的链接/重解析点"
	case errors.Is(err, ErrInvalidPath):
		return "路径不合法"
	case errors.Is(err, ErrNotFound), os.IsNotExist(err):
		return "备份目录或记录不存在"
	default:
		return err.Error()
	}
}

func automationFormatBytes(n int64) string {
	if n < 0 {
		n = 0
	}
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"KB", "MB", "GB", "TB", "PB", "EB"}
	val := float64(n)
	idx := -1
	for val >= 1024 && idx < len(units)-1 {
		val /= 1024
		idx++
	}
	return fmt.Sprintf("%.1f %s", val, units[idx])
}

func automationPercent(moved, planned int64) int {
	if planned <= 0 {
		if moved > 0 {
			return 100
		}
		return 0
	}
	p := int(moved * 100 / planned)
	if p < 0 {
		p = 0
	}
	if p > 100 {
		p = 100
	}
	return p
}

func automationCleanupSummary(state string, moved, failed int, movedBytes int64, errText string) string {
	switch state {
	case automationStateCompleted:
		if moved == 0 {
			return "没有需要清理的旧备份"
		}
		return fmt.Sprintf("已移入回收站 %d 个旧备份，共 %s", moved, automationFormatBytes(movedBytes))
	case automationStatePartial:
		if errText == "" {
			errText = "部分备份未能移入回收站"
		}
		return fmt.Sprintf("已移入回收站 %d 个旧备份（%s），%d 个失败：%s", moved, automationFormatBytes(movedBytes), failed, errText)
	default:
		if errText == "" {
			errText = "未知错误"
		}
		return "清理失败：" + errText
	}
}

// RunCleanup executes an explicit (manual) cleanup run. It moves every eligible
// record to the recycle bin via Storage.TrashRecords, records a cleanup task
// and returns the run result. Operational failures (no selected backup
// directory, unreachable root, per-record trash failures) are represented in
// the returned result and in the persisted failed/partial task; a non-nil error
// is returned only for persistence/internal problems.
func (a *Automation) RunCleanup() (CleanupResult, error) {
	if a == nil {
		return CleanupResult{Results: []CleanupItemResult{}, Warnings: []string{}}, errors.New("automation is not available")
	}
	return a.runCleanup(a.clock(), "manual", "")
}

// runCleanup is the single execution path for manual, automatic and retry
// cleanups. Callers must not hold mu or opsMu.
func (a *Automation) runCleanup(now time.Time, trigger, existingTaskID string) (CleanupResult, error) {
	a.opsMu.Lock()
	defer a.opsMu.Unlock()

	started := now.Unix()
	res := CleanupResult{
		Trigger:   trigger,
		StartedAt: started,
		Results:   []CleanupItemResult{},
		Warnings:  []string{},
	}

	a.mu.Lock()
	st := a.state
	a.mu.Unlock()
	res.Retention = st.Retention

	// Validate the target task of a retry once we hold opsMu; a concurrent retry
	// may have finished while we were waiting.
	if existingTaskID != "" {
		a.mu.Lock()
		task, ok := a.taskCopyLocked(existingTaskID)
		a.mu.Unlock()
		if !ok {
			return res, ErrTaskNotFound
		}
		if task.Kind != "cleanup" || !(task.State == automationStateFailed || task.State == automationStatePartial || task.State == automationStateCancelled) {
			return res, fmt.Errorf("%w：仅失败、部分完成或已取消的清理任务可以重试", ErrTaskState)
		}
	}

	// Check that a usable backup directory is selected before doing anything.
	var availErr error
	var selected string
	if a.storage == nil {
		availErr = ErrNoSelection
	} else {
		selected = a.storage.SelectedRel()
		if selected == "" {
			availErr = ErrNoSelection
		} else if _, err := a.storage.SelectedRoot(); err != nil {
			availErr = err
		}
	}
	_ = selected

	// Automatic runs never create a task when there is nothing to inspect.
	if trigger == "auto" && availErr != nil {
		summary := automationErrText(availErr) + "，自动清理已跳过"
		res.State = automationStateSkipped
		res.Summary = summary
		res.Error = automationErrText(availErr)
		res.CompletedAt = started
		if err := a.recordAutoSkipped(now, summary, summary); err != nil {
			return res, err
		}
		a.warnf("automation: automatic cleanup skipped: %s", summary)
		return res, nil
	}

	var records []Record
	if availErr == nil {
		_, _, scan := a.storage.Scan()
		records = scan.Records
		if len(scan.Warnings) > 0 {
			res.Warnings = append(res.Warnings, scan.Warnings...)
		}
	}
	eligible, _ := automationPlanCleanup(records, st.Retention)
	planned := int64(0)
	for _, rec := range eligible {
		planned += rec.SizeBytes
	}
	res.EligibleCount = len(eligible)
	res.PlannedBytes = planned

	// Automatic run with nothing to do: no task (avoids daily empty history
	// entries), just record the status and today's automatic run date.
	if trigger == "auto" && availErr == nil && len(eligible) == 0 {
		summary := "没有需要清理的旧备份"
		res.State = automationStateCompleted
		res.OK = true
		res.Summary = summary
		res.CompletedAt = started
		if err := a.recordAutoNoop(now, summary); err != nil {
			return res, err
		}
		a.logf("automation: automatic cleanup had nothing to do")
		return res, nil
	}

	// Create (or reset, for a retry) the running cleanup task before touching
	// any files, so that a failure always has a history entry.
	taskID := existingTaskID
	var prevTask Task
	prevExisted := false
	a.mu.Lock()
	if taskID == "" {
		taskID = a.newTaskIDLocked("cleanup")
		t := Task{
			ID:         taskID,
			Kind:       "cleanup",
			State:      automationStateRunning,
			Source:     "nas",
			Title:      automationCleanupTaskTitle,
			CreatedAt:  started,
			UpdatedAt:  started,
			Bytes:      0,
			TotalBytes: planned,
			Percent:    0,
		}
		a.tasks = append(a.tasks, t)
		a.trimTasksLocked()
	} else {
		if idx := a.taskIndexLocked(taskID); idx >= 0 {
			prevTask = a.tasks[idx]
			prevExisted = true
			t := &a.tasks[idx]
			t.State = automationStateRunning
			t.Error = ""
			t.Summary = ""
			t.Results = nil
			t.Bytes = 0
			t.TotalBytes = planned
			t.Percent = 0
			t.CompletedAt = 0
			t.PreviousState = ""
			t.UpdatedAt = started
		}
	}
	persistErr := a.persistTasksLocked()
	if persistErr != nil {
		// Roll back the in-memory transition so no phantom running task remains.
		if prevExisted {
			if idx := a.taskIndexLocked(taskID); idx >= 0 {
				a.tasks[idx] = prevTask
			}
		} else if idx := a.taskIndexLocked(taskID); idx >= 0 {
			a.tasks = append(a.tasks[:idx], a.tasks[idx+1:]...)
		}
		a.mu.Unlock()
		return res, fmt.Errorf("保存清理任务失败：%w", persistErr)
	}
	a.mu.Unlock()
	res.TaskID = taskID

	// Test seam: after the running task is durable, before any record moves.
	if hook := a.beforeTrashHook; hook != nil && availErr == nil && len(eligible) > 0 {
		ids := make([]string, len(eligible))
		for i, rec := range eligible {
			ids[i] = rec.ID
		}
		hook(taskID, ids)
	}

	var dels []DeleteResult
	var moveErr error
	if availErr == nil && len(eligible) > 0 {
		ids := make([]string, len(eligible))
		for i, rec := range eligible {
			ids[i] = rec.ID
		}
		dels, moveErr = a.storage.TrashRecords(ids)
	}

	// Build per-record outcomes from what TrashRecords reported. candidates
	// that vanished or were rejected become explicit failures; nothing is ever
	// removed permanently here.
	byID := make(map[string]DeleteResult, len(dels))
	for _, d := range dels {
		byID[d.ID] = d
	}
	items := make([]CleanupItemResult, 0, len(eligible))
	moved, failed := 0, 0
	movedBytes := int64(0)
	firstItemErr := ""
	for _, rec := range eligible {
		item := CleanupItemResult{
			ID:         rec.ID,
			Name:       rec.Name,
			DeviceID:   rec.DeviceID,
			DeviceName: rec.DeviceName,
			Kind:       rec.Kind,
			SizeBytes:  rec.SizeBytes,
		}
		switch {
		case availErr != nil:
			item.Error = automationErrText(availErr)
		case moveErr != nil:
			item.Error = automationErrText(moveErr)
		default:
			if d, ok := byID[rec.ID]; ok {
				item.OK = d.OK
				item.TrashID = d.TrashID
				if !d.OK {
					if d.Error != "" {
						item.Error = d.Error
					} else {
						item.Error = "移入回收站失败"
					}
				}
			} else {
				item.Error = "存储层未返回该记录的处理结果"
			}
		}
		if item.OK {
			moved++
			movedBytes += rec.SizeBytes
		} else {
			failed++
			if firstItemErr == "" {
				firstItemErr = item.Error
			}
		}
		items = append(items, item)
	}

	state := automationStateCompleted
	topErr := ""
	switch {
	case availErr != nil:
		state = automationStateFailed
		topErr = automationErrText(availErr)
	case moveErr != nil:
		state = automationStateFailed
		topErr = automationErrText(moveErr)
	case failed == 0:
		state = automationStateCompleted
	case moved > 0:
		state = automationStatePartial
		topErr = firstItemErr
	default:
		state = automationStateFailed
		topErr = firstItemErr
	}
	if state == automationStateFailed && topErr == "" {
		topErr = "没有备份成功移入回收站"
	}
	if state == automationStatePartial && topErr == "" {
		topErr = "部分备份未能移入回收站"
	}

	summary := automationCleanupSummary(state, moved, failed, movedBytes, topErr)
	if len(items) > automationMaxResultsPerCleanup {
		items = items[:automationMaxResultsPerCleanup]
	}
	errText := ""
	switch state {
	case automationStatePartial:
		errText = fmt.Sprintf("%d 个备份未能移入回收站：%s", failed, topErr)
	case automationStateFailed:
		errText = topErr
	}
	finished := now.Unix()

	res.State = state
	res.Moved = moved
	res.Failed = failed
	res.MovedBytes = movedBytes
	res.Results = items
	res.Summary = summary
	res.Error = topErr
	res.CompletedAt = finished
	res.OK = state == automationStateCompleted

	a.mu.Lock()
	finalState := state
	finalSummary := summary
	if idx := a.taskIndexLocked(taskID); idx >= 0 {
		t := &a.tasks[idx]
		if t.State == automationStateCancelled {
			// The task was cancelled while the run was in flight (cancel is
			// history-only). The moves already performed remain valid and
			// recoverable; keep the cancelled state and fill in the audit data.
			finalState = automationStateCancelled
			finalSummary = "任务已取消；" + summary
			t.State = automationStateCancelled
			t.Summary = finalSummary
			t.Bytes = movedBytes
			t.TotalBytes = planned
			t.Percent = automationPercent(movedBytes, planned)
			if state == automationStateCompleted {
				t.Percent = 100
			}
			t.Results = items
			t.Error = truncateRunes(errText, automationTaskErrorMaxRunes)
			t.UpdatedAt = finished
			if t.CompletedAt == 0 {
				t.CompletedAt = finished
			}
		} else {
			t.State = state
			t.Bytes = movedBytes
			t.TotalBytes = planned
			t.Percent = automationPercent(movedBytes, planned)
			if state == automationStateCompleted {
				t.Percent = 100
			}
			t.Results = items
			t.Summary = summary
			t.Error = truncateRunes(errText, automationTaskErrorMaxRunes)
			t.UpdatedAt = finished
			t.CompletedAt = finished
		}
	}
	res.State = finalState
	res.Summary = finalSummary
	res.OK = finalState == automationStateCompleted

	a.state.LastCleanupAt = finished
	a.state.LastCleanupSummary = truncateRunes(finalSummary, automationTaskSummaryMaxRunes)
	a.state.LastCleanupState = finalState
	if trigger == "auto" {
		a.state.LastAutoRunDate = now.In(time.Local).Format(automationDateLayout)
	}
	settingsErr := a.persistSettingsLocked()
	tasksErr := a.persistTasksLocked()
	a.mu.Unlock()

	a.logf("automation: cleanup finished task=%s trigger=%s state=%s eligible=%d moved=%d failed=%d movedBytes=%d", taskID, trigger, finalState, res.EligibleCount, moved, failed, movedBytes)
	if tasksErr != nil {
		return res, fmt.Errorf("保存任务历史失败：%w", tasksErr)
	}
	if settingsErr != nil {
		return res, fmt.Errorf("保存清理状态失败：%w", settingsErr)
	}
	return res, nil
}

// recordAutoNoop records a successful automatic run that had nothing to do.
func (a *Automation) recordAutoNoop(now time.Time, summary string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.state.LastAutoRunDate = now.In(time.Local).Format(automationDateLayout)
	a.state.LastCleanupAt = now.Unix()
	a.state.LastCleanupState = automationStateCompleted
	a.state.LastCleanupSummary = truncateRunes(summary, automationTaskSummaryMaxRunes)
	if err := a.persistSettingsLocked(); err != nil {
		return fmt.Errorf("保存清理状态失败：%w", err)
	}
	return nil
}

// recordAutoSkipped records an automatic run that could not inspect storage
// (no backup directory selected or root unavailable). No task is created.
func (a *Automation) recordAutoSkipped(now time.Time, summary, stateSummary string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.state.LastAutoRunDate = now.In(time.Local).Format(automationDateLayout)
	a.state.LastCleanupState = automationStateSkipped
	a.state.LastCleanupSummary = truncateRunes(summary, automationTaskSummaryMaxRunes)
	if stateSummary == "" {
		stateSummary = summary
	}
	if err := a.persistSettingsLocked(); err != nil {
		return fmt.Errorf("保存清理状态失败：%w", err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scheduler / lifecycle
// ---------------------------------------------------------------------------

// Start reconciles task history once and then starts the background scheduler
// (task reconciliation + automatic cleanup due check every ~25 seconds). It is
// idempotent. Automatic cleanup never runs at startup unless autoCleanup is
// enabled AND today's scheduled local time has already passed AND no automatic
// run has been recorded for today yet (catch-up); with the default
// autoCleanup=false nothing is ever cleaned automatically.
func (a *Automation) Start() {
	if a == nil {
		return
	}
	a.mu.Lock()
	if a.running {
		a.mu.Unlock()
		return
	}
	a.running = true
	stopCh := make(chan struct{})
	doneCh := make(chan struct{})
	a.stopCh = stopCh
	a.doneCh = doneCh
	interval := a.interval
	a.mu.Unlock()
	if interval <= 0 {
		interval = automationDefaultInterval
	}

	// Reconcile synchronously so task history is populated as soon as Start
	// returns; scanning is bounded by the backup directory size and happens
	// once here and once per scheduler tick.
	if err := a.ReconcileTasks(); err != nil {
		a.warnf("automation: initial task reconcile failed: %v", err)
	}
	go a.schedulerLoop(stopCh, doneCh, interval)
}

func (a *Automation) schedulerLoop(stopCh, doneCh chan struct{}, interval time.Duration) {
	defer close(doneCh)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-stopCh:
			return
		case <-ticker.C:
			a.runSchedulerTick(a.clock())
		}
	}
}

// Stop stops the scheduler and waits for its goroutine to exit. If an
// automatic/manual cleanup is in flight in another goroutine Stop does not wait
// for that caller-owned run; a scheduled tick already in progress is allowed to
// finish before the loop goroutine exits. Stop is safe to call multiple times
// and before/without Start. Close is an alias.
func (a *Automation) Stop() {
	if a == nil {
		return
	}
	a.mu.Lock()
	doneCh := a.doneCh
	if a.running {
		a.running = false
		if a.stopCh != nil {
			close(a.stopCh)
		}
	}
	a.mu.Unlock()
	if doneCh != nil {
		<-doneCh
	}
}

// Close is an alias for Stop.
func (a *Automation) Close() { a.Stop() }

// runSchedulerTick performs one scheduler iteration at the supplied logical
// time: reconcile task history, then run an automatic cleanup if it is due.
// Tests call it directly with an injected clock; the loop calls it every tick.
func (a *Automation) runSchedulerTick(now time.Time) {
	if a == nil || a.storage == nil {
		return
	}
	if err := a.ReconcileTasks(); err != nil {
		a.warnf("automation: scheduler task reconcile failed: %v", err)
	}
	a.mu.Lock()
	due := automationAutoCleanupDue(now, a.state)
	a.mu.Unlock()
	if !due {
		return
	}
	res, err := a.runCleanup(now, "auto", "")
	if err != nil {
		a.warnf("automation: automatic cleanup error: %v", err)
		return
	}
	a.logf("automation: scheduler tick trigger=auto state=%s task=%s moved=%d failed=%d", res.State, res.TaskID, res.Moved, res.Failed)
}

// ---------------------------------------------------------------------------
// Task persistence
// ---------------------------------------------------------------------------

func automationCloneDismissed(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func automationCloneTask(t Task) Task {
	c := t
	if t.Results != nil {
		c.Results = append([]CleanupItemResult(nil), t.Results...)
	}
	return c
}

func automationTaskStateTerminal(state string) bool {
	switch state {
	case automationStateCompleted, automationStatePartial, automationStateFailed, automationStateCancelled:
		return true
	}
	return false
}

// loadTasks reads tasks.json; a missing file simply means no history yet.
// Corrupt files are logged and ignored (the next persist overwrites them).
func (a *Automation) loadTasks() {
	data, err := os.ReadFile(a.tasksPath)
	if err != nil {
		if !os.IsNotExist(err) {
			a.warnf("automation: cannot read %s: %v", automationTasksFileName, err)
		}
		return
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return
	}
	var tasks []Task
	dismissed := map[string]string{}
	if trimmed[0] == '[' {
		// Tolerate a bare task array (hand-written/legacy file).
		if jerr := json.Unmarshal(trimmed, &tasks); jerr != nil {
			a.warnf("automation: ignoring unreadable %s: %v", automationTasksFileName, jerr)
			return
		}
	} else {
		var f automationTasksFile
		if jerr := json.Unmarshal(trimmed, &f); jerr != nil {
			a.warnf("automation: ignoring unreadable %s: %v", automationTasksFileName, jerr)
			return
		}
		tasks = f.Tasks
		for k, v := range f.DismissedRecords {
			if k != "" {
				dismissed[k] = v
			}
		}
	}

	nowU := a.clock().Unix()
	seen := make(map[string]bool, len(tasks))
	out := make([]Task, 0, len(tasks))
	for _, t := range tasks {
		t.ID = strings.TrimSpace(t.ID)
		t.Kind = strings.TrimSpace(t.Kind)
		t.State = strings.TrimSpace(t.State)
		if t.ID == "" || t.Kind == "" || t.State == "" || seen[t.ID] {
			continue
		}
		seen[t.ID] = true
		if t.CreatedAt <= 0 {
			t.CreatedAt = nowU
		}
		if t.UpdatedAt <= 0 {
			t.UpdatedAt = t.CreatedAt
		}
		if automationTaskStateTerminal(t.State) && t.CompletedAt <= 0 {
			t.CompletedAt = t.UpdatedAt
		}
		if !automationTaskStateTerminal(t.State) {
			t.CompletedAt = 0
		}
		t = automationSanitizeTaskText(t)
		t = automationNormalizeProgress(t)
		if t.Results != nil {
			t.Results = append([]CleanupItemResult(nil), t.Results...)
		}
		out = append(out, t)
	}
	a.tasks = out
	a.dismissed = dismissed
	if a.trimTasksLocked() {
		a.logf("automation: trimmed loaded task history to %d entries", len(a.tasks))
	}
}

// persistTasksLocked writes tasks.json atomically. The caller holds mu.
func (a *Automation) persistTasksLocked() error {
	f := automationTasksFile{
		Version:          automationTasksFileVersion,
		Tasks:            a.tasks,
		DismissedRecords: a.dismissed,
	}
	if f.Tasks == nil {
		f.Tasks = []Task{}
	}
	if len(f.DismissedRecords) == 0 {
		f.DismissedRecords = nil
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(a.tasksPath, append(data, '\n'), 0o644)
}

func (a *Automation) taskIndexLocked(id string) int {
	for i := range a.tasks {
		if a.tasks[i].ID == id {
			return i
		}
	}
	return -1
}

func (a *Automation) taskCopyLocked(id string) (Task, bool) {
	if idx := a.taskIndexLocked(id); idx >= 0 {
		return automationCloneTask(a.tasks[idx]), true
	}
	return Task{}, false
}

func automationValidTaskToken(s string, max int) bool {
	if s == "" || len(s) > max {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' {
			continue
		}
		return false
	}
	return true
}

// newTaskIDLocked returns "<prefix>-<16 random hex chars>" that is not yet in
// the history. The caller holds mu.
func (a *Automation) newTaskIDLocked(prefix string) string {
	prefix = strings.Trim(strings.TrimSpace(prefix), "-_. ")
	if !automationValidTaskToken(prefix, automationTaskKindMaxLen) {
		prefix = "task"
	}
	for attempt := 0; attempt < 8; attempt++ {
		id := prefix + "-" + randomHex(8)
		if a.taskIndexLocked(id) < 0 {
			return id
		}
	}
	// Practically unreachable; include the clock for extra uniqueness.
	return prefix + "-" + strconv.FormatInt(a.clock().UnixNano(), 36) + "-" + randomHex(4)
}

// trimTasksLocked enforces the last-500 bound. Oldest terminal tasks are
// removed first; if that is not enough, oldest tasks of any state are removed.
// When a backup task is trimmed its record is dismissed with the "*" wildcard
// so the next reconcile cannot recreate it and cause an endless add/trim cycle
// on large existing libraries. Returns true when anything was removed.
func (a *Automation) trimTasksLocked() bool {
	n := len(a.tasks)
	if n <= automationMaxTasks {
		return false
	}
	idx := make([]int, n)
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(i, j int) bool {
		ti, tj := a.tasks[idx[i]], a.tasks[idx[j]]
		if ti.CreatedAt != tj.CreatedAt {
			return ti.CreatedAt < tj.CreatedAt
		}
		return ti.ID < tj.ID
	})
	remove := make([]bool, n)
	over := n - automationMaxTasks
	for _, i := range idx {
		if over <= 0 {
			break
		}
		if automationTaskStateTerminal(a.tasks[i].State) {
			remove[i] = true
			over--
		}
	}
	for _, i := range idx {
		if over <= 0 {
			break
		}
		if !remove[i] {
			remove[i] = true
			over--
		}
	}
	kept := make([]Task, 0, automationMaxTasks)
	for i, t := range a.tasks {
		if !remove[i] {
			kept = append(kept, t)
			continue
		}
		if t.Kind == "backup" && t.RecordID != "" {
			a.dismissed[t.RecordID] = automationDismissWildcard
		}
	}
	a.tasks = kept
	return true
}

// ---------------------------------------------------------------------------
// Backup task reconciliation
// ---------------------------------------------------------------------------

// ReconcileTasks scans the selected backup directory and reflects records into
// backup tasks. It never removes backup tasks when records disappear and never
// downgrades a completed task; only known records in the scan are updated.
func (a *Automation) ReconcileTasks() error {
	if a == nil || a.storage == nil {
		return nil
	}
	now := a.clock()
	_, _, scan := a.storage.Scan()
	records := scan.Records

	a.mu.Lock()
	defer a.mu.Unlock()
	changed := a.reconcileTasksLocked(records, now)
	if !changed {
		return nil
	}
	if err := a.persistTasksLocked(); err != nil {
		a.warnf("automation: persist reconciled tasks: %v", err)
		return err
	}
	return nil
}

// reconcileTasksLocked merges a scan into the task history. The caller holds mu.
// It returns true when anything (task or dismissal) changed.
func (a *Automation) reconcileTasksLocked(records []Record, now time.Time) bool {
	changed := false
	nowU := now.Unix()

	// Index current backup tasks by record id. A record has at most one
	// non-cancelled task; cancelled tasks are history-only and tracked apart.
	byRecord := make(map[string]int)
	cancelledByRecord := make(map[string]bool)
	for i, t := range a.tasks {
		if t.Kind != "backup" || t.RecordID == "" {
			continue
		}
		// Apple backup tasks are owned by AppleManager and published through
		// AddTask/UpsertTask/UpdateTask. The Xiaomi record reconciler must never
		// rewrite their state, progress or title (RecordID namespaces differ,
		// but keep the ownership rule explicit).
		if t.Source == "apple" {
			continue
		}
		if t.State == automationStateCancelled {
			cancelledByRecord[t.RecordID] = true
			continue
		}
		if _, exists := byRecord[t.RecordID]; !exists {
			byRecord[t.RecordID] = i
		}
	}

	for _, rec := range records {
		if rec.ID == "" {
			continue
		}
		idx, known := byRecord[rec.ID]
		if !known {
			if d, ok := a.dismissed[rec.ID]; ok {
				if d == automationDismissWildcard || d == automationRecordSignature(rec) {
					continue
				}
				// The record changed since its history was deleted (e.g. a
				// cancelled receiving backup completed): surface it again.
				delete(a.dismissed, rec.ID)
				changed = true
			}
			if cancelledByRecord[rec.ID] && !rec.Complete {
				// History-only cancellation: keep the cancelled task while the
				// phone may still be writing. Files are untouched.
				continue
			}
			t := automationNewBackupTask(rec, now)
			t.ID = a.newTaskIDLocked("backup")
			a.tasks = append(a.tasks, t)
			byRecord[rec.ID] = len(a.tasks) - 1
			changed = true
			continue
		}

		// Known record: reconcile state and progress. A stale dismissal for
		// this record is obsolete now.
		if _, ok := a.dismissed[rec.ID]; ok {
			delete(a.dismissed, rec.ID)
			changed = true
		}
		t := &a.tasks[idx]
		targetState := t.State
		switch {
		case rec.Complete:
			targetState = automationStateCompleted
		case t.State == automationStateReceiving:
			targetState = automationStateReceiving
		}
		targetBytes, targetTotal, targetPercent := t.Bytes, t.TotalBytes, t.Percent
		switch targetState {
		case automationStateCompleted:
			targetBytes = rec.SizeBytes
			targetTotal = rec.SizeBytes
			targetPercent = 100
		case automationStateReceiving:
			// While receiving, the final total is unknown: bytes grows with the
			// record on disk, totalBytes stays 0 and percent stays 0 so the UI
			// can show an indeterminate progress. Never compute 100% early.
			targetBytes = rec.SizeBytes
			targetTotal = 0
			targetPercent = 0
		}
		targetCompletedAt := t.CompletedAt
		if targetState == automationStateCompleted && targetCompletedAt == 0 {
			targetCompletedAt = nowU
		}
		targetErr := t.Error
		if targetState == automationStateCompleted {
			targetErr = ""
		}
		targetTitle := t.Title
		if targetTitle == "" {
			targetTitle = automationBackupTitle(rec)
		}
		targetDevice := t.DeviceID
		if targetDevice == "" {
			targetDevice = rec.DeviceID
		}
		targetSource := t.Source
		if targetSource == "" {
			targetSource = "phone"
		}
		if targetState != t.State || targetBytes != t.Bytes || targetTotal != t.TotalBytes ||
			targetPercent != t.Percent || targetCompletedAt != t.CompletedAt ||
			targetErr != t.Error || targetTitle != t.Title || targetDevice != t.DeviceID || targetSource != t.Source {
			t.State = targetState
			t.Bytes = targetBytes
			t.TotalBytes = targetTotal
			t.Percent = targetPercent
			t.CompletedAt = targetCompletedAt
			t.Error = targetErr
			t.Title = targetTitle
			t.DeviceID = targetDevice
			t.Source = targetSource
			t.UpdatedAt = nowU
			changed = true
		}
	}

	if a.trimTasksLocked() {
		changed = true
	}
	return changed
}

func automationNewBackupTask(rec Record, now time.Time) Task {
	nowU := now.Unix()
	createdAt := nowU
	if t := automationRecordTime(rec); !t.IsZero() {
		createdAt = t.Unix()
	}
	t := Task{
		ID:         "", // filled by caller via newTaskIDLocked
		Kind:       "backup",
		State:      automationStateReceiving,
		Source:     "phone",
		Title:      automationBackupTitle(rec),
		DeviceID:   rec.DeviceID,
		RecordID:   rec.ID,
		CreatedAt:  createdAt,
		UpdatedAt:  nowU,
		Bytes:      rec.SizeBytes,
		TotalBytes: 0,
		Percent:    0,
	}
	if rec.Complete {
		t.State = automationStateCompleted
		t.TotalBytes = rec.SizeBytes
		t.Percent = 100
		t.CompletedAt = nowU
	}
	return t
}

// ---------------------------------------------------------------------------
// Task history API (also used by restore/cloud managers to publish tasks)
// ---------------------------------------------------------------------------

// automationSanitizeTaskText trims and length-limits free-text fields.
func automationSanitizeTaskText(t Task) Task {
	t.ID = strings.TrimSpace(t.ID)
	t.Kind = strings.TrimSpace(t.Kind)
	t.State = strings.TrimSpace(t.State)
	t.Source = truncateRunes(strings.TrimSpace(t.Source), 64)
	t.Title = truncateRunes(strings.TrimSpace(t.Title), automationTaskTitleMaxRunes)
	t.DeviceID = strings.TrimSpace(t.DeviceID)
	t.RecordID = strings.TrimSpace(t.RecordID)
	t.PreviousState = strings.TrimSpace(t.PreviousState)
	t.Error = truncateRunes(strings.TrimSpace(t.Error), automationTaskErrorMaxRunes)
	t.Summary = truncateRunes(strings.TrimSpace(t.Summary), automationTaskSummaryMaxRunes)
	return t
}

func automationNormalizeProgress(t Task) Task {
	if t.Bytes < 0 {
		t.Bytes = 0
	}
	if t.TotalBytes < 0 {
		t.TotalBytes = 0
	}
	if t.Percent < 0 {
		t.Percent = 0
	}
	if t.Percent > 100 {
		t.Percent = 100
	}
	if t.State == automationStateCompleted {
		t.Percent = 100
	} else if t.Percent == 0 && t.TotalBytes > 0 && t.Bytes > 0 {
		p := int(t.Bytes * 100 / t.TotalBytes)
		if p < 0 {
			p = 0
		}
		if p > 100 {
			p = 100
		}
		t.Percent = p
	}
	return t
}

// automationPrepareIncomingTask validates and normalizes a task supplied via
// AddTask/UpsertTask/UpdateTask. prev is nil for a new task. The caller holds mu.
func automationPrepareIncomingTask(t Task, now time.Time, prev *Task) (Task, error) {
	nowU := now.Unix()
	t = automationSanitizeTaskText(t)
	if t.Kind == "" {
		return Task{}, fmt.Errorf("%w：kind 不能为空", ErrInvalidTask)
	}
	if !automationValidTaskToken(t.Kind, automationTaskKindMaxLen) {
		return Task{}, fmt.Errorf("%w：kind 只能包含字母、数字、-、_、.，且不超过 %d 个字符", ErrInvalidTask, automationTaskKindMaxLen)
	}
	if t.State == "" {
		return Task{}, fmt.Errorf("%w：state 不能为空", ErrInvalidTask)
	}
	if !automationValidTaskToken(t.State, automationTaskStateMaxLen) {
		return Task{}, fmt.Errorf("%w：state 只能包含字母、数字、-、_、.，且不超过 %d 个字符", ErrInvalidTask, automationTaskStateMaxLen)
	}
	if t.Results != nil {
		t.Results = append([]CleanupItemResult(nil), t.Results...)
	}
	if prev == nil {
		if t.CreatedAt <= 0 {
			t.CreatedAt = nowU
		}
	} else if t.CreatedAt <= 0 {
		t.CreatedAt = prev.CreatedAt
	}
	t.UpdatedAt = nowU
	if automationTaskStateTerminal(t.State) {
		if t.CompletedAt <= 0 {
			if prev != nil && prev.State == t.State && prev.CompletedAt > 0 {
				t.CompletedAt = prev.CompletedAt
			} else {
				t.CompletedAt = nowU
			}
		}
	} else {
		t.CompletedAt = 0
	}
	t = automationNormalizeProgress(t)
	return t, nil
}

// AddTask inserts a task into history. Leave t.ID empty to get a generated safe
// id ("<kind>-<16 hex>"); a non-empty id must be unique (ErrTaskExists
// otherwise). Timestamps default to now, completedAt is set for terminal states
// and percent is derived when possible. It is safe for restore/cloud managers
// to call concurrently with everything else.
func (a *Automation) AddTask(t Task) (Task, error) {
	if a == nil {
		return Task{}, errors.New("automation is not available")
	}
	now := a.clock()
	t = automationSanitizeTaskText(t)
	if t.ID != "" && !automationValidTaskToken(t.ID, automationTaskIDMaxLen) {
		return Task{}, fmt.Errorf("%w：任务 id 只能包含字母、数字、-、_、.，且不超过 %d 个字符", ErrInvalidTask, automationTaskIDMaxLen)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if t.ID == "" {
		t.ID = a.newTaskIDLocked(t.Kind)
	} else if a.taskIndexLocked(t.ID) >= 0 {
		return Task{}, fmt.Errorf("%w：%s", ErrTaskExists, t.ID)
	}
	prepared, err := automationPrepareIncomingTask(t, now, nil)
	if err != nil {
		return Task{}, err
	}
	prevTasks := append([]Task(nil), a.tasks...)
	prevDismissed := automationCloneDismissed(a.dismissed)
	a.tasks = append(a.tasks, prepared)
	a.trimTasksLocked()
	if err := a.persistTasksLocked(); err != nil {
		a.tasks = prevTasks
		a.dismissed = prevDismissed
		return Task{}, fmt.Errorf("保存任务失败：%w", err)
	}
	return automationCloneTask(prepared), nil
}

// UpsertTask inserts a task or replaces the existing task with the same non-empty
// ID. When replacing, CreatedAt is preserved if t.CreatedAt is zero and
// completedAt is retained while the task stays in the same terminal state.
func (a *Automation) UpsertTask(t Task) (Task, error) {
	if a == nil {
		return Task{}, errors.New("automation is not available")
	}
	now := a.clock()
	t = automationSanitizeTaskText(t)
	if t.ID == "" {
		return a.AddTask(t)
	}
	if !automationValidTaskToken(t.ID, automationTaskIDMaxLen) {
		return Task{}, fmt.Errorf("%w：任务 id 只能包含字母、数字、-、_、.，且不超过 %d 个字符", ErrInvalidTask, automationTaskIDMaxLen)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	idx := a.taskIndexLocked(t.ID)
	var prev *Task
	if idx >= 0 {
		p := a.tasks[idx]
		prev = &p
	}
	prepared, err := automationPrepareIncomingTask(t, now, prev)
	if err != nil {
		return Task{}, err
	}
	prevTasks := append([]Task(nil), a.tasks...)
	prevDismissed := automationCloneDismissed(a.dismissed)
	if idx >= 0 {
		a.tasks[idx] = prepared
	} else {
		a.tasks = append(a.tasks, prepared)
	}
	a.trimTasksLocked()
	if err := a.persistTasksLocked(); err != nil {
		a.tasks = prevTasks
		a.dismissed = prevDismissed
		return Task{}, fmt.Errorf("保存任务失败：%w", err)
	}
	return automationCloneTask(prepared), nil
}

// UpdateTask applies fn to the stored task with the given id, refreshes
// UpdatedAt / completion fields / percent, and persists the change. If fn is
// nil the task is only re-normalized. The ID cannot be changed. Returns
// ErrTaskNotFound when the task does not exist.
func (a *Automation) UpdateTask(id string, fn func(*Task)) (Task, error) {
	if a == nil {
		return Task{}, errors.New("automation is not available")
	}
	id = strings.TrimSpace(id)
	now := a.clock()
	a.mu.Lock()
	defer a.mu.Unlock()
	idx := a.taskIndexLocked(id)
	if idx < 0 {
		return Task{}, ErrTaskNotFound
	}
	prev := a.tasks[idx]
	t := automationCloneTask(prev)
	if fn != nil {
		fn(&t)
	}
	t.ID = id
	prepared, err := automationPrepareIncomingTask(t, now, &prev)
	if err != nil {
		return Task{}, err
	}
	prevTasks := append([]Task(nil), a.tasks...)
	prevDismissed := automationCloneDismissed(a.dismissed)
	a.tasks[idx] = prepared
	a.trimTasksLocked()
	if err := a.persistTasksLocked(); err != nil {
		a.tasks = prevTasks
		a.dismissed = prevDismissed
		return Task{}, fmt.Errorf("保存任务失败：%w", err)
	}
	return automationCloneTask(prepared), nil
}

// TaskByID returns a copy of one task without reconciling.
func (a *Automation) TaskByID(id string) (Task, bool) {
	if a == nil {
		return Task{}, false
	}
	id = strings.TrimSpace(id)
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.taskCopyLocked(id)
}

// Tasks reconciles backup records into history and returns all tasks sorted by
// CreatedAt descending (tie: id ascending) together with per-state counts.
func (a *Automation) Tasks() TasksView {
	if a == nil {
		return TasksView{Tasks: []Task{}, Counts: map[string]int{"total": 0, "active": 0, "terminal": 0}, ServerTime: time.Now().Unix()}
	}
	if err := a.ReconcileTasks(); err != nil {
		a.warnf("automation: reconcile tasks: %v", err)
	}
	now := a.clock()
	a.mu.Lock()
	defer a.mu.Unlock()
	tasks := make([]Task, 0, len(a.tasks))
	for i := range a.tasks {
		tasks = append(tasks, automationCloneTask(a.tasks[i]))
	}
	sort.SliceStable(tasks, func(i, j int) bool {
		if tasks[i].CreatedAt != tasks[j].CreatedAt {
			return tasks[i].CreatedAt > tasks[j].CreatedAt
		}
		return tasks[i].ID < tasks[j].ID
	})
	counts := map[string]int{"total": len(tasks), "active": 0, "terminal": 0}
	for _, t := range tasks {
		counts[t.State]++
		if automationTaskStateTerminal(t.State) {
			counts["terminal"]++
		} else {
			counts["active"]++
		}
	}
	return TasksView{Tasks: tasks, Counts: counts, ServerTime: now.Unix()}
}

// DeleteTask removes one terminal task from history only. Files are never
// touched. For a terminal backup task whose record still exists, the record's
// current signature is remembered so the next reconcile does not recreate the
// task while the record is unchanged. Active tasks return ErrTaskNotTerminal.
func (a *Automation) DeleteTask(id string) error {
	if a == nil {
		return ErrTaskNotFound
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return ErrTaskNotFound
	}
	a.mu.Lock()
	idx := a.taskIndexLocked(id)
	if idx < 0 {
		a.mu.Unlock()
		return ErrTaskNotFound
	}
	t := a.tasks[idx]
	if !automationTaskStateTerminal(t.State) {
		a.mu.Unlock()
		return fmt.Errorf("%w：任务仍在进行中（%s），请等待结束或先取消任务", ErrTaskNotTerminal, t.State)
	}
	a.mu.Unlock()

	// Find the record this task represents, if any, before taking mu. This is a
	// read-only scan so a deleted completed backup stays deleted from history.
	dismissRecordID, dismissSig := "", ""
	if t.Kind == "backup" && t.RecordID != "" && a.storage != nil {
		_, _, scan := a.storage.Scan()
		for _, rec := range scan.Records {
			if rec.ID == t.RecordID {
				dismissRecordID = rec.ID
				dismissSig = automationRecordSignature(rec)
				break
			}
		}
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	idx = a.taskIndexLocked(id)
	if idx < 0 {
		return ErrTaskNotFound
	}
	t = a.tasks[idx]
	if !automationTaskStateTerminal(t.State) {
		return fmt.Errorf("%w：任务仍在进行中（%s），请等待结束或先取消任务", ErrTaskNotTerminal, t.State)
	}
	prevTasks := append([]Task(nil), a.tasks...)
	prevDismissed := automationCloneDismissed(a.dismissed)
	a.tasks = append(a.tasks[:idx], a.tasks[idx+1:]...)
	if dismissRecordID != "" {
		a.dismissed[dismissRecordID] = dismissSig
	}
	if err := a.persistTasksLocked(); err != nil {
		a.tasks = prevTasks
		a.dismissed = prevDismissed
		return fmt.Errorf("保存任务历史失败：%w", err)
	}
	a.logf("automation: deleted task history id=%s kind=%s (files untouched)", id, t.Kind)
	return nil
}

// TaskAction applies a user action to a task:
//   - "cancel": active tasks only; marks the task cancelled (history only). For
//     a receiving backup no files are deleted and the phone may keep writing;
//     the cancelled task stays cancelled while the record is incomplete and a
//     new completed task appears if/when it completes. For a running cleanup
//     the in-flight moves finish safely and remain recoverable from trash.
//   - "retry": cleanup tasks in failed/partial/cancelled state only; runs a new
//     cleanup pass reusing the same task id and returns the final task.
//   - anything else (including "pause"/"resume"): ErrTaskUnsupported.
func (a *Automation) TaskAction(id, action string) (Task, error) {
	if a == nil {
		return Task{}, errors.New("automation is not available")
	}
	id = strings.TrimSpace(id)
	action = strings.ToLower(strings.TrimSpace(action))
	if id == "" {
		return Task{}, ErrTaskNotFound
	}
	switch action {
	case "retry":
		return a.retryTask(id)
	case "cancel":
		return a.cancelTask(id)
	case "pause", "resume":
		return Task{}, fmt.Errorf("%w：该任务不支持 %s；手机备份通过 SMB 接收，NAS 端无法安全暂停或继续，请在手机端操作", ErrTaskUnsupported, action)
	default:
		if action == "" {
			action = "(empty)"
		}
		return Task{}, fmt.Errorf("%w：不支持的任务操作 %q（仅支持 retry、cancel）", ErrTaskUnsupported, action)
	}
}

func (a *Automation) cancelTask(id string) (Task, error) {
	now := a.clock()
	nowU := now.Unix()
	a.mu.Lock()
	defer a.mu.Unlock()
	idx := a.taskIndexLocked(id)
	if idx < 0 {
		return Task{}, ErrTaskNotFound
	}
	t := &a.tasks[idx]
	if automationTaskStateTerminal(t.State) {
		return Task{}, fmt.Errorf("%w：任务已结束（%s），无法取消", ErrTaskState, t.State)
	}
	prev := *t
	prev.Results = append([]CleanupItemResult(nil), t.Results...)
	oldState := t.State
	t.State = automationStateCancelled
	t.PreviousState = oldState
	t.UpdatedAt = nowU
	if t.CompletedAt == 0 {
		t.CompletedAt = nowU
	}
	t.Error = ""
	switch t.Kind {
	case "backup":
		t.Summary = "任务已取消；已接收的备份文件保留，手机可能仍在继续写入"
	case "cleanup":
		t.Summary = "任务已取消；已移入回收站的备份仍可在回收站还原"
	default:
		t.Summary = "任务已取消"
	}
	if err := a.persistTasksLocked(); err != nil {
		a.tasks[idx] = prev
		return Task{}, fmt.Errorf("保存任务失败：%w", err)
	}
	a.logf("automation: task cancelled id=%s kind=%s previousState=%s (files untouched)", id, t.Kind, oldState)
	return automationCloneTask(*t), nil
}

func (a *Automation) retryTask(id string) (Task, error) {
	now := a.clock()
	a.mu.Lock()
	idx := a.taskIndexLocked(id)
	if idx < 0 {
		a.mu.Unlock()
		return Task{}, ErrTaskNotFound
	}
	t := a.tasks[idx]
	a.mu.Unlock()
	if t.Kind != "cleanup" {
		return Task{}, fmt.Errorf("%w：只有清理任务可以重试；%s 任务请由手机端或对应设备重新发起", ErrTaskUnsupported, t.Kind)
	}
	if !(t.State == automationStateFailed || t.State == automationStatePartial || t.State == automationStateCancelled) {
		return Task{}, fmt.Errorf("%w：仅失败、部分完成或已取消的清理任务可以重试（当前状态 %s）", ErrTaskState, t.State)
	}
	res, err := a.runCleanup(now, "retry", id)
	if err != nil {
		if errors.Is(err, ErrTaskNotFound) || errors.Is(err, ErrTaskState) {
			return Task{}, err
		}
		if task, ok := a.TaskByID(id); ok {
			return task, err
		}
		return Task{}, err
	}
	_ = res
	if task, ok := a.TaskByID(id); ok {
		return task, nil
	}
	return Task{}, ErrTaskNotFound
}

// ---------------------------------------------------------------------------
// HTTP handlers
// ---------------------------------------------------------------------------

// routeAutomation handles the automation/settings/tasks API below /api/v1/.
// It returns true when sub was recognised (including when an error response was
// written) and false when the subpath is not ours, so the caller can fall
// through to its own 404 handling. The root router is expected to call it from
// routeAPI before its default branch. The App field a.automation is set by the
// root wiring; a nil service yields a 503 JSON error rather than a panic.
func (a *App) routeAutomation(w http.ResponseWriter, r *http.Request, sub string) bool {
	sub = strings.Trim(sub, "/")
	parts := strings.Split(sub, "/")
	kind := ""
	switch {
	case sub == "settings":
		kind = "settings"
	case sub == "automation":
		kind = "automation"
	case sub == "cleanup/preview":
		kind = "cleanup-preview"
	case sub == "cleanup":
		kind = "cleanup"
	case sub == "tasks":
		kind = "tasks"
	case len(parts) == 2 && parts[0] == "tasks" && parts[1] != "":
		kind = "task"
	case len(parts) == 3 && parts[0] == "tasks" && parts[1] != "" && parts[2] != "":
		kind = "task-action"
	default:
		return false
	}
	if a == nil {
		http.Error(w, `{"error":{"code":"automation_unavailable","message":"自动保留与任务服务尚未初始化"},"code":"automation_unavailable","message":"自动保留与任务服务尚未初始化"}`, http.StatusServiceUnavailable)
		return true
	}
	if a.automation == nil {
		a.writeError(w, http.StatusServiceUnavailable, "automation_unavailable", "自动保留与任务服务尚未初始化")
		return true
	}
	auto := a.automation

	switch kind {
	case "settings":
		switch r.Method {
		case http.MethodGet:
			a.writeJSON(w, http.StatusOK, auto.Settings())
		case http.MethodPut:
			if !a.checkWrite(w, r) {
				return true
			}
			var patch SettingsPatch
			if st, code, msg := decodeJSON(r, &patch); st != 0 {
				a.writeError(w, st, code, msg)
				return true
			}
			view, err := auto.UpdateSettings(patch)
			if err != nil {
				if errors.Is(err, ErrInvalidSettings) {
					a.writeError(w, http.StatusBadRequest, "invalid_settings", err.Error())
				} else {
					a.writeError(w, http.StatusInternalServerError, "settings_save_failed", "保存设置失败："+err.Error())
				}
				return true
			}
			a.writeJSON(w, http.StatusOK, view)
		default:
			a.allow(w, r, http.MethodGet, http.MethodPut)
		}
		return true

	case "automation":
		if !a.allow(w, r, http.MethodGet) {
			return true
		}
		a.writeJSON(w, http.StatusOK, auto.Settings())
		return true

	case "cleanup-preview":
		if !a.allow(w, r, http.MethodGet) {
			return true
		}
		a.writeJSON(w, http.StatusOK, auto.Preview())
		return true

	case "cleanup":
		if !a.allow(w, r, http.MethodPost) || !a.checkWrite(w, r) {
			return true
		}
		var req struct{}
		if st, code, msg := decodeJSON(r, &req); st != 0 {
			a.writeError(w, st, code, msg)
			return true
		}
		res, err := auto.RunCleanup()
		if err != nil {
			a.writeError(w, http.StatusInternalServerError, "cleanup_failed", "清理任务执行失败："+err.Error())
			return true
		}
		a.writeJSON(w, http.StatusOK, res)
		return true

	case "tasks":
		if !a.allow(w, r, http.MethodGet) {
			return true
		}
		a.writeJSON(w, http.StatusOK, auto.Tasks())
		return true

	case "task":
		id := parts[1]
		if r.Method != http.MethodDelete {
			a.allow(w, r, http.MethodDelete)
			return true
		}
		if !a.checkWrite(w, r) {
			return true
		}
		if err := auto.DeleteTask(id); err != nil {
			a.writeTaskError(w, err)
			return true
		}
		a.writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"id":      id,
			"deleted": id,
			"message": "已删除任务记录；备份文件保留",
		})
		return true

	case "task-action":
		id, action := parts[1], strings.ToLower(strings.TrimSpace(parts[2]))
		if !a.allow(w, r, http.MethodPost) || !a.checkWrite(w, r) {
			return true
		}
		var req struct{}
		if st, code, msg := decodeJSON(r, &req); st != 0 {
			a.writeError(w, st, code, msg)
			return true
		}
		task, err := auto.TaskAction(id, action)
		if err != nil {
			a.writeTaskError(w, err)
			return true
		}
		out := map[string]any{"ok": true, "action": action, "task": task}
		if action == "retry" {
			// Include the cleanup run result for clients that want the details;
			// the task object already carries state/bytes/results/summary.
			if task.Kind == "cleanup" {
				out["result"] = cleanupResultFromTask(task, "retry")
			}
		}
		a.writeJSON(w, http.StatusOK, out)
		return true
	}
	return false
}

// cleanupResultFromTask reconstructs the public CleanupResult shape from a
// finished cleanup task (used by the retry action response).
func cleanupResultFromTask(t Task, trigger string) CleanupResult {
	res := CleanupResult{
		OK:            t.State == automationStateCompleted,
		TaskID:        t.ID,
		State:         t.State,
		Trigger:       trigger,
		EligibleCount: len(t.Results),
		Moved:         0,
		Failed:        0,
		PlannedBytes:  t.TotalBytes,
		MovedBytes:    t.Bytes,
		Results:       append([]CleanupItemResult{}, t.Results...),
		Summary:       t.Summary,
		Error:         t.Error,
		StartedAt:     t.UpdatedAt,
		CompletedAt:   t.CompletedAt,
		Warnings:      []string{},
	}
	if res.CompletedAt == 0 {
		res.CompletedAt = t.UpdatedAt
	}
	for _, item := range t.Results {
		if item.OK {
			res.Moved++
		} else {
			res.Failed++
		}
	}
	if t.State == automationStateCancelled {
		res.OK = false
	}
	return res
}

func (a *App) writeTaskError(w http.ResponseWriter, err error) {
	msg := err.Error()
	switch {
	case errors.Is(err, ErrTaskNotFound):
		a.writeError(w, http.StatusNotFound, "task_not_found", "任务不存在或已被删除")
	case errors.Is(err, ErrTaskNotTerminal):
		a.writeError(w, http.StatusConflict, "task_not_terminal", msg)
	case errors.Is(err, ErrTaskState):
		a.writeError(w, http.StatusConflict, "task_invalid_state", msg)
	case errors.Is(err, ErrTaskUnsupported):
		a.writeError(w, http.StatusConflict, "task_unsupported", msg)
	case errors.Is(err, ErrTaskExists):
		a.writeError(w, http.StatusConflict, "task_exists", msg)
	case errors.Is(err, ErrInvalidTask):
		a.writeError(w, http.StatusBadRequest, "invalid_task", msg)
	default:
		a.writeError(w, http.StatusInternalServerError, "task_error", "任务操作失败："+msg)
	}
}
