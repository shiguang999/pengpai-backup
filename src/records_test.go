package main

import (
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseDeviceDir(t *testing.T) {
	valid := []struct{ name, label, id string }{
		{"a1b2c3d4e5f6", "", "a1b2c3d4e5f6"},
		{"Mi 12S--a1b2c3d4e5f6", "Mi 12S", "a1b2c3d4e5f6"},
		{"小米 14--0123456789ab", "小米 14", "0123456789ab"},
		{"Redmi_K70-Pro--deadbeefcafe", "Redmi_K70-Pro", "deadbeefcafe"},
		{"设备--ffffffffffff", "设备", "ffffffffffff"},
		{"a1b2c3d4e5f6--0123456789ab", "a1b2c3d4e5f6", "0123456789ab"},
	}
	for _, tc := range valid {
		label, id, ok := parseDeviceDir(tc.name)
		if !ok || label != tc.label || id != tc.id {
			t.Errorf("parseDeviceDir(%q) = (%q, %q, %v), want (%q, %q, true)", tc.name, label, id, ok, tc.label, tc.id)
		}
	}
	invalid := []string{
		"", "not-a-device", "Mi 12S--A1B2C3D4E5F6", "Mi 12S--a1b2c3d4e5f", "Mi 12S--a1b2c3d4e5f6x",
		"--a1b2c3d4e5f6", ".hidden--a1b2c3d4e5f6", "bad*name--a1b2c3d4e5f6",
		strings.Repeat("x", 33) + "--a1b2c3d4e5f6", "Mi/12--a1b2c3d4e5f6",
	}
	for _, name := range invalid {
		if label, id, ok := parseDeviceDir(name); ok {
			t.Errorf("parseDeviceDir(%q) unexpectedly accepted: label=%q id=%q", name, label, id)
		}
	}
}

func TestScanBackupLayout(t *testing.T) {
	root := t.TempDir()
	share := filepath.Join(root, "share")
	if err := os.MkdirAll(share, 0o755); err != nil {
		t.Fatal(err)
	}
	backup := makeBackupFixture(t, root)
	res := ScanBackup(backup)

	if len(res.Devices) != 2 {
		t.Fatalf("devices=%d, want 2: %+v", len(res.Devices), res.Devices)
	}
	if res.Devices[0].ID != "a1b2c3d4e5f6" || res.Devices[0].Name != "Mi 12S" || res.Devices[1].ID != "deadbeefcafe" {
		t.Fatalf("unexpected device metadata: %+v", res.Devices)
	}
	if res.Devices[0].RecordCount != 3 || res.Devices[0].CompleteCount != 2 || res.Devices[0].IncompleteCount != 1 {
		t.Fatalf("device counts wrong: %+v", res.Devices[0])
	}
	if len(res.Records) != 4 {
		t.Fatalf("records=%d, want 4: %v", len(res.Records), recordNames(res.Records))
	}
	if res.Summary.Complete != 3 || res.Summary.Incomplete != 1 || res.Summary.Devices != 2 || res.Summary.Records != 4 {
		t.Fatalf("summary wrong: %+v", res.Summary)
	}
	byName := map[string]Record{}
	for _, r := range res.Records {
		byName[r.Name] = r
	}
	r1 := byName["20261213_223000"]
	wantSize := int64(len("<backup/>") + len("hello smoke 你好") + len("JPEGDATA"))
	if r1.Complete != true || r1.HasDescriptor != true || r1.Status != "complete" || r1.SizeBytes != wantSize || r1.FileCount != 4 {
		t.Errorf("r1 metadata wrong: %+v (wantSize=%d)", r1, wantSize)
	}
	if r1.Kind != "all" || r1.KindLabel != "全部备份" || r1.DeviceID != "a1b2c3d4e5f6" || r1.DeviceName != "Mi 12S" {
		t.Errorf("r1 device/kind metadata wrong: %+v", r1)
	}
	if r1.RelPath != ".guicang-devices/Mi 12S--a1b2c3d4e5f6/.AllBackup/20261213_223000" {
		t.Errorf("r1 relPath=%q", r1.RelPath)
	}
	decoded, err := decodeRecordID(r1.ID)
	if err != nil || decoded != r1.RelPath {
		t.Errorf("record ID round-trip failed: %q -> %q err=%v", r1.ID, decoded, err)
	}
	if r1.CreatedAt != "2026-12-13T22:30:00+08:00" && r1.CreatedAt[:10] != "2026-12-13" {
		// The timestamp is parsed in time.Local; the date part must still be 2026-12-13.
		t.Errorf("r1 CreatedAt=%q, want local 2026-12-13T22:30:00", r1.CreatedAt)
	}
	r2 := byName["20261214_010203"]
	if r2.Complete || r2.Status != "incomplete" || !r2.HasDescriptor || r2.FileCount != 2 || r2.SizeBytes != int64(len("<partial/>")+10) {
		t.Errorf("incomplete record metadata wrong: %+v", r2)
	}
	r3 := byName["20261215_120000"]
	if r3.Kind != "app" || r3.KindLabel != "应用备份" || !r3.Complete || r3.FileCount != 3 || r3.SizeBytes != int64(len("<apps/>")+77) {
		t.Errorf("app record metadata wrong: %+v", r3)
	}
	// Records sorted newest timestamp first.
	if res.Records[0].Name != "20261215_120000" || res.Records[len(res.Records)-1].Name != "20261101_090000" {
		t.Errorf("records not sorted newest-first: %v", recordNames(res.Records))
	}
	if res.Summary.TotalBytes != r1.SizeBytes+r2.SizeBytes+r3.SizeBytes+byName["20261101_090000"].SizeBytes {
		t.Errorf("summary total bytes mismatch: %d", res.Summary.TotalBytes)
	}
	if len(res.Warnings) != 0 {
		t.Errorf("unexpected warnings: %v", res.Warnings)
	}

	// A missing layout is an empty result, not an error.
	empty := ScanBackup(filepath.Join(root, "does-not-exist"))
	if len(empty.Records) != 0 || len(empty.Devices) != 0 {
		t.Errorf("missing layout should be empty: %+v", empty)
	}
	if empty.Records == nil || empty.Devices == nil {
		t.Errorf("empty scan should return non-nil slices for JSON")
	}
}

func recordNames(recs []Record) []string {
	out := make([]string, 0, len(recs))
	for _, r := range recs {
		out = append(out, r.Name)
	}
	return out
}

func TestScanBackupExcludesJunctionTarget(t *testing.T) {
	root := t.TempDir()
	backup := makeBackupFixture(t, root)
	recDir := filepath.Join(backup, ".guicang-devices", "Mi 12S--a1b2c3d4e5f6", ".AllBackup", "20261213_223000")
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte(strings.Repeat("S", 4096)), 0o644); err != nil {
		t.Fatal(err)
	}
	if !makeJunction(t, filepath.Join(recDir, "J"), outside) {
		t.Skip("junction creation is not permitted in this environment")
	}
	res := ScanBackup(backup)
	for _, r := range res.Records {
		if r.Name != "20261213_223000" {
			continue
		}
		if r.FileCount != 4 || r.SizeBytes != int64(len("<backup/>")+len("hello smoke 你好")+len("JPEGDATA")) {
			t.Errorf("junction target leaked into scan: files=%d size=%d", r.FileCount, r.SizeBytes)
		}
		if r.SkippedLinks != 1 {
			t.Errorf("SkippedLinks=%d, want 1", r.SkippedLinks)
		}
		return
	}
	t.Fatal("expected record not found")
}

