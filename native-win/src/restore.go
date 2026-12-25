package main

// Cross-device restore sharing for the native Windows build.
//
// The closed-source Linux application exports a read-only go-fuse view for a
// sharing phone: while a share is active, the protocol advertises a DFS root
// below <root>/.guicang-restore/<source>/<job> and the SMB layer is pointed at
// the synthetic FUSE tree. Windows has neither FUSE nor a per-share SMB root
// switch. This manager materialises an equivalent *real* NTFS view of the
// source phone's verified backups with private copies, so the existing SMB
// helper and protocol can serve it unchanged:
//
//	<root>/.guicang-restore/<source>/<job>/.AllBackup/<record>/...
//	<root>/.guicang-restore/<source>/<job>/.AppBackup/<record>/...
//
// The view root is the SMB-visible directory below the advertised DFS root
// (/XiaomiStorage/Backup/.guicang-restore/<source>/<job>). The source backup
// files are never linked or exposed; the phone can only read or mutate the
// private staged copies. active.json is written only after staging completes
// and is the only signal the protocol uses to switch path_info/_storage_path.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	restoreRootDirName     = ".guicang-restore"
	restoreActiveName      = "active.json"
	restoreStateFileName   = "restore-shares.json"
	restoreTaskKind        = "restore-share"
	restoreStateStaging    = "staging"
	restoreStateWaiting    = "waiting_phone"
	restoreStateCompleted  = "completed"
	restoreStateCancelled  = "cancelled"
	restoreStateFailed     = "failed"
	restoreHistoryLimit    = 100
	restoreStageBufferSize = 256 * 1024
	restoreStopWait        = 15 * time.Second
)

// RestoreActive is the public projection of the currently active share. It
// deliberately contains no filesystem paths or credentials.
type RestoreActive struct {
	TaskID           string `json:"taskId"`
	SourceDeviceID   string `json:"sourceDeviceId"`
	SourceDeviceName string `json:"sourceDeviceName,omitempty"`
	State            string `json:"state"`
	Ready            bool   `json:"ready"`
	CreatedAt        int64  `json:"createdAt"`
	UpdatedAt        int64  `json:"updatedAt,omitempty"`
	StagedRecords    int    `json:"stagedRecords"`
	TotalRecords     int    `json:"totalRecords"`
	StagedBytes      int64  `json:"stagedBytes"`
	TotalBytes       int64  `json:"totalBytes"`
	Percent          int    `json:"percent,omitempty"`
}

// RestoreSource describes one device that has backup records on this NAS.
type RestoreSource struct {
	DeviceID        string `json:"deviceId"`
	DeviceName      string `json:"deviceName,omitempty"`
	EligibleRecords int    `json:"eligibleRecords"`
	EligibleBytes   int64  `json:"eligibleBytes"`
	RecordCount     int    `json:"recordCount"`
	TotalRecords    int    `json:"totalRecords"`
	Eligible        bool   `json:"eligible"`
	Active          bool   `json:"active"`
}

// RestoreTask mirrors the original restore-share task shape used by the UI.
type RestoreTask struct {
	ID               string `json:"id"`
	Kind             string `json:"kind"`
	State            string `json:"state"`
	Source           string `json:"source,omitempty"`
	Title            string `json:"title,omitempty"`
	DeviceID         string `json:"deviceId,omitempty"`
	SourceDeviceID   string `json:"sourceDeviceId,omitempty"`
	SourceDeviceName string `json:"sourceDeviceName,omitempty"`
	CreatedAt        int64  `json:"createdAt"`
	UpdatedAt        int64  `json:"updatedAt,omitempty"`
	CompletedAt      int64  `json:"completedAt,omitempty"`
	Bytes            int64  `json:"bytes"`
	TotalBytes       int64  `json:"totalBytes"`
	Percent          int    `json:"percent,omitempty"`
	Error            string `json:"error,omitempty"`
}

// RestoreView is the payload of GET /api/v1/restore-shares.
type RestoreView struct {
	OK      bool            `json:"ok,omitempty"`
	Active  *RestoreActive  `json:"active"`
	Sources []RestoreSource `json:"sources"`
	History []RestoreTask   `json:"history"`
	Task    *RestoreTask    `json:"task,omitempty"`
}

type restoreShareError struct {
	Status  int
	Code    string
	Message string
}

func (e *restoreShareError) Error() string { return e.Message }

type restorePointer struct {
	TaskID         string `json:"taskId"`
	SourceDeviceID string `json:"sourceDeviceId"`
}

type restoreStateFile struct {
	History []RestoreTask `json:"history"`
}

type restoreJob struct {
	TaskID           string
	SourceDeviceID   string
	SourceDeviceName string
	State            string
	CreatedAt        int64
	UpdatedAt        int64
	StagedRecords    int
	TotalRecords     int
	StagedBytes      int64
	TotalBytes       int64
	Error            string

	root        string
	viewRoot    string
	pointerPath string
	cancel      context.CancelFunc
	done        chan struct{}
	cancelled   bool

	lastSync time.Time
}

// RestoreManager owns restore-share state, staging and its persisted history.
type RestoreManager struct {
	mu      sync.Mutex
	opsMu   sync.Mutex // serialises Start/Stop recovery-relevant mutations
	storage *Storage
	cfg     Config
	log     *AppLog

	automation *Automation

	active       *restoreJob
	history      []RestoreTask
	recoveredFor string
}

