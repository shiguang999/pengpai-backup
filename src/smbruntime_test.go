package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestBoundedLineWriterRingAndSanitization(t *testing.T) {
	w := newBoundedLineWriter(3)
	if _, err := w.Write([]byte("one\n two \nthree\nfour\npartial")); err != nil {
		t.Fatal(err)
	}
	got := w.Lines()
	want := []string{"two", "three", "four"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("lines=%q want %q", got, want)
	}
	// A trailing line without newline is only committed by Flush, then the
	// ring drops the oldest entry again.
	w.Flush()
	got = w.Lines()
	if len(got) != 3 || got[2] != "partial" || got[0] != "three" {
		t.Fatalf("after Flush lines=%q", got)
	}
	// Secrets are redacted at capture time; oversized lines are truncated.
	secretLine := "pengpai-smbd: root refused token=smbsecret99 password=hunter2 Authorization: Bearer abc.def.ghi"
	if _, err := w.Write([]byte(secretLine + "\n")); err != nil {
		t.Fatal(err)
	}
	if last := w.Last(); strings.Contains(last, "smbsecret99") || strings.Contains(last, "hunter2") || strings.Contains(last, "abc.def.ghi") {
		t.Errorf("secret leaked into ring: %q", last)
	} else if !strings.Contains(last, "[redacted]") || !strings.Contains(last, "root refused") {
		t.Errorf("diagnostic text lost or not redacted: %q", last)
	}
	long := strings.Repeat("x", 2000)
	_, _ = w.Write([]byte(long + "\n"))
	if last := w.Last(); len([]rune(last)) > 502 {
		t.Errorf("long stderr line not truncated: runes=%d", len([]rune(last)))
	}
	// Many partial chunks without a newline remain bounded in memory.
	for i := 0; i < 100; i++ {
		_, _ = w.Write([]byte(strings.Repeat("y", 500)))
	}
	w.Flush()
	if last := w.Last(); len([]rune(last)) > 502 {
		t.Errorf("unbounded partial line: runes=%d", len([]rune(last)))
	}
	// Empty input and blank lines do not create entries.
	before := len(w.Lines())
	_, _ = w.Write([]byte("\n\n"))
	if len(w.Lines()) != before {
		t.Errorf("blank lines changed the ring")
	}
	// Concurrent writers must not race/corrupt line accounting.
	w2 := newBoundedLineWriter(50)
	done := make(chan struct{})
	for g := 0; g < 4; g++ {
		go func() {
			for i := 0; i < 25; i++ {
				_, _ = w2.Write([]byte("line with token=secretvalue\n"))
			}
			done <- struct{}{}
		}()
	}
	for g := 0; g < 4; g++ {
		<-done
	}
	w2.Flush()
	if len(w2.Lines()) != 50 {
		t.Errorf("concurrent ring len=%d want 50", len(w2.Lines()))
	}
	for _, line := range w2.Lines() {
		if strings.Contains(line, "secretvalue") {
			t.Fatalf("concurrent line leaked secret: %q", line)
		}
	}
}

func fakeSMBFailCommand() *exec.Cmd {
	if runtime.GOOS == "windows" {
		return exec.Command("cmd.exe", "/c", `echo pengpai-smbd: root E:\ is a filesystem root; refusing to share it token=smbsecret99 1>&2 & exit 2`)
	}
	return exec.Command("sh", "-c", `echo 'pengpai-smbd: root "E:/" is a filesystem root; refusing to share it token=smbsecret99' >&2; exit 2`)
}

func TestSMBHelperExit2StderrReachesErrorWarningLogAndDiagnostics(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	shareDir := filepath.Join(root, "share")
	for _, d := range []string{dataDir, shareDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	helper := filepath.Join(root, "pengpai-smbd.exe")
	if err := os.WriteFile(helper, []byte("fake helper placeholder"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PENGPAI_SMB_HELPER", helper)
	t.Setenv("PENGPAI_SMB_BIND", "127.0.0.1")
	t.Setenv("PENGPAI_SMB_PORT", "0")
	t.Setenv("PENGPAI_SMB", "")
	t.Setenv("PENGPAI_SMB_ALLOW", "")

	log := quietLog(t, filepath.Join(root, "logs"))
	rt := newSMBRuntime(Config{DataDir: dataDir, ShareDir: shareDir}, log)
	if rt.helper != helper {
		t.Fatalf("helper path=%q, want %q", rt.helper, helper)
	}
	// Replace the helper process with a cross-platform stand-in that writes one
	// diagnostic stderr line (with a secret) and exits 2, mirroring the real
	// "root is a filesystem root" refusal.
	rt.command = func(name string, args ...string) *exec.Cmd { return fakeSMBFailCommand() }
	t.Cleanup(func() { rt.Stop(time.Second) })

	err := rt.Start()
	if err == nil {
		t.Fatal("expected Start to fail for helper exit 2")
	}
	msg := err.Error()
	if !strings.Contains(msg, "exited before ready") || !strings.Contains(msg, "filesystem root") {
		t.Errorf("Start error lacks actionable helper stderr: %q", msg)
	}
	if strings.Contains(msg, "smbsecret99") || !strings.Contains(msg, "[redacted]") {
		t.Errorf("Start error did not sanitize stderr: %q", msg)
	}

	info := rt.Info()
	if info.Running {
		t.Errorf("helper should not be running: %+v", info)
	}
	if info.Root == "" || info.Port == 0 || info.Helper != helper {
		t.Errorf("SMB info lost root/port/helper: %+v", info)
	}
	if !strings.Contains(info.Warning, "filesystem root") || !strings.Contains(info.Warning, "[redacted]") {
		t.Errorf("SMB warning does not surface helper stderr: %q", info.Warning)
	}
	if strings.Contains(info.Warning, "smbsecret99") {
		t.Errorf("SMB warning leaked secret: %q", info.Warning)
	}
	if len(info.StderrTail) == 0 || !strings.Contains(strings.Join(info.StderrTail, "\n"), "filesystem root") {
		t.Errorf("SMBInfo.StderrTail missing diagnostic: %v", info.StderrTail)
	}
	for _, line := range info.StderrTail {
		if strings.Contains(line, "smbsecret99") {
			t.Errorf("SMBInfo.StderrTail leaked secret: %q", line)
		}
	}

	raw, rerr := os.ReadFile(log.Path())
	if rerr != nil {
		t.Fatal(rerr)
	}
	logText := string(raw)
	if !strings.Contains(logText, "smb: helper stderr: pengpai-smbd:") || !strings.Contains(logText, "filesystem root") {
		t.Errorf("backend log missing helper stderr diagnostic:\n%s", logText)
	}
	if strings.Contains(logText, "smbsecret99") || !strings.Contains(logText, "[redacted]") {
		t.Errorf("backend log helper stderr not redacted:\n%s", logText)
	}
}