func TestStorageSelectionAndViews(t *testing.T) {
	root := t.TempDir()
	share := filepath.Join(root, "share")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(share, 0o755); err != nil {
		t.Fatal(err)
	}
	makeBackupFixture(t, share)
	s, err := NewStorage(dataDir, share, nil)
	if err != nil {
		t.Fatalf("NewStorage: %v", err)
	}
	// Exactly one candidate with a layout -> auto-selected.
	if got := s.SelectedRel(); got != "backups" {
		t.Fatalf("auto-selected=%q, want backups", got)
	}
	view := s.View()
	if !view.SelectedExists || len(view.Candidates) != 1 || view.Candidates[0].Rel != "backups" || !view.Candidates[0].HasDevices || !view.Candidates[0].Selected {
		t.Fatalf("unexpected storage view: %+v", view)
	}
	if view.Capacity.TotalBytes <= 0 || view.Capacity.Error != "" || !view.Writable {
		t.Fatalf("capacity/writable wrong: %+v writable=%v", view.Capacity, view.Writable)
	}

	// Filters.
	all := s.RecordsView("", "", "")
	if len(all.Records) != 4 {
		t.Fatalf("all records=%d", len(all.Records))
	}
	if v := s.RecordsView("", "app", ""); len(v.Records) != 1 || v.Records[0].Kind != "app" {
		t.Errorf("kind=app filter: %v", recordNames(v.Records))
	}
	if v := s.RecordsView("", "", "incomplete"); len(v.Records) != 1 || v.Records[0].Name != "20261214_010203" {
		t.Errorf("incomplete filter: %v", recordNames(v.Records))
	}
	if v := s.RecordsView("deadbeefcafe", "", ""); len(v.Records) != 1 || v.Records[0].DeviceID != "deadbeefcafe" {
		t.Errorf("device id filter: %v", recordNames(v.Records))
	}
	if v := s.RecordsView("no-such-device", "", ""); len(v.Records) != 0 || v.Records == nil {
		t.Errorf("unknown device filter should yield empty non-nil list: %#v", v.Records)
	}

	// Selecting a new directory creates the layout; traversal/absolute escapes fail.
	if _, err := s.Select("新建 备份", true); err != nil {
		t.Fatalf("Select(create): %v", err)
	}
	if s.SelectedRel() != "新建 备份" {
		t.Fatalf("selected=%q", s.SelectedRel())
	}
	info, err := os.Stat(filepath.Join(share, "新建 备份", ".guicang-devices"))
	if err != nil || !info.IsDir() {
		t.Fatalf("created layout missing: %v", err)
	}
	if _, err := s.Select("../escape", true); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("Select traversal err=%v, want ErrInvalidPath", err)
	}
	if _, err := s.Select(filepath.Join(root, "outside"), false); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("Select absolute outside err=%v, want ErrInvalidPath", err)
	}
	if _, err := s.Select("missing-dir", false); !errors.Is(err, ErrNotFound) {
		t.Errorf("Select missing err=%v, want ErrNotFound", err)
	}
	if _, err := s.Select("backups", false); err != nil {
		t.Fatalf("re-select backups: %v", err)
	}
	// New selection persisted; a second Storage instance (restart) restores it.
	s2, err := NewStorage(dataDir, share, nil)
	if err != nil {
		t.Fatalf("NewStorage reopen: %v", err)
	}
	if s2.SelectedRel() != "backups" {
		t.Errorf("reloaded selection=%q, want backups", s2.SelectedRel())
	}
}

