package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	pathpkg "path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	recordTimeLayout = "20060102_150405"
	maxWarnings      = 40
	maxRecentEvents  = 60
	trashMetaName    = "meta.json"
	trashPayloadName = "record"
)

var backupKinds = []struct {
	Kind  string
	Dir   string
	Label string
}{
	{"all", ".AllBackup", "全部备份"},
	{"app", ".AppBackup", "应用备份"},
}

type BackupFolder struct {
	Kind        string `json:"kind"`
	Directory   string `json:"directory"`
	Label       string `json:"label"`
	Exists      bool   `json:"exists"`
	RecordCount int    `json:"recordCount"`
}

type Device struct {
	ID              string         `json:"id"`
	Name            string         `json:"name"`
	Directory       string         `json:"directory"`
	RelPath         string         `json:"relPath"`
	RecordCount     int            `json:"recordCount"`
	CompleteCount   int            `json:"completeCount"`
	IncompleteCount int            `json:"incompleteCount"`
	TotalBytes      int64          `json:"totalBytes"`
	LastBackupAt    string         `json:"lastBackupAt,omitempty"`
	Folders         []BackupFolder `json:"folders"`
}

type Record struct {
	ID              string `json:"id"`
	DeviceID        string `json:"deviceId"`
	DeviceName      string `json:"deviceName"`
	DeviceDirectory string `json:"deviceDirectory"`
	Kind            string `json:"kind"`
	KindLabel       string `json:"kindLabel"`
	Name            string `json:"name"`
	RelPath         string `json:"relPath"`
	SizeBytes       int64  `json:"sizeBytes"`
	FileCount       int    `json:"fileCount"`
	Complete        bool   `json:"complete"`
	HasDescriptor   bool   `json:"hasDescriptor"`
	Status          string `json:"status"`
	CreatedAt       string `json:"createdAt"`
	ModifiedAt      string `json:"modifiedAt"`
	SkippedLinks    int    `json:"skippedLinks,omitempty"`
}

type RecordSummary struct {
	Devices      int    `json:"devices"`
	Records      int    `json:"records"`
	Complete     int    `json:"complete"`
	Incomplete   int    `json:"incomplete"`
	TotalBytes   int64  `json:"totalBytes"`
	TotalFiles   int    `json:"totalFiles"`
	LastBackupAt string `json:"lastBackupAt,omitempty"`
	SkippedLinks int    `json:"skippedLinks,omitempty"`
	WarningCount int    `json:"warningCount"`
}

type ScanResult struct {
	Devices   []Device      `json:"devices"`
	Records   []Record      `json:"records"`
	Summary   RecordSummary `json:"summary"`
	Warnings  []string      `json:"warnings,omitempty"`
	ScannedAt string        `json:"scannedAt"`
}

type RecordsView struct {
	Selected     string        `json:"selected"`
	SelectedPath string        `json:"selectedPath"`
	GeneratedAt  string        `json:"generatedAt"`
	Devices      []Device      `json:"devices"`
	Records      []Record      `json:"records"`
	Summary      RecordSummary `json:"summary"`
	Warnings     []string      `json:"warnings,omitempty"`
}

type DevicesView struct {
	Selected     string        `json:"selected"`
	SelectedPath string        `json:"selectedPath"`
	GeneratedAt  string        `json:"generatedAt"`
	Devices      []Device      `json:"devices"`
	Summary      RecordSummary `json:"summary"`
	Warnings     []string      `json:"warnings,omitempty"`
}

func addWarning(warnings *[]string, format string, args ...any) {
	if len(*warnings) >= maxWarnings {
		return
	}
	*warnings = append(*warnings, fmt.Sprintf(format, args...))
}

