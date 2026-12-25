package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Migration copies the current backup tree into a new (empty) directory without
// ever overwriting an existing target file and without modifying the source.
// Data is first copied into a private staging folder inside the target, fully
// verified (size + SHA-256), and only then moved into place, so a failed copy
// leaves the target empty. The source is always preserved.
var (
	errMigrationTargetNotEmpty = errors.New("目标目录不是空目录")
	errMigrationUnsafeSource   = errors.New("源目录包含无法安全迁移的条目")
)

// migrationResult is the safe summary returned by POST /api/v1/backup-locations.
type migrationResult struct {
	Source   string `json:"source"`
	Target   string `json:"target"`
	Files    int64  `json:"files"`
	Dirs     int64  `json:"dirs"`
	Bytes    int64  `json:"bytes"`
	Verified bool   `json:"verified"`
	Skipped  bool   `json:"skipped,omitempty"`
}

type migrateCounts struct {
	files  int64
	dirs   int64
	bytes  int64
	hashes map[string]string
}

// migrateBackupTree copies every entry under source (including hidden root
// entries such as .guicang-devices and .guicang-trash) into target. The target
// must already exist and be empty. Nothing in source is removed or modified.
func migrateBackupTree(source, target string) (*migrationResult, error) {
	return migrateBackupTreeSkipping(source, target, nil)
}

// migrateBackupTreeSkipping is migrateBackupTree with an optional predicate that
// skips top-level source entries which must not be copied (for example owned
// friendly-alias links, which are recreated at the destination on restart).
func migrateBackupTreeSkipping(source, target string, skipTop func(name string, info os.FileInfo) bool) (*migrationResult, error) {
	srcInfo, err := os.Lstat(source)
	if err != nil {
		if os.IsNotExist(err) {
			return &migrationResult{Source: source, Target: target, Verified: true}, nil
		}
		return nil, err
	}
	if isLinkOrReparse(srcInfo) || !srcInfo.IsDir() {
		return nil, fmt.Errorf("%w: %s", errMigrationUnsafeSource, source)
	}
	tgtInfo, err := os.Lstat(target)
	if err != nil {
		return nil, err
	}
	if isLinkOrReparse(tgtInfo) || !tgtInfo.IsDir() {
		return nil, fmt.Errorf("%w: %s", ErrUnsafePath, target)
	}
	existing, err := os.ReadDir(target)
	if err != nil {
		return nil, err
	}
	if len(existing) > 0 {
		return nil, errMigrationTargetNotEmpty
	}

	staging := filepath.Join(target, ".pengpai-migration-"+randomHex(8))
	if err := os.Mkdir(staging, 0o755); err != nil {
		return nil, fmt.Errorf("创建迁移暂存目录失败：%w", err)
	}
	cleanup := func() { _ = safeRemoveAll(staging) }

	counts := &migrateCounts{hashes: map[string]string{}}
	if err := copyBackupTree(source, staging, "", counts, skipTop); err != nil {
		cleanup()
		return nil, err
	}
	if err := verifyMigratedTree(staging, counts); err != nil {
		cleanup()
		return nil, err
	}

	// Publish: move each verified top-level entry from staging into target.
	entries, err := os.ReadDir(staging)
	if err != nil {
		cleanup()
		return nil, err
	}
	var moved []string
	for _, e := range entries {
		from := filepath.Join(staging, e.Name())
		to := filepath.Join(target, e.Name())
		if err := os.Rename(from, to); err != nil {
			// Roll back the entries already moved, then drop the staging folder.
			for _, name := range moved {
				_ = os.Rename(filepath.Join(target, name), filepath.Join(staging, name))
			}
			cleanup()
			return nil, fmt.Errorf("迁移文件落盘失败（%s）：%w", e.Name(), err)
		}
		moved = append(moved, e.Name())
	}
	_ = os.Remove(staging)
	return &migrationResult{
		Source:   source,
		Target:   target,
		Files:    counts.files,
		Dirs:     counts.dirs,
		Bytes:    counts.bytes,
		Verified: true,
	}, nil
}