func TestTrashRestorePermanentPurge(t *testing.T) {
	root := t.TempDir()
	share := filepath.Join(root, "share")
	if err := os.MkdirAll(share, 0o755); err != nil {
		t.Fatal(err)
	}
	backup := makeBackupFixture(t, share)
	outside := filepath.Join(root, "outside secret")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("TOP SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := NewStorage(filepath.Join(root, "data"), share, nil)
	if err != nil {
		t.Fatalf("NewStorage: %v", err)
	}
	records := s.RecordsView("", "", "").Records
	byName := map[string]Record{}
	for _, r := range records {
		byName[r.Name] = r
	}
	incomplete := byName["20261214_010203"]
	appRec := byName["20261215_120000"]
	allRec := byName["20261213_223000"]

	tampered := base64.RawURLEncoding.EncodeToString([]byte(".guicang-devices/../../outside secret"))
	tampered2 := base64.RawURLEncoding.EncodeToString([]byte(".guicang-devices/Mi 12S--a1b2c3d4e5f6/.AllBackup/../../../outside secret"))

	// Trash moves to .guicang-trash/<id>/{meta.json,record}; tampered ids fail safely.
	results, err := s.TrashRecords([]string{incomplete.ID, tampered, tampered2})
	if err != nil {
		t.Fatalf("TrashRecords: %v", err)
	}
	if len(results) != 3 || !results[0].OK || results[1].OK || results[2].OK {
		t.Fatalf("trash results wrong: %+v", results)
	}
	if results[0].TrashID == "" || results[0].Name != incomplete.Name {
		t.Errorf("trash result metadata wrong: %+v", results[0])
	}
	if _, err := os.Stat(filepath.Join(backup, filepath.FromSlash(incomplete.RelPath))); !os.IsNotExist(err) {
		t.Errorf("trashed record still exists at original path (err=%v)", err)
	}
	trashRoot := filepath.Join(backup, ".guicang-trash")
	entry := filepath.Join(trashRoot, results[0].TrashID)
	if data, err := os.ReadFile(filepath.Join(entry, "meta.json")); err != nil || !strings.Contains(string(data), incomplete.RelPath) {
		t.Errorf("trash meta missing/wrong: data=%q err=%v", data, err)
	}
	if info, err := os.Stat(filepath.Join(entry, "record", "partial.bin")); err != nil || info.Size() != 10 {
		t.Errorf("trash payload missing/wrong: %v", err)
	}
	// Trash folder is not scanned as a record/device.
	after := s.RecordsView("", "", "")
	if len(after.Records) != 3 {
		t.Errorf("after trash records=%d, want 3", len(after.Records))
	}
	tv := s.ListTrash()
	if tv.Count != 1 || tv.Entries[0].ID != results[0].TrashID || tv.Entries[0].OriginalRelPath != incomplete.RelPath {
		t.Fatalf("trash view wrong: %+v", tv)
	}

	// Restore puts the record back.
	rres, err := s.RestoreTrash([]string{results[0].TrashID, "missing-entry"})
	if err != nil {
		t.Fatalf("RestoreTrash: %v", err)
	}
	if len(rres) != 2 || !rres[0].OK || rres[1].OK {
		t.Fatalf("restore results wrong: %+v", rres)
	}
	if _, err := os.Stat(filepath.Join(backup, filepath.FromSlash(incomplete.RelPath), "partial.bin")); err != nil {
		t.Errorf("restored record missing: %v", err)
	}
	if tv := s.ListTrash(); tv.Count != 0 {
		t.Errorf("trash should be empty after restore: %+v", tv)
	}

	// Trash again then purge; outside target must survive tampered and normal purges.
	if _, err := s.TrashRecords([]string{incomplete.ID}); err != nil {
		t.Fatalf("TrashRecords 2: %v", err)
	}
	tv = s.ListTrash()
	purgeRes, err := s.PurgeTrash([]string{tv.Entries[0].ID, tampered})
	if err != nil {
		t.Fatalf("PurgeTrash: %v", err)
	}
	if len(purgeRes) != 2 || !purgeRes[0].OK || purgeRes[1].OK {
		t.Fatalf("purge results wrong: %+v", purgeRes)
	}
	if _, err := os.Lstat(filepath.Join(trashRoot, tv.Entries[0].ID)); !os.IsNotExist(err) {
		t.Errorf("purged trash entry still present: %v", err)
	}

	// Permanent delete of a normal record, and of a record containing a junction:
	// the junction is unlinked while its target stays intact.
	perm, err := s.PermanentDeleteRecords([]string{appRec.ID, tampered})
	if err != nil {
		t.Fatalf("PermanentDeleteRecords: %v", err)
	}
	if len(perm) != 2 || !perm[0].OK || perm[1].OK {
		t.Fatalf("permanent results wrong: %+v", perm)
	}
	if _, err := os.Lstat(filepath.Join(backup, filepath.FromSlash(appRec.RelPath))); !os.IsNotExist(err) {
		t.Errorf("permanently deleted record still present: %v", err)
	}
	allDir := filepath.Join(backup, filepath.FromSlash(allRec.RelPath))
	if !makeJunction(t, filepath.Join(allDir, "J"), outside) {
		t.Log("junction not creatable; skipping junction-delete assertion")
	} else {
		perm2, err := s.PermanentDeleteRecords([]string{allRec.ID})
		if err != nil || len(perm2) != 1 || !perm2[0].OK {
			t.Fatalf("permanent delete with junction failed: %v %+v", err, perm2)
		}
		if _, err := os.Lstat(allDir); !os.IsNotExist(err) {
			t.Errorf("record dir still present after delete: %v", err)
		}
		if data, err := os.ReadFile(filepath.Join(outside, "secret.txt")); err != nil || string(data) != "TOP SECRET" {
			t.Errorf("outside junction target was affected: data=%q err=%v", data, err)
		}
	}
	if _, err := os.Stat(filepath.Join(outside, "secret.txt")); err != nil {
		t.Errorf("outside file vanished: %v", err)
	}

	// Trash with no selection is a selection-level error.
	empty := &Storage{shareReal: share, settingsPath: filepath.Join(root, "none.json")}
	if _, err := empty.TrashRecords([]string{appRec.ID}); !errors.Is(err, ErrNoSelection) {
		t.Errorf("TrashRecords without selection err=%v, want ErrNoSelection", err)
	}
	_ = outside
}

func TestFilesListAndOpenFileSafety(t *testing.T) {
	root := t.TempDir()
	share := filepath.Join(root, "share")
	if err := os.MkdirAll(share, 0o755); err != nil {
		t.Fatal(err)
	}
	backup := makeBackupFixture(t, share)
	s, err := NewStorage(filepath.Join(root, "data"), share, nil)
	if err != nil {
		t.Fatalf("NewStorage: %v", err)
	}
	recRel := ".guicang-devices/Mi 12S--a1b2c3d4e5f6/.AllBackup/20261213_223000"
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("TOP SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}
	junctionOK := makeJunction(t, filepath.Join(backup, filepath.FromSlash(recRel), "J"), outside)

	rootList, err := s.ListFiles(".")
	if err != nil {
		t.Fatalf("ListFiles(.): %v", err)
	}
	if len(rootList.Entries) == 0 || rootList.Entries[0].Name != ".guicang-devices" || rootList.Entries[0].Type != "dir" || rootList.Parent != "" {
		t.Errorf("root listing wrong: %+v", rootList)
	}
	recList, err := s.ListFiles(recRel)
	if err != nil {
		t.Fatalf("ListFiles(record): %v", err)
	}
	names := map[string]FileEntry{}
	for _, e := range recList.Entries {
		names[e.Name] = e
	}
	if _, ok := names["notes.txt"]; !ok {
		t.Errorf("notes.txt missing: %+v", recList.Entries)
	}
	if _, ok := names["相册"]; !ok || names["相册"].Type != "dir" {
		t.Errorf("相册 dir missing/typed wrong: %+v", recList.Entries)
	}
	if junctionOK {
		if _, ok := names["J"]; ok {
			t.Errorf("junction must not be listed: %+v", recList.Entries)
		}
		if len(recList.Warnings) == 0 {
			t.Errorf("expected a warning for the ignored junction")
		}
		if _, _, _, err := s.OpenFile(recRel + "/J/secret.txt"); !errors.Is(err, ErrUnsafePath) {
			t.Errorf("OpenFile through junction err=%v, want ErrUnsafePath", err)
		}
		if _, err := s.ListFiles(recRel + "/J"); !errors.Is(err, ErrUnsafePath) {
			t.Errorf("ListFiles through junction err=%v, want ErrUnsafePath", err)
		}
	}

	for _, bad := range []string{"../outside", recRel + "/../../../../x", "/etc/passwd", `a\b`, "a//b", "C:/Windows/win.ini"} {
		if _, err := s.ListFiles(bad); err == nil {
			t.Errorf("ListFiles(%q) should fail", bad)
		}
		if _, _, _, err := s.OpenFile(bad); err == nil {
			t.Errorf("OpenFile(%q) should fail", bad)
		}
	}
	if _, _, _, err := s.OpenFile(recRel); err == nil {
		t.Errorf("OpenFile on a directory should fail")
	}
	if _, err := s.ListFiles(recRel + "/notes.txt"); err == nil {
		t.Errorf("ListFiles on a file should fail")
	}
	if _, err := s.ListFiles("no-such-dir"); !errors.Is(err, ErrNotFound) {
		t.Errorf("ListFiles missing err=%v, want ErrNotFound", err)
	}

	f, info, name, err := s.OpenFile(recRel + "/notes.txt")
	if err != nil {
		t.Fatalf("OpenFile(notes.txt): %v", err)
	}
	defer f.Close()
	if name != "notes.txt" || info.Size() != int64(len("hello smoke 你好")) {
		t.Errorf("OpenFile metadata wrong: name=%q size=%d", name, info.Size())
	}
	buf := make([]byte, 64)
	n, _ := f.Read(buf)
	if string(buf[:n]) != "hello smoke 你好" {
		t.Errorf("OpenFile content=%q", string(buf[:n]))
	}
}