// NewRestoreManager constructs the manager and loads persisted history. Any
// pending active share pointer is recovered lazily once storage is selected.
func NewRestoreManager(storage *Storage, cfg Config, log *AppLog) *RestoreManager {
	m := &RestoreManager{storage: storage, cfg: cfg, log: log}
	m.loadHistory()
	m.maybeRecover()
	return m
}

// AttachAutomation lets restore-share tasks appear in GET /api/v1/tasks. It is
// optional so the manager also works in isolated tests and odd startup paths.
func (m *RestoreManager) AttachAutomation(a *Automation) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.automation = a
	m.mu.Unlock()
	if a != nil {
		m.mu.Lock()
		ids := make([]string, 0, len(m.history))
		for _, t := range m.history {
			ids = append(ids, t.ID)
		}
		m.mu.Unlock()
		for _, id := range ids {
			m.syncAutomation(id)
		}
	}
}

func (m *RestoreManager) logf(format string, args ...any) {
	if m != nil && m.log != nil {
		m.log.Infof(format, args...)
	}
}

func (m *RestoreManager) warnf(format string, args ...any) {
	if m != nil && m.log != nil {
		m.log.Warnf(format, args...)
	}
}

func nowUnix() int64 { return time.Now().Unix() }

func (m *RestoreManager) statePath() string {
	if m == nil || m.cfg.DataDir == "" {
		return ""
	}
	return filepath.Join(m.cfg.DataDir, restoreStateFileName)
}

func (m *RestoreManager) loadHistory() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.history = nil
	p := m.statePath()
	if p == "" {
		return
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return
	}
	var st restoreStateFile
	if err := json.Unmarshal(data, &st); err != nil {
		m.warnf("restore: ignoring unreadable %s: %v", restoreStateFileName, err)
		return
	}
	for _, t := range st.History {
		if t.ID == "" || t.Kind != restoreTaskKind {
			continue
		}
		m.history = append(m.history, t)
	}
	m.history = normaliseHistory(m.history)
}

func normaliseHistory(in []RestoreTask) []RestoreTask {
	seen := map[string]bool{}
	out := make([]RestoreTask, 0, len(in))
	for _, t := range in {
		if seen[t.ID] {
			continue
		}
		seen[t.ID] = true
		if t.Kind == "" {
			t.Kind = restoreTaskKind
		}
		if t.Source == "" {
			t.Source = "nas"
		}
		if t.DeviceID == "" {
			t.DeviceID = t.SourceDeviceID
		}
		if t.SourceDeviceID == "" {
			t.SourceDeviceID = t.DeviceID
		}
		out = append(out, t)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].CreatedAt == out[j].CreatedAt {
			return out[i].ID > out[j].ID
		}
		return out[i].CreatedAt > out[j].CreatedAt
	})
	if len(out) > restoreHistoryLimit {
		out = out[:restoreHistoryLimit]
	}
	if out == nil {
		out = []RestoreTask{}
	}
	return out
}

func (m *RestoreManager) persistHistoryLocked() {
	p := m.statePath()
	if p == "" {
		return
	}
	data, err := json.MarshalIndent(restoreStateFile{History: m.history}, "", "  ")
	if err != nil {
		return
	}
	if err := writeFileAtomic(p, append(data, '\n'), 0o600); err != nil {
		m.warnf("restore: persist history: %v", err)
	}
}

func (m *RestoreManager) historyEntryLocked(id string) (int, *RestoreTask) {
	for i := range m.history {
		if m.history[i].ID == id {
			return i, &m.history[i]
		}
	}
	return -1, nil
}

func (m *RestoreManager) putHistoryLocked(t RestoreTask) {
	if t.Kind == "" {
		t.Kind = restoreTaskKind
	}
	if t.Source == "" {
		t.Source = "nas"
	}
	if i, old := m.historyEntryLocked(t.ID); old != nil {
		m.history[i] = t
	} else {
		m.history = append([]RestoreTask{t}, m.history...)
	}
	m.history = normaliseHistory(m.history)
	m.persistHistoryLocked()
}

func (m *RestoreManager) taskFromJobLocked(job *restoreJob, state string) RestoreTask {
	now := nowUnix()
	t := RestoreTask{
		ID:               job.TaskID,
		Kind:             restoreTaskKind,
		State:            state,
		Source:           "nas",
		Title:            restoreTaskTitle(job.SourceDeviceName),
		DeviceID:         job.SourceDeviceID,
		SourceDeviceID:   job.SourceDeviceID,
		SourceDeviceName: job.SourceDeviceName,
		CreatedAt:        job.CreatedAt,
		UpdatedAt:        now,
		Bytes:            job.StagedBytes,
		TotalBytes:       job.TotalBytes,
		Percent:          restorePercent(job.StagedBytes, job.TotalBytes),
		Error:            job.Error,
	}
	if state == restoreStateWaiting {
		t.Bytes = job.TotalBytes
		t.Percent = 100
	}
	if state == restoreStateCompleted || state == restoreStateCancelled || state == restoreStateFailed {
		t.CompletedAt = now
	}
	return t
}

func restoreTaskTitle(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return "手机的备份"
	}
	return name + " 的备份"
}