func copyBackupTree(src, dst, rel string, counts *migrateCounts, skipTop func(name string, info os.FileInfo) bool) error {
	entries, err := os.ReadDir(src)
	if err != nil {
		return fmt.Errorf("读取源目录失败（%s）：%w", displayRel(rel), err)
	}
	for _, e := range entries {
		name := e.Name()
		childRel := name
		if rel != "" {
			childRel = path.Join(rel, name)
		}
		s := filepath.Join(src, name)
		d := filepath.Join(dst, name)
		info, err := os.Lstat(s)
		if err != nil {
			return err
		}
		if rel == "" && skipTop != nil && skipTop(name, info) {
			continue
		}
		switch {
		case isLinkOrReparse(info):
			return fmt.Errorf("%w（%s）", errMigrationUnsafeSource, childRel)
		case info.IsDir():
			if err := os.Mkdir(d, 0o755); err != nil {
				return fmt.Errorf("创建目录失败（%s）：%w", childRel, err)
			}
			counts.dirs++
			if err := copyBackupTree(s, d, childRel, counts, skipTop); err != nil {
				return err
			}
			_ = os.Chtimes(d, info.ModTime(), info.ModTime())
		case info.Mode().IsRegular():
			if err := copyBackupFile(s, d, childRel, info, counts); err != nil {
				return err
			}
		default:
			return fmt.Errorf("%w（%s：不支持的条目类型）", errMigrationUnsafeSource, childRel)
		}
	}
	return nil
}

func displayRel(rel string) string {
	if rel == "" || rel == "." {
		return "."
	}
	return rel
}

func copyBackupFile(src, dst, rel string, info os.FileInfo, counts *migrateCounts) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("读取源文件失败（%s）：%w", rel, err)
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm()|0o600)
	if err != nil {
		return fmt.Errorf("创建目标文件失败（%s）：%w", rel, err)
	}
	h := sha256.New()
	written, cpErr := io.Copy(io.MultiWriter(out, h), in)
	closeErr := out.Close()
	if cpErr != nil {
		return fmt.Errorf("复制文件失败（%s）：%w", rel, cpErr)
	}
	if closeErr != nil {
		return fmt.Errorf("关闭目标文件失败（%s）：%w", rel, closeErr)
	}
	if written != info.Size() {
		return fmt.Errorf("复制文件大小不一致（%s）：源 %d 字节，目标 %d 字节", rel, info.Size(), written)
	}
	counts.files++
	counts.bytes += written
	counts.hashes[rel] = hex.EncodeToString(h.Sum(nil))
	_ = os.Chtimes(dst, info.ModTime(), info.ModTime())
	return nil
}

// verifyMigratedTree re-reads every staged file and compares its size and
// SHA-256 digest against what was read from the source.
func verifyMigratedTree(root string, counts *migrateCounts) error {
	seen := int64(0)
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return ierr
		}
		if isLinkOrReparse(info) || !info.Mode().IsRegular() {
			return fmt.Errorf("迁移暂存目录出现异常条目：%s", p)
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return rerr
		}
		rel = filepath.ToSlash(rel)
		want, ok := counts.hashes[rel]
		if !ok {
			return fmt.Errorf("迁移校验失败：未记录的暂存文件 %s", rel)
		}
		f, oerr := os.Open(p)
		if oerr != nil {
			return oerr
		}
		h := sha256.New()
		n, cerr := io.Copy(h, f)
		_ = f.Close()
		if cerr != nil {
			return cerr
		}
		if hex.EncodeToString(h.Sum(nil)) != want {
			return fmt.Errorf("迁移校验失败：%s 的 SHA-256 不一致", rel)
		}
		seen++
		if n < 0 {
			return fmt.Errorf("迁移校验失败：%s 大小异常", rel)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if seen != counts.files {
		return fmt.Errorf("迁移校验失败：预期 %d 个文件，实际 %d 个", counts.files, seen)
	}
	return nil
}

// migrationErrorStatus maps migration errors to an HTTP status and API code.
func migrationErrorStatus(err error) (int, string) {
	switch {
	case errors.Is(err, errMigrationTargetNotEmpty):
		return 409, "target_not_empty"
	case errors.Is(err, errMigrationUnsafeSource):
		return 409, "unsafe_source"
	case errors.Is(err, ErrUnsafePath), errors.Is(err, ErrInvalidPath):
		return 400, "invalid_path"
	default:
		return 500, "migration_failed"
	}
}

// isBackupRootEmpty reports whether dir exists and has no entries.
func isBackupRootEmpty(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".") {
			return false
		}
	}
	return len(entries) == 0
}