func isLowerHex12(s string) bool {
	if len(s) != 12 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// validDeviceLabel mirrors the original managed_storage.py label alphabet:
// 1–32 characters from [A-Za-z0-9_ -] plus CJK, and never a leading dot (so
// hidden directories are not treated as devices).
func validDeviceLabel(label string) bool {
	if label == "" || strings.HasPrefix(label, ".") {
		return false
	}
	n := 0
	for _, r := range label {
		n++
		if n > 32 {
			return false
		}
		switch {
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', r >= '0' && r <= '9':
		case r == '_' || r == '-' || r == ' ':
		case r >= 0x4e00 && r <= 0x9fff:
		default:
			return false
		}
	}
	return n > 0
}

// parseDeviceDir splits a .guicang-devices child name into optional market
// label and 12-hex device id: "<label>--<id>" or just "<id>".
func parseDeviceDir(name string) (label, id string, ok bool) {
	if isLowerHex12(name) {
		return "", name, true
	}
	i := strings.LastIndex(name, "--")
	if i <= 0 || i+2 >= len(name) {
		return "", "", false
	}
	id = name[i+2:]
	if !isLowerHex12(id) {
		return "", "", false
	}
	label = name[:i]
	if !validDeviceLabel(label) {
		return "", "", false
	}
	return label, id, true
}

func recordID(rel string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(rel))
}

func decodeRecordID(id string) (string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(id))
	if err != nil || len(raw) == 0 {
		return "", fmt.Errorf("%w: invalid record id", ErrInvalidPath)
	}
	return string(raw), nil
}

// parseRecordRel checks that rel addresses exactly one record directory:
// .guicang-devices/<deviceDir>/<.AllBackup|.AppBackup>/<name>.
func parseRecordRel(rel string) (deviceDir, deviceName, deviceID, kind, kindDir, name string, err error) {
	clean, err := cleanRelPath(rel, false)
	if err != nil {
		return
	}
	parts := strings.Split(clean, "/")
	if len(parts) != 4 || parts[0] != devicesDirName {
		err = fmt.Errorf("%w: not a backup record path", ErrInvalidPath)
		return
	}
	deviceDir, name = parts[1], parts[3]
	kindDir = parts[2]
	label, id, ok := parseDeviceDir(deviceDir)
	if !ok {
		err = fmt.Errorf("%w: invalid device directory", ErrInvalidPath)
		return
	}
	found := false
	for _, k := range backupKinds {
		if k.Dir == kindDir {
			kind, found = k.Kind, true
			break
		}
	}
	if !found {
		err = fmt.Errorf("%w: invalid backup kind directory", ErrInvalidPath)
		return
	}
	deviceName, deviceID = label, id
	return
}

func statRecordMarkers(recordDir string) (complete, hasDescriptor bool) {
	if info, err := os.Lstat(filepath.Join(recordDir, "end")); err == nil && info.Mode().IsRegular() && !isLinkOrReparse(info) {
		complete = true
	}
	if info, err := os.Lstat(filepath.Join(recordDir, "descript.xml")); err == nil && info.Mode().IsRegular() && !isLinkOrReparse(info) {
		hasDescriptor = true
	}
	return
}