func restorePercent(done, total int64) int {
	if total <= 0 {
		return 0
	}
	if done >= total {
		return 100
	}
	p := int(done * 100 / total)
	if p < 0 {
		return 0
	}
	if p > 99 {
		p = 99
	}
	return p
}

// --- pointer helpers -------------------------------------------------------

func writeRestorePointer(path, taskID, source string) error {
	if !isLowerHex12(source) || len(taskID) != 24 || !isLowerHex(taskID) {
		return errors.New("invalid restore share identity")
	}
	data, err := json.Marshal(restorePointer{TaskID: taskID, SourceDeviceID: source})
	if err != nil {
		return err
	}
	return writeFileAtomic(path, append(data, '\n'), 0o600)
}

func isLowerHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// readRestorePointer reads active.json without following symlinks/reparse
// points. The original accepts at most 1 KiB and only the two hex identifiers.
func readRestorePointer(path string) (restorePointer, error) {
	var zero restorePointer
	info, err := os.Lstat(path)
	if err != nil {
		return zero, err
	}
	if isLinkOrReparse(info) || !info.Mode().IsRegular() || info.Size() > 1024 {
		return zero, errors.New("invalid restore pointer file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return zero, err
	}
	var p restorePointer
	if err := json.Unmarshal(data, &p); err != nil {
		return zero, errors.New("invalid restore pointer JSON")
	}
	if len(p.TaskID) != 24 || !isLowerHex(p.TaskID) || !isLowerHex12(p.SourceDeviceID) {
		return zero, errors.New("invalid restore pointer identifiers")
	}
	return p, nil
}

// removeRestorePointer removes active.json only when it still names this job.
func removeRestorePointer(path, taskID, source string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if isLinkOrReparse(info) || !info.Mode().IsRegular() {
		return errors.New("restore pointer is not a regular file")
	}
	p, err := readRestorePointer(path)
	if err != nil {
		return err
	}
	if p.TaskID != taskID || p.SourceDeviceID != source {
		return fmt.Errorf("restore pointer belongs to another share")
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func ensurePlainDir(path string) error {
	info, err := os.Lstat(path)
	if err == nil {
		if isLinkOrReparse(info) || !info.IsDir() {
			return fmt.Errorf("path is not a plain directory: %s", filepath.Base(path))
		}
		return nil
	}
	if !os.IsNotExist(err) {
		return err
	}
	return os.MkdirAll(path, 0o700)
}

// --- recovery --------------------------------------------------------------

func (m *RestoreManager) maybeRecover() {
	if m == nil || m.storage == nil {
		return
	}
	root, err := m.storage.SelectedRoot()
	if err != nil || root == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.recoveredFor == root {
		return
	}
	m.recoverLocked(root)
	m.recoveredFor = root
}

// recoverLocked adopts a valid active.json + staged view from a previous
// process and removes orphaned staging directories left by interrupted runs.
func (m *RestoreManager) recoverLocked(root string) {
	if m.active != nil {
		return
	}
	base := filepath.Join(root, restoreRootDirName)
	info, err := os.Lstat(base)
	if err != nil {
		return
	}
	if isLinkOrReparse(info) || !info.IsDir() {
		m.warnf("restore: %s is not a plain directory; ignoring restore state", restoreRootDirName)
		return
	}
	pointerPath := filepath.Join(base, restoreActiveName)
	var keepSource, keepJob string
	if p, perr := readRestorePointer(pointerPath); perr == nil {
		viewRoot := filepath.Join(base, p.SourceDeviceID, p.TaskID)
		vinfo, verr := os.Lstat(viewRoot)
		if verr == nil && vinfo.IsDir() && !isLinkOrReparse(vinfo) {
			job := &restoreJob{
				TaskID:         p.TaskID,
				SourceDeviceID: p.SourceDeviceID,
				State:          restoreStateWaiting,
				CreatedAt:      nowUnix(),
				UpdatedAt:      nowUnix(),
				root:           root,
				viewRoot:       viewRoot,
				pointerPath:    pointerPath,
				done:           make(chan struct{}),
			}
			// Fill metadata from matching history first, then from the view.
			if _, old := m.historyEntryLocked(p.TaskID); old != nil {
				job.SourceDeviceName = old.SourceDeviceName
				job.CreatedAt = old.CreatedAt
				job.TotalBytes = old.TotalBytes
			}
			if job.SourceDeviceName == "" {
				scan := ScanBackup(root)
				for _, d := range scan.Devices {
					if d.ID == p.SourceDeviceID {
						job.SourceDeviceName = d.Name
						break
					}
				}
			}
			records, bytes := measureRestoreView(viewRoot)
			job.TotalRecords, job.StagedRecords = records, records
			job.TotalBytes, job.StagedBytes = bytes, bytes
			if bytes == 0 && job.TotalBytes > 0 {
				job.StagedBytes = job.TotalBytes
			}
			close(job.done)
			m.active = job
			keepSource, keepJob = p.SourceDeviceID, p.TaskID
			t := m.taskFromJobLocked(job, restoreStateWaiting)
			t.CompletedAt = 0
			if _, old := m.historyEntryLocked(p.TaskID); old != nil {
				t.CreatedAt = old.CreatedAt
				if old.State == restoreStateWaiting || old.State == restoreStateStaging {
					m.putHistoryLocked(t)
				}
			} else {
				m.putHistoryLocked(t)
			}
			m.logf("restore: recovered active share task=%s source=%s", p.TaskID, p.SourceDeviceID)
		} else {
			m.warnf("restore: active pointer has no staged view; removing stale pointer")
			_ = os.Remove(pointerPath)
		}
	} else if !os.IsNotExist(perr) {
		m.warnf("restore: invalid active pointer (%v); removing it", perr)
		_ = os.Remove(pointerPath)
	}

	// Remove stale staging directories. Only 12-hex source dirs containing
	// 24-hex job dirs are considered; anything else is left alone.
	children, err := os.ReadDir(base)
	if err != nil {
		return
	}
	for _, child := range children {
		if !child.IsDir() || !isLowerHex12(child.Name()) {
			continue
		}
		srcDir := filepath.Join(base, child.Name())
		sinfo, serr := os.Lstat(srcDir)
		if serr != nil || isLinkOrReparse(sinfo) || !sinfo.IsDir() {
			continue
		}
		jobs, jerr := os.ReadDir(srcDir)
		if jerr != nil {
			continue
		}
		remaining := 0
		for _, j := range jobs {
			if !j.IsDir() || len(j.Name()) != 24 || !isLowerHex(j.Name()) {
				remaining++
				continue
			}
			if child.Name() == keepSource && j.Name() == keepJob {
				remaining++
				continue
			}
			orphan := filepath.Join(srcDir, j.Name())
			if err := safeRemoveAll(orphan); err != nil {
				m.warnf("restore: remove stale staging directory failed: %v", err)
				remaining++
			}
		}
		if remaining == 0 {
			_ = os.Remove(srcDir)
		}
	}
}

// measureRestoreView counts staged records and bytes in a recovered view.
func measureRestoreView(viewRoot string) (records int, bytes int64) {
	for _, kind := range []string{".AllBackup", ".AppBackup"} {
		entries, err := os.ReadDir(filepath.Join(viewRoot, kind))
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			records++
			_ = filepath.WalkDir(filepath.Join(viewRoot, kind, e.Name()), func(p string, d fs.DirEntry, err error) error {
				if err != nil || d == nil || d.IsDir() {
					return nil
				}
				if info, ierr := d.Info(); ierr == nil && info.Mode().IsRegular() {
					bytes += info.Size()
				}
				return nil
			})
		}
	}
	return
}

// --- eligibility / views ---------------------------------------------------

func restoreEligible(r Record) bool {
	if !isLowerHex12(r.DeviceID) {
		return false
	}
	// The UI's original rule is completed + integrity passed + not staged.
	// Native records have no integrity state; a complete record with its
	// descriptor (and end marker) is the closest equivalent.
	return r.Complete && r.HasDescriptor && r.Status == "complete"
}

func eligibleRecordsFor(res ScanResult, source string) (eligible []Record, total int) {
	for _, r := range res.Records {
		if r.DeviceID != source {
			continue
		}
		total++
		if restoreEligible(r) {
			eligible = append(eligible, r)
		}
	}
	return
}

func buildRestoreSources(res ScanResult, activeSource string) []RestoreSource {
	out := make([]RestoreSource, 0, len(res.Devices))
	seen := map[string]bool{}
	add := func(id, name string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		recs, total := eligibleRecordsFor(res, id)
		var bytes int64
		for _, r := range recs {
			bytes += r.SizeBytes
		}
		out = append(out, RestoreSource{
			DeviceID:        id,
			DeviceName:      name,
			EligibleRecords: len(recs),
			EligibleBytes:   bytes,
			RecordCount:     total,
			TotalRecords:    total,
			Eligible:        len(recs) > 0,
			Active:          activeSource != "" && activeSource == id,
		})
	}
	for _, d := range res.Devices {
		add(d.ID, d.Name)
	}
	for _, r := range res.Records {
		add(r.DeviceID, r.DeviceName)
	}
	return out
}

func (m *RestoreManager) activeViewLocked() *RestoreActive {
	j := m.active
	if j == nil {
		return nil
	}
	if j.State != restoreStateStaging && j.State != restoreStateWaiting {
		return nil
	}
	a := &RestoreActive{
		TaskID:           j.TaskID,
		SourceDeviceID:   j.SourceDeviceID,
		SourceDeviceName: j.SourceDeviceName,
		State:            j.State,
		Ready:            j.State == restoreStateWaiting,
		CreatedAt:        j.CreatedAt,
		UpdatedAt:        j.UpdatedAt,
		StagedRecords:    j.StagedRecords,
		TotalRecords:     j.TotalRecords,
		StagedBytes:      j.StagedBytes,
		TotalBytes:       j.TotalBytes,
		Percent:          restorePercent(j.StagedBytes, j.TotalBytes),
	}
	if j.State == restoreStateWaiting {
		a.StagedRecords = j.TotalRecords
		a.StagedBytes = j.TotalBytes
		a.Percent = 100
	}
	return a
}

// View builds the pollable snapshot for GET /api/v1/restore-shares.
func (m *RestoreManager) View() RestoreView {
	v := RestoreView{Active: nil, Sources: []RestoreSource{}, History: []RestoreTask{}}
	if m == nil {
		return v
	}
	m.maybeRecover()
	root, _ := m.storage.SelectedRoot()
	m.mu.Lock()
	v.Active = m.activeViewLocked()
	v.History = make([]RestoreTask, len(m.history))
	copy(v.History, m.history)
	activeSource := ""
	if m.active != nil {
		activeSource = m.active.SourceDeviceID
	}
	m.mu.Unlock()
	if root != "" {
		res := ScanBackup(root)
		v.Sources = buildRestoreSources(res, activeSource)
	}
	return v
}

// Active returns the active share, if any, for other backend components.
func (m *RestoreManager) Active() *RestoreActive {
	if m == nil {
		return nil
	}
	m.maybeRecover()
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.activeViewLocked()
}

// TasksInfo returns restore-share history newest first.
func (m *RestoreManager) TasksInfo() []RestoreTask {
	if m == nil {
		return []RestoreTask{}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]RestoreTask, len(m.history))
	copy(out, m.history)
	return out
}

// --- start -----------------------------------------------------------------

func (m *RestoreManager) fail(code, message string, status int) (*RestoreView, *restoreShareError) {
	return nil, &restoreShareError{Status: status, Code: code, Message: message}
}

// Start validates the source and begins staging a private view. It returns
// immediately: the task is "staging" until the goroutine publishes active.json.
func (m *RestoreManager) Start(source string) (*RestoreView, *restoreShareError) {
	if m == nil || m.storage == nil {
		return m.fail("restore_unavailable", "跨设备还原服务尚未就绪", 503)
	}
	source = strings.TrimSpace(source)
	if !isLowerHex12(source) {
		return m.fail("invalid_request", "设备 ID 格式不正确", 400)
	}
	m.opsMu.Lock()
	defer m.opsMu.Unlock()
	m.maybeRecover()
	root, err := m.storage.SelectedRoot()
	if err != nil || root == "" {
		return m.fail("storage_not_ready", "尚未选择可用的备份目录，请先在“存储”中选择或新建备份目录", 409)
	}
	m.mu.Lock()
	if m.active != nil {
		cur := m.active.SourceDeviceID
		m.mu.Unlock()
		msg := "请先结束另一台手机的跨设备还原共享"
		if cur == source {
			msg = "这台手机的跨设备还原共享已经开启，无需重复开启"
		}
		return m.fail("restore_share_active", msg, 409)
	}
	scan := ScanBackup(root)
	if scan.Summary.Records == 0 || !deviceHasAnyRecord(scan, source) {
		m.mu.Unlock()
		return m.fail("source_not_found", "未找到这台手机的备份记录", 404)
	}
	eligible, _ := eligibleRecordsFor(scan, source)
	if len(eligible) == 0 {
		m.mu.Unlock()
		return m.fail("source_not_eligible", "这台手机暂无已校验的完整备份", 409)
	}
	name := ""
	for _, d := range scan.Devices {
		if d.ID == source {
			name = d.Name
			break
		}
	}
	if name == "" {
		for _, r := range scan.Records {
			if r.DeviceID == source {
				name = r.DeviceName
				break
			}
		}
	}
	var totalBytes int64
	for _, r := range eligible {
		totalBytes += r.SizeBytes
	}
	base := filepath.Join(root, restoreRootDirName)
	if err := ensurePlainDir(base); err != nil {
		m.mu.Unlock()
		m.warnf("restore: prepare staging base: %v", err)
		return m.fail("stage_failed", "无法创建还原暂存目录："+err.Error(), 500)
	}
	srcDir := filepath.Join(base, source)
	if err := ensurePlainDir(srcDir); err != nil {
		m.mu.Unlock()
		m.warnf("restore: prepare staging source dir: %v", err)
		return m.fail("stage_failed", "无法创建还原暂存目录："+err.Error(), 500)
	}
	taskID := randomHex(12)
	viewRoot := filepath.Join(srcDir, taskID)
	now := nowUnix()
	ctx, cancel := context.WithCancel(context.Background())
	job := &restoreJob{
		TaskID:           taskID,
		SourceDeviceID:   source,
		SourceDeviceName: name,
		State:            restoreStateStaging,
		CreatedAt:        now,
		UpdatedAt:        now,
		TotalRecords:     len(eligible),
		TotalBytes:       totalBytes,
		root:             root,
		viewRoot:         viewRoot,
		pointerPath:      filepath.Join(base, restoreActiveName),
		cancel:           cancel,
		done:             make(chan struct{}),
	}
	m.active = job
	m.putHistoryLocked(m.taskFromJobLocked(job, restoreStateStaging))
	m.mu.Unlock()
	m.logf("restore: staging task=%s source=%s records=%d bytes=%d", taskID, source, len(eligible), totalBytes)
	m.syncAutomation(taskID)
	go m.runStage(ctx, job, eligible)
	v := m.View()
	if t, ok := m.TaskByID(taskID); ok {
		v.Task = &t
	}
	return &v, nil
}

func deviceHasAnyRecord(res ScanResult, id string) bool {
	for _, r := range res.Records {
		if r.DeviceID == id {
			return true
		}
	}
	return false
}

// TaskByID returns one restore-share task snapshot.
func (m *RestoreManager) TaskByID(id string) (RestoreTask, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, t := m.historyEntryLocked(id); t != nil {
		return *t, true
	}
	return RestoreTask{}, false
}

// runStage copies the eligible records into the private view, then publishes
// active.json. All failures clean up the partial view and never touch source.
func (m *RestoreManager) runStage(ctx context.Context, job *restoreJob, records []Record) {
	defer close(job.done)
	fail := func(err error) {
		cancelled := ctx.Err() != nil
		_ = safeRemoveAll(job.viewRoot)
		_ = os.Remove(filepath.Dir(job.viewRoot)) // only succeeds when empty
		m.mu.Lock()
		if m.active == job {
			m.active = nil
		}
		now := nowUnix()
		if _, t := m.historyEntryLocked(job.TaskID); t != nil {
			if t.State == restoreStateStaging || t.State == restoreStateWaiting {
				if cancelled || job.cancelled {
					t.State = restoreStateCancelled
					t.Error = ""
				} else {
					t.State = restoreStateFailed
					t.Error = err.Error()
				}
				t.UpdatedAt = now
				t.CompletedAt = now
				m.putHistoryLocked(*t)
			}
		}
		m.mu.Unlock()
		if cancelled || job.cancelled {
			m.logf("restore: staging cancelled task=%s", job.TaskID)
		} else {
			m.warnf("restore: staging failed task=%s: %v", job.TaskID, err)
		}
		m.syncAutomation(job.TaskID)
	}
	if err := ensurePlainDir(job.viewRoot); err != nil {
		fail(fmt.Errorf("创建还原暂存目录失败：%w", err))
		return
	}
	var copiedBytes int64
	completed := 0
	for _, rec := range records {
		if ctx.Err() != nil {
			fail(ctx.Err())
			return
		}
		srcDir := filepath.Join(job.root, filepath.FromSlash(rec.RelPath))
		kindDir := ".AllBackup"
		if rec.Kind == "app" {
			kindDir = ".AppBackup"
		}
		dstDir := filepath.Join(job.viewRoot, kindDir, rec.Name)
		baseBytes := copiedBytes
		_, err := copyTreeCtx(ctx, srcDir, dstDir, func(n int64) {
			copiedBytes += n
			m.progress(job, completed, copiedBytes, baseBytes+n)
		})
		if err != nil {
			fail(fmt.Errorf("复制备份 %s 失败：%w", rec.Name, err))
			return
		}
		completed++
		m.progress(job, completed, copiedBytes, copiedBytes)
		m.syncAutomation(job.TaskID)
	}
	if ctx.Err() != nil || job.cancelled {
		fail(context.Canceled)
		return
	}
	// Publish only when the whole view is ready and this job is still current.
	m.mu.Lock()
	if m.active != job || job.State != restoreStateStaging || job.cancelled {
		m.mu.Unlock()
		fail(errors.New("share was cancelled before it became active"))
		return
	}
	if err := writeRestorePointer(job.pointerPath, job.TaskID, job.SourceDeviceID); err != nil {
		m.mu.Unlock()
		m.warnf("restore: write active pointer: %v", err)
		fail(fmt.Errorf("发布还原共享失败：%w", err))
		return
	}
	now := nowUnix()
	job.State = restoreStateWaiting
	job.StagedRecords = completed
	job.TotalRecords = completed
	job.StagedBytes = copiedBytes
	if job.TotalBytes <= 0 {
		job.TotalBytes = copiedBytes
	}
	job.UpdatedAt = now
	t := m.taskFromJobLocked(job, restoreStateWaiting)
	m.putHistoryLocked(t)
	m.mu.Unlock()
	m.logf("restore: share active task=%s source=%s records=%d bytes=%d", job.TaskID, job.SourceDeviceID, completed, copiedBytes)
	m.syncAutomation(job.TaskID)
}

func (m *RestoreManager) progress(job *restoreJob, records int, bytes, _ int64) {
	now := nowUnix()
	m.mu.Lock()
	if m.active != job || job.State != restoreStateStaging {
		m.mu.Unlock()
		return
	}
	job.StagedRecords = records
	job.StagedBytes = bytes
	job.UpdatedAt = now
	if _, t := m.historyEntryLocked(job.TaskID); t != nil && (t.State == restoreStateStaging || t.State == restoreStateWaiting) {
		t.Bytes = bytes
		if job.TotalBytes > 0 {
			t.TotalBytes = job.TotalBytes
		}
		t.Percent = restorePercent(bytes, job.TotalBytes)
		t.UpdatedAt = now
	}
	m.mu.Unlock()
}

// --- stop / refresh / shutdown --------------------------------------------

// Stop ends the active share for device. It is idempotent for a device that
// has already finished: a repeated DELETE with no active share returns the view.
func (m *RestoreManager) Stop(device string) (*RestoreView, *restoreShareError) {
	if m == nil {
		return m.fail("restore_unavailable", "跨设备还原服务尚未就绪", 503)
	}
	device = strings.TrimSpace(device)
	if !isLowerHex12(device) {
		return m.fail("invalid_request", "设备 ID 格式不正确", 400)
	}
	m.opsMu.Lock()
	defer m.opsMu.Unlock()
	m.maybeRecover()
	m.mu.Lock()
	job := m.active
	if job == nil {
		known := false
		for _, t := range m.history {
			if t.DeviceID == device || t.SourceDeviceID == device {
				known = true
				break
			}
		}
		m.mu.Unlock()
		if !known {
			return m.fail("not_found", "当前没有该手机的还原共享", 404)
		}
		v := m.View()
		v.OK = true
		return &v, nil
	}
	if job.SourceDeviceID != device {
		m.mu.Unlock()
		return m.fail("source_mismatch", "当前共享的备份来源不是这台手机，请先结束当前共享", 409)
	}
	job.cancelled = true
	wasStaging := job.State == restoreStateStaging
	if job.cancel != nil {
		job.cancel()
	}
	m.active = nil
	now := nowUnix()
	finalState := restoreStateCompleted
	if wasStaging {
		finalState = restoreStateCancelled
	}
	taskID := job.TaskID
	if _, t := m.historyEntryLocked(taskID); t != nil {
		if t.State == restoreStateStaging || t.State == restoreStateWaiting {
			t.State = finalState
			t.UpdatedAt = now
			t.CompletedAt = now
			if finalState == restoreStateCompleted {
				t.Bytes = job.TotalBytes
				t.Percent = 100
				t.Error = ""
			} else {
				t.Error = ""
			}
			m.putHistoryLocked(*t)
		}
	}
	done := job.done
	pointer := job.pointerPath
	source := job.SourceDeviceID
	viewRoot := job.viewRoot
	m.mu.Unlock()
	if err := removeRestorePointer(pointer, taskID, source); err != nil {
		m.warnf("restore: remove active pointer task=%s: %v", taskID, err)
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(restoreStopWait):
			m.warnf("restore: staging goroutine still running after stop task=%s", taskID)
		}
	}
	if err := safeRemoveAll(viewRoot); err != nil {
		m.warnf("restore: remove staged view task=%s: %v", taskID, err)
	}
	_ = os.Remove(filepath.Dir(viewRoot))
	m.logf("restore: share stopped task=%s source=%s state=%s", taskID, source, finalState)
	m.syncAutomation(taskID)
	v := m.View()
	v.OK = true
	return &v, nil
}

