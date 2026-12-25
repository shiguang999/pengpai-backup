package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
)

const appleNeedsPasswordErrorPrefix = "apple_backup_needs_password："

// StartBackup validates the request, reserves a per-UDID job slot and launches
// `idevicebackup2 -u <udid> backup [--full] <appleRoot>` in the background. It
// returns as soon as the task is running (HTTP 202). Different UDIDs may run
// concurrently up to maxConcurrent (PENGPAI_APPLE_MAX_CONCURRENT, default 2);
// a second request for the same UDID is rejected with apple_backup_active.
//
// The tool writes into <selected backup root>/apple/<udid>/ (the directory is
// created by idevicebackup2 itself; the manager only creates <appleRoot>).
// No shell is involved, the UDID is validated before reaching argv/paths, and
// passwords are never supplied or logged.
func (m *AppleManager) StartBackup(udid string, full bool) (Task, error) {
	udid = strings.TrimSpace(udid)
	if !validAppleUDID(udid) {
		return Task{}, newAppleError(400, "invalid_udid", "UDID 格式不合法：仅允许 8–64 位字母、数字和连字符")
	}
	startedAt := m.nowTime()
	job := &appleJob{udid: udid, full: full, startedAt: startedAt, taskID: appleTaskIDPrefix + udid}

	// Reserve the slot (and the WaitGroup count) under one lock, so Shutdown
	// can never observe zero in-flight jobs while a new one is being launched.
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return Task{}, newAppleError(503, "apple_unavailable", "服务正在关闭，无法开始新的 Apple 备份")
	}
	if _, busy := m.jobs[udid]; busy {
		m.mu.Unlock()
		return Task{}, newAppleError(409, "apple_backup_active", "该 Apple 设备已有备份任务正在进行，请等待其完成后重试")
	}
	if max := m.maxConcurrent; max > 0 && len(m.jobs) >= max {
		m.mu.Unlock()
		return Task{}, newAppleError(429, "apple_backup_limit", fmt.Sprintf("最多同时进行 %d 个 Apple 备份，请等待其他设备的备份完成后再试", max))
	}
	m.jobs[udid] = job
	m.wg.Add(1)
	m.mu.Unlock()

	launched := false
	defer func() {
		if !launched {
			m.removeJob(udid, job)
			m.wg.Done()
		}
	}()

	tools, bins := m.resolveTools()
	if !tools.Found {
		ae := newAppleError(409, "apple_tools_missing", "未找到 Apple 备份工具（"+strings.Join(tools.Missing, "、")+"）；请安装上游 libimobiledevice 工具后重试。")
		ae.Extra = map[string]any{"tools": tools, "installHint": appleToolsInstallHint, "installDocs": appleInstallDocsURL}
		return Task{}, ae
	}
	if m.storage == nil {
		return Task{}, newAppleError(409, "no_storage_selected", "尚未选择备份目录，请先在“存储”中选择或新建备份目录")
	}
	appleRoot, serr := m.storage.AppleRoot()
	if serr != nil {
		return Task{}, appleStorageErr(serr)
	}
	runner := appleRunnerFor(m.runner, bins)

	// `idevice_id -l` tells us both whether the device service works and which
	// devices are connected. A failing command is driver_missing, not a missing
	// device; a successful list without the UDID is apple_device_not_found.
	res := m.listConnectedUDIDs(tools, runner)
	if res.Code != 0 || res.Err != nil {
		ae := newAppleError(503, "apple_driver_missing", "无法连接 Apple 设备服务（usbmuxd / Apple Mobile Device Service），无法开始备份。")
		ae.Extra = map[string]any{
			"tools": tools, "driverError": m.listErrorText(res),
			"installHint": appleDriverInstallHint, "installDocs": appleInstallDocsURL,
		}
		return Task{}, ae
	}
	connected := false
	for _, id := range res.UDIDs {
		if id == udid {
			connected = true
			break
		}
	}
	if !connected {
		return Task{}, newAppleError(404, "apple_device_not_found", "未检测到该 Apple 设备（"+udid+"）；请确认 USB 已连接、设备已解锁并已信任此电脑")
	}

	name, _, _ := m.readDeviceInfo(runner, udid)
	existing := m.scanAppleUDIDDir(appleRoot, udid)
	if existing.Encrypted {
		return Task{}, newAppleError(409, "apple_backup_needs_password", "该设备的现有备份已加密；当前版本不支持加密备份或密码输入，请在 iPhone 上关闭备份加密后重试。")
	}
	if (name == "" || name == udid) && existing.DeviceName != "" && existing.DeviceName != udid {
		name = existing.DeviceName
	}
	if name == "" {
		name = udid
	}
	job.deviceName = name
	// Create <appleRoot> only once the attempt has passed every precondition
	// (tools, storage, device service, connected device, encryption check).
	// GET/status never creates it, and rejected starts leave no directory behind.
	if err := os.MkdirAll(appleRoot, 0o755); err != nil {
		return Task{}, newAppleError(500, "apple_storage_error", "无法创建 Apple 备份目录："+err.Error())
	}

	modeLabel := appleBackupModeLabel(full)
	nowU := startedAt.Unix()
	task := Task{
		ID:        job.taskID,
		Kind:      "backup",
		State:     automationStateRunning,
		Source:    "apple",
		Title:     name + " 的 Apple 备份",
		DeviceID:  udid,
		RecordID:  appleBackupIDPrefix + udid,
		CreatedAt: nowU,
		UpdatedAt: nowU,
		Summary:   fmt.Sprintf("正在执行 Apple %s备份（idevicebackup2）", modeLabel),
	}
	if a := m.automationRef(); a != nil {
		if saved, uerr := a.UpsertTask(task); uerr != nil {
			m.logf("cannot record task %s: %v", task.ID, uerr)
		} else {
			task = saved
		}
	}
	m.logf("backup starting udid=%s full=%v task=%s", udid, full, job.taskID)

	launched = true
	go m.runAppleBackup(job, appleRoot, m.storage.BaseRoot(), runner)
	return task, nil
}

