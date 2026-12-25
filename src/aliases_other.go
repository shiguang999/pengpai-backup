//go:build !windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// createAliasLink creates a Unix directory symlink at link pointing to the
// absolute canonical target. It refuses to overwrite anything at link.
func createAliasLink(link, target string) error {
	link = filepath.Clean(link)
	target = filepath.Clean(target)
	if _, err := os.Lstat(link); err == nil {
		return fmt.Errorf("目标路径已存在：%s", link)
	}
	if err := os.Symlink(target, link); err != nil {
		return fmt.Errorf("symlink 失败：%w", err)
	}
	return nil
}

// readAliasTarget returns the absolute target of a symlink; relative targets are
// resolved against the link's directory.
func readAliasTarget(link string) (string, bool) {
	info, err := os.Lstat(link)
	if err != nil || !isLinkOrReparse(info) {
		return "", false
	}
	t, err := os.Readlink(link)
	if err != nil || strings.TrimSpace(t) == "" {
		return "", false
	}
	if !filepath.IsAbs(t) {
		t = filepath.Join(filepath.Dir(link), t)
	}
	return filepath.Clean(t), true
}