// Refresh checks the active share is still published and returns a fresh view.
// It is intentionally cheap; the UI may call it while the drawer is open.
func (m *RestoreManager) Refresh(device string) (*RestoreView, *restoreShareError) {
	if m == nil {
		return m.fail("restore_unavailable", "跨设备还原服务尚未就绪", 503)
	}
	device = strings.TrimSpace(device)
	if !isLowerHex12(device) {
		return m.fail("invalid_request", "设备 ID 格式不正确", 400)
	}
	m.maybeRecover()
	m.mu.Lock()
	job := m.active
	if job == nil {
		known := false
		for _, t := range m.history {
			if t.DeviceID == device || t.SourceDeviceID == device {
				known = true
				break
			}
		}
		m.mu.Unlock()
		if !known {
			return m.fail("not_found", "当前没有该手机的还原共享", 404)
		}
		v := m.View()
		return &v, nil
	}
	if job.SourceDeviceID != device {
		m.mu.Unlock()
		return m.fail("source_mismatch", "当前共享的备份来源不是这台手机", 409)
	}
	m.mu.Unlock()
	v := m.View()
	return &v, nil
}

// Shutdown ends any active share and removes the pointer/view. Safe to call
// more than once; root should call it during graceful shutdown.
func (m *RestoreManager) Shutdown() {
	if m == nil {
		return
	}
	m.opsMu.Lock()
	defer m.opsMu.Unlock()
	m.maybeRecover()
	m.mu.Lock()
	job := m.active
	if job == nil {
		m.mu.Unlock()
		return
	}
	job.cancelled = true
	if job.cancel != nil {
		job.cancel()
	}
	m.active = nil
	now := nowUnix()
	if _, t := m.historyEntryLocked(job.TaskID); t != nil {
		if t.State == restoreStateStaging || t.State == restoreStateWaiting {
			if t.State == restoreStateStaging {
				t.State = restoreStateCancelled
			} else {
				t.State = restoreStateCompleted
				t.Bytes = job.TotalBytes
				t.Percent = 100
			}
			t.UpdatedAt = now
			t.CompletedAt = now
			m.putHistoryLocked(*t)
		}
	}
	done := job.done
	pointer := job.pointerPath
	taskID := job.TaskID
	source := job.SourceDeviceID
	viewRoot := job.viewRoot
	m.mu.Unlock()
	if err := removeRestorePointer(pointer, taskID, source); err != nil {
		m.warnf("restore: shutdown remove pointer task=%s: %v", taskID, err)
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	}
	_ = safeRemoveAll(viewRoot)
	_ = os.Remove(filepath.Dir(viewRoot))
	m.logf("restore: shutdown cleaned task=%s", taskID)
}