// runAppleBackup executes one backup job, translates progress lines into task
// updates and persists the terminal state. The per-UDID slot is released only
// after the terminal task update has been attempted.
func (m *AppleManager) runAppleBackup(job *appleJob, appleRoot, storageRoot string, runner AppleRunner) {
	defer m.wg.Done()
	defer m.removeJob(job.udid, job)

	ctx, cancel := context.WithTimeout(m.baseCtx, m.backupTimeout)
	defer cancel()

	// Upstream libimobiledevice syntax (1.4): CMD [CMDOPTIONS] DIRECTORY, with
	// global options before the command:
	//   idevicebackup2 -u <udid> backup [--full] <appleRoot>
	// Without --full idevicebackup2 performs an incremental backup.
	args := []string{"-u", job.udid, "backup"}
	if job.full {
		args = append(args, "--full")
	}
	args = append(args, appleRoot)
	modeLabel := appleBackupModeLabel(job.full)

	var (
		lineMu        sync.Mutex
		needsPassword atomic.Bool
		lastPercent   = -1
		tail          = make([]string, 0, appleOutputTailLines)
	)
	onLine := func(raw string) {
		line := appleSanitizeOutputLine(raw)
		if line == "" {
			return
		}
		needsPW := appleLineNeedsPassword(line)
		lineMu.Lock()
		if len(tail) >= appleOutputTailLines {
			tail = tail[1:]
		}
		tail = append(tail, line)
		updatePercent := -1
		if !needsPW {
			if pct, ok := appleParsePercent(line); ok && pct != lastPercent {
				lastPercent = pct
				updatePercent = pct
			}
		}
		lineMu.Unlock()
		if needsPW {
			// The tool may be waiting on stdin for a password. Stdin is EOF, but a
			// tool that retries the prompt could spin/hang: cancel the process and
			// let the terminal branch below record apple_backup_needs_password.
			if needsPassword.CompareAndSwap(false, true) {
				m.logf("backup for %s appears to need a password/passcode; aborting (encrypted backups are not supported)", job.udid)
				cancel()
			}
			return
		}
		if updatePercent >= 0 {
			m.updateAppleTask(job.taskID, func(t *Task) {
				t.State = automationStateRunning
				t.Percent = updatePercent
				t.Summary = fmt.Sprintf("正在执行 Apple %s备份… %d%%", modeLabel, updatePercent)
			})
		}
	}

	code, runErr := runner.Run(ctx, "idevicebackup2", args, onLine)
	lineMu.Lock()
	tailCopy := append([]string(nil), tail...)
	lineMu.Unlock()

	backup := m.scanAppleUDIDDir(appleRoot, job.udid)
	detail := appleJoinTail(tailCopy, 600, appleRoot, storageRoot)
	// After the tool has written the canonical UDID dir, recreate the friendly
	// alias from the most specific device name known (metadata or live info).
	aliasName := job.deviceName
	if backup.DeviceName != "" && backup.DeviceName != job.udid {
		aliasName = backup.DeviceName
	}
	m.syncAppleAlias(appleRoot, job.udid, aliasName)

	finish := func(state, errMsg, summary string, apply func(*Task)) {
		if a := m.automationRef(); a != nil {
			if _, uerr := a.UpdateTask(job.taskID, func(t *Task) {
				// A history-only cancel issued via /api/v1/tasks must not be
				// overwritten by late progress or terminal updates.
				if t.State == automationStateCancelled {
					return
				}
				t.State = state
				t.Error = errMsg
				t.Summary = summary
				t.PreviousState = ""
				if apply != nil {
					apply(t)
				}
			}); uerr != nil && !errors.Is(uerr, ErrTaskNotFound) {
				m.logf("cannot finalize task %s: %v", job.taskID, uerr)
			}
		}
		if state == automationStateCompleted {
			m.logf("backup finished udid=%s full=%v state=completed bytes=%d files=%d", job.udid, job.full, backup.Bytes, backup.Files)
		} else {
			m.logf("backup failed udid=%s full=%v state=%s err=%s", job.udid, job.full, state, errMsg)
		}
	}

	switch {
	case needsPassword.Load():
		finish(automationStateFailed,
			appleNeedsPasswordErrorPrefix+appleNeedsPasswordHint,
			"Apple 备份未完成：需要密码或设备启用了加密备份（MVP 暂不支持）",
			func(t *Task) { t.Percent = 0; t.Bytes = backup.Bytes })
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		finish(automationStateFailed,
			fmt.Sprintf("apple_backup_timeout：Apple 备份超过 %s 未完成，已终止 idevicebackup2", m.backupTimeout),
			"Apple 备份超时",
			func(t *Task) { t.Bytes = backup.Bytes })
	case m.baseCtx.Err() != nil || errors.Is(ctx.Err(), context.Canceled):
		finish(automationStateFailed,
			"apple_backup_interrupted：服务正在关闭，Apple 备份已中断",
			"Apple 备份已中断（服务关闭）",
			func(t *Task) { t.Bytes = backup.Bytes })
	case runErr != nil || code != 0:
		msg := fmt.Sprintf("idevicebackup2 备份失败（退出码 %d）", appleExitCode(code))
		if detail != "" {
			msg += "：" + detail
		} else if runErr != nil {
			msg += "：" + appleSanitizeOutputLine(runErr.Error())
		}
		if len(msg) > 900 {
			msg = truncateRunes(msg, 900)
		}
		finish(automationStateFailed, msg, "Apple 备份失败", func(t *Task) { t.Bytes = backup.Bytes })
	case backup.Complete:
		finish(automationStateCompleted, "",
			fmt.Sprintf("Apple %s备份完成：%d 个文件，%s", modeLabel, backup.Files, appleHumanBytes(backup.Bytes)),
			func(t *Task) {
				t.Bytes = backup.Bytes
				t.TotalBytes = backup.Bytes
				t.Percent = 100
			})
	default:
		// Exit code 0 is not trusted blindly: a backup missing a manifest or
		// with an unfinished Status.plist is reported as failed, never complete.
		missing := appleBackupMissingParts(filepath.Join(appleRoot, job.udid), backup.SnapshotState)
		if len(missing) == 0 {
			missing = []string{"Status.plist 尚未标记为 finished"}
		}
		finish(automationStateFailed,
			"idevicebackup2 已退出（退出码 0），但备份目录不完整："+strings.Join(missing, "、"),
			"Apple 备份不完整",
			func(t *Task) {
				t.Bytes = backup.Bytes
				t.TotalBytes = 0
				t.Percent = 0
			})
	}
}

