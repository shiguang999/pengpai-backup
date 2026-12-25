package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// Test helpers
// ---------------------------------------------------------------------------

const (
	autoDevA = "PhoneA--aaaaaaaaaaaa"
	autoDevB = "PhoneB--bbbbbbbbbbbb"
	autoDevC = "PhoneC--cccccccccccc"
)

func autoLocal(y int, mo time.Month, d, h, mi, s int) time.Time {
	return time.Date(y, mo, d, h, mi, s, 0, time.Local)
}

func autoBoolPtr(b bool) *bool         { return &b }
func autoStrPtr(s string) *string      { return &s }
func autoRaw(s string) json.RawMessage { return json.RawMessage(s) }

// autoSetup creates an isolated temp data dir + share, selects a backup
// directory "backups" and returns an unstarted Automation service.
func autoSetup(t *testing.T) (a *Automation, s *Storage, root, shareDir, backupRoot, dataDir string) {
	t.Helper()
	root = t.TempDir()
	dataDir = filepath.Join(root, "data")
	shareDir = filepath.Join(root, "share")
	if err := os.MkdirAll(shareDir, 0o755); err != nil {
		t.Fatalf("mkdir share: %v", err)
	}
	log := quietLog(t, dataDir)
	st, err := NewStorage(dataDir, shareDir, log)
	if err != nil {
		t.Fatalf("NewStorage: %v", err)
	}
	if _, err := st.Select("backups", true); err != nil {
		t.Fatalf("select backups: %v", err)
	}
	backupRoot = filepath.Join(shareDir, "backups")
	aut, err := NewAutomation(st, dataDir, log)
	if err != nil {
		t.Fatalf("NewAutomation: %v", err)
	}
	return aut, st, root, shareDir, backupRoot, dataDir
}

// autoAddRecord writes a synthetic backup record directory. kindDir is
// ".AllBackup" or ".AppBackup"; complete controls the "end" marker. It returns
// the record id (recordID of the canonical rel path).
func autoAddRecord(t *testing.T, backupRoot, deviceDir, kindDir, name string, complete bool, payloadBytes int) string {
	t.Helper()
	rel := devicesDirName + "/" + deviceDir + "/" + kindDir + "/" + name
	dir := filepath.Join(backupRoot, filepath.FromSlash(rel))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir record %s: %v", rel, err)
	}
	write := func(p string, data []byte) {
		t.Helper()
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
	write(filepath.Join(dir, "descript.xml"), []byte("<backup/>"))
	write(filepath.Join(dir, "payload.bin"), bytes.Repeat([]byte("x"), payloadBytes))
	if complete {
		write(filepath.Join(dir, "end"), nil)
	}
	return recordID(rel)
}

func autoScanRecords(t *testing.T, s *Storage) []Record {
	t.Helper()
	_, _, res := s.Scan()
	return res.Records
}

func autoRecordByID(t *testing.T, s *Storage, id string) (Record, bool) {
	t.Helper()
	for _, r := range autoScanRecords(t, s) {
		if r.ID == id {
			return r, true
		}
	}
	return Record{}, false
}

func autoRecordByName(t *testing.T, s *Storage, name string) Record {
	t.Helper()
	for _, r := range autoScanRecords(t, s) {
		if r.Name == name {
			return r
		}
	}
	t.Fatalf("record %q not found in scan", name)
	return Record{}
}

func autoAllTasks(t *testing.T, a *Automation) []Task {
	t.Helper()
	return a.Tasks().Tasks
}

func autoBackupTasksForRecord(view TasksView, recordID string) []Task {
	var out []Task
	for _, task := range view.Tasks {
		if task.Kind == "backup" && task.RecordID == recordID {
			out = append(out, task)
		}
	}
	return out
}

func autoCleanupTasks(view TasksView) []Task {
	var out []Task
	for _, task := range view.Tasks {
		if task.Kind == "cleanup" {
			out = append(out, task)
		}
	}
	return out
}

func autoMustTask(t *testing.T, a *Automation, id string) Task {
	t.Helper()
	task, ok := a.TaskByID(id)
	if !ok {
		t.Fatalf("task %q not found", id)
	}
	return task
}

func autoMUSTStat(t *testing.T, path string, wantExists bool) {
	t.Helper()
	_, err := os.Lstat(path)
	if wantExists && err != nil {
		t.Fatalf("expected %s to exist: %v", path, err)
	}
	if !wantExists && err == nil {
		t.Fatalf("expected %s not to exist", path)
	}
}

func autoRecordDir(backupRoot string, rec Record) string {
	return filepath.Join(backupRoot, filepath.FromSlash(rec.RelPath))
}

// autoThreeDeviceFixture fills the backup directory with a policy fixture:
//
//	PhoneA .AllBackup: 4 complete (20261201..20261204) + 1 newer incomplete (20261205)
//	PhoneA .AppBackup: 3 complete (20261201..20261203)
//	PhoneB .AllBackup: 2 complete (20261201, 20261202)
//	PhoneB .AppBackup: 1 incomplete only
func autoThreeDeviceFixture(t *testing.T, backupRoot string) map[string]string {
	t.Helper()
	ids := map[string]string{}
	add := func(dev, kindDir, name string, complete bool, size int) {
		id := autoAddRecord(t, backupRoot, dev, kindDir, name, complete, size)
		ids[name] = id
	}
	add(autoDevA, ".AllBackup", "20261201_010000", true, 11)
	add(autoDevA, ".AllBackup", "20261202_010000", true, 22)
	add(autoDevA, ".AllBackup", "20261203_010000", true, 33)
	add(autoDevA, ".AllBackup", "20261204_010000", true, 44)
	add(autoDevA, ".AllBackup", "20261205_010000", false, 9)
	add(autoDevA, ".AppBackup", "20261201_020000", true, 5)
	add(autoDevA, ".AppBackup", "20261202_020000", true, 6)
	add(autoDevA, ".AppBackup", "20261203_020000", true, 7)
	add(autoDevB, ".AllBackup", "20261201_030000", true, 8)
	add(autoDevB, ".AllBackup", "20261202_030000", true, 9)
	add(autoDevB, ".AppBackup", "20261203_030000", false, 4)
	return ids
}

// ---------------------------------------------------------------------------
// Settings
// ---------------------------------------------------------------------------

func TestAutomationSettingsDefaultsValidationAndPersistence(t *testing.T) {
	a, _, _, _, _, dataDir := autoSetup(t)
	base := autoLocal(2026, 12, 24, 10, 0, 0)
	a.now = func() time.Time { return base }

	v := a.Settings()
	if v.Retention != 7 || v.AutoCleanup || v.CleanupTime != "03:30" || !v.Notify {
		t.Fatalf("unexpected defaults: %+v", v)
	}
	if v.NextCleanupAt != nil || v.LastCleanupAt != 0 || v.LastCleanupSummary != "" || v.LastCleanupState != "" {
		t.Fatalf("unexpected default status: %+v", v)
	}
	if v.ServerTime != base.Unix() {
		t.Fatalf("serverTime=%d want %d", v.ServerTime, base.Unix())
	}
	// Loading defaults must not create files by itself.
	autoMUSTStat(t, filepath.Join(dataDir, automationFileName), false)

	// Full update: auto enabled at 10:00 with cleanupTime 04:15 and no recorded
	// run today => today's run is pending catch-up, so nextCleanupAt == now.
	v, err := a.UpdateSettings(SettingsPatch{
		Retention:   autoRaw("3"),
		AutoCleanup: autoBoolPtr(true),
		CleanupTime: autoStrPtr("04:15"),
		Notify:      autoBoolPtr(false),
	})
	if err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	if v.Retention != 3 || !v.AutoCleanup || v.CleanupTime != "04:15" || v.Notify {
		t.Fatalf("update not applied: %+v", v)
	}
	if v.NextCleanupAt == nil || *v.NextCleanupAt != base.Unix() {
		t.Fatalf("expected pending catch-up nextCleanupAt=%d, got %v", base.Unix(), v.NextCleanupAt)
	}
	// Before the scheduled time the next run is today's HH:MM local.
	morning := autoLocal(2026, 12, 24, 3, 0, 0)
	a.now = func() time.Time { return morning }
	wantNext := autoLocal(2026, 12, 24, 4, 15, 0).Unix()
	if got := a.Settings(); got.NextCleanupAt == nil || *got.NextCleanupAt != wantNext {
		t.Fatalf("nextCleanupAt=%v want %d", got.NextCleanupAt, wantNext)
	}

	// Atomic persistent file has the documented keys and values.
	raw, err := os.ReadFile(filepath.Join(dataDir, automationFileName))
	if err != nil {
		t.Fatalf("read automation.json: %v", err)
	}
	var fileMap map[string]any
	if err := json.Unmarshal(raw, &fileMap); err != nil {
		t.Fatalf("automation.json is not valid JSON: %v", err)
	}
	if fileMap["retention"] != float64(3) || fileMap["autoCleanup"] != true || fileMap["cleanupTime"] != "04:15" || fileMap["notify"] != false {
		t.Fatalf("persisted settings mismatch: %v", fileMap)
	}

	// Reload in a brand new service instance.
	a2, err := NewAutomation(a.storage, dataDir, a.log)
	if err != nil {
		t.Fatalf("reload NewAutomation: %v", err)
	}
	a2.now = func() time.Time { return morning }
	got := a2.Settings()
	if got.Retention != 3 || !got.AutoCleanup || got.CleanupTime != "04:15" || got.Notify {
		t.Fatalf("settings not persisted: %+v", got)
	}
	if got.NextCleanupAt == nil || *got.NextCleanupAt != wantNext {
		t.Fatalf("reloaded nextCleanupAt=%v want %d", got.NextCleanupAt, wantNext)
	}

	// Partial update: only notify changes.
	a.now = func() time.Time { return base }
	v, err = a.UpdateSettings(SettingsPatch{Notify: autoBoolPtr(true)})
	if err != nil {
		t.Fatalf("partial UpdateSettings: %v", err)
	}
	if v.Retention != 3 || !v.AutoCleanup || v.CleanupTime != "04:15" || !v.Notify {
		t.Fatalf("partial update touched other fields: %+v", v)
	}

	// Invalid patches are rejected atomically and never touch the file.
	before, _ := os.ReadFile(filepath.Join(dataDir, automationFileName))
	invalid := []SettingsPatch{
		{Retention: autoRaw("-1")},
		{Retention: autoRaw("101")},
		{Retention: autoRaw("1.5")},
		{Retention: autoRaw(`"abc"`)},
		{Retention: autoRaw(`"1.5"`)},
		{Retention: autoRaw(`true`)},
		{Retention: autoRaw(`{}`)},
		{Retention: autoRaw(`3`), CleanupTime: autoStrPtr("24:00")},
		{CleanupTime: autoStrPtr("3:30")},
		{CleanupTime: autoStrPtr("12:60")},
		{CleanupTime: autoStrPtr("ab:cd")},
		{CleanupTime: autoStrPtr("")},
		{CleanupTime: autoStrPtr("03:3")},
		{CleanupTime: autoStrPtr("03:30:00")},
		{Notify: autoBoolPtr(false), CleanupTime: autoStrPtr("99:99")},
	}
	for i, p := range invalid {
		if _, err := a.UpdateSettings(p); !errors.Is(err, ErrInvalidSettings) {
			t.Fatalf("invalid patch #%d: err=%v, want ErrInvalidSettings", i, err)
		}
	}
	after, _ := os.ReadFile(filepath.Join(dataDir, automationFileName))
	if !bytes.Equal(before, after) {
		t.Fatalf("rejected patches modified automation.json")
	}
	if got := a.Settings(); got.Retention != 3 || got.CleanupTime != "04:15" || !got.Notify || !got.AutoCleanup {
		t.Fatalf("rejected patches modified in-memory settings: %+v", got)
	}

	// Valid boundaries and lenient retention forms.
	for _, tc := range []struct {
		raw  string
		want int
	}{{"0", 0}, {"1", 1}, {"100", 100}, {`"all"`, 0}, {`"14"`, 14}, {`" 7 "`, 7}, {"0", 0}} {
		v, err := a.UpdateSettings(SettingsPatch{Retention: autoRaw(tc.raw)})
		if err != nil {
			t.Fatalf("retention %s: %v", tc.raw, err)
		}
		if v.Retention != tc.want {
			t.Fatalf("retention %s -> %d want %d", tc.raw, v.Retention, tc.want)
		}
	}
	for _, ct := range []string{"00:00", "23:59", " 04:05 "} {
		if _, err := a.UpdateSettings(SettingsPatch{CleanupTime: autoStrPtr(ct)}); err != nil {
			t.Fatalf("cleanupTime %q: %v", ct, err)
		}
	}
	// null / omitted retention leaves the value unchanged.
	cur := a.Settings().Retention
	if v, err := a.UpdateSettings(SettingsPatch{Retention: autoRaw("null")}); err != nil || v.Retention != cur {
		t.Fatalf("null retention: v=%+v err=%v", v, err)
	}
	if v, err := a.UpdateSettings(SettingsPatch{}); err != nil || v.Retention != cur {
		t.Fatalf("empty patch: v=%+v err=%v", v, err)
	}

	// Disabling auto cleanup removes nextCleanupAt; retention 0 also removes it.
	a.UpdateSettings(SettingsPatch{AutoCleanup: autoBoolPtr(false), Retention: autoRaw("5")})
	if got := a.Settings(); got.NextCleanupAt != nil {
		t.Fatalf("nextCleanupAt should be omitted when autoCleanup=false")
	}
	a.UpdateSettings(SettingsPatch{AutoCleanup: autoBoolPtr(true), Retention: autoRaw("0")})
	if got := a.Settings(); got.NextCleanupAt != nil {
		t.Fatalf("nextCleanupAt should be omitted when retention=0")
	}
}

