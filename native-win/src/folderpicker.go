package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// folderPickerTimeout bounds how long the native folder chooser may stay open
// before the helper process is killed. A test may inject App.pickFolder.
const folderPickerTimeout = 5 * time.Minute

// folderPickerScript opens the standard Windows folder chooser on an STA
// thread. The selected path (if any) is written to stdout as UTF-8; Cancel /
// close writes nothing. It runs only on demand from
// POST /api/v1/backup-locations/pick-folder.
const folderPickerScript = `$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
Add-Type -AssemblyName System.Windows.Forms
$dialog = New-Object System.Windows.Forms.FolderBrowserDialog
$dialog.Description = '选择备份文件夹'
$dialog.ShowNewFolderButton = $true
$result = $dialog.ShowDialog()
if ($result -eq [System.Windows.Forms.DialogResult]::OK) {
  [Console]::Out.Write($dialog.SelectedPath)
}`

// pickFolderWindows launches the native Windows folder chooser. It returns
// (path, cancelled, err). It is never called during startup or in tests unless
// App.pickFolder is left as the default and the endpoint is hit.
func pickFolderWindows() (string, bool, error) {
	if runtime.GOOS != "windows" {
		return "", false, errors.New("原生文件夹选择器仅支持 Windows")
	}
	ctx, cancel := context.WithTimeout(context.Background(), folderPickerTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile",
		"-STA", "-WindowStyle", "Hidden", "-Command", folderPickerScript)
	configureCommand(cmd)
	cmd.WaitDelay = 5 * time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return "", false, fmt.Errorf("选择文件夹超时（%s）", folderPickerTimeout)
	}
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return "", false, fmt.Errorf("%v：%s", err, truncateRunes(msg, 300))
		}
		return "", false, err
	}
	selected := strings.TrimSpace(strings.TrimPrefix(stdout.String(), "\ufeff"))
	if selected == "" {
		return "", true, nil
	}
	return selected, false, nil
}