// updateAppleTask applies fn to a running task unless it was cancelled (cancel
// is history-only for Apple backups: the process keeps running and files are
// untouched). Missing automation / missing task is silently tolerated.
func (m *AppleManager) updateAppleTask(id string, fn func(*Task)) {
	a := m.automationRef()
	if a == nil || fn == nil {
		return
	}
	if cur, ok := a.TaskByID(id); ok && cur.State == automationStateCancelled {
		return
	}
	if _, err := a.UpdateTask(id, func(t *Task) {
		if t.State == automationStateCancelled {
			return
		}
		fn(t)
	}); err != nil && !errors.Is(err, ErrTaskNotFound) {
		m.logf("cannot update task %s: %v", id, err)
	}
}

// appleSanitizeOutputLine makes one tool output line safe to store in task
// history / logs: control characters (including ANSI escapes) are removed,
// tabs collapse to spaces and the length is bounded.
func appleSanitizeOutputLine(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	lastSpace := false
	for _, r := range s {
		switch {
		case r == '\t' || r == '\n' || r == '\r':
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
		case r < 0x20 || r == 0x7f:
			// Drop other control characters.
		default:
			b.WriteRune(r)
			lastSpace = false
		}
	}
	out := strings.TrimSpace(b.String())
	if len(out) > 400 {
		out = truncateRunes(out, 400) + "…"
	}
	return out
}

// appleJoinTail joins the last lines of tool output into a bounded, sanitized
// error tail and redacts absolute backup roots before the text is persisted or
// returned (no absolute path leaks through task errors).
func appleJoinTail(lines []string, limit int, redact ...string) string {
	clean := make([]string, 0, len(lines))
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if l != "" {
			clean = append(clean, l)
		}
	}
	joined := strings.Join(clean, " | ")
	for _, r := range redact {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		joined = strings.ReplaceAll(joined, r, "[备份目录]")
	}
	if limit <= 0 {
		limit = 300
	}
	if len(joined) > limit {
		joined = truncateRunes(joined, limit) + "…"
	}
	return joined
}

func appleBackupModeLabel(full bool) string {
	if full {
		return "完整"
	}
	return "增量"
}

func appleHumanBytes(n int64) string {
	if n < 0 {
		n = 0
	}
	const unit = int64(1024)
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"KB", "MB", "GB", "TB", "PB"}
	div := unit
	exp := 0
	for v := n / unit; v >= unit && exp < len(units)-1; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %s", float64(n)/float64(div), units[exp])
}