func TestAutomationSettingsLoadFallbacks(t *testing.T) {
	a, _, _, _, _, dataDir := autoSetup(t)
	// Invalid persisted values fall back to defaults field by field; a valid
	// explicit false/notify=false is respected.
	path := filepath.Join(dataDir, automationFileName)
	if err := os.WriteFile(path, []byte(`{"retention":-5,"autoCleanup":true,"cleanupTime":"99:99","notify":false,"lastAutoRunDate":"not-a-date","lastCleanupState":"bogus","lastCleanupSummary":"old"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := NewAutomation(a.storage, dataDir, a.log)
	if err != nil {
		t.Fatalf("NewAutomation: %v", err)
	}
	v := b.Settings()
	if v.Retention != 7 || !v.AutoCleanup || v.CleanupTime != "03:30" || v.Notify {
		t.Fatalf("fallback settings wrong: %+v", v)
	}
	if v.LastAutoRunDate != "" || v.LastCleanupState != "" || v.LastCleanupSummary != "old" {
		t.Fatalf("invalid status fields not sanitized: %+v", v)
	}

	// Corrupt JSON is ignored and defaults are used; a later update rewrites it.
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := NewAutomation(a.storage, dataDir, a.log)
	if err != nil {
		t.Fatalf("NewAutomation corrupt: %v", err)
	}
	if v := c.Settings(); v.Retention != 7 || v.AutoCleanup || v.CleanupTime != "03:30" || !v.Notify {
		t.Fatalf("defaults after corrupt file wrong: %+v", v)
	}
	if _, err := c.UpdateSettings(SettingsPatch{Retention: autoRaw("4")}); err != nil {
		t.Fatalf("update after corrupt file: %v", err)
	}
	raw, _ := os.ReadFile(path)
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || m["retention"] != float64(4) {
		t.Fatalf("automation.json not rewritten cleanly: %v err=%v", m, err)
	}
}

// ---------------------------------------------------------------------------
// Preview / retention policy
// ---------------------------------------------------------------------------

func TestAutomationPreviewRetentionPolicy(t *testing.T) {
	a, st, _, _, backupRoot, dataDir := autoSetup(t)
	base := autoLocal(2026, 12, 24, 12, 0, 0)
	a.now = func() time.Time { return base }
	ids := autoThreeDeviceFixture(t, backupRoot)
	// Imported/legacy backup outside .guicang-devices must never be touched or
	// reported as a candidate.
	legacyDir := filepath.Join(backupRoot, "LegacyBackup", "old_version")
	if err := os.MkdirAll(legacyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(legacyDir, "end"), nil, 0o644)
	_ = os.WriteFile(filepath.Join(legacyDir, "payload.bin"), bytes.Repeat([]byte("L"), 77), 0o644)

	records := autoScanRecords(t, st)
	byID := map[string]Record{}
	for _, r := range records {
		byID[r.ID] = r
	}
	if len(records) != 11 {
		t.Fatalf("fixture scan got %d records, want 11", len(records))
	}
	sumSizes := func(names ...string) int64 {
		var total int64
		for _, n := range names {
			rec, ok := byID[ids[n]]
			if !ok {
				t.Fatalf("fixture record %q missing from scan", n)
			}
			total += rec.SizeBytes
		}
		return total
	}
	candidateNames := func(p CleanupPreview) []string {
		out := make([]string, 0, len(p.EligibleRecords))
		for _, c := range p.EligibleRecords {
			out = append(out, c.Name)
		}
		return out
	}

	if _, err := a.UpdateSettings(SettingsPatch{Retention: autoRaw("2")}); err != nil {
		t.Fatalf("set retention: %v", err)
	}
	p := a.Preview()
	if p.Retention != 2 || p.GeneratedAt != base.Unix() || p.Selected != "backups" {
		t.Fatalf("preview header wrong: retention=%d generatedAt=%d selected=%q", p.Retention, p.GeneratedAt, p.Selected)
	}
	// PhoneA/all: 4 complete + 1 incomplete -> keep 2 complete, move 2 oldest complete.
	// PhoneA/app: 3 complete -> keep 2, move 1 oldest.
	// PhoneB/all: 2 complete -> keep 2, move 0.
	// PhoneB/app: only incomplete -> move 0.
	wantNames := []string{"20261201_010000", "20261202_010000", "20261201_020000"}
	gotNames := candidateNames(p)
	if strings.Join(gotNames, ",") != strings.Join(wantNames, ",") {
		t.Fatalf("candidates=%v want %v", gotNames, wantNames)
	}
	if p.EligibleCount != 3 || len(p.EligibleRecords) != 3 {
		t.Fatalf("eligibleCount=%d len=%d want 3", p.EligibleCount, len(p.EligibleRecords))
	}
	wantBytes := sumSizes("20261201_010000", "20261202_010000", "20261201_020000")
	if p.EligibleBytes != wantBytes {
		t.Fatalf("eligibleBytes=%d want %d", p.EligibleBytes, wantBytes)
	}
	for _, c := range p.EligibleRecords {
		if c.ID == "" || c.DeviceID == "" || c.DeviceName == "" || c.Kind == "" || c.SizeBytes <= 0 || c.CreatedAt == 0 {
			t.Fatalf("candidate missing fields: %+v", c)
		}
		if c.ID != ids[c.Name] {
			t.Fatalf("candidate id mismatch for %s: %s != %s", c.Name, c.ID, ids[c.Name])
		}
		// Incomplete newest record must never be a candidate.
		if c.Name == "20261205_010000" || c.Name == "20261203_030000" {
			t.Fatalf("incomplete record appeared as candidate: %+v", c)
		}
		// The two newest complete PhoneA/all records are kept.
		if c.Name == "20261203_010000" || c.Name == "20261204_010000" || c.Name == "20261202_020000" || c.Name == "20261203_020000" {
			t.Fatalf("newest N record appeared as candidate: %+v", c)
		}
	}
	if len(p.Groups) != 4 {
		t.Fatalf("groups=%d want 4: %+v", len(p.Groups), p.Groups)
	}
	g := map[string]CleanupGroup{}
	for _, grp := range p.Groups {
		g[grp.DeviceID+"/"+grp.Kind] = grp
	}
	aAll := g["aaaaaaaaaaaa/all"]
	if aAll.Total != 5 || aAll.Complete != 4 || aAll.Incomplete != 1 || aAll.Kept != 2 || aAll.Eligible != 2 {
		t.Fatalf("PhoneA/all group wrong: %+v", aAll)
	}
	if aAll.DeviceName != "PhoneA" || aAll.DeviceDirectory != autoDevA || aAll.KindLabel == "" {
		t.Fatalf("PhoneA/all group metadata wrong: %+v", aAll)
	}
	aApp := g["aaaaaaaaaaaa/app"]
	if aApp.Total != 3 || aApp.Complete != 3 || aApp.Incomplete != 0 || aApp.Kept != 2 || aApp.Eligible != 1 {
		t.Fatalf("PhoneA/app group wrong: %+v", aApp)
	}
	bAll := g["bbbbbbbbbbbb/all"]
	if bAll.Total != 2 || bAll.Complete != 2 || bAll.Kept != 2 || bAll.Eligible != 0 {
		t.Fatalf("PhoneB/all group wrong: %+v", bAll)
	}
	bApp := g["bbbbbbbbbbbb/app"]
	if bApp.Total != 1 || bApp.Complete != 0 || bApp.Incomplete != 1 || bApp.Kept != 0 || bApp.Eligible != 0 {
		t.Fatalf("PhoneB/app group wrong: %+v", bApp)
	}

	// Preview is read-only: no record moved, no trash created, no task written.
	for _, id := range ids {
		rec := byID[id]
		autoMUSTStat(t, autoRecordDir(backupRoot, rec), true)
	}
	_, statErr := os.Lstat(filepath.Join(backupRoot, trashDirName))
	if !os.IsNotExist(statErr) {
		t.Fatalf("preview must not create a trash directory (err=%v)", statErr)
	}
	autoMUSTStat(t, filepath.Join(dataDir, automationTasksFileName), false)
	// Repeated previews are identical and still mutate nothing.
	p2 := a.Preview()
	if fmt.Sprintf("%+v", p) != fmt.Sprintf("%+v", p2) {
		t.Fatalf("preview is not deterministic:\n%+v\n%+v", p, p2)
	}
	autoMUSTStat(t, filepath.Join(backupRoot, trashDirName), false)
	if _, ok := autoRecordByID(t, st, ids["20261201_010000"]); !ok {
		t.Fatalf("preview removed a record")
	}

	// retention=0 means keep all: no candidates, but groups are still reported.
	a.UpdateSettings(SettingsPatch{Retention: autoRaw("0")})
	p = a.Preview()
	if p.EligibleCount != 0 || len(p.EligibleRecords) != 0 || p.EligibleBytes != 0 {
		t.Fatalf("retention=0 produced candidates: %+v", p)
	}
	if p.EligibleRecords == nil || p.Groups == nil || len(p.Groups) != 4 {
		t.Fatalf("preview arrays must be non-nil and groups kept: %+v", p)
	}
	if grp := p.Groups[0]; grp.Eligible != 0 || grp.Kept != grp.Complete {
		t.Fatalf("retention=0 group accounting wrong: %+v", grp)
	}

	// retention larger than any group keeps everything.
	a.UpdateSettings(SettingsPatch{Retention: autoRaw("100")})
	if p = a.Preview(); p.EligibleCount != 0 {
		t.Fatalf("retention=100 produced candidates: %+v", p.EligibleRecords)
	}

	// retention=1: 3 + 2 + 1 + 0 candidates across the four groups.
	a.UpdateSettings(SettingsPatch{Retention: autoRaw("1")})
	p = a.Preview()
	want := []string{"20261201_010000", "20261202_010000", "20261203_010000", "20261201_020000", "20261202_020000", "20261201_030000"}
	if got := candidateNames(p); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("retention=1 candidates=%v want %v", got, want)
	}
	if p.EligibleCount != 6 {
		t.Fatalf("retention=1 eligibleCount=%d want 6", p.EligibleCount)
	}
	// Incomplete records were not counted towards N: PhoneA/all still keeps 1
	// complete record even though the newest record overall is incomplete.
	if grp := p.Groups[0]; grp.Kept != 1 || grp.Eligible != 3 || grp.Incomplete != 1 {
		t.Fatalf("retention=1 PhoneA/all group wrong: %+v", grp)
	}
}

func TestAutomationPreviewTieBreakByName(t *testing.T) {
	a, st, _, _, backupRoot, _ := autoSetup(t)
	a.now = func() time.Time { return autoLocal(2026, 12, 24, 12, 0, 0) }
	idB := autoAddRecord(t, backupRoot, autoDevC, ".AllBackup", "b_old", true, 5)
	idA := autoAddRecord(t, backupRoot, autoDevC, ".AllBackup", "a_old", true, 6)
	// Non timestamp names fall back to directory mtime; force both to the same
	// instant so the name tie-break decides.
	same := time.Date(2025, 6, 1, 8, 0, 0, 0, time.Local)
	for _, dir := range []string{"b_old", "a_old"} {
		p := filepath.Join(backupRoot, devicesDirName, autoDevC, ".AllBackup", dir)
		if err := os.Chtimes(p, same, same); err != nil {
			t.Fatalf("chtimes %s: %v", p, err)
		}
	}
	records := autoScanRecords(t, st)
	if len(records) != 2 || records[0].CreatedAt != records[1].CreatedAt {
		t.Fatalf("tie fixture not set up as expected: %+v", records)
	}
	if _, err := a.UpdateSettings(SettingsPatch{Retention: autoRaw("1")}); err != nil {
		t.Fatal(err)
	}
	p := a.Preview()
	if p.EligibleCount != 1 || len(p.EligibleRecords) != 1 {
		t.Fatalf("expected exactly one candidate, got %+v", p.EligibleRecords)
	}
	if p.EligibleRecords[0].ID != idA || p.EligibleRecords[0].Name != "a_old" {
		t.Fatalf("tie-break should keep the lexicographically greater name b_old; candidate=%+v (idB=%s idA=%s)", p.EligibleRecords[0], idB, idA)
	}
}

// ---------------------------------------------------------------------------
// Cleanup execution
// ---------------------------------------------------------------------------

func TestAutomationRunCleanupMovesOldestToTrash(t *testing.T) {
	a, st, _, _, backupRoot, dataDir := autoSetup(t)
	now := autoLocal(2026, 12, 24, 13, 0, 0)
	a.now = func() time.Time { return now }
	ids := autoThreeDeviceFixture(t, backupRoot)
	if _, err := a.UpdateSettings(SettingsPatch{Retention: autoRaw("2")}); err != nil {
		t.Fatal(err)
	}
	records := autoScanRecords(t, st)
	byID := map[string]Record{}
	for _, r := range records {
		byID[r.ID] = r
	}
	oldA1, oldA2, oldApp := byID[ids["20261201_010000"]], byID[ids["20261202_010000"]], byID[ids["20261201_020000"]]
	incomplete := byID[ids["20261205_010000"]]
	kept := []Record{byID[ids["20261203_010000"]], byID[ids["20261204_010000"]], byID[ids["20261202_020000"]], byID[ids["20261203_020000"]], byID[ids["20261201_030000"]], byID[ids["20261202_030000"]]}
	wantPlanned := oldA1.SizeBytes + oldA2.SizeBytes + oldApp.SizeBytes

	res, err := a.RunCleanup()
	if err != nil {
		t.Fatalf("RunCleanup: %v", err)
	}
	if !res.OK || res.State != "completed" || res.Trigger != "manual" || res.Retention != 2 {
		t.Fatalf("unexpected result header: %+v", res)
	}
	if !strings.HasPrefix(res.TaskID, "cleanup-") || len(res.TaskID) < 12 {
		t.Fatalf("unexpected task id %q", res.TaskID)
	}
	if res.EligibleCount != 3 || res.Moved != 3 || res.Failed != 0 {
		t.Fatalf("counts wrong: eligible=%d moved=%d failed=%d", res.EligibleCount, res.Moved, res.Failed)
	}
	if res.PlannedBytes != wantPlanned || res.MovedBytes != wantPlanned {
		t.Fatalf("bytes wrong: planned=%d moved=%d want %d", res.PlannedBytes, res.MovedBytes, wantPlanned)
	}
	if res.StartedAt != now.Unix() || res.CompletedAt != now.Unix() {
		t.Fatalf("timestamps wrong: started=%d completed=%d want %d", res.StartedAt, res.CompletedAt, now.Unix())
	}
	if res.Error != "" || !strings.Contains(res.Summary, "3 个旧备份") {
		t.Fatalf("summary/error wrong: %q / %q", res.Summary, res.Error)
	}
	if len(res.Results) != 3 {
		t.Fatalf("results=%d want 3", len(res.Results))
	}
	wantMoved := map[string]bool{oldA1.ID: true, oldA2.ID: true, oldApp.ID: true}
	trashIDs := map[string]bool{}
	for _, item := range res.Results {
		if !item.OK || item.TrashID == "" || item.Error != "" || item.SizeBytes <= 0 {
			t.Fatalf("bad item result: %+v", item)
		}
		if !wantMoved[item.ID] {
			t.Fatalf("unexpected record moved: %+v", item)
		}
		trashIDs[item.TrashID] = true
	}
	if len(trashIDs) != 3 {
		t.Fatalf("expected 3 distinct trash ids, got %v", trashIDs)
	}

	// Oldest complete records were moved to trash; kept records and incomplete
	// records remain at their original paths.
	for _, rec := range []Record{oldA1, oldA2, oldApp} {
		autoMUSTStat(t, autoRecordDir(backupRoot, rec), false)
	}
	for _, rec := range append(kept, incomplete) {
		autoMUSTStat(t, autoRecordDir(backupRoot, rec), true)
	}
	autoMUSTStat(t, filepath.Join(backupRoot, trashDirName), true)
	trash := st.ListTrash()
	if trash.Count != 3 || trash.TotalBytes != wantPlanned {
		t.Fatalf("trash view wrong: count=%d bytes=%d want 3/%d", trash.Count, trash.TotalBytes, wantPlanned)
	}
	for _, e := range trash.Entries {
		if e.DeviceID == "" || e.OriginalRelPath == "" || e.Kind == "" {
			t.Fatalf("trash entry missing metadata: %+v", e)
		}
	}
	// Nothing was permanently deleted: payloads are present inside trash.
	for id := range trashIDs {
		autoMUSTStat(t, filepath.Join(backupRoot, trashDirName, id, "record", "payload.bin"), true)
		autoMUSTStat(t, filepath.Join(backupRoot, trashDirName, id, "meta.json"), true)
	}

	// Result is persisted in the cleanup task.
	task := autoMustTask(t, a, res.TaskID)
	if task.Kind != "cleanup" || task.State != "completed" || task.Source != "nas" || task.Title == "" {
		t.Fatalf("cleanup task fields wrong: %+v", task)
	}
	if task.Bytes != res.MovedBytes || task.TotalBytes != res.PlannedBytes || task.Percent != 100 {
		t.Fatalf("cleanup task progress wrong: bytes=%d total=%d percent=%d", task.Bytes, task.TotalBytes, task.Percent)
	}
	if task.CreatedAt != now.Unix() || task.UpdatedAt != now.Unix() || task.CompletedAt != now.Unix() {
		t.Fatalf("cleanup task timestamps wrong: %+v", task)
	}
	if task.Summary != res.Summary || task.Error != "" || len(task.Results) != 3 {
		t.Fatalf("cleanup task detail wrong: %+v", task)
	}
	if task.RecordID != "" || task.DeviceID != "" {
		t.Fatalf("cleanup task must not be tied to a record/device: %+v", task)
	}

	// Settings status is updated; manual runs must not set lastAutoRunDate.
	sv := a.Settings()
	if sv.LastCleanupAt != now.Unix() || sv.LastCleanupState != "completed" || sv.LastCleanupSummary != res.Summary {
		t.Fatalf("settings status wrong after run: %+v", sv)
	}
	if sv.LastAutoRunDate != "" {
		t.Fatalf("manual run must not record lastAutoRunDate: %q", sv.LastAutoRunDate)
	}
	if sv.NextCleanupAt != nil {
		t.Fatalf("autoCleanup is false; nextCleanupAt must be nil")
	}

	// Preview after cleanup: nothing eligible; trash still holds the 3 versions.
	if p := a.Preview(); p.EligibleCount != 0 {
		t.Fatalf("preview after cleanup still has candidates: %+v", p.EligibleRecords)
	}
	if st.ListTrash().Count != 3 {
		t.Fatalf("trash count changed unexpectedly after preview")
	}

	// Task list: 8 remaining records -> 8 backup tasks + 1 cleanup task.
	view := a.Tasks()
	if len(view.Tasks) != 9 {
		t.Fatalf("tasks after cleanup=%d want 9: %+v", len(view.Tasks), view.Tasks)
	}
	if view.Counts["total"] != 9 || view.Counts["completed"] != 7 || view.Counts["receiving"] != 2 || view.Counts["active"] != 2 || view.Counts["terminal"] != 7 {
		t.Fatalf("task counts wrong: %v", view.Counts)
	}
	if n := len(autoCleanupTasks(view)); n != 1 {
		t.Fatalf("cleanup task count=%d want 1", n)
	}

	// Files on disk: automation.json and tasks.json persisted.
	rawSettings, err := os.ReadFile(filepath.Join(dataDir, automationFileName))
	if err != nil {
		t.Fatalf("read automation.json: %v", err)
	}
	var sm map[string]any
	if err := json.Unmarshal(rawSettings, &sm); err != nil {
		t.Fatalf("automation.json invalid: %v", err)
	}
	if sm["lastCleanupAt"] != float64(now.Unix()) || sm["lastCleanupState"] != "completed" || sm["lastCleanupSummary"] != res.Summary || sm["retention"] != float64(2) {
		t.Fatalf("automation.json status mismatch: %v", sm)
	}
	if _, ok := sm["lastAutoRunDate"]; ok {
		t.Fatalf("manual run persisted lastAutoRunDate: %v", sm)
	}
	rawTasks, err := os.ReadFile(filepath.Join(dataDir, automationTasksFileName))
	if err != nil {
		t.Fatalf("read tasks.json: %v", err)
	}
	var tf automationTasksFile
	if err := json.Unmarshal(rawTasks, &tf); err != nil {
		t.Fatalf("tasks.json invalid: %v", err)
	}
	if tf.Version != automationTasksFileVersion || len(tf.Tasks) != 9 || len(tf.DismissedRecords) != 0 {
		t.Fatalf("tasks.json content mismatch: version=%d tasks=%d dismissed=%d", tf.Version, len(tf.Tasks), len(tf.DismissedRecords))
	}

	// Reload in a fresh instance: settings and task history survive.
	a2, err := NewAutomation(st, dataDir, a.log)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	a2.now = func() time.Time { return now }
	if got := a2.Settings(); got.LastCleanupAt != now.Unix() || got.LastCleanupState != "completed" || got.LastCleanupSummary != res.Summary {
		t.Fatalf("reloaded settings status wrong: %+v", got)
	}
	t2, ok := a2.TaskByID(res.TaskID)
	if !ok || t2.State != "completed" || t2.Bytes != res.MovedBytes || len(t2.Results) != 3 {
		t.Fatalf("reloaded cleanup task wrong: ok=%v task=%+v", ok, t2)
	}
	view2 := a2.Tasks()
	if len(view2.Tasks) != 9 {
		t.Fatalf("reloaded task view=%d want 9", len(view2.Tasks))
	}
	for _, task := range view2.Tasks {
		if task.Kind == "cleanup" && task.ID != res.TaskID {
			t.Fatalf("unexpected extra cleanup task: %+v", task)
		}
	}

	// Explicit run with nothing eligible still records a completed cleanup task,
	// moves nothing and does not touch the recycle bin.
	res2, err := a.RunCleanup()
	if err != nil {
		t.Fatalf("second RunCleanup: %v", err)
	}
	if res2.State != "completed" || !res2.OK || res2.Moved != 0 || res2.Failed != 0 || res2.EligibleCount != 0 || res2.TaskID == "" || res2.TaskID == res.TaskID {
		t.Fatalf("no-op manual run result wrong: %+v", res2)
	}
	if res2.Summary != "没有需要清理的旧备份" || res2.MovedBytes != 0 || res2.PlannedBytes != 0 || len(res2.Results) != 0 || res2.Error != "" {
		t.Fatalf("no-op manual run detail wrong: %+v", res2)
	}
	if res2.Results == nil || res2.Warnings == nil {
		t.Fatalf("result arrays must be non-nil: %+v", res2)
	}
	task2 := autoMustTask(t, a, res2.TaskID)
	if task2.Kind != "cleanup" || task2.State != "completed" || task2.Bytes != 0 || task2.TotalBytes != 0 || task2.Percent != 100 || task2.Summary != res2.Summary {
		t.Fatalf("no-op manual task wrong: %+v", task2)
	}
	if st.ListTrash().Count != 3 {
		t.Fatalf("no-op run altered the recycle bin")
	}
	if sv := a.Settings(); sv.LastCleanupSummary != res2.Summary || sv.LastCleanupAt != now.Unix() || sv.LastAutoRunDate != "" {
		t.Fatalf("settings after no-op manual run wrong: %+v", sv)
	}
	if n := len(autoCleanupTasks(a.Tasks())); n != 2 {
		t.Fatalf("expected 2 cleanup history entries, got %d", n)
	}
}

func TestAutomationRunCleanupFailureModes(t *testing.T) {
	t.Run("partial when one record disappears", func(t *testing.T) {
		a, st, _, _, backupRoot, _ := autoSetup(t)
		now := autoLocal(2026, 12, 24, 13, 0, 0)
		a.now = func() time.Time { return now }
		autoThreeDeviceFixture(t, backupRoot)
		if _, err := a.UpdateSettings(SettingsPatch{Retention: autoRaw("1")}); err != nil {
			t.Fatal(err)
		}
		byID := map[string]Record{}
		for _, r := range autoScanRecords(t, st) {
			byID[r.ID] = r
		}
		// Candidates for PhoneA/all with retention 1 are the 3 oldest complete
		// records; delete the middle one from disk right before the move.
		var vanishedID string
		var hookTaskID string
		a.beforeTrashHook = func(taskID string, recordIDs []string) {
			hookTaskID = taskID
			// While running, deleting the task must be refused.
			if derr := a.DeleteTask(taskID); !errors.Is(derr, ErrTaskNotTerminal) {
				t.Errorf("DeleteTask(running cleanup) err=%v, want ErrTaskNotTerminal", derr)
			}
			vanishedID = recordIDs[1]
			rel, derr := decodeRecordID(vanishedID)
			if derr != nil {
				t.Fatalf("decode vanished id: %v", derr)
			}
			if rerr := os.RemoveAll(filepath.Join(backupRoot, filepath.FromSlash(rel))); rerr != nil {
				t.Fatalf("remove record for partial test: %v", rerr)
			}
		}
		res, err := a.RunCleanup()
		if err != nil {
			t.Fatalf("RunCleanup partial: %v", err)
		}
		if res.State != "partial" || res.OK || res.Moved != 5 || res.Failed != 1 || res.EligibleCount != 6 {
			t.Fatalf("partial result wrong: %+v", res)
		}
		if res.TaskID != hookTaskID || res.Error == "" || !strings.Contains(res.Summary, "已移入回收站 5 个旧备份") || !strings.Contains(res.Summary, "1 个失败") {
			t.Fatalf("partial summary/task wrong: task=%q hook=%q summary=%q error=%q", res.TaskID, hookTaskID, res.Summary, res.Error)
		}
		if len(res.Results) != 6 {
			t.Fatalf("partial results=%d want 6", len(res.Results))
		}
		vanishedItem, ok := func() (CleanupItemResult, bool) {
			for _, it := range res.Results {
				if it.ID == vanishedID {
					return it, true
				}
			}
			return CleanupItemResult{}, false
		}()
		if !ok || vanishedItem.OK || vanishedItem.Error == "" {
			t.Fatalf("vanished record should be an explicit failed item: %+v", vanishedItem)
		}
		wantMovedBytes := res.PlannedBytes - byID[vanishedID].SizeBytes
		if res.MovedBytes != wantMovedBytes {
			t.Fatalf("movedBytes=%d want %d", res.MovedBytes, wantMovedBytes)
		}
		if st.ListTrash().Count != 5 {
			t.Fatalf("trash count=%d want 5", st.ListTrash().Count)
		}
		task := autoMustTask(t, a, res.TaskID)
		if task.State != "partial" || task.Error == "" || task.Bytes != res.MovedBytes || task.TotalBytes != res.PlannedBytes || task.Percent <= 0 || task.Percent >= 100 {
			t.Fatalf("partial task wrong: %+v", task)
		}
		if !strings.Contains(task.Summary, "1 个失败") || len(task.Results) != 6 || task.CompletedAt != now.Unix() {
			t.Fatalf("partial task detail wrong: %+v", task)
		}
		sv := a.Settings()
		if sv.LastCleanupState != "partial" || sv.LastCleanupAt != now.Unix() || sv.LastAutoRunDate != "" {
			t.Fatalf("settings after partial wrong: %+v", sv)
		}
		// The task is terminal and can be deleted; the history entry goes away
		// but files (including trash) remain.
		if err := a.DeleteTask(res.TaskID); err != nil {
			t.Fatalf("delete partial cleanup task: %v", err)
		}
		if _, ok := a.TaskByID(res.TaskID); ok {
			t.Fatalf("deleted cleanup task still present")
		}
		if st.ListTrash().Count != 5 {
			t.Fatalf("deleting cleanup history touched trash")
		}
	})

	t.Run("failed when nothing can be moved, then retry succeeds", func(t *testing.T) {
		a, st, _, _, backupRoot, dataDir := autoSetup(t)
		now := autoLocal(2026, 12, 24, 13, 0, 0)
		a.now = func() time.Time { return now }
		autoThreeDeviceFixture(t, backupRoot)
		if _, err := a.UpdateSettings(SettingsPatch{Retention: autoRaw("1")}); err != nil {
			t.Fatal(err)
		}
		// A regular file where the trash directory should be makes every
		// TrashRecords item fail (ensureTrashDir -> ErrUnsafePath) while the
		// top-level call still returns per-item results. No record is moved.
		blocker := filepath.Join(backupRoot, trashDirName)
		if err := os.WriteFile(blocker, []byte("not a directory"), 0o644); err != nil {
			t.Fatal(err)
		}
		res, err := a.RunCleanup()
		if err != nil {
			t.Fatalf("RunCleanup failed-all: %v", err)
		}
		if res.State != "failed" || res.OK || res.Moved != 0 || res.Failed != 6 || res.EligibleCount != 6 {
			t.Fatalf("failed-all result wrong: state=%s moved=%d failed=%d eligible=%d", res.State, res.Moved, res.Failed, res.EligibleCount)
		}
		if res.MovedBytes != 0 || res.PlannedBytes <= 0 || res.Error == "" || !strings.HasPrefix(res.Summary, "清理失败：") {
			t.Fatalf("failed-all summary wrong: %+v", res)
		}
		if len(res.Results) != 6 {
			t.Fatalf("failed-all results=%d want 6", len(res.Results))
		}
		for _, it := range res.Results {
			if it.OK || it.Error == "" || it.TrashID != "" {
				t.Fatalf("item should be failed: %+v", it)
			}
		}
		// No candidate record was moved or removed.
		for _, r := range autoScanRecords(t, st) {
			if r.Name == "20261201_010000" || r.Name == "20261202_010000" || r.Name == "20261203_010000" {
				autoMUSTStat(t, autoRecordDir(backupRoot, r), true)
			}
		}
		task := autoMustTask(t, a, res.TaskID)
		if task.State != "failed" || task.Bytes != 0 || task.Percent != 0 || task.TotalBytes != res.PlannedBytes || task.Error == "" || task.Summary != res.Summary || len(task.Results) != 6 {
			t.Fatalf("failed cleanup task wrong: %+v", task)
		}
		if sv := a.Settings(); sv.LastCleanupState != "failed" || sv.LastCleanupAt != now.Unix() {
			t.Fatalf("settings after failed run wrong: %+v", sv)
		}
		// A failed task cannot be cancelled (already terminal) but can be retried.
		if _, err := a.TaskAction(res.TaskID, "cancel"); !errors.Is(err, ErrTaskState) {
			t.Fatalf("cancel failed task: err=%v want ErrTaskState", err)
		}

		// Fix the trash blocker, advance the clock, retry: same task id, new
		// completion time, same createdAt, all candidates moved.
		if err := os.Remove(blocker); err != nil {
			t.Fatal(err)
		}
		later := now.Add(10 * time.Minute)
		a.now = func() time.Time { return later }
		retried, err := a.TaskAction(res.TaskID, "retry")
		if err != nil {
			t.Fatalf("retry failed cleanup: %v", err)
		}
		if retried.ID != res.TaskID || retried.State != "completed" || retried.CreatedAt != now.Unix() || retried.CompletedAt != later.Unix() || retried.UpdatedAt != later.Unix() {
			t.Fatalf("retried task identity/timestamps wrong: %+v", retried)
		}
		if retried.Bytes != res.PlannedBytes || retried.TotalBytes != res.PlannedBytes || retried.Percent != 100 || retried.Error != "" || len(retried.Results) != 6 {
			t.Fatalf("retried task progress wrong: %+v", retried)
		}
		for _, it := range retried.Results {
			if !it.OK || it.TrashID == "" {
				t.Fatalf("retried item not ok: %+v", it)
			}
		}
		if st.ListTrash().Count != 6 {
			t.Fatalf("trash after retry=%d want 6", st.ListTrash().Count)
		}
		if sv := a.Settings(); sv.LastCleanupState != "completed" || sv.LastCleanupAt != later.Unix() || sv.LastAutoRunDate != "" {
			t.Fatalf("settings after retry wrong: %+v", sv)
		}
		// The retried task is now completed: a second retry is a state error.
		if _, err := a.TaskAction(res.TaskID, "retry"); !errors.Is(err, ErrTaskState) {
			t.Fatalf("retry completed cleanup: err=%v want ErrTaskState", err)
		}
		// It is terminal, so deleting the history entry is allowed and sticks.
		if err := a.DeleteTask(res.TaskID); err != nil {
			t.Fatalf("delete retried cleanup task: %v", err)
		}
		if n := len(autoCleanupTasks(a.Tasks())); n != 0 {
			t.Fatalf("cleanup task resurrected after delete: %d", n)
		}
		_ = dataDir
	})

	t.Run("failed when the selected root is unreachable during the run", func(t *testing.T) {
		a, _, _, _, backupRoot, _ := autoSetup(t)
		now := autoLocal(2026, 12, 24, 13, 0, 0)
		a.now = func() time.Time { return now }
		autoThreeDeviceFixture(t, backupRoot)
		if _, err := a.UpdateSettings(SettingsPatch{Retention: autoRaw("1")}); err != nil {
			t.Fatal(err)
		}
		a.beforeTrashHook = func(taskID string, recordIDs []string) {
			if rerr := os.RemoveAll(backupRoot); rerr != nil {
				t.Fatalf("remove root: %v", rerr)
			}
		}
		res, err := a.RunCleanup()
		if err != nil {
			t.Fatalf("RunCleanup unreachable root: %v", err)
		}
		if res.State != "failed" || res.OK || res.Moved != 0 || res.Failed != 6 || res.Error == "" || len(res.Results) != 6 {
			t.Fatalf("unreachable-root result wrong: %+v", res)
		}
		for _, it := range res.Results {
			if it.OK || it.Error == "" {
				t.Fatalf("unreachable-root item should fail: %+v", it)
			}
		}
		task := autoMustTask(t, a, res.TaskID)
		if task.State != "failed" || task.Error == "" || task.Bytes != 0 || len(task.Results) != 6 || task.CompletedAt != now.Unix() {
			t.Fatalf("unreachable-root task wrong: %+v", task)
		}
		autoMUSTStat(t, filepath.Join(backupRoot, trashDirName), false)
	})

	t.Run("cancel while running keeps moves and task cancelled", func(t *testing.T) {
		a, st, _, _, backupRoot, _ := autoSetup(t)
		now := autoLocal(2026, 12, 24, 13, 0, 0)
		a.now = func() time.Time { return now }
		autoThreeDeviceFixture(t, backupRoot)
		if _, err := a.UpdateSettings(SettingsPatch{Retention: autoRaw("2")}); err != nil {
			t.Fatal(err)
		}
		var hookTaskID string
		var deleteErr, cancelErr error
		var cancelled Task
		a.beforeTrashHook = func(taskID string, recordIDs []string) {
			hookTaskID = taskID
			deleteErr = a.DeleteTask(taskID)
			cancelled, cancelErr = a.TaskAction(taskID, "cancel")
		}
		res, err := a.RunCleanup()
		if err != nil {
			t.Fatalf("RunCleanup cancel-in-flight: %v", err)
		}
		if hookTaskID == "" || res.TaskID != hookTaskID {
			t.Fatalf("hook/task id mismatch: hook=%q res=%q", hookTaskID, res.TaskID)
		}
		if !errors.Is(deleteErr, ErrTaskNotTerminal) {
			t.Fatalf("DeleteTask while running: err=%v want ErrTaskNotTerminal", deleteErr)
		}
		if cancelErr != nil {
			t.Fatalf("cancel running cleanup: %v", cancelErr)
		}
		if cancelled.State != "cancelled" || cancelled.PreviousState != "running" || cancelled.CompletedAt == 0 {
			t.Fatalf("cancel response wrong: %+v", cancelled)
		}
		// The in-flight moves still happened (to trash, recoverable) and the
		// task stays cancelled with its audit data filled in.
		if res.State != "cancelled" || res.OK || res.Moved != 3 || res.Failed != 0 || res.MovedBytes <= 0 {
			t.Fatalf("cancelled run result wrong: %+v", res)
		}
		if !strings.HasPrefix(res.Summary, "任务已取消；") || len(res.Results) != 3 {
			t.Fatalf("cancelled run summary/results wrong: %q / %d", res.Summary, len(res.Results))
		}
		for _, it := range res.Results {
			if !it.OK || it.TrashID == "" {
				t.Fatalf("cancelled run item should still be moved: %+v", it)
			}
		}
		if st.ListTrash().Count != 3 {
			t.Fatalf("trash after cancelled run=%d want 3", st.ListTrash().Count)
		}
		task := autoMustTask(t, a, res.TaskID)
		if task.State != "cancelled" || task.Bytes != res.MovedBytes || task.TotalBytes != res.PlannedBytes || task.Percent != 100 || len(task.Results) != 3 {
			t.Fatalf("cancelled task audit data wrong: %+v", task)
		}
		if !strings.HasPrefix(task.Summary, "任务已取消；") || task.CompletedAt != now.Unix() || task.UpdatedAt != now.Unix() {
			t.Fatalf("cancelled task summary/timestamps wrong: %+v", task)
		}
		sv := a.Settings()
		if sv.LastCleanupState != "cancelled" || sv.LastCleanupAt != now.Unix() || sv.LastCleanupSummary != res.Summary {
			t.Fatalf("settings after cancelled run wrong: %+v", sv)
		}

		// A cancelled cleanup task may be retried. It runs again (now with
		// nothing eligible) and ends completed with the same id.
		later := now.Add(5 * time.Minute)
		a.now = func() time.Time { return later }
		retried, err := a.TaskAction(res.TaskID, "retry")
		if err != nil {
			t.Fatalf("retry cancelled cleanup: %v", err)
		}
		if retried.ID != res.TaskID || retried.State != "completed" || retried.PreviousState != "" || retried.CompletedAt != later.Unix() {
			t.Fatalf("retry of cancelled cleanup wrong: %+v", retried)
		}
		if retried.Summary != "没有需要清理的旧备份" || retried.Bytes != 0 || retried.TotalBytes != 0 || retried.Percent != 100 || len(retried.Results) != 0 {
			t.Fatalf("retry of cancelled cleanup detail wrong: %+v", retried)
		}
		if st.ListTrash().Count != 3 {
			t.Fatalf("retry moved more records than expected: %d", st.ListTrash().Count)
		}
		// Completed cleanup: cancel and retry are both invalid now.
		if _, err := a.TaskAction(res.TaskID, "cancel"); !errors.Is(err, ErrTaskState) {
			t.Fatalf("cancel completed cleanup: err=%v want ErrTaskState", err)
		}
		if _, err := a.TaskAction(res.TaskID, "retry"); !errors.Is(err, ErrTaskState) {
			t.Fatalf("retry completed cleanup: err=%v want ErrTaskState", err)
		}
	})
}

// ---------------------------------------------------------------------------
// Automatic cleanup scheduling
// ---------------------------------------------------------------------------

func TestAutomationAutoCleanupDueAndCatchUp(t *testing.T) {
	a, st, _, _, backupRoot, _ := autoSetup(t)
	var mu sync.Mutex
	cur := autoLocal(2026, 12, 24, 3, 0, 0)
	setClock := func(now time.Time) {
		mu.Lock()
		cur = now
		mu.Unlock()
	}
	a.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return cur
	}
	autoThreeDeviceFixture(t, backupRoot)
	if _, err := a.UpdateSettings(SettingsPatch{Retention: autoRaw("2"), AutoCleanup: autoBoolPtr(true), CleanupTime: autoStrPtr("03:30")}); err != nil {
		t.Fatal(err)
	}
	cleanupCount := func() int { return len(autoCleanupTasks(a.Tasks())) }

	// 03:00: before the scheduled time -> no automatic run, next = today 03:30.
	t0 := autoLocal(2026, 12, 24, 3, 0, 0)
	setClock(t0)
	if sv := a.Settings(); sv.NextCleanupAt == nil || *sv.NextCleanupAt != autoLocal(2026, 12, 24, 3, 30, 0).Unix() {
		t.Fatalf("03:00 nextCleanupAt=%v want 03:30", sv.NextCleanupAt)
	}
	a.runSchedulerTick(t0)
	if cleanupCount() != 0 {
		t.Fatalf("auto cleanup ran before scheduled time")
	}
	if sv := a.Settings(); sv.LastAutoRunDate != "" || sv.LastCleanupAt != 0 {
		t.Fatalf("tick before schedule recorded a run: %+v", sv)
	}
	if st.ListTrash().Count != 0 {
		t.Fatalf("tick before schedule moved records")
	}

	// 03:29:59: still not due.
	setClock(autoLocal(2026, 12, 24, 3, 29, 59))
	a.runSchedulerTick(autoLocal(2026, 12, 24, 3, 29, 59))
	if cleanupCount() != 0 || st.ListTrash().Count != 0 {
		t.Fatalf("auto cleanup ran at 03:29:59")
	}

	// 03:30:00 sharp: due. Moves the 2 oldest PhoneA/all records plus the
	// oldest PhoneA/app record (3 total), records a
	// completed cleanup task and today's lastAutoRunDate.
	due := autoLocal(2026, 12, 24, 3, 30, 0)
	setClock(due)
	a.runSchedulerTick(due)
	if st.ListTrash().Count != 3 {
		t.Fatalf("auto cleanup at 03:30 moved %d records, want 3", st.ListTrash().Count)
	}
	view := a.Tasks()
	cleanups := autoCleanupTasks(view)
	if len(cleanups) != 1 {
		t.Fatalf("auto cleanup tasks=%d want 1", len(cleanups))
	}
	ct := cleanups[0]
	if ct.State != "completed" || ct.Source != "nas" || ct.Kind != "cleanup" || ct.Bytes <= 0 || ct.TotalBytes != ct.Bytes || ct.Percent != 100 || ct.CreatedAt != due.Unix() || ct.CompletedAt != due.Unix() {
		t.Fatalf("auto cleanup task wrong: %+v", ct)
	}
	sv := a.Settings()
	if sv.LastAutoRunDate != "2026-12-24" || sv.LastCleanupState != "completed" || sv.LastCleanupAt != due.Unix() || !strings.Contains(sv.LastCleanupSummary, "3 个旧备份") {
		t.Fatalf("settings after auto run wrong: %+v", sv)
	}
	wantNext := autoLocal(2026, 12, 25, 3, 30, 0).Unix()
	if sv.NextCleanupAt == nil || *sv.NextCleanupAt != wantNext {
		t.Fatalf("after auto run nextCleanupAt=%v want %d", sv.NextCleanupAt, wantNext)
	}
	if sv := a.Settings(); sv.NextCleanupAt == nil || *sv.NextCleanupAt != wantNext {
		t.Fatalf("same instant after run nextCleanupAt=%v want %d", sv.NextCleanupAt, wantNext)
	}

	// Same day later: never runs twice, even if new candidates appear.
	autoAddRecord(t, backupRoot, autoDevB, ".AppBackup", "20261224_090000", true, 30) // PhoneB/app now has 1 complete (incomplete one ignored)
	autoAddRecord(t, backupRoot, autoDevB, ".AppBackup", "20261224_100000", true, 31) // and 2 complete -> with retention 2 nothing eligible
	autoAddRecord(t, backupRoot, autoDevB, ".AppBackup", "20261224_110000", true, 32) // 3 complete -> 1 eligible
	for _, at := range []time.Time{autoLocal(2026, 12, 24, 3, 30, 1), autoLocal(2026, 12, 24, 12, 0, 0), autoLocal(2026, 12, 24, 23, 59, 59)} {
		setClock(at)
		a.runSchedulerTick(at)
	}
	if got := len(autoCleanupTasks(a.Tasks())); got != 1 {
		t.Fatalf("automatic cleanup ran more than once on the same day: %d", got)
	}
	if st.ListTrash().Count != 3 {
		t.Fatalf("same-day extra auto runs moved records: %d", st.ListTrash().Count)
	}
	if sv := a.Settings(); sv.NextCleanupAt == nil || *sv.NextCleanupAt != wantNext {
		t.Fatalf("same day nextCleanupAt=%v want %d", sv.NextCleanupAt, wantNext)
	}

	// Next day 02:00: before 03:30 -> nothing; next is today 03:30.
	day2 := autoLocal(2026, 12, 25, 2, 0, 0)
	setClock(day2)
	if sv := a.Settings(); sv.NextCleanupAt == nil || *sv.NextCleanupAt != autoLocal(2026, 12, 25, 3, 30, 0).Unix() {
		t.Fatalf("day2 02:00 nextCleanupAt=%v", sv.NextCleanupAt)
	}
	a.runSchedulerTick(day2)
	if got := len(autoCleanupTasks(a.Tasks())); got != 1 || st.ListTrash().Count != 3 {
		t.Fatalf("auto cleanup ran before schedule on day 2")
	}
	// Day 2 03:30:05 -> runs; PhoneB/app now has 3 complete so oldest is moved.
	day2Due := autoLocal(2026, 12, 25, 3, 30, 5)
	setClock(day2Due)
	a.runSchedulerTick(day2Due)
	if st.ListTrash().Count != 4 {
		t.Fatalf("day2 auto cleanup trash=%d want 4", st.ListTrash().Count)
	}
	if got := len(autoCleanupTasks(a.Tasks())); got != 2 {
		t.Fatalf("day2 cleanup tasks=%d want 2", got)
	}
	if sv := a.Settings(); sv.LastAutoRunDate != "2026-12-25" || sv.LastCleanupAt != day2Due.Unix() {
		t.Fatalf("day2 settings wrong: %+v", sv)
	}

	// Day 3 15:00: scheduled time missed (app was off) -> catch up ONCE.
	// Add enough new complete records for candidates to exist.
	autoAddRecord(t, backupRoot, autoDevA, ".AppBackup", "20261226_100000", true, 40)
	autoAddRecord(t, backupRoot, autoDevA, ".AppBackup", "20261226_110000", true, 41)
	// PhoneA/app currently has 2 complete (20261202_020000, 20261203_020000) kept
	// from retention 2 + 2 new = 4 -> 2 eligible.
	day3 := autoLocal(2026, 12, 26, 15, 0, 0)
	setClock(day3)
	if sv := a.Settings(); sv.NextCleanupAt == nil || *sv.NextCleanupAt != day3.Unix() {
		t.Fatalf("pending catch-up nextCleanupAt=%v want now=%d", sv.NextCleanupAt, day3.Unix())
	}
	a.runSchedulerTick(day3)
	if st.ListTrash().Count != 6 {
		t.Fatalf("day3 catch-up trash=%d want 6", st.ListTrash().Count)
	}
	if got := len(autoCleanupTasks(a.Tasks())); got != 3 {
		t.Fatalf("day3 catch-up cleanup tasks=%d want 3", got)
	}
	sv = a.Settings()
	if sv.LastAutoRunDate != "2026-12-26" || sv.LastCleanupAt != day3.Unix() || sv.LastCleanupState != "completed" {
		t.Fatalf("day3 settings wrong: %+v", sv)
	}
	if sv.NextCleanupAt == nil || *sv.NextCleanupAt != autoLocal(2026, 12, 27, 3, 30, 0).Unix() {
		t.Fatalf("day3 nextCleanupAt=%v want day4 03:30", sv.NextCleanupAt)
	}
	// Another tick later that day must not run again.
	later := day3.Add(10 * time.Minute)
	setClock(later)
	a.runSchedulerTick(later)
	if got := len(autoCleanupTasks(a.Tasks())); got != 3 || st.ListTrash().Count != 6 {
		t.Fatalf("catch-up ran more than once on day3")
	}
	// 03:30:00 was covered on day1/day2; early-morning boundary: next day 03:29:59 no run.
	day4Early := autoLocal(2026, 12, 27, 3, 29, 59)
	setClock(day4Early)
	a.runSchedulerTick(day4Early)
	if got := len(autoCleanupTasks(a.Tasks())); got != 3 {
		t.Fatalf("day4 early tick ran auto cleanup: %d", got)
	}
	day4Due := autoLocal(2026, 12, 27, 3, 30, 0)
	setClock(day4Due)
	a.runSchedulerTick(day4Due)
	if sv := a.Settings(); sv.LastAutoRunDate != "2026-12-27" {
		t.Fatalf("day4 auto run not recorded: %+v", sv)
	}
}

func TestAutomationAutoCleanupDefaultsOffAndZeroCandidates(t *testing.T) {
	t.Run("disabled by default never runs", func(t *testing.T) {
		a, st, _, _, backupRoot, _ := autoSetup(t)
		now := autoLocal(2026, 12, 24, 4, 0, 0)
		a.now = func() time.Time { return now }
		autoThreeDeviceFixture(t, backupRoot)
		// Default retention is 7; set retention 2 so candidates exist, but leave
		// autoCleanup at its default (false).
		if _, err := a.UpdateSettings(SettingsPatch{Retention: autoRaw("2")}); err != nil {
			t.Fatal(err)
		}
		sv := a.Settings()
		if sv.AutoCleanup || sv.NextCleanupAt != nil {
			t.Fatalf("autoCleanup should default to false with no next run: %+v", sv)
		}
		for _, at := range []time.Time{autoLocal(2026, 12, 24, 4, 0, 0), autoLocal(2026, 12, 24, 23, 59, 0), autoLocal(2026, 12, 25, 4, 0, 0)} {
			a.runSchedulerTick(at)
		}
		if got := len(autoCleanupTasks(a.Tasks())); got != 0 {
			t.Fatalf("auto cleanup ran while disabled: %d", got)
		}
		if st.ListTrash().Count != 0 {
			t.Fatalf("auto cleanup moved records while disabled")
		}
		sv = a.Settings()
		if sv.LastAutoRunDate != "" || sv.LastCleanupAt != 0 || sv.LastCleanupState != "" {
			t.Fatalf("disabled scheduler recorded a run: %+v", sv)
		}
	})

	t.Run("enabled with zero candidates records status without creating a task", func(t *testing.T) {
		a, st, _, _, backupRoot, _ := autoSetup(t)
		now := autoLocal(2026, 12, 24, 4, 0, 0)
		a.now = func() time.Time { return now }
		// Only 2 complete PhoneA/all records and retention 2 -> nothing eligible.
		autoAddRecord(t, backupRoot, autoDevA, ".AllBackup", "20261201_010000", true, 10)
		autoAddRecord(t, backupRoot, autoDevA, ".AllBackup", "20261202_010000", true, 20)
		if _, err := a.UpdateSettings(SettingsPatch{Retention: autoRaw("2"), AutoCleanup: autoBoolPtr(true), CleanupTime: autoStrPtr("03:30")}); err != nil {
			t.Fatal(err)
		}
		a.runSchedulerTick(now)
		view := a.Tasks()
		if got := len(autoCleanupTasks(view)); got != 0 {
			t.Fatalf("zero-candidate auto run created %d cleanup tasks, want 0", got)
		}
		if len(view.Tasks) != 2 {
			t.Fatalf("backup tasks=%d want 2", len(view.Tasks))
		}
		if st.ListTrash().Count != 0 {
			t.Fatalf("zero-candidate auto run touched trash")
		}
		sv := a.Settings()
		if sv.LastAutoRunDate != "2026-12-24" || sv.LastCleanupState != "completed" || sv.LastCleanupAt != now.Unix() || sv.LastCleanupSummary != "没有需要清理的旧备份" {
			t.Fatalf("zero-candidate auto status wrong: %+v", sv)
		}
		if sv.NextCleanupAt == nil || *sv.NextCleanupAt != autoLocal(2026, 12, 25, 3, 30, 0).Unix() {
			t.Fatalf("zero-candidate nextCleanupAt=%v want tomorrow 03:30", sv.NextCleanupAt)
		}
		// A second tick the same day does nothing and creates no task.
		a.runSchedulerTick(now.Add(time.Hour))
		if got := len(autoCleanupTasks(a.Tasks())); got != 0 {
			t.Fatalf("zero-candidate auto run repeated: %d", got)
		}
		if sv := a.Settings(); sv.LastAutoRunDate != "2026-12-24" || sv.LastCleanupAt != now.Unix() {
			t.Fatalf("second tick changed auto status: %+v", sv)
		}
	})

	t.Run("retention zero keeps everything even with auto enabled", func(t *testing.T) {
		a, st, _, _, backupRoot, _ := autoSetup(t)
		now := autoLocal(2026, 12, 24, 12, 0, 0)
		a.now = func() time.Time { return now }
		autoThreeDeviceFixture(t, backupRoot)
		if _, err := a.UpdateSettings(SettingsPatch{Retention: autoRaw("0"), AutoCleanup: autoBoolPtr(true), CleanupTime: autoStrPtr("00:00")}); err != nil {
			t.Fatal(err)
		}
		if sv := a.Settings(); sv.NextCleanupAt != nil {
			t.Fatalf("retention=0 should have no nextCleanupAt, got %v", *sv.NextCleanupAt)
		}
		a.runSchedulerTick(now)
		if st.ListTrash().Count != 0 || len(autoCleanupTasks(a.Tasks())) != 0 {
			t.Fatalf("retention=0 auto cleanup moved records or created tasks")
		}
		sv := a.Settings()
		if sv.LastAutoRunDate != "" || sv.LastCleanupAt != 0 || sv.LastCleanupState != "" {
			t.Fatalf("retention=0 auto tick recorded a run: %+v", sv)
		}
	})

	t.Run("no selected directory is skipped without a task", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		shareDir := filepath.Join(root, "share")
		if err := os.MkdirAll(shareDir, 0o755); err != nil {
			t.Fatal(err)
		}
		log := quietLog(t, dataDir)
		st, err := NewStorage(dataDir, shareDir, log)
		if err != nil {
			t.Fatal(err)
		}
		a, err := NewAutomation(st, dataDir, log)
		if err != nil {
			t.Fatal(err)
		}
		now := autoLocal(2026, 12, 24, 12, 0, 0)
		a.now = func() time.Time { return now }
		if _, err := a.UpdateSettings(SettingsPatch{Retention: autoRaw("2"), AutoCleanup: autoBoolPtr(true), CleanupTime: autoStrPtr("00:00")}); err != nil {
			t.Fatal(err)
		}
		a.runSchedulerTick(now)
		if st.ListTrash().Count != 0 {
			t.Fatalf("unexpected trash without selection")
		}
		sv := a.Settings()
		if sv.LastAutoRunDate != "2026-12-24" || sv.LastCleanupState != "skipped" || sv.LastCleanupAt != 0 || !strings.Contains(sv.LastCleanupSummary, "自动清理已跳过") {
			t.Fatalf("no-selection auto status wrong: %+v", sv)
		}
		if sv.NextCleanupAt == nil || *sv.NextCleanupAt != autoLocal(2026, 12, 25, 0, 0, 0).Unix() {
			t.Fatalf("no-selection nextCleanupAt=%v want tomorrow 00:00", sv.NextCleanupAt)
		}
		// No cleanup task was written; a second same-day tick does not persist
		// another skipped run (date already recorded).
		a.runSchedulerTick(now.Add(time.Hour))
		if got := len(autoCleanupTasks(a.Tasks())); got != 0 {
			t.Fatalf("skipped auto run created %d tasks", got)
		}
		if sv := a.Settings(); sv.LastAutoRunDate != "2026-12-24" || sv.LastCleanupAt != 0 {
			t.Fatalf("second skipped tick changed status: %+v", sv)
		}
	})

	t.Run("unavailable root is skipped without a task", func(t *testing.T) {
		a, _, _, _, backupRoot, _ := autoSetup(t)
		now := autoLocal(2026, 12, 24, 12, 0, 0)
		a.now = func() time.Time { return now }
		autoThreeDeviceFixture(t, backupRoot)
		if _, err := a.UpdateSettings(SettingsPatch{Retention: autoRaw("1"), AutoCleanup: autoBoolPtr(true), CleanupTime: autoStrPtr("00:00")}); err != nil {
			t.Fatal(err)
		}
		// Selection still points at "backups", but the directory vanished.
		if err := os.RemoveAll(backupRoot); err != nil {
			t.Fatal(err)
		}
		a.runSchedulerTick(now)
		if got := len(autoCleanupTasks(a.Tasks())); got != 0 {
			t.Fatalf("unavailable-root auto run created %d tasks, want 0", got)
		}
		sv := a.Settings()
		if sv.LastAutoRunDate != "2026-12-24" || sv.LastCleanupState != "skipped" || sv.LastCleanupAt != 0 || !strings.Contains(sv.LastCleanupSummary, "自动清理已跳过") {
			t.Fatalf("unavailable-root auto status wrong: %+v", sv)
		}
	})
}

// ---------------------------------------------------------------------------
// Task reconciliation
// ---------------------------------------------------------------------------

func TestAutomationTasksReconcileAndTransitions(t *testing.T) {
	a, st, _, _, backupRoot, dataDir := autoSetup(t)
	var mu sync.Mutex
	cur := autoLocal(2026, 12, 24, 12, 0, 0)
	setClock := func(now time.Time) {
		mu.Lock()
		cur = now
		mu.Unlock()
	}
	a.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return cur
	}
	base := autoLocal(2026, 12, 24, 12, 0, 0)
	recCompleteA := autoAddRecord(t, backupRoot, autoDevA, ".AllBackup", "20261220_100000", true, 100)
	recReceivingA := autoAddRecord(t, backupRoot, autoDevA, ".AllBackup", "20261221_100000", false, 50)
	recCompleteB := autoAddRecord(t, backupRoot, autoDevB, ".AppBackup", "20261222_100000", true, 30)

	view := a.Tasks()
	if len(view.Tasks) != 3 {
		t.Fatalf("tasks=%d want 3: %+v", len(view.Tasks), view.Tasks)
	}
	if view.ServerTime != base.Unix() {
		t.Fatalf("serverTime=%d want %d", view.ServerTime, base.Unix())
	}
	wantCounts := map[string]int{"total": 3, "active": 1, "terminal": 2, "receiving": 1, "completed": 2}
	for k, want := range wantCounts {
		if view.Counts[k] != want {
			t.Fatalf("counts[%q]=%d want %d (all=%v)", k, view.Counts[k], want, view.Counts)
		}
	}

	byRec := map[string]Task{}
	for _, task := range view.Tasks {
		if task.Kind != "backup" || task.Source != "phone" {
			t.Fatalf("unexpected task kind/source: %+v", task)
		}
		if !strings.HasPrefix(task.ID, "backup-") || len(task.ID) < 12 {
			t.Fatalf("unexpected backup task id %q", task.ID)
		}
		if task.RecordID == "" || task.DeviceID == "" || task.Title == "" {
			t.Fatalf("backup task missing linkage fields: %+v", task)
		}
		if _, dup := byRec[task.RecordID]; dup {
			t.Fatalf("duplicate task for record %s", task.RecordID)
		}
		byRec[task.RecordID] = task
	}
	for _, recID := range []string{recCompleteA, recReceivingA, recCompleteB} {
		if _, ok := byRec[recID]; !ok {
			t.Fatalf("no backup task created for record %s", recID)
		}
	}
	recA, _ := autoRecordByID(t, st, recCompleteA)
	recR, _ := autoRecordByID(t, st, recReceivingA)
	recB, _ := autoRecordByID(t, st, recCompleteB)

	tc := byRec[recCompleteA]
	if tc.State != "completed" || tc.Bytes != recA.SizeBytes || tc.TotalBytes != recA.SizeBytes || tc.Percent != 100 {
		t.Fatalf("completed backup task progress wrong: task=%+v rec=%+v", tc, recA)
	}
	if tc.CompletedAt != base.Unix() || tc.UpdatedAt != base.Unix() || tc.CreatedAt != automationRecordTime(recA).Unix() {
		t.Fatalf("completed backup task timestamps wrong: task=%+v wantCreated=%d", tc, automationRecordTime(recA).Unix())
	}
	if tc.Title != "PhoneA 的备份" || tc.DeviceID != "aaaaaaaaaaaa" || tc.Error != "" || tc.Results != nil || tc.CompletedAt == 0 {
		t.Fatalf("completed backup task detail wrong: %+v", tc)
	}
	tr := byRec[recReceivingA]
	if tr.State != "receiving" || tr.Bytes != recR.SizeBytes || tr.TotalBytes != 0 || tr.Percent != 0 || tr.CompletedAt != 0 {
		t.Fatalf("receiving backup task progress wrong: task=%+v rec=%+v", tr, recR)
	}
	if tr.CreatedAt != automationRecordTime(recR).Unix() || tr.UpdatedAt != base.Unix() || tr.Title != "PhoneA 的备份" {
		t.Fatalf("receiving backup task timestamps/title wrong: %+v", tr)
	}
	tb := byRec[recCompleteB]
	if tb.State != "completed" || tb.Title != "PhoneB 的备份" || tb.DeviceID != "bbbbbbbbbbbb" || tb.Bytes != recB.SizeBytes || tb.TotalBytes != recB.SizeBytes || tb.Percent != 100 || tb.CompletedAt != base.Unix() {
		t.Fatalf("PhoneB backup task wrong: %+v", tb)
	}
	// tasks.json written by the first reconcile.
	raw, err := os.ReadFile(filepath.Join(dataDir, automationTasksFileName))
	if err != nil {
		t.Fatalf("tasks.json not written by Tasks(): %v", err)
	}
	var tf automationTasksFile
	if err := json.Unmarshal(raw, &tf); err != nil || tf.Version != automationTasksFileVersion || len(tf.Tasks) != 3 {
		t.Fatalf("tasks.json after first reconcile wrong: %v err=%v", tf, err)
	}

	// Repeat: same ids, no duplicates, no updatedAt churn when nothing changed.
	setClock(base.Add(20 * time.Second))
	view2 := a.Tasks()
	if len(view2.Tasks) != 3 {
		t.Fatalf("repeated Tasks changed count: %d", len(view2.Tasks))
	}
	for _, task := range view2.Tasks {
		old := byRec[task.RecordID]
		if task.ID != old.ID || task.UpdatedAt != old.UpdatedAt {
			t.Fatalf("unchanged reconcile churned task: old=%+v new=%+v", old, task)
		}
	}

	// An in-progress phone backup grows: bytes follow the underlying scan even
	// if a RecordsView was taken beforehand (no stale cache), same task id,
	// updatedAt advances, state stays receiving.
	_ = st.RecordsView("", "", "") // populate any view/cache layer before mutating
	payload := filepath.Join(autoRecordDir(backupRoot, recR), "payload.bin")
	f, err := os.OpenFile(payload, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open payload for append: %v", err)
	}
	if _, err := f.Write(bytes.Repeat([]byte("y"), 70)); err != nil {
		t.Fatalf("append payload: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	growAt := base.Add(40 * time.Second)
	setClock(growAt)
	view3 := a.Tasks()
	var grown Task
	for _, task := range view3.Tasks {
		if task.RecordID == recReceivingA {
			grown = task
		}
	}
	recRGrown, _ := autoRecordByID(t, st, recReceivingA)
	if grown.ID != tr.ID {
		t.Fatalf("receiving task id changed while growing: %q -> %q", tr.ID, grown.ID)
	}
	if grown.Bytes != recRGrown.SizeBytes || grown.Bytes <= tr.Bytes || grown.State != "receiving" || grown.TotalBytes != 0 || grown.Percent != 0 || grown.CompletedAt != 0 {
		t.Fatalf("grown receiving task wrong: %+v recSize=%d", grown, recRGrown.SizeBytes)
	}
	if grown.UpdatedAt != growAt.Unix() {
		t.Fatalf("grown task updatedAt=%d want %d", grown.UpdatedAt, growAt.Unix())
	}
	if got := byRec[recCompleteA]; got.UpdatedAt != base.Unix() {
		t.Fatalf("unrelated task updatedAt churned: %d", got.UpdatedAt)
	}

	// Phone writes the end marker: same task transitions receiving -> completed.
	if err := os.WriteFile(filepath.Join(autoRecordDir(backupRoot, recR), "end"), nil, 0o644); err != nil {
		t.Fatalf("write end marker: %v", err)
	}
	doneAt := base.Add(60 * time.Second)
	setClock(doneAt)
	view4 := a.Tasks()
	var done Task
	for _, task := range view4.Tasks {
		if task.RecordID == recReceivingA {
			done = task
		}
	}
	recRDone, _ := autoRecordByID(t, st, recReceivingA)
	if done.ID != tr.ID || done.State != "completed" {
		t.Fatalf("completed transition wrong: id=%q old=%q state=%q", done.ID, tr.ID, done.State)
	}
	if done.Bytes != recRDone.SizeBytes || done.TotalBytes != recRDone.SizeBytes || done.Percent != 100 || done.CompletedAt != doneAt.Unix() || done.UpdatedAt != doneAt.Unix() {
		t.Fatalf("completed transition progress wrong: %+v recSize=%d", done, recRDone.SizeBytes)
	}
	if done.CreatedAt != tr.CreatedAt || done.Title != tr.Title || done.DeviceID != tr.DeviceID {
		t.Fatalf("completed transition lost identity fields: %+v", done)
	}
	if view4.Counts["active"] != 0 || view4.Counts["terminal"] != 3 || view4.Counts["completed"] != 3 || view4.Counts["receiving"] != 0 {
		t.Fatalf("counts after completion wrong: %v", view4.Counts)
	}

	// Persistence: a new instance loads the same history; reconciling again
	// does not duplicate or reset completedAt.
	a2, err := NewAutomation(st, dataDir, a.log)
	if err != nil {
		t.Fatalf("reload NewAutomation: %v", err)
	}
	a2.now = func() time.Time { return doneAt }
	view5 := a2.Tasks()
	if len(view5.Tasks) != 3 {
		t.Fatalf("reloaded tasks=%d want 3", len(view5.Tasks))
	}
	for _, want := range []Task{tc, tb, done} {
		got, ok := a2.TaskByID(want.ID)
		if !ok {
			t.Fatalf("reloaded history missing task %s", want.ID)
		}
		if got.State != want.State || got.Bytes != want.Bytes || got.TotalBytes != want.TotalBytes || got.Percent != want.Percent || got.CompletedAt != want.CompletedAt || got.CreatedAt != want.CreatedAt || got.RecordID != want.RecordID || got.Title != want.Title {
			t.Fatalf("reloaded task mismatch:\n got=%+v\nwant=%+v", got, want)
		}
	}

	// A record removed outside the app does not delete or fail its history task.
	if err := os.RemoveAll(autoRecordDir(backupRoot, recB)); err != nil {
		t.Fatalf("remove PhoneB record: %v", err)
	}
	afterRemove := doneAt.Add(10 * time.Second)
	setClock(afterRemove)
	view6 := a.Tasks()
	if len(view6.Tasks) != 3 {
		t.Fatalf("missing record removed task history: %d", len(view6.Tasks))
	}
	stillB, ok := a2.TaskByID(tb.ID)
	if !ok || stillB.State != "completed" || stillB.Bytes != tb.Bytes || stillB.UpdatedAt != tb.UpdatedAt {
		t.Fatalf("history task for missing record was changed: ok=%v task=%+v", ok, stillB)
	}

	// Rebuild history from scratch (tasks.json missing, e.g. first upgrade):
	// reconcile recreates backup tasks for all current records with createdAt
	// derived from the record timestamps; the missing PhoneB record is gone.
	if err := os.Remove(filepath.Join(dataDir, automationTasksFileName)); err != nil {
		t.Fatal(err)
	}
	a3, err := NewAutomation(st, dataDir, a.log)
	if err != nil {
		t.Fatalf("reload after deleting tasks.json: %v", err)
	}
	rebuildAt := autoLocal(2026, 12, 24, 14, 0, 0)
	a3.now = func() time.Time { return rebuildAt }
	if err := a3.ReconcileTasks(); err != nil {
		t.Fatalf("ReconcileTasks after reset: %v", err)
	}
	// ReconcileTasks alone must persist.
	raw, err = os.ReadFile(filepath.Join(dataDir, automationTasksFileName))
	if err != nil {
		t.Fatalf("ReconcileTasks did not persist tasks.json: %v", err)
	}
	var rebuilt automationTasksFile
	if err := json.Unmarshal(raw, &rebuilt); err != nil || len(rebuilt.Tasks) != 2 {
		t.Fatalf("rebuilt tasks.json wrong: len=%d err=%v", len(rebuilt.Tasks), err)
	}
	view7 := a3.Tasks()
	if len(view7.Tasks) != 2 {
		t.Fatalf("rebuilt tasks=%d want 2 (two PhoneA records)", len(view7.Tasks))
	}
	for _, task := range view7.Tasks {
		if task.Kind != "backup" || task.State != "completed" || task.Source != "phone" || task.RecordID == "" {
			t.Fatalf("rebuilt task wrong: %+v", task)
		}
		rec, ok := autoRecordByID(t, st, task.RecordID)
		if !ok {
			t.Fatalf("rebuilt task references missing record %s", task.RecordID)
		}
		if task.CreatedAt != automationRecordTime(rec).Unix() {
			t.Fatalf("rebuilt task createdAt=%d want record time %d", task.CreatedAt, automationRecordTime(rec).Unix())
		}
		if task.CompletedAt != rebuildAt.Unix() || task.UpdatedAt != rebuildAt.Unix() {
			t.Fatalf("rebuilt task completion timestamps wrong: %+v", task)
		}
		if task.Title != "PhoneA 的备份" {
			t.Fatalf("rebuilt task title wrong: %q", task.Title)
		}
	}
}

// ---------------------------------------------------------------------------
// Task actions / delete restrictions
// ---------------------------------------------------------------------------

func TestAutomationBackupTaskCancelAndDelete(t *testing.T) {
	a, st, _, _, backupRoot, dataDir := autoSetup(t)
	var mu sync.Mutex
	cur := autoLocal(2026, 12, 24, 12, 0, 0)
	setClock := func(now time.Time) {
		mu.Lock()
		cur = now
		mu.Unlock()
	}
	a.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return cur
	}
	base := autoLocal(2026, 12, 24, 12, 0, 0)

	recComplete := autoAddRecord(t, backupRoot, autoDevA, ".AllBackup", "20261220_100000", true, 100)
	recRecv := autoAddRecord(t, backupRoot, autoDevA, ".AllBackup", "20261221_100000", false, 40)

	view := a.Tasks()
	if len(view.Tasks) != 2 {
		t.Fatalf("tasks=%d want 2", len(view.Tasks))
	}
	recvTask := autoBackupTasksForRecord(view, recRecv)[0]
	completeTask := autoBackupTasksForRecord(view, recComplete)[0]

	// Cancel a receiving backup: history-only; files remain untouched.
	cancelAt := base.Add(5 * time.Second)
	setClock(cancelAt)
	cancelled, err := a.TaskAction(recvTask.ID, "cancel")
	if err != nil {
		t.Fatalf("cancel receiving backup: %v", err)
	}
	if cancelled.ID != recvTask.ID || cancelled.State != "cancelled" || cancelled.PreviousState != "receiving" || cancelled.CompletedAt != cancelAt.Unix() || cancelled.UpdatedAt != cancelAt.Unix() {
		t.Fatalf("cancel response wrong: %+v", cancelled)
	}
	if !strings.Contains(cancelled.Summary, "已取消") || cancelled.Bytes != recvTask.Bytes || cancelled.TotalBytes != 0 || cancelled.Percent != 0 {
		t.Fatalf("cancelled backup task should keep progress and carry summary: %+v", cancelled)
	}
	recR, _ := autoRecordByID(t, st, recRecv)
	autoMUSTStat(t, autoRecordDir(backupRoot, recR), true)
	autoMUSTStat(t, filepath.Join(autoRecordDir(backupRoot, recR), "payload.bin"), true)
	autoMUSTStat(t, filepath.Join(autoRecordDir(backupRoot, recR), "end"), false)

	// While the record is still incomplete the cancelled task stays cancelled
	// and no replacement task is created -- even if more bytes arrive.
	payload := filepath.Join(autoRecordDir(backupRoot, recR), "payload.bin")
	f, err := os.OpenFile(payload, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open payload: %v", err)
	}
	if _, err := f.Write(bytes.Repeat([]byte("z"), 25)); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	growAt := cancelAt.Add(10 * time.Second)
	setClock(growAt)
	view2 := a.Tasks()
	recvTasks := autoBackupTasksForRecord(view2, recRecv)
	if len(recvTasks) != 1 || recvTasks[0].ID != recvTask.ID || recvTasks[0].State != "cancelled" {
		t.Fatalf("cancelled receiving task should stay the only task while incomplete: %+v", recvTasks)
	}
	if recvTasks[0].UpdatedAt != cancelAt.Unix() {
		t.Fatalf("cancelled task updatedAt churned: %d want %d", recvTasks[0].UpdatedAt, cancelAt.Unix())
	}
	// The record's files still grow on disk: cancel never deletes.
	recR, _ = autoRecordByID(t, st, recRecv)
	if recR.SizeBytes <= recvTask.Bytes {
		t.Fatalf("record size did not grow on disk: before=%d after=%d", recvTask.Bytes, recR.SizeBytes)
	}

	// When the phone eventually completes the record, a NEW completed backup
	// task appears; the cancelled history entry remains.
	if err := os.WriteFile(filepath.Join(autoRecordDir(backupRoot, recR), "end"), nil, 0o644); err != nil {
		t.Fatalf("write end: %v", err)
	}
	completeAt := growAt.Add(10 * time.Second)
	setClock(completeAt)
	view3 := a.Tasks()
	recvTasks = autoBackupTasksForRecord(view3, recRecv)
	if len(recvTasks) != 2 {
		t.Fatalf("after completion expected cancelled + new completed task, got %d: %+v", len(recvTasks), recvTasks)
	}
	var newDone *Task
	cancelledStillThere := false
	for i := range recvTasks {
		if recvTasks[i].ID == recvTask.ID {
			if recvTasks[i].State != "cancelled" {
				t.Fatalf("old cancelled task changed state: %+v", recvTasks[i])
			}
			cancelledStillThere = true
		} else {
			newDone = &recvTasks[i]
		}
	}
	if !cancelledStillThere || newDone == nil {
		t.Fatalf("missing cancelled or new completed task: %+v", recvTasks)
	}
	recRDone, _ := autoRecordByID(t, st, recRecv)
	if newDone.State != "completed" || newDone.RecordID != recRecv || newDone.Bytes != recRDone.SizeBytes || newDone.TotalBytes != recRDone.SizeBytes || newDone.Percent != 100 || newDone.CompletedAt != completeAt.Unix() || newDone.CompletedAt == 0 {
		t.Fatalf("new completed task wrong: %+v recSize=%d", newDone, recRDone.SizeBytes)
	}

	// Delete restrictions: active receiving task cannot be deleted.
	recRecv2 := autoAddRecord(t, backupRoot, autoDevB, ".AllBackup", "20261222_100000", false, 20)
	view4 := a.Tasks()
	active := autoBackupTasksForRecord(view4, recRecv2)[0]
	if active.State != "receiving" {
		t.Fatalf("expected receiving task, got %+v", active)
	}
	if err := a.DeleteTask(active.ID); !errors.Is(err, ErrTaskNotTerminal) {
		t.Fatalf("DeleteTask(active) err=%v want ErrTaskNotTerminal", err)
	}
	if _, ok := a.TaskByID(active.ID); !ok {
		t.Fatalf("active task removed despite error")
	}

	// Delete a completed backup task: history only, files untouched, and the
	// next reconcile must NOT recreate it while the record is unchanged.
	if err := a.DeleteTask(completeTask.ID); err != nil {
		t.Fatalf("DeleteTask(completed backup): %v", err)
	}
	if _, ok := a.TaskByID(completeTask.ID); ok {
		t.Fatalf("deleted completed task still present")
	}
	autoMUSTStat(t, autoRecordDir(backupRoot, autoMUSTRecord(t, st, recComplete)), true)
	if err := a.ReconcileTasks(); err != nil {
		t.Fatalf("ReconcileTasks after delete: %v", err)
	}
	view5 := a.Tasks()
	if got := autoBackupTasksForRecord(view5, recComplete); len(got) != 0 {
		t.Fatalf("deleted completed backup task resurrected: %+v", got)
	}
	// Repeated reconciles + a reload must keep it dismissed.
	if err := a.ReconcileTasks(); err != nil {
		t.Fatal(err)
	}
	if got := autoBackupTasksForRecord(a.Tasks(), recComplete); len(got) != 0 {
		t.Fatalf("deleted completed backup task resurrected on second reconcile")
	}
	raw, err := os.ReadFile(filepath.Join(dataDir, automationTasksFileName))
	if err != nil {
		t.Fatal(err)
	}
	var tf automationTasksFile
	if err := json.Unmarshal(raw, &tf); err != nil {
		t.Fatalf("tasks.json invalid: %v", err)
	}
	if sig := tf.DismissedRecords[recComplete]; sig == "" || sig == automationDismissWildcard {
		t.Fatalf("dismissed signature for deleted completed backup missing/incorrect: %q", sig)
	}
	if sig := tf.DismissedRecords[recComplete]; sig != automationRecordSignature(autoMUSTRecord(t, st, recComplete)) {
		t.Fatalf("dismissed signature %q != record signature %q", sig, automationRecordSignature(autoMUSTRecord(t, st, recComplete)))
	}
	a2, err := NewAutomation(st, dataDir, a.log)
	if err != nil {
		t.Fatalf("reload after delete: %v", err)
	}
	a2.now = func() time.Time { return completeAt }
	if got := autoBackupTasksForRecord(a2.Tasks(), recComplete); len(got) != 0 {
		t.Fatalf("dismissed task resurrected after reload: %+v", got)
	}

	// Delete the cancelled task: allowed (terminal); the record still has a
	// completed task, so history remains consistent.
	if err := a.DeleteTask(recvTask.ID); err != nil {
		t.Fatalf("DeleteTask(cancelled backup): %v", err)
	}
	if _, ok := a.TaskByID(recvTask.ID); ok {
		t.Fatalf("deleted cancelled task still present")
	}
	view6 := a.Tasks()
	left := autoBackupTasksForRecord(view6, recRecv)
	if len(left) != 1 || left[0].ID != newDone.ID {
		t.Fatalf("after deleting cancelled entry expected only the completed task: %+v", left)
	}
	if _, ok := a.TaskByID(active.ID); !ok {
		t.Fatalf("unrelated active task disappeared")
	}

	// Unknown ids / empty ids.
	if err := a.DeleteTask("does-not-exist"); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("DeleteTask(unknown) err=%v want ErrTaskNotFound", err)
	}
	if err := a.DeleteTask(""); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("DeleteTask(empty) err=%v want ErrTaskNotFound", err)
	}

	// Cancel-then-delete while still receiving: deletion sticks while the
	// record is unchanged; once it changes (more bytes / completion) the record
	// surfaces again as a fresh task.
	recRecv3 := autoAddRecord(t, backupRoot, autoDevC, ".AllBackup", "20261223_100000", false, 10)
	view7 := a.Tasks()
	active3 := autoBackupTasksForRecord(view7, recRecv3)[0]
	if _, err := a.TaskAction(active3.ID, "cancel"); err != nil {
		t.Fatalf("cancel active3: %v", err)
	}
	if err := a.DeleteTask(active3.ID); err != nil {
		t.Fatalf("delete cancelled active3: %v", err)
	}
	if got := autoBackupTasksForRecord(a.Tasks(), recRecv3); len(got) != 0 {
		t.Fatalf("deleted cancelled receiving task resurrected while unchanged: %+v", got)
	}
	// Append bytes -> signature changes -> fresh receiving task.
	rec3, _ := autoRecordByID(t, st, recRecv3)
	f, err = os.OpenFile(filepath.Join(autoRecordDir(backupRoot, rec3), "payload.bin"), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("more")); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	view8 := a.Tasks()
	reappeared := autoBackupTasksForRecord(view8, recRecv3)
	if len(reappeared) != 1 || reappeared[0].State != "receiving" || reappeared[0].ID == active3.ID {
		t.Fatalf("changed record should surface a new receiving task: %+v", reappeared)
	}
	// Complete it: same new task transitions to completed.
	if err := os.WriteFile(filepath.Join(autoRecordDir(backupRoot, rec3), "end"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	view9 := a.Tasks()
	reappeared = autoBackupTasksForRecord(view9, recRecv3)
	var newOne Task
	for _, task := range view8.Tasks {
		if task.RecordID == recRecv3 {
			newOne = task
		}
	}
	reappeared = autoBackupTasksForRecord(view9, recRecv3)
	if len(reappeared) != 1 || reappeared[0].ID != newOne.ID || reappeared[0].State != "completed" || reappeared[0].Percent != 100 {
		t.Fatalf("reappeared task did not complete correctly: %+v", reappeared)
	}
}

func autoMUSTRecord(t *testing.T, s *Storage, id string) Record {
	t.Helper()
	rec, ok := autoRecordByID(t, s, id)
	if !ok {
		t.Fatalf("record %s missing from scan", id)
	}
	return rec
}

func TestAutomationTaskActionsForOtherKinds(t *testing.T) {
	a, _, _, _, _, _ := autoSetup(t)
	base := autoLocal(2026, 12, 24, 12, 0, 0)
	var mu sync.Mutex
	cur := base
	setClock := func(now time.Time) {
		mu.Lock()
		cur = now
		mu.Unlock()
	}
	a.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return cur
	}

	// AddTask: generated safe id, defaults, percent derived from bytes/total.
	t1, err := a.AddTask(Task{Kind: "restore-share", Title: "恢复到手机", DeviceID: "dev-1", RecordID: "rec-1", State: "running", Source: "nas", Bytes: 10, TotalBytes: 100})
	if err != nil {
		t.Fatalf("AddTask: %v", err)
	}
	if !strings.HasPrefix(t1.ID, "restore-share-") || len(t1.ID) < len("restore-share-")+8 {
		t.Fatalf("generated id unsafe/unexpected: %q", t1.ID)
	}
	if t1.CreatedAt != base.Unix() || t1.UpdatedAt != base.Unix() || t1.CompletedAt != 0 || t1.Percent != 10 || t1.Bytes != 10 || t1.TotalBytes != 100 {
		t.Fatalf("AddTask defaults wrong: %+v", t1)
	}
	if t1.Title != "恢复到手机" || t1.DeviceID != "dev-1" || t1.RecordID != "rec-1" || t1.Source != "nas" {
		t.Fatalf("AddTask fields wrong: %+v", t1)
	}

	// UpdateTask: progress + terminal state; CreatedAt preserved, CompletedAt set.
	at2 := base.Add(5 * time.Second)
	setClock(at2)
	t2, err := a.UpdateTask(t1.ID, func(t *Task) {
		t.Bytes = 55
		t.State = "completed"
		t.Summary = "恢复完成"
	})
	if err != nil {
		t.Fatalf("UpdateTask: %v", err)
	}
	if t2.ID != t1.ID || t2.State != "completed" || t2.Percent != 100 || t2.CompletedAt != at2.Unix() || t2.UpdatedAt != at2.Unix() || t2.CreatedAt != base.Unix() || t2.Bytes != 55 || t2.Summary != "恢复完成" {
		t.Fatalf("UpdateTask result wrong: %+v", t2)
	}
	t1 = t2 // reload expectations below compare against the latest state
	if got, ok := a.TaskByID(t1.ID); !ok || got.State != "completed" || got.Bytes != 55 || got.Percent != 100 {
		t.Fatalf("TaskByID after update wrong: ok=%v %+v", ok, got)
	}
	if _, err := a.UpdateTask("missing-task", func(t *Task) {}); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("UpdateTask(missing) err=%v want ErrTaskNotFound", err)
	}
	// A nil fn only normalizes/refreshes UpdatedAt and keeps the task valid.
	if got, err := a.UpdateTask(t1.ID, nil); err != nil || got.State != "completed" || got.CompletedAt != at2.Unix() {
		t.Fatalf("UpdateTask(nil): got=%+v err=%v", got, err)
	}

	// AddTask validation / duplicates.
	if _, err := a.AddTask(Task{ID: t1.ID, Kind: "restore", State: "running"}); !errors.Is(err, ErrTaskExists) {
		t.Fatalf("duplicate AddTask err=%v want ErrTaskExists", err)
	}
	for i, bad := range []Task{
		{State: "running"},
		{Kind: "restore"},
		{Kind: "bad kind", State: "running"},
		{Kind: "restore", State: "bad state!"},
		{ID: "bad/id", Kind: "restore", State: "running"},
		{ID: "../escape", Kind: "restore", State: "running"},
	} {
		if _, err := a.AddTask(bad); !errors.Is(err, ErrInvalidTask) {
			t.Fatalf("invalid AddTask #%d (%+v): err=%v want ErrInvalidTask", i, bad, err)
		}
	}

	// Fixed id add + upsert replacements.
	fixed, err := a.AddTask(Task{ID: "fixed-restore-1", Kind: "restore", State: "running", Title: "恢复"})
	if err != nil {
		t.Fatalf("AddTask fixed id: %v", err)
	}
	if fixed.ID != "fixed-restore-1" || fixed.CreatedAt != at2.Unix() || fixed.TotalBytes != 0 || fixed.Percent != 0 {
		t.Fatalf("fixed id task wrong: %+v", fixed)
	}
	at3 := at2.Add(3 * time.Second)
	setClock(at3)
	up1, err := a.UpsertTask(Task{ID: "fixed-restore-1", Kind: "restore", State: "failed", Error: "network down", Bytes: 3, TotalBytes: 10})
	if err != nil {
		t.Fatalf("UpsertTask existing failed: %v", err)
	}
	if up1.ID != "fixed-restore-1" || up1.CreatedAt != at2.Unix() || up1.UpdatedAt != at3.Unix() || up1.State != "failed" || up1.CompletedAt != at3.Unix() || up1.Error != "network down" || up1.Percent != 30 || up1.Bytes != 3 || up1.TotalBytes != 10 {
		t.Fatalf("UpsertTask failed state wrong: %+v", up1)
	}
	if up1.Title != "" {
		t.Fatalf("UpsertTask should replace fields not present in input: title=%q", up1.Title)
	}
	at4 := at3.Add(4 * time.Second)
	setClock(at4)
	up2, err := a.UpsertTask(Task{ID: "fixed-restore-1", Kind: "restore", State: "running", Bytes: 4, TotalBytes: 10})
	if err != nil {
		t.Fatalf("UpsertTask existing running: %v", err)
	}
	if up2.State != "running" || up2.CompletedAt != 0 || up2.Error != "" || up2.CreatedAt != at2.Unix() || up2.UpdatedAt != at4.Unix() || up2.Percent != 40 || up2.Bytes != 4 {
		t.Fatalf("UpsertTask running state wrong: %+v", up2)
	}
	// Upsert unknown id inserts; empty id generates via AddTask.
	upNew, err := a.UpsertTask(Task{ID: "new-id-1", Kind: "verify", State: "completed", Bytes: 7, TotalBytes: 7})
	if err != nil {
		t.Fatalf("UpsertTask new id: %v", err)
	}
	if upNew.ID != "new-id-1" || upNew.State != "completed" || upNew.Percent != 100 || upNew.CompletedAt != at4.Unix() || upNew.CreatedAt != at4.Unix() {
		t.Fatalf("UpsertTask new task wrong: %+v", upNew)
	}
	gen, err := a.UpsertTask(Task{Kind: "verify", State: "completed"})
	if err != nil || !strings.HasPrefix(gen.ID, "verify-") || gen.CreatedAt != at4.Unix() || gen.CompletedAt != at4.Unix() || gen.Percent != 100 {
		t.Fatalf("UpsertTask generated id wrong: %+v err=%v", gen, err)
	}

	// These non-cleanup tasks reject retry/pause/resume/unknown actions, but
	// cancel works on active ones (history-only) and terminal ones can be deleted.
	if _, err := a.TaskAction(upNew.ID, "retry"); !errors.Is(err, ErrTaskUnsupported) {
		t.Fatalf("retry verify task err=%v want ErrTaskUnsupported", err)
	}
	for _, action := range []string{"pause", "resume", "bogus", ""} {
		if _, err := a.TaskAction(up2.ID, action); !errors.Is(err, ErrTaskUnsupported) {
			t.Fatalf("action %q on restore task err=%v want ErrTaskUnsupported", action, err)
		}
	}
	if _, err := a.TaskAction("missing", "cancel"); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("cancel missing err=%v want ErrTaskNotFound", err)
	}
	cancelled, err := a.TaskAction(up2.ID, "cancel")
	if err != nil || cancelled.State != "cancelled" || cancelled.PreviousState != "running" || cancelled.Summary != "任务已取消" {
		t.Fatalf("cancel restore task wrong: %+v err=%v", cancelled, err)
	}
	if _, err := a.TaskAction(up2.ID, "cancel"); !errors.Is(err, ErrTaskState) {
		t.Fatalf("cancel terminal restore task err=%v want ErrTaskState", err)
	}
	if err := a.DeleteTask(up2.ID); err != nil {
		t.Fatalf("delete cancelled restore task: %v", err)
	}
	// Active task cannot be deleted; terminal can.
	if err := a.DeleteTask("new-id-1"); err != nil {
		t.Fatalf("delete completed verify task: %v", err)
	}

	// Persistence + counts for other-manager tasks.
	view := a.Tasks()
	if view.Counts["total"] != len(view.Tasks) || view.Counts["active"]+view.Counts["terminal"] != len(view.Tasks) {
		t.Fatalf("counts inconsistent: %v len=%d", view.Counts, len(view.Tasks))
	}
	a2, err := NewAutomation(a.storage, a.dataDir, a.log)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	a2.now = func() time.Time { return at4 }
	for _, want := range []Task{t1, gen} {
		got, ok := a2.TaskByID(want.ID)
		if !ok || got.State != want.State || got.CreatedAt != want.CreatedAt || got.CompletedAt != want.CompletedAt || got.Percent != want.Percent || got.Title != want.Title {
			t.Fatalf("reloaded task mismatch: ok=%v got=%+v want=%+v", ok, got, want)
		}
	}
}

func TestAutomationTaskHistoryBoundAndTrimDismissal(t *testing.T) {
	a, st, _, _, backupRoot, dataDir := autoSetup(t)
	base := autoLocal(2026, 12, 24, 12, 0, 0)
	var mu sync.Mutex
	cur := base
	a.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return cur
	}
	// One old backup record: its backup task (createdAt 2025) is the oldest task
	// and will be trimmed first once the history exceeds 500 entries.
	recID := autoAddRecord(t, backupRoot, autoDevA, ".AllBackup", "20250101_000000", true, 12)
	view := a.Tasks()
	backupTask := autoBackupTasksForRecord(view, recID)[0]
	if backupTask.CreatedAt != autoLocal(2025, 1, 1, 0, 0, 0).Unix() {
		t.Fatalf("backup task createdAt=%d unexpected", backupTask.CreatedAt)
	}

	// Add 500 newer terminal tasks (each call persists tasks.json).
	for i := 0; i < automationMaxTasks; i++ {
		_, err := a.AddTask(Task{
			Kind:      "verify",
			State:     "completed",
			Title:     fmt.Sprintf("校验 %d", i),
			CreatedAt: base.Unix() + int64(i),
		})
		if err != nil {
			t.Fatalf("AddTask #%d: %v", i, err)
		}
	}
	// The validation AddTask above caused a trim: oldest terminal was the backup
	// task, which must now be gone and dismissed with the wildcard so reconcile
	// cannot resurrect it.
	view = a.Tasks()
	if len(view.Tasks) != automationMaxTasks {
		t.Fatalf("task history not bounded: %d entries", len(view.Tasks))
	}
	if got := autoBackupTasksForRecord(view, recID); len(got) != 0 {
		t.Fatalf("trimmed backup task still present: %+v", got)
	}
	if _, ok := a.TaskByID(backupTask.ID); ok {
		t.Fatalf("trimmed backup task still found by id")
	}
	a.mu.Lock()
	dismissed := a.dismissed[recID]
	a.mu.Unlock()
	if dismissed != automationDismissWildcard {
		t.Fatalf("trimmed backup record not dismissed with wildcard: %q", dismissed)
	}
	// Reconcile must not re-add it: history stays exactly at the bound.
	if got := a.Tasks(); len(got.Tasks) != automationMaxTasks || len(autoBackupTasksForRecord(got, recID)) != 0 {
		t.Fatalf("trimmed backup task resurrected after reconcile: len=%d", len(got.Tasks))
	}
	// Even if the record's signature changes (e.g. files touched), the wildcard
	// keeps the trimmed history hidden.
	payload := filepath.Join(backupRoot, devicesDirName, autoDevA, ".AllBackup", "20250101_000000", "extra.bin")
	if err := os.WriteFile(payload, []byte("extra"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := a.Tasks(); len(got.Tasks) != automationMaxTasks || len(autoBackupTasksForRecord(got, recID)) != 0 {
		t.Fatalf("wildcard-dismissed record reappeared after change: len=%d", len(got.Tasks))
	}
	// The backup file itself is untouched by trimming history.
	autoMUSTStat(t, autoRecordDir(backupRoot, autoMUSTRecord(t, st, recID)), true)

	// Persisted wildcard survives a reload; loaded history is bounded too.
	raw, err := os.ReadFile(filepath.Join(dataDir, automationTasksFileName))
	if err != nil {
		t.Fatal(err)
	}
	var tf automationTasksFile
	if err := json.Unmarshal(raw, &tf); err != nil {
		t.Fatalf("tasks.json invalid: %v", err)
	}
	if len(tf.Tasks) != automationMaxTasks || tf.DismissedRecords[recID] != automationDismissWildcard {
		t.Fatalf("persisted bound/dismissal wrong: tasks=%d dismissed=%q", len(tf.Tasks), tf.DismissedRecords[recID])
	}
	a2, err := NewAutomation(st, dataDir, a.log)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	a2.now = a.now
	if view2 := a2.Tasks(); len(view2.Tasks) != automationMaxTasks || len(autoBackupTasksForRecord(view2, recID)) != 0 {
		t.Fatalf("reloaded history bound/wildcard wrong: len=%d", len(view2.Tasks))
	}

	// An over-long legacy file is trimmed on load (and the backup record hidden).
	if err := os.Remove(filepath.Join(dataDir, automationTasksFileName)); err != nil {
		t.Fatal(err)
	}
	a3, err := NewAutomation(st, dataDir, a.log)
	if err != nil {
		t.Fatal(err)
	}
	a3.now = a.now
	// Recreate a backup task first, then append a raw oversized history file.
	_ = a3.Tasks()
	big := automationTasksFile{Version: automationTasksFileVersion, Tasks: []Task{}, DismissedRecords: map[string]string{}}
	for i := 0; i < automationMaxTasks+25; i++ {
		big.Tasks = append(big.Tasks, Task{
			ID:        fmt.Sprintf("verify-%04d", i),
			Kind:      "verify",
			State:     "completed",
			CreatedAt: base.Unix() + int64(i),
			UpdatedAt: base.Unix() + int64(i),
			Percent:   100,
		})
	}
	data, _ := json.MarshalIndent(big, "", "  ")
	if err := os.WriteFile(filepath.Join(dataDir, automationTasksFileName), data, 0o644); err != nil {
		t.Fatal(err)
	}
	a4, err := NewAutomation(st, dataDir, a.log)
	if err != nil {
		t.Fatal(err)
	}
	a4.now = a.now
	loaded := a4.Tasks()
	if len(loaded.Tasks) != automationMaxTasks {
		t.Fatalf("oversized tasks.json not bounded on load: %d", len(loaded.Tasks))
	}
	for _, task := range loaded.Tasks {
		if strings.HasPrefix(task.ID, "verify-") && task.ID < fmt.Sprintf("verify-%04d", 25) {
			t.Fatalf("load trim removed newer task instead of oldest: %s", task.ID)
		}
	}
	// Old backup task from the previous 500-entry history is not back after trim.
	if got := autoBackupTasksForRecord(loaded, recID); len(got) != 0 {
		t.Fatalf("backup task reappeared after oversized load trim: %+v", got)
	}
}

// ---------------------------------------------------------------------------
// Scheduler lifecycle
// ---------------------------------------------------------------------------

func TestAutomationSchedulerStartStop(t *testing.T) {
	a, st, _, _, backupRoot, dataDir := autoSetup(t)
	var mu sync.Mutex
	cur := autoLocal(2026, 12, 24, 3, 0, 0)
	setClock := func(now time.Time) {
		mu.Lock()
		cur = now
		mu.Unlock()
	}
	a.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return cur
	}
	autoThreeDeviceFixture(t, backupRoot)
	if _, err := a.UpdateSettings(SettingsPatch{Retention: autoRaw("2"), AutoCleanup: autoBoolPtr(true), CleanupTime: autoStrPtr("03:30")}); err != nil {
		t.Fatal(err)
	}
	a.interval = 10 * time.Millisecond

	waitFor := func(what string, timeout time.Duration, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(timeout)
		for {
			if cond() {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	countCleanup := func() int {
		view := a.Tasks()
		n := 0
		for _, task := range view.Tasks {
			if task.Kind == "cleanup" {
				n++
			}
		}
		return n
	}

	// Start reconciles synchronously: backup history is persisted before Start
	// returns, even though it is 03:00 (not due).
	a.Start()
	if got := len(autoBackupTasksForRecord(a.Tasks(), autoAddRecordIDForTest(t, st, "20261201_010000"))); got != 1 {
		t.Fatalf("Start did not reconcile backup tasks synchronously: got %d", got)
	}
	autoMUSTStat(t, filepath.Join(dataDir, automationTasksFileName), true)
	time.Sleep(60 * time.Millisecond)
	if n := countCleanup(); n != 0 {
		t.Fatalf("scheduler ran automatic cleanup before 03:30: %d", n)
	}
	if st.ListTrash().Count != 0 {
		t.Fatalf("scheduler moved records before 03:30")
	}

	// Stop, then advance the clock past the due time: nothing may run while
	// stopped.
	a.Stop()
	a.Stop() // idempotent
	setClock(autoLocal(2026, 12, 24, 3, 31, 0))
	time.Sleep(80 * time.Millisecond)
	if n := countCleanup(); n != 0 || st.ListTrash().Count != 0 {
		t.Fatalf("stopped scheduler still ran cleanup (tasks=%d trash=%d)", n, st.ListTrash().Count)
	}

	// Restart: the first tick (10ms) catches up and performs the auto run once.
	a.Start()
	waitFor("automatic cleanup after restart", 3*time.Second, func() bool {
		return st.ListTrash().Count == 3 && countCleanup() == 1
	})
	waitFor("completed cleanup task", 2*time.Second, func() bool {
		for _, task := range autoCleanupTasks(a.Tasks()) {
			if task.State == "completed" {
				return true
			}
		}
		return false
	})
	sv := a.Settings()
	if sv.LastAutoRunDate != "2026-12-24" || sv.LastCleanupState != "completed" {
		t.Fatalf("scheduler auto run status wrong: %+v", sv)
	}
	// Let several more ticks pass: same-day single-run guarantee holds.
	time.Sleep(70 * time.Millisecond)
	if n := countCleanup(); n != 1 {
		t.Fatalf("scheduler created extra cleanup tasks: %d", n)
	}
	if st.ListTrash().Count != 3 {
		t.Fatalf("scheduler moved extra records: %d", st.ListTrash().Count)
	}
	a.Close() // alias for Stop

	// A second Start after Stop works again without duplicating history.
	a.Start()
	time.Sleep(40 * time.Millisecond)
	a.Stop()
	// Start reconciled all 11 fixture records into backup tasks before the auto
	// run; moving 3 records to trash does not erase their backup history. So:
	// 11 backup tasks + 1 cleanup task = 12.
	if n := len(a.Tasks().Tasks); n != 12 {
		t.Fatalf("task count after restart: %d want 12", n)
	}
}

func autoAddRecordIDForTest(t *testing.T, s *Storage, name string) string {
	t.Helper()
	for _, r := range autoScanRecords(t, s) {
		if r.Name == name {
			return r.ID
		}
	}
	t.Fatalf("record %q not found", name)
	return ""
}

// ---------------------------------------------------------------------------
// HTTP handlers
// ---------------------------------------------------------------------------

func TestAutomationHTTPRoutes(t *testing.T) {
	app, baseSrv, cfg := newTestServer(t, nil)
	defer baseSrv.Close()
	fixed := autoLocal(2026, 12, 24, 12, 0, 0)
	auto, err := NewAutomation(app.storage, cfg.DataDir, app.log)
	if err != nil {
		t.Fatalf("NewAutomation: %v", err)
	}
	auto.now = func() time.Time { return fixed }
	app.automation = auto

	// Add one older complete record to the fixture so retention=1 has a candidate
	// in the Mi 12S / all group (r1 20261213, new one 20261101, r2 incomplete).
	backupRoot := filepath.Join(cfg.ShareDir, "backups")
	oldID := autoAddRecord(t, backupRoot, "Mi 12S--a1b2c3d4e5f6", ".AllBackup", "20261101_000000", true, 12)
	oldRec, ok := autoRecordByID(t, app.storage, oldID)
	if !ok {
		t.Fatalf("added old record missing from scan")
	}

	// Route automation first (as root's routeAPI will), then fall through to the
	// existing App handler so capabilities/CSRF/auth middleware still work.
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sub, ok := apiSubpath(r.URL.Path); ok {
			if app.routeAutomation(w, r, sub) {
				return
			}
		}
		app.ServeHTTP(w, r)
	})
	srv := httptest.NewServer(handler)
	defer srv.Close()
	c := newTestClient(t, srv)

	// 1) GET settings defaults.
	status, m, hdr := c.json(http.MethodGet, "/api/v1/settings", nil)
	if status != 200 || !strings.HasPrefix(hdr.Get("Content-Type"), "application/json") || hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("GET settings status=%d content-type=%q cache=%q body=%v", status, hdr.Get("Content-Type"), hdr.Get("Cache-Control"), m)
	}
	if m["retention"] != float64(7) || m["autoCleanup"] != false || m["cleanupTime"] != "03:30" || m["notify"] != true {
		t.Fatalf("GET settings defaults wrong: %v", m)
	}
	if _, has := m["nextCleanupAt"]; has {
		t.Fatalf("nextCleanupAt should be omitted with auto off: %v", m)
	}
	if m["serverTime"] != float64(fixed.Unix()) {
		t.Fatalf("serverTime=%v want %d", m["serverTime"], fixed.Unix())
	}
	if _, has := m["lastCleanupAt"]; has {
		t.Fatalf("lastCleanupAt should be omitted before any run: %v", m)
	}

	// 2) PUT without CSRF headers is rejected by checkWrite and changes nothing.
	cNoCSRF := newTestClient(t, srv)
	resp, raw := cNoCSRF.request(http.MethodPut, "/api/v1/settings", map[string]any{"retention": 2}, nil)
	var em map[string]any
	_ = json.Unmarshal(raw, &em)
	if resp.StatusCode != http.StatusForbidden || em["code"] != "csrf_required" {
		t.Fatalf("PUT without CSRF status=%d body=%s", resp.StatusCode, string(raw))
	}
	if got := auto.Settings(); got.Retention != 7 {
		t.Fatalf("rejected PUT changed settings: %+v", got)
	}

	c.loadCSRF()
	// 3) PUT full patch with CSRF.
	status, m, _ = c.json(http.MethodPut, "/api/v1/settings", map[string]any{
		"retention": 1, "autoCleanup": true, "cleanupTime": "04:05", "notify": false,
	})
	if status != 200 || m["retention"] != float64(1) || m["autoCleanup"] != true || m["cleanupTime"] != "04:05" || m["notify"] != false {
		t.Fatalf("PUT settings status=%d body=%v", status, m)
	}
	if m["nextCleanupAt"] != float64(fixed.Unix()) {
		t.Fatalf("PUT settings nextCleanupAt=%v want pending catch-up now=%d", m["nextCleanupAt"], fixed.Unix())
	}
	// Unknown/status fields echoed back are ignored; partial patch works.
	status, m, _ = c.json(http.MethodPut, "/api/v1/settings", map[string]any{
		"notify": true, "nextCleanupAt": 123, "lastCleanupAt": 456, "serverTime": 789, "visitor": "ignored",
	})
	if status != 200 || m["notify"] != true || m["retention"] != float64(1) || m["autoCleanup"] != true || m["cleanupTime"] != "04:05" || m["lastCleanupAt"] != nil {
		t.Fatalf("partial PUT settings wrong: status=%d body=%v", status, m)
	}

	// 4) Invalid settings -> 400 invalid_settings in the standard error shape.
	for _, body := range []map[string]any{
		{"retention": 101},
		{"retention": -1},
		{"retention": 1.5},
		{"retention": "many"},
		{"cleanupTime": "24:00"},
		{"cleanupTime": "3:30"},
		{"cleanupTime": "12:60"},
		{"retention": 2, "cleanupTime": "bad"},
	} {
		status, em, _ = c.json(http.MethodPut, "/api/v1/settings", body)
		if status != http.StatusBadRequest || em["code"] != "invalid_settings" {
			t.Fatalf("invalid PUT %v -> status=%d body=%v", body, status, em)
		}
		errObj, _ := em["error"].(map[string]any)
		if errObj["code"] != "invalid_settings" || errObj["message"] == "" || errObj["message"] == nil {
			t.Fatalf("invalid PUT error shape wrong: %v", em)
		}
	}
	if got := auto.Settings(); got.Retention != 1 || got.CleanupTime != "04:05" || !got.AutoCleanup || !got.Notify {
		t.Fatalf("invalid PUTs changed settings: %+v", got)
	}
	// retention as string "all" and numeric string are accepted over HTTP.
	status, m, _ = c.json(http.MethodPut, "/api/v1/settings", map[string]any{"retention": "all"})
	if status != 200 || m["retention"] != float64(0) {
		t.Fatalf("PUT retention=all status=%d body=%v", status, m)
	}
	if _, has := m["nextCleanupAt"]; has {
		t.Fatalf("nextCleanupAt should be omitted with retention=0: %v", m)
	}
	status, m, _ = c.json(http.MethodPut, "/api/v1/settings", map[string]any{"retention": "1"})
	if status != 200 || m["retention"] != float64(1) {
		t.Fatalf("PUT retention=\"1\" status=%d body=%v", status, m)
	}

	// 5) GET /automation alias.
	status, m, _ = c.json(http.MethodGet, "/api/v1/automation", nil)
	if status != 200 || m["retention"] != float64(1) || m["autoCleanup"] != true || m["cleanupTime"] != "04:05" {
		t.Fatalf("GET /automation alias wrong: status=%d body=%v", status, m)
	}
	if status, _, _ := c.json(http.MethodPut, "/api/v1/automation", map[string]any{"retention": 3}); status != http.StatusMethodNotAllowed {
		t.Fatalf("PUT /automation alias status=%d want 405", status)
	}

	// 6) Preview: read-only, policy-consistent.
	status, m, _ = c.json(http.MethodGet, "/api/v1/cleanup/preview", nil)
	if status != 200 {
		t.Fatalf("GET preview status=%d body=%v", status, m)
	}
	if m["retention"] != float64(1) || m["generatedAt"] != float64(fixed.Unix()) || m["selected"] != "backups" {
		t.Fatalf("preview header wrong: %v", m)
	}
	if m["eligibleCount"] != float64(1) || m["eligibleBytes"] != float64(oldRec.SizeBytes) {
		t.Fatalf("preview counts wrong: eligibleCount=%v eligibleBytes=%v want 1/%d", m["eligibleCount"], m["eligibleBytes"], oldRec.SizeBytes)
	}
	recs, _ := m["eligibleRecords"].([]any)
	if len(recs) != 1 {
		t.Fatalf("preview eligibleRecords=%v", m["eligibleRecords"])
	}
	cand, _ := recs[0].(map[string]any)
	if cand["id"] != oldID || cand["name"] != "20261101_000000" || cand["deviceName"] != "Mi 12S" || cand["deviceId"] != "a1b2c3d4e5f6" || cand["kind"] != "all" || cand["sizeBytes"] != float64(oldRec.SizeBytes) || cand["createdAt"] == nil || cand["createdAt"] == float64(0) {
		t.Fatalf("preview candidate wrong: %v", cand)
	}
	groups, _ := m["groups"].([]any)
	if len(groups) != 3 {
		t.Fatalf("preview groups=%d want 3 (Mi12S/all, Mi12S/app, R/all): %v", len(groups), m["groups"])
	}
	for _, g := range groups {
		gm, _ := g.(map[string]any)
		if gm["deviceId"] == "a1b2c3d4e5f6" && gm["kind"] == "all" {
			if gm["total"] != float64(3) || gm["complete"] != float64(2) || gm["incomplete"] != float64(1) || gm["kept"] != float64(1) || gm["eligible"] != float64(1) {
				t.Fatalf("Mi12S/all group wrong: %v", gm)
			}
		}
	}
	autoMUSTStat(t, autoRecordDir(backupRoot, oldRec), true)
	if _, statErr := os.Lstat(filepath.Join(backupRoot, trashDirName)); !os.IsNotExist(statErr) {
		t.Fatalf("preview must not create trash")
	}
	if _, ok := auto.TaskByID("cleanup-none"); ok {
		t.Fatalf("unexpected cleanup task after preview")
	}

	// 7) POST /cleanup without CSRF -> 403, no mutation.
	resp, raw = cNoCSRF.request(http.MethodPost, "/api/v1/cleanup", map[string]any{}, nil)
	_ = json.Unmarshal(raw, &em)
	if resp.StatusCode != http.StatusForbidden || em["code"] != "csrf_required" {
		t.Fatalf("POST cleanup without CSRF status=%d body=%s", resp.StatusCode, string(raw))
	}
	autoMUSTStat(t, autoRecordDir(backupRoot, oldRec), true)

	// 8) POST /cleanup with CSRF (empty body) -> completed result; moves to trash.
	resp, raw = c.request(http.MethodPost, "/api/v1/cleanup", nil, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("POST cleanup status=%d body=%s", resp.StatusCode, string(raw))
	}
	var result CleanupResult
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatalf("POST cleanup body not a CleanupResult: %v body=%s", err, string(raw))
	}
	if !result.OK || result.State != "completed" || result.Moved != 1 || result.Failed != 0 || result.EligibleCount != 1 || result.Trigger != "manual" || result.MovedBytes != oldRec.SizeBytes || result.PlannedBytes != oldRec.SizeBytes {
		t.Fatalf("POST cleanup result wrong: %+v", result)
	}
	if !strings.HasPrefix(result.TaskID, "cleanup-") || len(result.Results) != 1 || !result.Results[0].OK || result.Results[0].ID != oldID || result.Results[0].TrashID == "" {
		t.Fatalf("POST cleanup task/results wrong: %+v", result)
	}
	autoMUSTStat(t, autoRecordDir(backupRoot, oldRec), false)
	if trash := app.storage.ListTrash(); trash.Count != 1 || trash.Entries[0].OriginalRelPath != oldRec.RelPath {
		t.Fatalf("trash after HTTP cleanup wrong: %+v", trash)
	}

	// 9) GET /tasks -> object with tasks + counts.
	status, m, _ = c.json(http.MethodGet, "/api/v1/tasks", nil)
	if status != 200 {
		t.Fatalf("GET tasks status=%d body=%v", status, m)
	}
	tasksAny, ok := m["tasks"].([]any)
	if !ok {
		t.Fatalf("GET tasks must return {tasks:[...],counts:{...}}: %v", m)
	}
	counts, _ := m["counts"].(map[string]any)
	if counts["total"] != float64(5) || counts["active"] != float64(1) || counts["terminal"] != float64(4) || counts["receiving"] != float64(1) || counts["completed"] != float64(4) {
		t.Fatalf("GET tasks counts wrong: %v (len=%d)", counts, len(tasksAny))
	}
	var cleanupTaskID, receivingID, completedBackupID, receivingRecordID string
	decoded := map[string]map[string]any{}
	for _, tv := range tasksAny {
		tm, _ := tv.(map[string]any)
		id, _ := tm["id"].(string)
		decoded[id] = tm
		switch {
		case tm["kind"] == "cleanup":
			cleanupTaskID = id
			if tm["state"] != "completed" || tm["bytes"] != float64(result.MovedBytes) || tm["totalBytes"] != float64(result.PlannedBytes) || tm["percent"] != float64(100) || tm["completedAt"] == nil || tm["summary"] == nil || tm["summary"] == "" {
				t.Fatalf("cleanup task JSON wrong: %v", tm)
			}
			if rr, _ := tm["results"].([]any); len(rr) != 1 {
				t.Fatalf("cleanup task results missing: %v", tm)
			}
		case tm["kind"] == "backup" && tm["state"] == "receiving":
			receivingID = id
			receivingRecordID, _ = tm["recordId"].(string)
			if tm["bytes"] == float64(0) || tm["totalBytes"] != float64(0) || tm["percent"] != float64(0) || tm["source"] != "phone" || tm["title"] != "Mi 12S 的备份" || tm["completedAt"] != nil {
				t.Fatalf("receiving backup task JSON wrong: %v", tm)
			}
		case tm["kind"] == "backup" && tm["state"] == "completed" && tm["recordId"] != oldID:
			// pick the first completed backup task that isn't the removed one
			if completedBackupID == "" {
				completedBackupID = id
				if tm["percent"] != float64(100) || tm["bytes"] != tm["totalBytes"] || tm["totalBytes"] == float64(0) || tm["completedAt"] == nil {
					t.Fatalf("completed backup task JSON wrong: %v", tm)
				}
			}
		}
	}
	if cleanupTaskID == "" || receivingID == "" || completedBackupID == "" || receivingRecordID == "" {
		t.Fatalf("missing expected tasks: cleanup=%q receiving=%q completed=%q recvRec=%q", cleanupTaskID, receivingID, completedBackupID, receivingRecordID)
	}
	if decoded[receivingID]["recordId"] == oldID {
		t.Fatalf("receiving task references a moved record")
	}

	// 10) Task actions: error mappings.
	postAction := func(id, action string) (int, map[string]any) {
		t.Helper()
		st, body, _ := c.json(http.MethodPost, "/api/v1/tasks/"+id+"/"+action, map[string]any{})
		return st, body
	}
	if st, body := postAction(cleanupTaskID, "retry"); st != http.StatusConflict || body["code"] != "task_invalid_state" {
		t.Fatalf("retry completed cleanup -> %d %v", st, body)
	}
	if st, body := postAction(completedBackupID, "retry"); st != http.StatusConflict || body["code"] != "task_unsupported" {
		t.Fatalf("retry backup -> %d %v", st, body)
	}
	for _, action := range []string{"pause", "resume", "bogus-action"} {
		if st, body := postAction(receivingID, action); st != http.StatusConflict || body["code"] != "task_unsupported" {
			t.Fatalf("action %q on receiving backup -> %d %v", action, st, body)
		}
	}
	if st, body := postAction("no-such-task", "cancel"); st != http.StatusNotFound || body["code"] != "task_not_found" {
		t.Fatalf("cancel unknown -> %d %v", st, body)
	}
	if st, body := postAction(cleanupTaskID, "cancel"); st != http.StatusConflict || body["code"] != "task_invalid_state" {
		t.Fatalf("cancel completed cleanup -> %d %v", st, body)
	}
	// POST action without CSRF -> 403.
	if resp, raw := cNoCSRF.request(http.MethodPost, "/api/v1/tasks/"+receivingID+"/cancel", map[string]any{}, nil); resp.StatusCode != http.StatusForbidden || !strings.Contains(string(raw), "csrf_required") {
		t.Fatalf("task action without CSRF -> %d %s", resp.StatusCode, string(raw))
	}

	// 11) Cancel the receiving backup via HTTP: history-only; record still on disk.
	resp, raw = c.request(http.MethodPost, "/api/v1/tasks/"+receivingID+"/cancel", map[string]any{}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("cancel receiving backup -> %d %s", resp.StatusCode, string(raw))
	}
	var actionResp struct {
		OK     bool   `json:"ok"`
		Action string `json:"action"`
		Task   Task   `json:"task"`
	}
	if err := json.Unmarshal(raw, &actionResp); err != nil {
		t.Fatalf("cancel response not JSON: %v", err)
	}
	if !actionResp.OK || actionResp.Action != "cancel" || actionResp.Task.ID != receivingID || actionResp.Task.State != "cancelled" || actionResp.Task.CompletedAt == 0 {
		t.Fatalf("cancel response wrong: %+v", actionResp)
	}
	if _, ok := autoRecordByID(t, app.storage, receivingRecordID); !ok {
		t.Fatalf("cancelling backup task deleted files/record")
	}

	// 12) DELETE restrictions.
	// Active task = the freshly cancelled? no, cancelled is terminal. Make a new
	// active receiving record via a second incomplete record and re-poll.
	recv2 := autoAddRecord(t, backupRoot, "R--deadbeefcafe", ".AllBackup", "20261224_000000", false, 5)
	status, m, _ = c.json(http.MethodGet, "/api/v1/tasks", nil)
	tasksAny, _ = m["tasks"].([]any)
	activeID := ""
	for _, tv := range tasksAny {
		tm, _ := tv.(map[string]any)
		if tm["recordId"] == recv2 && tm["state"] == "receiving" {
			activeID, _ = tm["id"].(string)
		}
	}
	if activeID == "" {
		t.Fatalf("new receiving task not present after reconcile: %v", m["tasks"])
	}
	if resp, raw := cNoCSRF.request(http.MethodDelete, "/api/v1/tasks/"+activeID, nil, nil); resp.StatusCode != http.StatusForbidden || !strings.Contains(string(raw), "csrf_required") {
		t.Fatalf("DELETE task without CSRF -> %d %s", resp.StatusCode, string(raw))
	}
	if st, body, _ := c.json(http.MethodDelete, "/api/v1/tasks/"+activeID, nil); st != http.StatusConflict || body["code"] != "task_not_terminal" {
		t.Fatalf("DELETE active task -> %d %v", st, body)
	}
	// Cancelled backup task can be deleted; it must not come back while the
	// record is unchanged.
	status, m, _ = c.json(http.MethodDelete, "/api/v1/tasks/"+receivingID, nil)
	if status != 200 || m["ok"] != true || m["id"] != receivingID || m["message"] == nil {
		t.Fatalf("DELETE cancelled task -> %d %v", status, m)
	}
	status, m, _ = c.json(http.MethodGet, "/api/v1/tasks", nil)
	for _, tv := range m["tasks"].([]any) {
		tm, _ := tv.(map[string]any)
		if tm["id"] == receivingID || tm["recordId"] == receivingRecordID {
			t.Fatalf("deleted backup history resurrected over HTTP: %v", tm)
		}
	}
	if _, ok := autoRecordByID(t, app.storage, receivingRecordID); !ok {
		t.Fatalf("deleting task history removed the backup record")
	}
	// Completed backup task delete sticks too.
	if status, m, _ = c.json(http.MethodDelete, "/api/v1/tasks/"+completedBackupID, nil); status != 200 || m["ok"] != true {
		t.Fatalf("DELETE completed backup task -> %d %v", status, m)
	}
	if _, ok := auto.TaskByID(completedBackupID); ok {
		t.Fatalf("deleted completed backup task still present")
	}
	status, m, _ = c.json(http.MethodGet, "/api/v1/tasks", nil)
	for _, tv := range m["tasks"].([]any) {
		tm, _ := tv.(map[string]any)
		if tm["id"] == completedBackupID {
			t.Fatalf("completed backup history resurrected over HTTP: %v", tm)
		}
	}
	// Cleanup history delete.
	if status, m, _ = c.json(http.MethodDelete, "/api/v1/tasks/"+cleanupTaskID, nil); status != 200 || m["ok"] != true {
		t.Fatalf("DELETE cleanup task -> %d %v", status, m)
	}
	if _, ok := auto.TaskByID(cleanupTaskID); ok {
		t.Fatalf("deleted cleanup task still present")
	}
	// Unknown DELETE -> 404 task_not_found.
	if st, body, _ := c.json(http.MethodDelete, "/api/v1/tasks/nope", nil); st != http.StatusNotFound || body["code"] != "task_not_found" {
		t.Fatalf("DELETE unknown -> %d %v", st, body)
	}

	// 13) Method / allow handling and unknown subpaths.
	if st, _, h := c.json(http.MethodGet, "/api/v1/tasks/some-id", nil); st != http.StatusMethodNotAllowed || h.Get("Allow") != "DELETE" {
		t.Fatalf("GET /tasks/{id} -> %d allow=%q", st, h.Get("Allow"))
	}
	if st, _, h := c.json(http.MethodGet, "/api/v1/cleanup", nil); st != http.StatusMethodNotAllowed || h.Get("Allow") != "POST" {
		t.Fatalf("GET /cleanup -> %d allow=%q", st, h.Get("Allow"))
	}
	if st, _, _ := c.json(http.MethodGet, "/api/v1/settings/extra", nil); st != http.StatusNotFound {
		t.Fatalf("GET /settings/extra -> %d want 404", st)
	}
	if st, _, _ := c.json(http.MethodGet, "/api/v1/tasks/a/b/c", nil); st != http.StatusNotFound {
		t.Fatalf("GET /tasks/a/b/c -> %d want 404", st)
	}
	// Direct handler: unknown sub is not handled (returns false, writes nothing).
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/nope", nil)
	if app.routeAutomation(rr, req, "nope") {
		t.Fatalf("routeAutomation claimed an unknown subpath")
	}
	if rr.Body.Len() != 0 || rr.Code != http.StatusOK {
		t.Fatalf("routeAutomation wrote on unknown subpath: code=%d body=%q", rr.Code, rr.Body.String())
	}

	// 14) Nil automation must yield 503 JSON, never a panic.
	saved := app.automation
	app.automation = nil
	status, m, _ = c.json(http.MethodGet, "/api/v1/settings", nil)
	if status != http.StatusServiceUnavailable || m["code"] != "automation_unavailable" {
		t.Fatalf("nil automation GET settings -> %d %v", status, m)
	}
	if st, body, _ := c.json(http.MethodPost, "/api/v1/cleanup", map[string]any{}); st != http.StatusServiceUnavailable || body["code"] != "automation_unavailable" {
		t.Fatalf("nil automation POST cleanup -> %d %v", st, body)
	}
	if st, body, _ := c.json(http.MethodGet, "/api/v1/tasks", nil); st != http.StatusServiceUnavailable || body["code"] != "automation_unavailable" {
		t.Fatalf("nil automation GET tasks -> %d %v", st, body)
	}
	app.automation = saved
}
