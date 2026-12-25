package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// isAddrInUse recognises the platform-specific "port already in use" errors
// without importing x/sys/windows.
func isAddrInUse(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.EADDRINUSE) {
		return true
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "only one usage of each socket address") ||
		strings.Contains(s, "address already in use") ||
		strings.Contains(s, "eaddrinuse") ||
		strings.Contains(s, "10048")
}

func openBrowser(url string, log *AppLog) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	if err := cmd.Start(); err != nil {
		if log != nil {
			log.Warnf("browser: could not launch default browser: %v", err)
		}
		return
	}
	go func() { _ = cmd.Wait() }()
	if log != nil {
		log.Infof("browser: launch requested for %s", url)
	}
}

func run(args []string, stdout, stderr io.Writer) int {
	cfg, showVersion, err := parseConfig(args, stdout, stderr)
	if showVersion {
		fmt.Fprintln(stdout, versionString())
		return 0
	}
	if err != nil {
		if errors.Is(err, flagErrHelp) {
			return 0
		}
		fmt.Fprintf(stderr, "%s: %v\n", appName, err)
		return 2
	}

	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		fmt.Fprintf(stderr, "%s: cannot create data directory %q: %v\n", appName, cfg.DataDir, err)
		return 1
	}
	appLog, err := openAppLog(cfg.DataDir)
	if err != nil {
		fmt.Fprintf(stderr, "%s: cannot open log in %q: %v\n", appName, cfg.DataDir, err)
		return 1
	}
	defer appLog.Close()

	appLog.Infof("%s starting pid=%d go=%s os=%s/%s", versionString(), os.Getpid(), runtime.Version(), runtime.GOOS, runtime.GOARCH)
	appLog.Infof("config dataDir=%q shareDir=%q listen=%q desktop=%v webListen=%q csrf=%v accessToken=%v noBrowser=%v", cfg.DataDir, cfg.ShareDir, cfg.Listen, cfg.Desktop, cfg.WebListen, cfg.CSRF, cfg.AccessToken != "", cfg.NoBrowser)

	// Single-instance guard: an exclusive kernel handle on <data-dir>\pengpai-win.lock.
	lock, err := acquireInstanceLock(filepath.Join(cfg.DataDir, "pengpai-win.lock"))
	if err != nil {
		if errors.Is(err, ErrAlreadyRunning) {
			msg := fmt.Sprintf("另一个 %s 实例正在使用数据目录 %s；请先关闭它，或使用不同的 --data-dir", appName, cfg.DataDir)
			appLog.Errorf("startup: %s", msg)
			fmt.Fprintln(stderr, appName+": "+msg)
			return 2
		}
		appLog.Errorf("startup: acquire instance lock: %v", err)
		fmt.Fprintf(stderr, "%s: acquire instance lock: %v\n", appName, err)
		return 1
	}
	defer lock.Release()
	appLog.Infof("self-check lock acquired dataDir=%q", cfg.DataDir)

	// Desktop preferences are read BEFORE storage/SMB: ui-settings.json decides
	// the backup root (default: legacy <shareDir>\Backup), which in turn drives
	// the storage share root, SMB logical root and protocol --settings-file.
	prefs, perr := OpenUISettings(cfg.DataDir, appLog)
	if perr != nil {
		appLog.Warnf("preferences: cannot open %s: %v (continuing with in-memory defaults)", uiSettingsFileName, perr)
		prefs = newVolatileUISettings()
	}
	savedRoot := prefs.BackupRoot()
	defaultRoot := filepath.Join(cfg.ShareDir, "Backup")
	resolution := resolveStartupBackupRoot(savedRoot, defaultRoot, cfg.DataDir, cfg.ProtocolDataDir, appLog)
	cfg.BackupRoot = resolution.Root
	cfg.XiaomiRoot = resolution.Layout.XiaomiRoot
	cfg.AppleRoot = resolution.Layout.AppleRoot
	cfg.uiSettings = prefs
	if resolution.Fallback {
		cfg.backupRootWarning = resolution.Warning
	} else if resolution.Warning != "" {
		cfg.backupRootWarning = resolution.Warning
	}
	// Persist the unified base path: migrate native.7 child roots such as
	// E:\Pengpai\pengpaiback to their parent E:\Pengpai, and rewrite saved
	// location entries the same way so they do not become duplicates. A fresh
	// install (no saved root) keeps an empty backupRoot and uses the default.
	if resolution.Fallback || (strings.TrimSpace(savedRoot) != "" && !sameBackupPath(savedRoot, resolution.Root)) {
		if serr := prefs.SetBackupRoot(resolution.Root); serr != nil {
			appLog.Warnf("preferences: cannot persist unified backup base: %v", serr)
		}
	}
	if serr := prefs.MigrateBackupLocations(func(p string) string {
		return basePathForStoredLocation(p, cfg.ShareDir)
	}); serr != nil {
		appLog.Warnf("preferences: cannot rewrite legacy backup locations: %v", serr)
	}
	appLog.Infof("preferences: displayName=%q backupRoot=%q defaultBackupRoot=%q custom=%v fallback=%v webEnabled=%v", prefs.DisplayName(), cfg.BackupRoot, defaultRoot, resolution.Custom, resolution.Fallback, prefs.WebEnabled())
	if cfg.Desktop {
		// A signal left over from an earlier run must not immediately stop us;
		// the shell removes signals after handling our exit.
		clearDesktopControlSignals(cfg.DataDir)
	}

	if err := os.MkdirAll(cfg.ShareDir, 0o755); err != nil {
		appLog.Errorf("startup: cannot create share dir %q: %v", cfg.ShareDir, err)
		fmt.Fprintf(stderr, "%s: cannot create share directory %q: %v\n", appName, cfg.ShareDir, err)
		return 1
	}
	storage, err := NewStorageWithLayout(cfg.DataDir, resolution.Layout, appLog)
	if err != nil {
		appLog.Errorf("startup: storage: %v", err)
		fmt.Fprintf(stderr, "%s: storage initialization failed: %v\n", appName, err)
		return 1
	}
	// Force the initial selection to the configured Xiaomi root and make sure
	// the managed directory (and its .guicang-devices marker) exists.
	if _, serr := storage.Select(storage.ConfiguredRel(), true); serr != nil {
		appLog.Warnf("storage: cannot select configured backup root %q: %v", resolution.Layout.XiaomiRoot, serr)
	}
	// Recreate friendly device directories from existing canonical backups.
	storage.SyncFriendlyAliases()

	// Start the optional unprivileged SMB helper before the protocol manager is
	// created, so its private storage-runtime.json can be handed to ui_bridge.
	smb := newSMBRuntime(cfg, appLog)
	if err := smb.Start(); err != nil {
		appLog.Warnf("smb: %v (continuing without phone SMB storage)", err)
	}
	defer smb.Stop(4 * time.Second)
	protocolArgs := append([]string(nil), cfg.ProtocolArgs...)
	if smb.Ready() {
		protocolArgs = append(protocolArgs, "--storage-config", smb.ConfigPath())
		if err := os.Setenv("PENGPAI_SMB_PROBE_EXE", smb.HelperPath()); err != nil {
			appLog.Warnf("smb: cannot export PENGPAI_SMB_PROBE_EXE: %v", err)
		}
		if storage.SelectedRel() == "" {
			if _, err := storage.Select(storage.ConfiguredRel(), true); err != nil {
				appLog.Warnf("smb: cannot preselect managed backup directory: %v", err)
			}
		}
	}
	// ALWAYS pass the desktop preferences file to the protocol: storage name,
	// directed discovery targets and the legacy-name migration flag live there.
	// Appended last so it wins over any --settings-file in --protocol-args.
	uiSettingsPath := filepath.Join(cfg.DataDir, uiSettingsFileName)
	protocolArgs = withUISettingsFile(protocolArgs, uiSettingsPath)
	appLog.Infof("protocol: passing --settings-file %q", uiSettingsPath)

	sessCfg := SessionConfig{
		Python:         cfg.Python,
		ProtocolDir:    cfg.ProtocolDir,
		DataDir:        cfg.ProtocolDataDir,
		PydepsDirs:     cfg.PydepsDirs,
		PublicRootFile: cfg.PublicRootFile,
		ExtraArgs:      protocolArgs,
	}
	sess := NewSessionManager(sessCfg, appLog)
	app, err := NewApp(cfg, appLog, storage, sess)
	if err != nil {
		appLog.Errorf("startup: web UI: %v", err)
		fmt.Fprintf(stderr, "%s: web UI initialization failed: %v\n", appName, err)
		return 1
	}
	app.smb = smb
	if automation, aerr := NewAutomation(storage, cfg.DataDir, appLog); aerr != nil {
		appLog.Warnf("automation: initialization failed (retention/tasks unavailable): %v", aerr)
	} else {
		app.automation = automation
		automation.Start()
		defer automation.Stop()
	}
	app.cloud = NewCloudManager(sess, appLog)
	app.restore = NewRestoreManager(storage, cfg, appLog)
	if app.automation != nil {
		app.restore.AttachAutomation(app.automation)
	}
	defer app.restore.Shutdown()
	// Apple (iPhone/iPad) USB backup adapter: uses upstream libimobiledevice
	// tools when installed; missing tools/driver never prevent startup. Jobs
	// are cancelled and waited for (bounded) on shutdown.
	apple := NewAppleManager(storage, appLog)
	if app.automation != nil {
		apple.AttachAutomation(app.automation)
	}
	app.setAppleManager(apple)
	defer apple.Shutdown(5 * time.Second)

	// Startup self-checks (non-fatal, logged for diagnostics).
	info := sess.ProtocolInfo()
	appLog.Infof("self-check dataDirWritable=%v shareDirWritable=%v baseRoot=%q xiaomiRoot=%q appleRoot=%q selected=%q", dirWritable(cfg.DataDir), dirWritable(cfg.ShareDir), resolution.Layout.BaseRoot, resolution.Layout.XiaomiRoot, resolution.Layout.AppleRoot, storage.SelectedRel())
	appLog.Infof("self-check protocol available=%v python=%q pythonSource=%q embedded=%v protocolDir=%q script=%q protocolDataDir=%q publicRoot=%q pydeps=%d", info.Available, info.Python, info.PythonSource, info.Embedded, info.ProtocolDir, info.Script, info.DataDir, info.PublicRoot, len(info.Pydeps))
	for _, w := range info.Warnings {
		appLog.Warnf("self-check protocol warning: %s", w)
	}
	if info.Available {
		appLog.Infof("self-check protocol ready: python=%q embedded=%v script=%q", info.Python, info.Embedded, info.Script)
	} else {
		appLog.Warnf("self-check protocol not ready (server still starts): %s", info.unavailableMessage())
	}
	appLog.Infof("self-check web mode=%s dir=%q smbHelper=%v", app.WebMode(), cfg.WebDir, app.smbHelper)
	smbInfo := smb.Info()
	appLog.Infof("self-check smb enabled=%v available=%v running=%v listen=%q port=%d root=%q warning=%q", smbInfo.Enabled, smbInfo.Available, smbInfo.Running, smbInfo.Listen, smbInfo.Port, smbInfo.Root, smbInfo.Warning)
	if !isLoopbackListen(cfg.Listen) {
		appLog.Warnf("listen address %q is not loopback; the management UI may be reachable from the LAN. Prefer 127.0.0.1 and use an access token on untrusted networks.", cfg.Listen)
		if cfg.AccessToken == "" {
			appLog.Warnf("no access token is configured while listening on a non-loopback address; configure --access-token or firewall the port")
		} else {
			appLog.Warnf("access token is sent over plaintext HTTP; only use trusted LAN or a TLS reverse proxy")
		}
	}
	if !cfg.CSRF {
		appLog.Warnf("CSRF/request-header checks are disabled (--csrf=false); only recommended for a trusted local reverse proxy or UI compatibility")
	}
	if cfg.AccessToken != "" {
		appLog.Infof("access token authentication is enabled (token not logged)")
	}

	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		appLog.Errorf("startup: listen %s failed: %v", cfg.Listen, err)
		if isAddrInUse(err) {
			msg := fmt.Sprintf("端口 %s 已被占用（可能另一个实例或程序正在使用）；请换用 --listen 127.0.0.1:<其他端口>，或先关闭占用该端口的程序", cfg.Listen)
			appLog.Errorf("startup: %s", msg)
			fmt.Fprintln(stderr, appName+": "+msg)
			return 2
		}
		fmt.Fprintf(stderr, "%s: listen on %s failed: %v\n", appName, cfg.Listen, err)
		return 1
	}
	actual := ln.Addr().String()
	app.SetListenAddr(actual)
	// Optional secondary public listener (desktop mode only, off by default).
	// A bind failure is non-fatal and is surfaced through /api/v1/web-service.
	app.startWebService()

	srv := &http.Server{
		Handler:           app,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      0, // SSE streams stay open; per-request deadlines are handled by handlers/context
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	srv.RegisterOnShutdown(app.BeginShutdown)

	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()

	url := app.URL()
	healthURL := "http://" + actual + "/healthz"
	appLog.Infof("listening url=%s health=%s api=http://%s/api/v1/", url, healthURL, actual)
	fmt.Fprintf(stdout, "\n  澎湃备份 · 本机管理已启动\n  管理页面: %s\n  健康检查: %s\n  按 Ctrl+C 停止服务\n\n", url, healthURL)

	if cfg.NoBrowser {
		appLog.Infof("browser: launch disabled (--no-browser)")
	} else {
		go func() {
			time.Sleep(350 * time.Millisecond)
			openBrowser(url, appLog)
		}()
	}

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	// Desktop shell control signals: desktop-restart.signal -> exit 75 (file is
	// left for the shell), desktop-quit.signal -> exit 0. Polled every ~250ms.
	var controlCh <-chan desktopControlEvent
	if cfg.Desktop {
		watchCtx, watchCancel := context.WithCancel(context.Background())
		defer watchCancel()
		controlCh = watchDesktopControls(watchCtx, cfg.DataDir, desktopWatchInterval, appLog)
	}

	exitCode := 0
	select {
	case sig := <-sigCh:
		appLog.Infof("shutdown: signal received (%s); stopping server", sig)
	case ctrl := <-controlCh:
		switch ctrl {
		case desktopControlRestart:
			appLog.Infof("shutdown: desktop restart signal received; exiting with code %d for the desktop shell", restartExitCode)
			exitCode = restartExitCode
		case desktopControlQuit:
			appLog.Infof("shutdown: desktop quit signal received; exiting cleanly")
			exitCode = 0
		}
	case serr := <-errCh:
		if serr != nil && !errors.Is(serr, http.ErrServerClosed) {
			appLog.Errorf("http server error: %v", serr)
			exitCode = 1
		} else {
			appLog.Infof("shutdown: server stopped")
		}
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	shutErr := srv.Shutdown(shutdownCtx)
	cancel()
	if shutErr != nil {
		appLog.Warnf("shutdown: graceful HTTP shutdown timed out (%v); closing remaining connections", shutErr)
		_ = srv.Close()
	}
	// Close the optional public web listener as well, then the protocol child.
	app.stopWebService(2 * time.Second)
	sess.Shutdown(4 * time.Second)
	app.removeDesktopRuntime()
	appLog.Infof("shutdown complete exitCode=%d", exitCode)
	return exitCode
}

// flagErrHelp is declared in flags_help.go to keep main.go imports tidy.
var flagErrHelp = errFlagHelp

// withUISettingsFile appends the protocol's --settings-file argument last so it
// always wins over a --settings-file that may have been supplied through
// --protocol-args.
func withUISettingsFile(args []string, settingsPath string) []string {
	out := make([]string, 0, len(args)+2)
	out = append(out, args...)
	return append(out, "--settings-file", settingsPath)
}