// Close is an alias for Shutdown.
func (m *RestoreManager) Close() { m.Shutdown() }

// syncAutomation mirrors the restore-share task into the shared task store.
func (m *RestoreManager) syncAutomation(id string) {
	m.mu.Lock()
	a := m.automation
	var task RestoreTask
	found := false
	if _, t := m.historyEntryLocked(id); t != nil {
		task = *t
		found = true
	}
	m.mu.Unlock()
	if a == nil || !found {
		return
	}
	at := Task{
		ID:            task.ID,
		Kind:          restoreTaskKind,
		State:         task.State,
		Source:        "nas",
		Title:         task.Title,
		DeviceID:      task.DeviceID,
		CreatedAt:     task.CreatedAt,
		UpdatedAt:     task.UpdatedAt,
		CompletedAt:   task.CompletedAt,
		Bytes:         task.Bytes,
		TotalBytes:    task.TotalBytes,
		Percent:       task.Percent,
		Error:         task.Error,
		PreviousState: "",
	}
	if _, err := a.UpsertTask(at); err != nil {
		m.warnf("restore: sync automation task=%s: %v", id, err)
	}
}

// --- staging copy ----------------------------------------------------------

// copyTreeCtx copies a record directory into the private view. Symlinks and
// reparse points are never followed. "restoring" transient markers are skipped
// (the original FUSE view also hides them).
func copyTreeCtx(ctx context.Context, srcDir, dstDir string, onBytes func(int64)) (int64, error) {
	var total int64
	err := filepath.WalkDir(srcDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(srcDir, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return os.MkdirAll(dstDir, 0o755)
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if isLinkOrReparse(info) {
			if info.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.Name() == "restoring" {
			if info.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		dst := filepath.Join(dstDir, rel)
		if info.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		n, err := copyFileCtx(ctx, p, dst, info)
		if err != nil {
			return err
		}
		total += n
		if onBytes != nil {
			onBytes(n)
		}
		return nil
	})
	return total, err
}

func copyFileCtx(ctx context.Context, src, dst string, info os.FileInfo) (int64, error) {
	in, err := os.Open(src)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return 0, err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return 0, err
	}
	buf := make([]byte, restoreStageBufferSize)
	var written int64
	fail := func(e error) (int64, error) {
		_ = out.Close()
		_ = os.Remove(dst)
		return written, e
	}
	for {
		if err := ctx.Err(); err != nil {
			return fail(err)
		}
		n, rerr := in.Read(buf)
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				return fail(werr)
			}
			written += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return fail(rerr)
		}
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dst)
		return written, err
	}
	if written != info.Size() {
		// Source changed while being copied; never publish a torn backup.
		_ = os.Remove(dst)
		return written, fmt.Errorf("源文件大小在复制期间发生变化：%s", filepath.Base(src))
	}
	_ = os.Chtimes(dst, time.Now(), info.ModTime())
	return written, nil
}