// scanRecordTree measures a record directory without following symlinks or
// reparse points. Outside targets of a junction are never counted.
func scanRecordTree(recordDir string) (size int64, files int, skipped int, warnings []string) {
	_ = filepath.WalkDir(recordDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			addWarning(&warnings, "无法读取 %s：%v", filepath.Base(p), err)
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if p == recordDir {
			return nil
		}
		info, ierr := d.Info() // Lstat-like: describes the link/reparse point itself
		if ierr != nil {
			addWarning(&warnings, "无法读取 %s：%v", d.Name(), ierr)
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if isLinkOrReparse(info) {
			skipped++
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if info.Mode().IsRegular() {
			files++
			size += info.Size()
		}
		return nil
	})
	return
}

func recordCreatedAt(name string, mod time.Time) time.Time {
	if t, err := time.ParseInLocation(recordTimeLayout, name, time.Local); err == nil && t.Format(recordTimeLayout) == name {
		return t
	}
	return mod
}

// ScanBackup inspects <root>\.guicang-devices. A missing layout is not an
// error: it yields an empty result. Only direct child directories of the two
// known backup folders are records; hidden entries are ignored.
func ScanBackup(root string) ScanResult {
	res := ScanResult{
		Devices:   []Device{},
		Records:   []Record{},
		Warnings:  []string{},
		ScannedAt: time.Now().Format(time.RFC3339),
	}
	devicesRoot := filepath.Join(root, devicesDirName)
	dinfo, err := os.Lstat(devicesRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return res
		}
		addWarning(&res.Warnings, "无法读取设备目录：%v", err)
		return res
	}
	if isLinkOrReparse(dinfo) {
		addWarning(&res.Warnings, "%s 是链接或重解析点，已忽略", devicesDirName)
		return res
	}
	if !dinfo.IsDir() {
		addWarning(&res.Warnings, "%s 不是目录，已忽略", devicesDirName)
		return res
	}
	deviceEntries, err := os.ReadDir(devicesRoot)
	if err != nil {
		addWarning(&res.Warnings, "无法列出设备目录：%v", err)
		return res
	}
	var lastTime time.Time
	for _, de := range deviceEntries {
		name := de.Name()
		label, id, ok := parseDeviceDir(name)
		if !ok {
			continue
		}
		if strings.HasPrefix(name, ".") && !ok {
			continue
		}
		dinfo, ierr := de.Info()
		if ierr != nil {
			addWarning(&res.Warnings, "无法读取设备 %s：%v", name, ierr)
			continue
		}
		if isLinkOrReparse(dinfo) {
			addWarning(&res.Warnings, "设备目录 %s 是链接或重解析点，已忽略", name)
			continue
		}
		if !dinfo.IsDir() {
			continue
		}
		dev := Device{
			ID:        id,
			Name:      label,
			Directory: name,
			RelPath:   devicesDirName + "/" + name,
			Folders:   make([]BackupFolder, 0, len(backupKinds)),
		}
		for _, kind := range backupKinds {
			folder := BackupFolder{Kind: kind.Kind, Directory: kind.Dir, Label: kind.Label}
			kindRoot := filepath.Join(devicesRoot, name, kind.Dir)
			kinfo, kerr := os.Lstat(kindRoot)
			if kerr != nil {
				if !os.IsNotExist(kerr) {
					addWarning(&res.Warnings, "无法读取 %s/%s：%v", name, kind.Dir, kerr)
				}
				dev.Folders = append(dev.Folders, folder)
				continue
			}
			if isLinkOrReparse(kinfo) {
				addWarning(&res.Warnings, "%s/%s 是链接或重解析点，已忽略", name, kind.Dir)
				dev.Folders = append(dev.Folders, folder)
				continue
			}
			if !kinfo.IsDir() {
				dev.Folders = append(dev.Folders, folder)
				continue
			}
			folder.Exists = true
			entries, rerr := os.ReadDir(kindRoot)
			if rerr != nil {
				addWarning(&res.Warnings, "无法列出 %s/%s：%v", name, kind.Dir, rerr)
				dev.Folders = append(dev.Folders, folder)
				continue
			}
			for _, re := range entries {
				rname := re.Name()
				if strings.HasPrefix(rname, ".") || !re.IsDir() {
					continue
				}
				rinfo, rerr := re.Info()
				if rerr != nil {
					addWarning(&res.Warnings, "无法读取记录 %s/%s/%s：%v", name, kind.Dir, rname, rerr)
					continue
				}
				if isLinkOrReparse(rinfo) {
					addWarning(&res.Warnings, "记录 %s/%s/%s 是链接或重解析点，已忽略", name, kind.Dir, rname)
					continue
				}
				if !rinfo.IsDir() {
					continue
				}
				recDir := filepath.Join(kindRoot, rname)
				complete, hasDescriptor := statRecordMarkers(recDir)
				size, files, skipped, rw := scanRecordTree(recDir)
				for _, w := range rw {
					addWarning(&res.Warnings, "%s/%s: %s", name, rname, w)
				}
				created := recordCreatedAt(rname, rinfo.ModTime())
				rel := devicesDirName + "/" + name + "/" + kind.Dir + "/" + rname
				rec := Record{
					ID:              recordID(rel),
					DeviceID:        id,
					DeviceName:      label,
					DeviceDirectory: name,
					Kind:            kind.Kind,
					KindLabel:       kind.Label,
					Name:            rname,
					RelPath:         rel,
					SizeBytes:       size,
					FileCount:       files,
					Complete:        complete,
					HasDescriptor:   hasDescriptor,
					Status:          "incomplete",
					CreatedAt:       created.Format(time.RFC3339),
					ModifiedAt:      rinfo.ModTime().Format(time.RFC3339),
					SkippedLinks:    skipped,
				}
				if complete {
					rec.Status = "complete"
					dev.CompleteCount++
				} else {
					dev.IncompleteCount++
				}
				dev.RecordCount++
				dev.TotalBytes += size
				if created.After(lastTime) {
					lastTime = created
				}
				if dev.LastBackupAt == "" || created.Format(time.RFC3339) > dev.LastBackupAt {
					dev.LastBackupAt = created.Format(time.RFC3339)
				}
				folder.RecordCount++
				res.Records = append(res.Records, rec)
			}
			dev.Folders = append(dev.Folders, folder)
		}
		res.Devices = append(res.Devices, dev)
	}
	sort.Slice(res.Devices, func(i, j int) bool { return res.Devices[i].Directory < res.Devices[j].Directory })
	sort.SliceStable(res.Records, func(i, j int) bool {
		if res.Records[i].CreatedAt != res.Records[j].CreatedAt {
			return res.Records[i].CreatedAt > res.Records[j].CreatedAt
		}
		if res.Records[i].Name != res.Records[j].Name {
			return res.Records[i].Name > res.Records[j].Name
		}
		return res.Records[i].RelPath < res.Records[j].RelPath
	})
	res.Summary = summarizeRecords(res.Devices, res.Records, len(res.Warnings))
	if !lastTime.IsZero() {
		res.Summary.LastBackupAt = lastTime.Format(time.RFC3339)
	}
	return res
}

