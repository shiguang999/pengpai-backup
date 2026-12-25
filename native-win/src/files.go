package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type FileEntry struct {
	Name       string `json:"name"`
	Path       string `json:"path"`
	Type       string `json:"type"` // "dir" or "file"
	Size       int64  `json:"size"`
	ModifiedAt string `json:"modifiedAt"`
}

type FileListing struct {
	Path     string      `json:"path"`
	Parent   string      `json:"parent"`
	Entries  []FileEntry `json:"entries"`
	Warnings []string    `json:"warnings,omitempty"`
}

// ListFiles lists one directory inside the selected backup root. Links and
// reparse points are never followed or returned; they are reported as warnings.
func (s *Storage) ListFiles(rel string) (FileListing, error) {
	root, err := s.SelectedRoot()
	if err != nil {
		return FileListing{}, err
	}
	full, clean, err := resolveExisting(root, rel, true)
	if err != nil {
		return FileListing{}, err
	}
	info, err := os.Lstat(full)
	if err != nil {
		if os.IsNotExist(err) {
			return FileListing{}, fmt.Errorf("%w: %s", ErrNotFound, clean)
		}
		return FileListing{}, err
	}
	if isLinkOrReparse(info) {
		return FileListing{}, fmt.Errorf("%w: %s", ErrUnsafePath, clean)
	}
	if !info.IsDir() {
		return FileListing{}, fmt.Errorf("%w: not a directory", ErrInvalidPath)
	}
	entries, err := os.ReadDir(full)
	if err != nil {
		return FileListing{}, err
	}
	listing := FileListing{Path: clean, Parent: "", Entries: []FileEntry{}, Warnings: []string{}}
	if clean == "." {
		listing.Parent = ""
	} else {
		parent := clean
		if i := strings.LastIndex(clean, "/"); i >= 0 {
			parent = clean[:i]
		} else {
			parent = "."
		}
		listing.Parent = parent
	}
	for _, e := range entries {
		name := e.Name()
		ei, ierr := e.Info()
		if ierr != nil {
			addWarning(&listing.Warnings, "无法读取 %s：%v", name, ierr)
			continue
		}
		if isLinkOrReparse(ei) {
			addWarning(&listing.Warnings, "已忽略链接/重解析点：%s", name)
			continue
		}
		childRel := name
		if clean != "." {
			childRel = clean + "/" + name
		}
		fe := FileEntry{Name: name, Path: childRel, ModifiedAt: ei.ModTime().Format(time.RFC3339)}
		switch {
		case ei.IsDir():
			fe.Type = "dir"
		case ei.Mode().IsRegular():
			fe.Type = "file"
			fe.Size = ei.Size()
		default:
			addWarning(&listing.Warnings, "已忽略特殊文件：%s", name)
			continue
		}
		listing.Entries = append(listing.Entries, fe)
	}
	sort.SliceStable(listing.Entries, func(i, j int) bool {
		a, b := listing.Entries[i], listing.Entries[j]
		if (a.Type == "dir") != (b.Type == "dir") {
			return a.Type == "dir"
		}
		return strings.ToLower(a.Name) < strings.ToLower(b.Name)
	})
	return listing, nil
}

// OpenFile opens a regular file inside the selected backup root for download.
// It returns the open file, its FileInfo and base name.
func (s *Storage) OpenFile(rel string) (*os.File, os.FileInfo, string, error) {
	root, err := s.SelectedRoot()
	if err != nil {
		return nil, nil, "", err
	}
	full, _, err := resolveExisting(root, rel, false)
	if err != nil {
		return nil, nil, "", err
	}
	info, err := os.Lstat(full)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, "", fmt.Errorf("%w: file not found", ErrNotFound)
		}
		return nil, nil, "", err
	}
	if isLinkOrReparse(info) {
		return nil, nil, "", fmt.Errorf("%w: file is a link or reparse point", ErrUnsafePath)
	}
	if !info.Mode().IsRegular() {
		return nil, nil, "", fmt.Errorf("%w: not a regular file", ErrInvalidPath)
	}
	f, err := os.Open(full)
	if err != nil {
		return nil, nil, "", err
	}
	// Re-check the opened handle to narrow the stat/open race window.
	if fstat, serr := f.Stat(); serr != nil || !fstat.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, "", fmt.Errorf("%w: file changed while opening", ErrUnsafePath)
	}
	return f, info, filepath.Base(full), nil
}
