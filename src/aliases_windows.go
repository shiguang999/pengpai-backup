//go:build windows

package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// createAliasLink creates a Windows directory junction (no administrator rights
// needed) at link pointing to the absolute canonical target. It refuses to
// overwrite anything at link.
func createAliasLink(link, target string) error {
	link = filepathCleanAbs(link)
	target = filepathCleanAbs(target)
	if _, err := os.Lstat(link); err == nil {
		return fmt.Errorf("目标路径已存在：%s", link)
	}
	cmd := exec.Command("cmd", "/c", "mklink", "/J", link, target)
	configureCommand(cmd)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(out.String())
		if msg != "" {
			return fmt.Errorf("mklink /J 失败：%v（%s）", err, msg)
		}
		return fmt.Errorf("mklink /J 失败：%v", err)
	}
	info, err := os.Lstat(link)
	if err != nil || !isLinkOrReparse(info) {
		return fmt.Errorf("mklink /J 未在 %s 生成目录联接", link)
	}
	return nil
}

// readAliasTarget returns the absolute target of a directory junction/symlink.
// Go's Readlink returns junctions as \\?\Global\E:\... or \??\E:\...; those
// prefixes are normalised by normalizeAliasTarget.
func readAliasTarget(link string) (string, bool) {
	info, err := os.Lstat(link)
	if err != nil || !isLinkOrReparse(info) {
		return "", false
	}
	t, err := os.Readlink(link)
	if err != nil || strings.TrimSpace(t) == "" {
		return "", false
	}
	return normalizeAliasTarget(link, t), true
}