func summarizeRecords(devices []Device, records []Record, warnings int) RecordSummary {
	sum := RecordSummary{Devices: len(devices), Records: len(records), WarningCount: warnings}
	for _, r := range records {
		sum.TotalBytes += r.SizeBytes
		sum.TotalFiles += r.FileCount
		sum.SkippedLinks += r.SkippedLinks
		if r.Complete {
			sum.Complete++
		} else {
			sum.Incomplete++
		}
		if r.CreatedAt > sum.LastBackupAt {
			sum.LastBackupAt = r.CreatedAt
		}
	}
	return sum
}

// Scan returns the raw scan of the currently selected backup directory. Missing
// selections and vanished directories are reported as warnings, not errors.
func (s *Storage) Scan() (selectedRel, selectedPath string, res ScanResult) {
	selectedRel = s.SelectedRel()
	selectedPath = s.SelectedPath()
	res = ScanResult{Devices: []Device{}, Records: []Record{}, Warnings: []string{}, ScannedAt: time.Now().Format(time.RFC3339)}
	if selectedRel == "" {
		res.Warnings = append(res.Warnings, "尚未选择备份目录")
		return
	}
	root, err := s.SelectedRoot()
	if err != nil {
		switch {
		case os.IsNotExist(err) || errIs(err, ErrNotFound):
			res.Warnings = append(res.Warnings, "已选择的备份目录不存在："+selectedPath)
		case errIs(err, ErrUnsafePath):
			res.Warnings = append(res.Warnings, "已选择的备份目录是链接或重解析点，已拒绝访问")
		default:
			res.Warnings = append(res.Warnings, "无法访问备份目录："+err.Error())
		}
		return
	}
	res = ScanBackup(root)
	res.ScannedAt = time.Now().Format(time.RFC3339)
	return
}

// RecordsView scans and applies optional device/kind/status filters.
func (s *Storage) RecordsView(device, kind, status string) RecordsView {
	// Refresh friendly device alias dirs whenever records are refreshed.
	s.SyncFriendlyAliases()
	rel, abs, res := s.Scan()
	view := RecordsView{
		Selected: rel, SelectedPath: abs, GeneratedAt: res.ScannedAt,
		Devices: res.Devices, Records: []Record{}, Warnings: res.Warnings,
	}
	kindDir := ""
	if kind == "all" {
		kindDir = ".AllBackup"
	} else if kind == "app" {
		kindDir = ".AppBackup"
	}
	for _, r := range res.Records {
		if device != "" && r.DeviceDirectory != device && r.DeviceID != device {
			continue
		}
		if kindDir != "" && r.Kind != kind {
			continue
		}
		if status != "" && r.Status != status {
			continue
		}
		view.Records = append(view.Records, r)
	}
	view.Summary = summarizeRecords(res.Devices, view.Records, len(res.Warnings))
	if view.Records == nil {
		view.Records = []Record{}
	}
	return view
}

