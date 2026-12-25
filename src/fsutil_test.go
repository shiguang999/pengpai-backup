package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCleanRelPath(t *testing.T) {
	valid := map[string]string{
		"a":                "a",
		"a/b":              "a/b",
		"a/":               "a",
		".guicang-devices": ".guicang-devices",
		".guicang-devices/A--a1b2c3d4e5f6/.AllBackup/20261213_223000": ".guicang-devices/A--a1b2c3d4e5f6/.AllBackup/20261213_223000",
		"相册/照片 1.jpg":                 "相册/照片 1.jpg",
		"新建 备份":                       "新建 备份",
		"dir.with.dots/file.name.txt": "dir.with.dots/file.name.txt",
	}
	for in, want := range valid {
		got, err := cleanRelPath(in, false)
		if err != nil {
			t.Errorf("cleanRelPath(%q) unexpected error: %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("cleanRelPath(%q) = %q, want %q", in, got, want)
		}
	}
	if got, err := cleanRelPath("", true); err != nil || got != "." {
		t.Errorf("cleanRelPath('', true) = %q, %v; want '.', nil", got, err)
	}
	if got, err := cleanRelPath(".", true); err != nil || got != "." {
		t.Errorf("cleanRelPath('.', true) = %q, %v; want '.', nil", got, err)
	}
	if _, err := cleanRelPath("", false); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("cleanRelPath('', false) err=%v, want ErrInvalidPath", err)
	}
	if _, err := cleanRelPath(".", false); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("cleanRelPath('.', false) err=%v, want ErrInvalidPath", err)
	}

	invalid := []string{
		"..", "../x", "a/../b", "a/./b", "./a", "a//b", "/abs", `a\b`, `..\x`,
		`C:/Windows`, `C:\Windows`, "a:b", "a*b", "a?b", `a"b`, "a<b", "a>b", "a|b",
		"trailing.", "trailing ", "a/trailing./b", "a/NUL", "CON", "con.txt", "x/COM1",
		"a/lpt9.log", "a/\x00b", "a/\x01b", "a\tb", strings.Repeat("a", 201),
	}
	for _, in := range invalid {
		if got, err := cleanRelPath(in, false); err == nil {
			t.Errorf("cleanRelPath(%q) = %q, want error", in, got)
		} else if !errors.Is(err, ErrInvalidPath) {
			t.Errorf("cleanRelPath(%q) err=%v, want ErrInvalidPath", in, err)
		}
	}
	// "Console" is not a reserved device name; only exact names (optionally with extension) are.
	if _, err := cleanRelPath("Console", false); err != nil {
		t.Errorf("cleanRelPath(Console) unexpected error: %v", err)
	}
}

func TestResolveExistingAndTraversal(t *testing.T) {
	root := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(root, "sub", "deep"), 0o755))
	must(os.WriteFile(filepath.Join(root, "sub", "deep", "file.txt"), []byte("x"), 0o644))

	if got, clean, err := resolveExisting(root, "sub/deep/file.txt", false); err != nil || clean != "sub/deep/file.txt" || !strings.HasSuffix(got, "file.txt") {
		t.Fatalf("resolveExisting valid path: got=%q clean=%q err=%v", got, clean, err)
	}
	if got, clean, err := resolveExisting(root, ".", true); err != nil || clean != "." || got == "" {
		t.Fatalf("resolveExisting root: got=%q clean=%q err=%v", got, clean, err)
	}
	for _, rel := range []string{"../outside", "sub/../../outside", "/etc/passwd", `sub\deep\file.txt`, "C:/Windows/win.ini"} {
		if _, _, err := resolveExisting(root, rel, false); err == nil {
			t.Errorf("resolveExisting(%q) succeeded; want error", rel)
		}
	}
	if _, _, err := resolveExisting(root, "missing.txt", false); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing path err=%v, want ErrNotFound", err)
	}
	if _, _, err := resolveExisting(root, "sub/deep/file.txt/child", false); !errors.Is(err, ErrNotFound) {
		t.Errorf("path through a file err=%v, want ErrNotFound", err)
	}
}

func TestResolveExistingRejectsJunctionAndSafeRemoveDoesNotFollow(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("TOP SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}
	junk := filepath.Join(root, "junk")
	if err := os.MkdirAll(junk, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(junk, "keep.txt"), []byte("k"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(junk, "J")
	if !makeJunction(t, link, outside) {
		t.Skip("junction creation is not permitted in this environment")
	}
	if _, _, err := resolveExisting(root, "junk/J", false); !errors.Is(err, ErrUnsafePath) {
		t.Errorf("resolveExisting(junction) err=%v, want ErrUnsafePath", err)
	}
	if _, _, err := resolveExisting(root, "junk/J/secret.txt", false); !errors.Is(err, ErrUnsafePath) {
		t.Errorf("resolveExisting(through junction) err=%v, want ErrUnsafePath", err)
	}
	// safeRemoveAll must unlink the junction itself, never recurse into its target.
	if err := safeRemoveAll(junk); err != nil {
		t.Fatalf("safeRemoveAll: %v", err)
	}
	if _, err := os.Lstat(junk); !os.IsNotExist(err) {
		t.Errorf("junk directory still exists (err=%v)", err)
	}
	if data, err := os.ReadFile(filepath.Join(outside, "secret.txt")); err != nil || string(data) != "TOP SECRET" {
		t.Fatalf("junction target was modified by removal: data=%q err=%v", data, err)
	}
}

func TestSplitArgs(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"--a 1 --b two", []string{"--a", "1", "--b", "two"}},
		{`--settings-file "C:\My Data\state.json" --x`, []string{"--settings-file", `C:\My Data\state.json`, "--x"}},
		{`--name 'a b' --flag`, []string{"--name", "a b", "--flag"}},
		{`a\ b`, []string{"a b"}},
	}
	for _, tc := range cases {
		got, err := splitArgs(tc.in)
		if err != nil {
			t.Errorf("splitArgs(%q) error: %v", tc.in, err)
			continue
		}
		if len(got) != len(tc.want) {
			t.Errorf("splitArgs(%q) = %#v, want %#v", tc.in, got, tc.want)
			continue
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("splitArgs(%q)[%d] = %q, want %q", tc.in, i, got[i], tc.want[i])
			}
		}
	}
	if _, err := splitArgs(`--x "unterminated`); err == nil {
		t.Error("unterminated quote should be an error")
	}
}

func TestRedactionHelpers(t *testing.T) {
	s := "Authorization: Bearer abc.def-123 token=supersecret password: hunter2 keep=ok"
	r := redactSecrets(s)
	for _, bad := range []string{"abc.def-123", "supersecret", "hunter2"} {
		if strings.Contains(r, bad) {
			t.Errorf("redactSecrets left %q in %q", bad, r)
		}
	}
	if !strings.Contains(r, "keep=ok") {
		t.Errorf("redactSecrets removed unrelated text: %q", r)
	}
}
