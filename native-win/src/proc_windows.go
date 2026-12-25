//go:build windows

package main

import (
	"context"
	"os/exec"
	"strconv"
	"syscall"
	"time"
)

const createNoWindow = 0x08000000 // CREATE_NO_WINDOW

// configureCommand hides console windows for helper processes and puts the
// protocol child in its own process group so the whole tree can be terminated.
func configureCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP | createNoWindow,
	}
}

// terminateProcessTree force-kills the protocol child and any descendants
// (taskkill /T), then falls back to a direct process kill. Windows has no
// preexec_fn; this is the supported equivalent for clean-up.
func terminateProcessTree(cmd *exec.Cmd, pid int) {
	if pid > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		kill := exec.CommandContext(ctx, "taskkill", "/PID", strconv.Itoa(pid), "/T", "/F")
		configureCommand(kill)
		_ = kill.Run()
		cancel()
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