// DevicesView returns devices plus the unfiltered summary.
func (s *Storage) DevicesView() DevicesView {
	s.SyncFriendlyAliases()
	rel, abs, res := s.Scan()
	return DevicesView{Selected: rel, SelectedPath: abs, GeneratedAt: res.ScannedAt, Devices: res.Devices, Summary: res.Summary, Warnings: res.Warnings}
}

// DeleteResult reports the outcome of one record/trash operation. For trash
// operations ID is the original record id and TrashID is the created trash
// entry; for restore/purge ID is the trash entry id.
type DeleteResult struct {
	ID      string `json:"id"`
	Name    string `json:"name,omitempty"`
	Action  string `json:"action"`
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
	TrashID string `json:"trashId,omitempty"`
}

type TrashMeta struct {
	TrashID         string `json:"trashId"`
	OriginalRelPath string `json:"originalRelPath"`
	Name            string `json:"name"`
	DeviceDirectory string `json:"deviceDirectory"`
	DeviceName      string `json:"deviceName"`
	DeviceID        string `json:"deviceId"`
	Kind            string `json:"kind"`
	DeletedAt       string `json:"deletedAt"`
	SizeBytes       int64  `json:"sizeBytes"`
	FileCount       int    `json:"fileCount"`
}

type TrashEntry struct {
	ID              string `json:"id"`
	OriginalRelPath string `json:"originalRelPath"`
	Name            string `json:"name"`
	DeviceDirectory string `json:"deviceDirectory"`
	DeviceName      string `json:"deviceName"`
	DeviceID        string `json:"deviceId"`
	Kind            string `json:"kind"`
	DeletedAt       string `json:"deletedAt"`
	SizeBytes       int64  `json:"sizeBytes"`
	FileCount       int    `json:"fileCount"`
}

type TrashView struct {
	Selected     string       `json:"selected"`
	SelectedPath string       `json:"selectedPath"`
	Entries      []TrashEntry `json:"entries"`
	Count        int          `json:"count"`
	TotalBytes   int64        `json:"totalBytes"`
	Warnings     []string     `json:"warnings,omitempty"`
	GeneratedAt  string       `json:"generatedAt"`
}

func errIs(err, target error) bool {
	if err == nil {
		return false
	}
	for e := err; e != nil; {
		if e == target {
			return true
		}
		u, ok := e.(interface{ Unwrap() error })
		if !ok {
			break
		}
		e = u.Unwrap()
	}
	return false
}

// resolveRecord validates a record rel path against the current selection and
// returns its real directory path.
func resolveRecord(root, rel string) (abs string, name string, err error) {
	deviceDir, _, _, _, _, rname, perr := parseRecordRel(rel)
	if perr != nil {
		return "", "", perr
	}
	_ = deviceDir
	abs, clean, err := resolveExisting(root, rel, false)
	if err != nil {
		return "", "", err
	}
	if clean != rel {
		return "", "", fmt.Errorf("%w: non-canonical record path", ErrInvalidPath)
	}
	info, lerr := os.Lstat(abs)
	if lerr != nil {
		if os.IsNotExist(lerr) {
			return "", "", fmt.Errorf("%w: record not found", ErrNotFound)
		}
		return "", "", lerr
	}
	if isLinkOrReparse(info) || !info.IsDir() {
		return "", "", fmt.Errorf("%w: record is not a plain directory", ErrUnsafePath)
	}
	return abs, rname, nil
}

func ensureTrashDir(root string) (string, error) {
	dir := filepath.Join(root, trashDirName)
	info, err := os.Lstat(dir)
	if err == nil {
		if isLinkOrReparse(info) || !info.IsDir() {
			return "", fmt.Errorf("%w: %s is not a plain directory", ErrUnsafePath, trashDirName)
		}
		return dir, nil
	}
	if !os.IsNotExist(err) {
		return "", err
	}
	if merr := os.Mkdir(dir, 0o755); merr != nil && !os.IsExist(merr) {
		return "", fmt.Errorf("create trash directory: %w", merr)
	}
	return dir, nil
}

