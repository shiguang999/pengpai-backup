//go:build windows

// Command pengpai-desktop is the native Windows desktop shell for 澎湃备份.
//
// It is a single GUI-subsystem executable that:
//   - shows the backend-served management UI inside Microsoft Edge WebView2,
//   - lives in the system tray (close/minimize hides to tray),
//   - starts, supervises and restarts the adjacent pengpai-win.exe backend,
//   - can optionally expose the same UI to a browser (backend-controlled).
//
// Build (CGO-free, no MinGW/windres needed):
//
//	go build -mod=vendor -trimpath -buildvcs=false -ldflags "-H=windowsgui -s -w" -o pengpai-desktop.exe .
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"golang.org/x/sys/windows"
)

const appVersion = "pengpai-desktop 1.0.0"

// options holds the desktop shell's command line.
type options struct {
	dataDir    string
	backend    string
	smokeTest  bool
	noTray     bool
	debug      bool
	noFirewall bool
	version    bool
}

func parseOptions(args []string) (options, error) {
	var o options
	fs := flag.NewFlagSet("pengpai-desktop", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&o.dataDir, "data-dir", "", "数据目录（默认 %LOCALAPPDATA%\\Pengpai）")
	fs.StringVar(&o.backend, "backend", "", "后台程序路径（默认使用同目录的 pengpai-win.exe）")
	fs.BoolVar(&o.smokeTest, "smoke-test", false, "无界面生命周期自检：启动后台、等待 runtime、GET /healthz、优雅退出")
	fs.BoolVar(&o.noTray, "no-tray", false, "不创建系统托盘图标（调试用；关闭主窗口即退出）")
	fs.BoolVar(&o.debug, "debug", false, "启用 WebView2 开发者工具与右键菜单")
	fs.BoolVar(&o.noFirewall, "no-firewall", false, "调试/自动化：跳过启动时的手机连接防火墙提示，且不修改防火墙")
	fs.BoolVar(&o.version, "version", false, "打印版本并退出")
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	if fs.NArg() > 0 {
		return o, fmt.Errorf("无法识别的参数 %q", fs.Arg(0))
	}
	return o, nil
}

// resolvePaths determines the data directory and the adjacent backend path.
func resolvePaths(o options) (dataDir, backendPath, exeDir string, err error) {
	exe, err := os.Executable()
	if err != nil {
		return "", "", "", fmt.Errorf("无法定位当前程序: %w", err)
	}
	if resolved, rerr := filepath.EvalSymlinks(exe); rerr == nil {
		exe = resolved
	}
	exeDir = filepath.Dir(exe)

	backendPath = o.backend
	if backendPath == "" {
		backendPath = filepath.Join(exeDir, "pengpai-win.exe")
	}
	if abs, aerr := filepath.Abs(backendPath); aerr == nil {
		backendPath = abs
	}

	if o.dataDir == "" {
		base := os.Getenv("LOCALAPPDATA")
		if base == "" {
			if d, derr := os.UserCacheDir(); derr == nil {
				base = d
			} else {
				base = filepath.Join(os.Getenv("USERPROFILE"), "AppData", "Local")
			}
		}
		dataDir = filepath.Join(base, "Pengpai")
	} else {
		dataDir, err = filepath.Abs(o.dataDir)
		if err != nil {
			return "", "", "", fmt.Errorf("无法解析 --data-dir: %w", err)
		}
	}
	return filepath.Clean(dataDir), filepath.Clean(backendPath), exeDir, nil
}

func main() {
	// All Win32 windows, the WebView2 controller and the tray icon belong to
	// the main OS thread; lock the goroutine to it before doing anything.
	runtime.LockOSThread()
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	o, err := parseOptions(args)
	if err != nil {
		if wantsSmoke(args) {
			fmt.Fprintln(os.Stderr, "pengpai-desktop:", err)
			return 2
		}
		showNativeError("命令行参数错误：\n"+err.Error(), "澎湃备份")
		return 2
	}
	if o.version {
		fmt.Println(appVersion)
		return 0
	}

	dataDir, backendPath, exeDir, err := resolvePaths(o)
	if err != nil {
		if o.smokeTest {
			fmt.Fprintln(os.Stderr, "pengpai-desktop:", err)
		} else {
			showNativeError(err.Error(), "澎湃备份")
		}
		return 1
	}
	if err := ensureDir(dataDir); err != nil {
		msg := fmt.Sprintf("无法创建数据目录：\n%s\n\n%v", dataDir, err)
		if o.smokeTest {
			fmt.Fprintln(os.Stderr, "pengpai-desktop:", msg)
		} else {
			showNativeError(msg, "澎湃备份")
		}
		return 1
	}

	if o.smokeTest {
		return runSmoke(o, dataDir, backendPath, exeDir)
	}

	// Single instance: a fixed per-session named mutex, acquired before any
	// window is created, any log is opened or any backend is spawned.  A
	// second launch only asks the already-running instance to show its main
	// window (even if hidden in the tray) and exits 0 immediately.
	handle, already, merr := acquireSingleInstance()
	if already {
		if handle != 0 {
			_ = windows.CloseHandle(handle)
		}
		signalExistingInstance()
		return 0
	}
	if handle != 0 {
		defer windows.CloseHandle(handle)
	}

	logger, logFile, err := openShellLog(dataDir)
	if err != nil {
		showNativeError("无法写入桌面壳日志：\n"+filepath.Join(dataDir, "desktop-shell.log")+"\n\n"+err.Error(), "澎湃备份")
		return 1
	}
	logger.Printf("%s starting pid=%d dataDir=%q backend=%q rawArgs=%q", appVersion, os.Getpid(), dataDir, backendPath, args)
	logger.Printf("single-instance mutex acquired: %s", singleInstanceMutex)
	if merr != nil {
		logger.Printf("single-instance mutex error (continuing without duplicate protection): %v", merr)
	}

	if st, serr := os.Stat(backendPath); serr != nil || st.IsDir() {
		logger.Printf("backend not found at %q: %v", backendPath, serr)
		_ = logFile.Close()
		showNativeError("未找到后台服务程序：\n"+backendPath+"\n\n请确认 pengpai-desktop.exe 与 pengpai-win.exe 位于同一目录，或使用 --backend 指定路径。", "澎湃备份")
		return 1
	}

	enableDPIAwareness()

	app := &App{
		opts:        o,
		dataDir:     dataDir,
		backendPath: backendPath,
		exeDir:      exeDir,
		logger:      logger,
		logFile:     logFile,
	}
	return app.run()
}

func wantsSmoke(args []string) bool {
	for _, a := range args {
		if a == "--smoke-test" || a == "-smoke-test" || a == "--smoke-test=true" {
			return true
		}
	}
	return false
}

var _ = strings.TrimSpace