// --- HTTP handlers ---------------------------------------------------------

// routeRestore dispatches /api/v1/restore-shares[/...]. It returns false for
// paths it does not own so the root router can fall through.
func (a *App) routeRestore(w http.ResponseWriter, r *http.Request, sub string) bool {
	sub = strings.Trim(sub, "/")
	if sub != "restore-shares" && !strings.HasPrefix(sub, "restore-shares/") {
		return false
	}
	if a.restore == nil {
		a.writeError(w, http.StatusServiceUnavailable, "restore_unavailable", "跨设备还原服务尚未就绪")
		return true
	}
	if sub == "restore-shares" {
		switch r.Method {
		case http.MethodGet, http.MethodHead:
			a.writeJSON(w, http.StatusOK, a.restore.View())
		case http.MethodPost:
			if !a.checkWrite(w, r) {
				return true
			}
			var req struct {
				SourceDeviceID string `json:"sourceDeviceId"`
			}
			if st, code, msg := decodeJSON(r, &req); st != 0 {
				a.writeError(w, st, code, msg)
				return true
			}
			view, rerr := a.restore.Start(req.SourceDeviceID)
			if rerr != nil {
				a.writeError(w, rerr.Status, rerr.Code, rerr.Message)
				return true
			}
			a.writeJSON(w, http.StatusOK, view)
		default:
			a.allow(w, r, http.MethodGet, http.MethodPost)
		}
		return true
	}
	rest := strings.TrimPrefix(sub, "restore-shares/")
	device := rest
	action := ""
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		device = rest[:i]
		action = rest[i+1:]
	}
	if action != "" && action != "refresh" {
		a.writeError(w, http.StatusNotFound, "not_found", "未知的还原共享路径")
		return true
	}
	if !isLowerHex12(device) {
		a.writeError(w, http.StatusBadRequest, "invalid_request", "设备 ID 格式不正确")
		return true
	}
	if action == "refresh" {
		if !a.allow(w, r, http.MethodPost) || !a.checkWrite(w, r) {
			return true
		}
		var req struct{}
		if st, code, msg := decodeJSON(r, &req); st != 0 {
			a.writeError(w, st, code, msg)
			return true
		}
		view, rerr := a.restore.Refresh(device)
		if rerr != nil {
			a.writeError(w, rerr.Status, rerr.Code, rerr.Message)
			return true
		}
		a.writeJSON(w, http.StatusOK, view)
		return true
	}
	if !a.allow(w, r, http.MethodDelete, http.MethodGet) {
		return true
	}
	if r.Method == http.MethodGet {
		a.writeJSON(w, http.StatusOK, a.restore.View())
		return true
	}
	if !a.checkWrite(w, r) {
		return true
	}
	var req struct{}
	if st, code, msg := decodeJSON(r, &req); st != 0 {
		a.writeError(w, st, code, msg)
		return true
	}
	view, rerr := a.restore.Stop(device)
	if rerr != nil {
		a.writeError(w, rerr.Status, rerr.Code, rerr.Message)
		return true
	}
	a.writeJSON(w, http.StatusOK, view)
	return true
}