// TrashRecords moves each record directory into <selected>\.guicang-trash\<id>\
// record and writes a meta.json descriptor. The move stays on the same volume
// and never follows links inside the record.
func (s *Storage) TrashRecords(ids []string) ([]DeleteResult, error) {
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	root, err := s.SelectedRoot()
	if err != nil {
		return nil, err
	}
	results := make([]DeleteResult, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		res := DeleteResult{ID: id, Action: "trash"}
		if seen[id] {
			continue
		}
		seen[id] = true
		rel, derr := decodeRecordID(id)
		if derr != nil {
			res.Error = derr.Error()
			results = append(results, res)
			continue
		}
		if terr := s.trashOne(root, id, rel, &res); terr != nil {
			res.Error = terr.Error()
		}
		results = append(results, res)
	}
	return results, nil
}

func (s *Storage) trashOne(root, id, rel string, res *DeleteResult) error {
	abs, name, err := resolveRecord(root, rel)
	if err != nil {
		return err
	}
	res.Name = name
	deviceDir, deviceName, deviceID, kind, _, _, perr := parseRecordRel(rel)
	if perr != nil {
		return perr
	}
	trashRoot, err := ensureTrashDir(root)
	if err != nil {
		return err
	}
	size, files, _, _ := scanRecordTree(abs)
	meta := TrashMeta{
		OriginalRelPath: rel,
		Name:            name,
		DeviceDirectory: deviceDir,
		DeviceName:      deviceName,
		DeviceID:        deviceID,
		Kind:            kind,
		DeletedAt:       time.Now().Format(time.RFC3339),
		SizeBytes:       size,
		FileCount:       files,
	}
	var dest, trashID string
	for attempt := 0; attempt < 5; attempt++ {
		trashID = time.Now().Format("20060102-150405") + "-" + name + "-" + randomHex(3)
		dest = filepath.Join(trashRoot, trashID)
		if mkerr := os.Mkdir(dest, 0o755); mkerr == nil {
			break
		} else if !os.IsExist(mkerr) {
			return fmt.Errorf("create trash entry: %w", mkerr)
		}
		dest = ""
	}
	if dest == "" {
		return fmt.Errorf("could not allocate a unique trash entry")
	}
	meta.TrashID = trashID
	metaBytes, _ := json.MarshalIndent(meta, "", "  ")
	metaPath := filepath.Join(dest, trashMetaName)
	if werr := os.WriteFile(metaPath, append(metaBytes, '\n'), 0o644); werr != nil {
		_ = os.Remove(dest)
		return fmt.Errorf("write trash metadata: %w", werr)
	}
	payload := filepath.Join(dest, trashPayloadName)
	if rerr := os.Rename(abs, payload); rerr != nil {
		_ = os.Remove(metaPath)
		_ = os.Remove(dest)
		return fmt.Errorf("move record to trash: %w", rerr)
	}
	res.OK = true
	res.TrashID = trashID
	s.logf("records: moved record name=%q to trash id=%s", name, trashID)
	return nil
}

// PermanentDeleteRecords removes records with safeRemoveAll (links/junctions
// inside a record are unlinked, never followed).
func (s *Storage) PermanentDeleteRecords(ids []string) ([]DeleteResult, error) {
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	root, err := s.SelectedRoot()
	if err != nil {
		return nil, err
	}
	results := make([]DeleteResult, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		res := DeleteResult{ID: id, Action: "permanent"}
		if seen[id] {
			continue
		}
		seen[id] = true
		rel, derr := decodeRecordID(id)
		if derr != nil {
			res.Error = derr.Error()
			results = append(results, res)
			continue
		}
		abs, name, rerr := resolveRecord(root, rel)
		if rerr != nil {
			res.Error = rerr.Error()
			results = append(results, res)
			continue
		}
		res.Name = name
		if derr := safeRemoveAll(abs); derr != nil {
			res.Error = fmt.Sprintf("delete record: %v", derr)
			results = append(results, res)
			continue
		}
		res.OK = true
		s.logf("records: permanently deleted record name=%q", name)
		results = append(results, res)
	}
	return results, nil
}

func readTrashMeta(trashEntryDir string) (TrashMeta, error) {
	var meta TrashMeta
	metaPath := filepath.Join(trashEntryDir, trashMetaName)
	info, err := os.Lstat(metaPath)
	if err != nil {
		return meta, fmt.Errorf("missing trash metadata")
	}
	if isLinkOrReparse(info) || !info.Mode().IsRegular() || info.Size() > 64<<10 {
		return meta, fmt.Errorf("invalid trash metadata")
	}
	data, err := os.ReadFile(metaPath)
	if err != nil {
		return meta, err
	}
	if err := json.Unmarshal(data, &meta); err != nil {
		return meta, fmt.Errorf("unreadable trash metadata")
	}
	return meta, nil
}

