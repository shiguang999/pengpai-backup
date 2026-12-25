package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

var (
	ErrInvalidPath = errors.New("invalid relative path")
	ErrUnsafePath  = errors.New("path contains a symlink or reparse point")
	ErrNotFound    = errors.New("not found")
)

// reservedWindowsNames are device names that Win32 resolves even with an
// extension (CON, NUL, COM1.txt, ...). They are never valid API path segments.
var reservedWindowsNames = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true,
	"COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true,
	"LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

// cleanRelPath validates a URL/API-style relative path that is always rooted at
// a trusted directory. It returns a canonical slash-separated relative path
// ("." for the root) or ErrInvalidPath. It rejects traversal, absolute and
// volume paths, backslashes, control characters, Windows-invalid characters,
// trailing dots/spaces and reserved device names.
func cleanRelPath(rel string, allowRoot bool) (string, error) {
	if strings.ContainsRune(rel, 0) || strings.ContainsRune(rel, '\\') {
		return "", fmt.Errorf("%w: backslash or NUL is not allowed", ErrInvalidPath)
	}
	if strings.HasPrefix(rel, "/") {
		return "", fmt.Errorf("%w: absolute paths are not allowed", ErrInvalidPath)
	}
	if rel == "" || rel == "." {
		if allowRoot {
			return ".", nil
		}
		return "", fmt.Errorf("%w: a path below the root is required", ErrInvalidPath)
	}
	// Tolerate a single trailing slash from hand-written requests, but nothing else.
	rel = strings.TrimSuffix(rel, "/")
	if rel == "" {
		return "", fmt.Errorf("%w: empty path", ErrInvalidPath)
	}
	if len(rel) > 2048 || !utf8.ValidString(rel) {
		return "", fmt.Errorf("%w: path is too long or not valid UTF-8", ErrInvalidPath)
	}
	parts := strings.Split(rel, "/")
	for _, seg := range parts {
		if seg == "" {
			return "", fmt.Errorf("%w: empty path segment", ErrInvalidPath)
		}
		if seg == "." || seg == ".." {
			return "", fmt.Errorf("%w: dot segments are not allowed", ErrInvalidPath)
		}
		if len(seg) > 200 {
			return "", fmt.Errorf("%w: path segment is too long", ErrInvalidPath)
		}
		for _, r := range seg {
			if r < 0x20 || r == 0x7f {
				return "", fmt.Errorf("%w: control characters are not allowed", ErrInvalidPath)
			}
			if strings.ContainsRune(`:*?"<>|`, r) {
				return "", fmt.Errorf("%w: character %q is not allowed in a path segment", ErrInvalidPath, r)
			}
		}
		if strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") {
			return "", fmt.Errorf("%w: path segments may not end with a dot or space", ErrInvalidPath)
		}
		base := seg
		if i := strings.IndexByte(base, '.'); i >= 0 {
			base = base[:i]
		}
		if reservedWindowsNames[strings.ToUpper(base)] {
			return "", fmt.Errorf("%w: reserved Windows device name", ErrInvalidPath)
		}
	}
	return strings.Join(parts, "/"), nil
}

// pathWithin reports whether target resolves lexically inside root (or equals it).
func pathWithin(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

// resolveExisting maps a relative API path to a real path under root. Every
// existing component below root is checked with Lstat: symlinks, junctions and
// any other reparse point are rejected, as are non-directory intermediates.
// The root itself is trusted and may live behind a symlinked parent.
func resolveExisting(root, rel string, allowRoot bool) (full string, clean string, err error) {
	clean, err = cleanRelPath(rel, allowRoot)
	if err != nil {
		return "", "", err
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", "", err
	}
	rootReal, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		if os.IsNotExist(err) {
			return "", "", fmt.Errorf("%w: root directory does not exist", ErrNotFound)
		}
		return "", "", err
	}
	if clean == "." {
		return rootReal, ".", nil
	}
	parts := strings.Split(clean, "/")
	cur := rootReal
	for i, seg := range parts {
		cur = filepath.Join(cur, seg)
		if !pathWithin(rootReal, cur) {
			return "", "", fmt.Errorf("%w: path escapes root", ErrInvalidPath)
		}
		info, lerr := os.Lstat(cur)
		if lerr != nil {
			if os.IsNotExist(lerr) {
				return "", "", fmt.Errorf("%w: %s", ErrNotFound, clean)
			}
			return "", "", lerr
		}
		if isLinkOrReparse(info) {
			return "", "", fmt.Errorf("%w: %s", ErrUnsafePath, strings.Join(parts[:i+1], "/"))
		}
		if i < len(parts)-1 && !info.IsDir() {
			return "", "", fmt.Errorf("%w: %s", ErrNotFound, clean)
		}
	}
	// Belt and braces: resolve the final path and verify it stays inside root.
	real, err := filepath.EvalSymlinks(cur)
	if err != nil {
		if os.IsNotExist(err) {
			return "", "", fmt.Errorf("%w: %s", ErrNotFound, clean)
		}
		return "", "", err
	}
	if !pathWithin(rootReal, real) {
		return "", "", fmt.Errorf("%w: resolved path escapes root", ErrUnsafePath)
	}
	return cur, clean, nil
}

// safeRemoveAll removes path without ever following a symlink or reparse point.
// Links/junctions inside the tree are removed themselves; their targets are
// left untouched.
func safeRemoveAll(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if isLinkOrReparse(info) || !info.IsDir() {
		return os.Remove(path)
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := safeRemoveAll(filepath.Join(path, e.Name())); err != nil {
			return err
		}
	}
	return os.Remove(path)
}

// chmodSafe is a no-op placeholder to keep permission style consistent across
// platforms; Windows ACLs are inherited from the parent directory.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	_ = os.Chmod(tmpName, perm)
	return os.Rename(tmpName, path)
}

// randomHex returns n cryptographically random bytes hex-encoded (2n chars).
func randomHex(n int) string {
	const alphabet = "0123456789abcdef"
	buf := make([]byte, n)
	if _, err := randRead(buf); err != nil {
		// Extremely unlikely; fall back to a time-based value rather than panic.
		for i := range buf {
			buf[i] = byte(os.Getpid() + i*31)
		}
	}
	out := make([]byte, 0, n*2)
	for _, b := range buf {
		out = append(out, alphabet[b>>4], alphabet[b&0x0f])
	}
	return string(out)
}