// ListTrash returns trash entries for the current selection. A missing trash
// folder is simply empty.
func (s *Storage) ListTrash() TrashView {
	rel, abs := s.SelectedRel(), s.SelectedPath()
	view := TrashView{Selected: rel, SelectedPath: abs, Entries: []TrashEntry{}, Warnings: []string{}, GeneratedAt: time.Now().Format(time.RFC3339)}
	if rel == "" {
		view.Warnings = append(view.Warnings, "尚未选择备份目录")
		return view
	}
	root, err := s.SelectedRoot()
	if err != nil {
		view.Warnings = append(view.Warnings, "无法访问备份目录："+err.Error())
		return view
	}
	trashRoot := filepath.Join(root, trashDirName)
	info, err := os.Lstat(trashRoot)
	if err != nil {
		if !os.IsNotExist(err) {
			view.Warnings = append(view.Warnings, "无法读取回收站："+err.Error())
		}
		return view
	}
	if isLinkOrReparse(info) || !info.IsDir() {
		view.Warnings = append(view.Warnings, "回收站目录是链接或重解析点，已忽略")
		return view
	}
	entries, err := os.ReadDir(trashRoot)
	if err != nil {
		view.Warnings = append(view.Warnings, "无法列出回收站："+err.Error())
		return view
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(trashRoot, e.Name())
		ei, ierr := e.Info()
		if ierr != nil || isLinkOrReparse(ei) {
			continue
		}
		meta, merr := readTrashMeta(dir)
		if merr != nil {
			addWarning(&view.Warnings, "忽略无效的回收站条目 %s：%v", e.Name(), merr)
			continue
		}
		view.Entries = append(view.Entries, TrashEntry{
			ID: e.Name(), OriginalRelPath: meta.OriginalRelPath, Name: meta.Name,
			DeviceDirectory: meta.DeviceDirectory, DeviceName: meta.DeviceName, DeviceID: meta.DeviceID,
			Kind: meta.Kind, DeletedAt: meta.DeletedAt, SizeBytes: meta.SizeBytes, FileCount: meta.FileCount,
		})
		view.TotalBytes += meta.SizeBytes
	}
	sort.SliceStable(view.Entries, func(i, j int) bool {
		if view.Entries[i].DeletedAt != view.Entries[j].DeletedAt {
			return view.Entries[i].DeletedAt > view.Entries[j].DeletedAt
		}
		return view.Entries[i].ID > view.Entries[j].ID
	})
	view.Count = len(view.Entries)
	return view
}

func cleanTrashID(id string) (string, error) {
	clean, err := cleanRelPath(strings.TrimSpace(id), false)
	if err != nil {
		return "", err
	}
	if strings.Contains(clean, "/") {
		return "", fmt.Errorf("%w: invalid trash id", ErrInvalidPath)
	}
	return clean, nil
}

// RestoreTrash moves a trashed record back to its original record path when
// that path's parent still exists and the destination is free.
func (s *Storage) RestoreTrash(ids []string) ([]DeleteResult, error) {
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	root, err := s.SelectedRoot()
	if err != nil {
		return nil, err
	}
	trashRoot, terr := ensureTrashDir(root)
	if terr != nil {
		return nil, terr
	}
	results := make([]DeleteResult, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		res := DeleteResult{ID: id, Action: "restore"}
		if seen[id] {
			continue
		}
		seen[id] = true
		clean, cerr := cleanTrashID(id)
		if cerr != nil {
			res.Error = cerr.Error()
			results = append(results, res)
			continue
		}
		entryDir, _, rerr := resolveExisting(trashRoot, clean, false)
		if rerr != nil {
			res.Error = rerr.Error()
			results = append(results, res)
			continue
		}
		einfo, serr := os.Lstat(entryDir)
		if serr != nil || isLinkOrReparse(einfo) || !einfo.IsDir() {
			res.Error = "无效的回收站条目"
			results = append(results, res)
			continue
		}
		meta, merr := readTrashMeta(entryDir)
		if merr != nil {
			res.Error = merr.Error()
			results = append(results, res)
			continue
		}
		res.Name = meta.Name
		cleanOrig, oerr := cleanRelPath(meta.OriginalRelPath, false)
		if oerr != nil {
			res.Error = "回收站元数据中的原始路径无效"
			results = append(results, res)
			continue
		}
		if _, _, _, _, _, _, perr := parseRecordRel(cleanOrig); perr != nil {
			res.Error = "回收站元数据中的原始路径不是备份记录"
			results = append(results, res)
			continue
		}
		destAbs := filepath.Join(root, filepath.FromSlash(cleanOrig))
		if _, lerr := os.Lstat(destAbs); lerr == nil {
			res.Error = "原位置已存在同名记录，未还原"
			results = append(results, res)
			continue
		} else if !os.IsNotExist(lerr) {
			res.Error = lerr.Error()
			results = append(results, res)
			continue
		}
		parentRel := pathpkg.Dir(cleanOrig)
		parentAbs, _, perr := resolveExisting(root, parentRel, false)
		if perr != nil {
			res.Error = "原记录所在目录不存在：" + perr.Error()
			results = append(results, res)
			continue
		}
		if pinfo, ierr := os.Lstat(parentAbs); ierr != nil || isLinkOrReparse(pinfo) || !pinfo.IsDir() {
			res.Error = "原记录所在目录不可用"
			results = append(results, res)
			continue
		}
		payload := filepath.Join(entryDir, trashPayloadName)
		pinfo, perr := os.Lstat(payload)
		if perr != nil || isLinkOrReparse(pinfo) || !pinfo.IsDir() {
			res.Error = "回收站中的记录数据缺失"
			results = append(results, res)
			continue
		}
		if rerr := os.Rename(payload, destAbs); rerr != nil {
			res.Error = fmt.Sprintf("还原失败：%v", rerr)
			results = append(results, res)
			continue
		}
		_ = os.Remove(filepath.Join(entryDir, trashMetaName))
		_ = os.Remove(entryDir)
		res.OK = true
		res.TrashID = clean
		s.logf("records: restored trash entry %s to name=%q", clean, meta.Name)
		results = append(results, res)
	}
	return results, nil
}

// PurgeTrash permanently removes trash entries (safeRemoveAll; links inside the
// payload are unlinked, not followed).
func (s *Storage) PurgeTrash(ids []string) ([]DeleteResult, error) {
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	root, err := s.SelectedRoot()
	if err != nil {
		return nil, err
	}
	trashRoot := filepath.Join(root, trashDirName)
	listInfo, lerr := os.Lstat(trashRoot)
	if lerr != nil {
		if os.IsNotExist(lerr) {
			// Nothing to purge; report each id as not found.
			results := make([]DeleteResult, 0, len(ids))
			for _, id := range ids {
				results = append(results, DeleteResult{ID: id, Action: "purge", Error: "回收站条目不存在"})
			}
			return results, nil
		}
		return nil, lerr
	}
	if isLinkOrReparse(listInfo) || !listInfo.IsDir() {
		return nil, fmt.Errorf("%w: trash directory is not a plain directory", ErrUnsafePath)
	}
	results := make([]DeleteResult, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		res := DeleteResult{ID: id, Action: "purge"}
		if seen[id] {
			continue
		}
		seen[id] = true
		clean, cerr := cleanTrashID(id)
		if cerr != nil {
			res.Error = cerr.Error()
			results = append(results, res)
			continue
		}
		entryDir, _, rerr := resolveExisting(trashRoot, clean, false)
		if rerr != nil {
			res.Error = rerr.Error()
			results = append(results, res)
			continue
		}
		einfo, serr := os.Lstat(entryDir)
		if serr != nil || isLinkOrReparse(einfo) || !einfo.IsDir() {
			res.Error = "无效的回收站条目"
			results = append(results, res)
			continue
		}
		if meta, merr := readTrashMeta(entryDir); merr == nil {
			res.Name = meta.Name
		}
		if derr := safeRemoveAll(entryDir); derr != nil {
			res.Error = fmt.Sprintf("清除失败：%v", derr)
			results = append(results, res)
			continue
		}
		res.OK = true
		s.logf("records: purged trash entry %s", clean)
		results = append(results, res)
	}
	return results, nil
}
