package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	appName       = "guicang-win"
	appVersion    = "1.1.36-native.9"
	upstreamVer   = "1.1.36"
	appPrefix     = "/app/pengpai-yueqihe/"
	defaultListen = "127.0.0.1:8080"
)

// Config is the fully resolved runtime configuration for one server process.
type Config struct {
	DataDir         string
	ShareDir        string
	Listen          string
	Python          string
	ProtocolDir     string
	ProtocolDataDir string
	ProtocolArgs    []string
	PydepsDirs      []string
	PublicRootFile  string
	WebDir          string
	NoBrowser       bool
	AccessToken     string
	CSRF            bool
	AllowedHosts    []string

	// Desktop edition (native.6).
	BackupRoot string // effective BASE backup folder for this run (default <shareDir>)
	XiaomiRoot string // effective Xiaomi protocol/SMB root (default <shareDir>\pengpaiback)
	AppleRoot  string // effective Apple iOS backup root (default <shareDir>\apple)
	Desktop    bool   // --desktop: managed by the desktop shell (primary private listener + optional public web listener)
	WebListen  string // --web-listen: optional public web listener address (desktop mode)

	// Set by run() before storage/SMB are created. Tests that build Config
	// directly leave these zero/nil; NewApp then loads ui-settings.json itself.
	uiSettings        *uiSettingsStore
	backupRootWarning string
}

func versionString() string {
	return fmt.Sprintf("%s %s (pengpai.yueqihe %s clean-room native backend; %s/%s; %s)",
		appName, appVersion, upstreamVer, runtime.GOOS, runtime.GOARCH, runtime.Version())
}

// parseConfig resolves flags, environment variables and defaults. Flags win over
// the environment, which wins over built-in defaults.
func parseConfig(args []string, stdout, stderr io.Writer) (cfg Config, showVersion bool, err error) {
	fs := flag.NewFlagSet(appName, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintf(stderr, "%s %s - native Windows management backend for pengpai.yueqihe\n\n", appName, appVersion)
		fmt.Fprintf(stderr, "Usage: %s [flags]\n\nFlags:\n", appName)
		fs.PrintDefaults()
		fmt.Fprintf(stderr, "\nEnvironment overrides: PENGPAI_DATA_DIR, PENGPAI_SHARE_DIR, PENGPAI_LISTEN, PENGPAI_PYTHON,\n"+
			"PENGPAI_PROTOCOL_DIR, PENGPAI_PROTOCOL_DATA_DIR, PENGPAI_PROTOCOL_ARGS, PENGPAI_PYDEPS_DIR,\n"+
			"PENGPAI_PUBLIC_ROOT_FILE, PENGPAI_PUBLIC_ROOT, PENGPAI_WEB_DIR, PENGPAI_NO_BROWSER,\n"+
			"PENGPAI_ACCESS_TOKEN, PENGPAI_CSRF, PENGPAI_ALLOWED_HOSTS, PENGPAI_DESKTOP, PENGPAI_WEB_LISTEN\n")
	}

	var (
		dataDir     = fs.String("data-dir", envOr("PENGPAI_DATA_DIR", ""), "persistent app data directory (default %LOCALAPPDATA%\\Pengpai)")
		shareDir    = fs.String("share-dir", envOr("PENGPAI_SHARE_DIR", ""), "backup share root; backup directories are selected below it (default <data-dir>\\share)")
		listen      = fs.String("listen", envOr("PENGPAI_LISTEN", defaultListen), "HTTP listen address (loopback only by default)")
		python      = fs.String("python", envOr("PENGPAI_PYTHON", ""), "Python 3 interpreter for ui_bridge.py (default: auto-discover next to exe / runtime / PATH)")
		protocolDir = fs.String("protocol-dir", envOr("PENGPAI_PROTOCOL_DIR", ""), "directory containing ui_bridge.py (default: auto-discover)")
		protoData   = fs.String("protocol-data-dir", envOr("PENGPAI_PROTOCOL_DATA_DIR", ""), "protocol state root passed as --root (default <data-dir>\\protocol)")
		protoArgs   = fs.String("protocol-args", envOr("PENGPAI_PROTOCOL_ARGS", ""), "extra arguments appended to the ui_bridge.py command line (shell-like quoting)")
		pydeps      = fs.String("pydeps-dir", envOr("PENGPAI_PYDEPS_DIR", ""), "extra Python dependency directories for PYTHONPATH (comma/semicolon separated)")
		publicRoot  = fs.String("public-root", envOr("PENGPAI_PUBLIC_ROOT_FILE", ""), "path to public-root.json injected as PENGPAI_PUBLIC_ROOT")
		webDir      = fs.String("web-dir", envOr("PENGPAI_WEB_DIR", ""), "serve a recovered/static UI from this directory instead of the embedded fallback UI")
		noBrowser   = fs.Bool("no-browser", envBool("PENGPAI_NO_BROWSER", false), "do not open the management page in the default browser")
		accessToken = fs.String("access-token", envOr("PENGPAI_ACCESS_TOKEN", ""), "optional local access token required for API requests")
		csrf        = fs.Bool("csrf", envBool("PENGPAI_CSRF", true), "require X-Guicang-Request: 1 and the X-Guicang-CSRF token on write endpoints")
		allowed     = fs.String("allowed-hosts", envOr("PENGPAI_ALLOWED_HOSTS", ""), "extra comma-separated Host names allowed in HTTP requests (for LAN/reverse-proxy use)")
		desktop     = fs.Bool("desktop", envBool("PENGPAI_DESKTOP", false), "desktop edition: write desktop-runtime.json, watch restart/quit signals, manage the optional public web listener")
		webListen   = fs.String("web-listen", envOr("PENGPAI_WEB_LISTEN", publicWebListenDefault), "optional public web listener address managed at runtime in --desktop mode (default 127.0.0.1:8080)")
		version     = fs.Bool("version", false, "print version and exit")
	)

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return Config{}, false, err
		}
		return Config{}, false, err
	}
	if fs.NArg() > 0 {
		return Config{}, false, fmt.Errorf("unexpected positional arguments: %s", strings.Join(fs.Args(), " "))
	}
	if *version {
		return Config{}, true, nil
	}

	cfg.DataDir = strings.TrimSpace(*dataDir)
	cfg.ShareDir = strings.TrimSpace(*shareDir)
	cfg.Listen = strings.TrimSpace(*listen)
	cfg.Python = strings.TrimSpace(*python)
	cfg.ProtocolDir = strings.TrimSpace(*protocolDir)
	cfg.ProtocolDataDir = strings.TrimSpace(*protoData)
	cfg.PublicRootFile = strings.TrimSpace(*publicRoot)
	cfg.WebDir = strings.TrimSpace(*webDir)
	cfg.AccessToken = strings.TrimSpace(*accessToken)
	cfg.NoBrowser = *noBrowser
	cfg.CSRF = *csrf
	cfg.Desktop = *desktop
	cfg.WebListen = strings.TrimSpace(*webListen)

	// In desktop mode the primary listener is private to the WebView; the public
	// 8080 listener is opt-in. If --listen was not given explicitly, bind an
	// ephemeral loopback port so the two never collide by default.
	listenExplicit := strings.TrimSpace(os.Getenv("PENGPAI_LISTEN")) != ""
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "listen" {
			listenExplicit = true
		}
	})
	if cfg.Desktop && !listenExplicit {
		cfg.Listen = "127.0.0.1:0"
	}
	if cfg.Listen == "" {
		cfg.Listen = defaultListen
	}
	if _, _, err := net.SplitHostPort(cfg.Listen); err != nil {
		return Config{}, false, fmt.Errorf("invalid --listen %q: expected host:port (e.g. 127.0.0.1:8080): %v", cfg.Listen, err)
	}
	if cfg.Desktop {
		// --desktop implies --no-browser.
		cfg.NoBrowser = true
	}
	if cfg.WebListen == "" {
		cfg.WebListen = publicWebListenDefault
	}
	if _, _, err := net.SplitHostPort(cfg.WebListen); err != nil {
		return Config{}, false, fmt.Errorf("invalid --web-listen %q: expected host:port (e.g. 127.0.0.1:8080): %v", cfg.WebListen, err)
	}

	// Resolve directories to absolute paths so the server behaves identically
	// from any current working directory (including paths with spaces / CJK).
	if cfg.DataDir == "" {
		cfg.DataDir = defaultDataDir()
	}
	absData, err := filepath.Abs(cfg.DataDir)
	if err != nil {
		return Config{}, false, fmt.Errorf("resolve --data-dir: %w", err)
	}
	cfg.DataDir = filepath.Clean(absData)

	if cfg.ShareDir == "" {
		cfg.ShareDir = filepath.Join(cfg.DataDir, "share")
	} else if !filepath.IsAbs(cfg.ShareDir) {
		absShare, err := filepath.Abs(cfg.ShareDir)
		if err != nil {
			return Config{}, false, fmt.Errorf("resolve --share-dir: %w", err)
		}
		cfg.ShareDir = filepath.Clean(absShare)
	} else {
		cfg.ShareDir = filepath.Clean(cfg.ShareDir)
	}
	// Unified default base: <share-dir> itself, with canonical platform roots
	// <share-dir>\pengpaiback and <share-dir>\apple. The legacy
	// <share-dir>\Backup is only used during upgrade resolution when it holds
	// existing data. run() overrides these from ui-settings.json + resolution.
	cfg.BackupRoot = cfg.ShareDir
	cfg.XiaomiRoot = filepath.Join(cfg.ShareDir, xiaomiPlatformDirName)
	cfg.AppleRoot = filepath.Join(cfg.ShareDir, appleDirName)

	if cfg.ProtocolDataDir == "" {
		cfg.ProtocolDataDir = filepath.Join(cfg.DataDir, "protocol")
	} else if !filepath.IsAbs(cfg.ProtocolDataDir) {
		abs, err := filepath.Abs(cfg.ProtocolDataDir)
		if err != nil {
			return Config{}, false, fmt.Errorf("resolve --protocol-data-dir: %w", err)
		}
		cfg.ProtocolDataDir = filepath.Clean(abs)
	}

	if cfg.ProtocolDir != "" && !filepath.IsAbs(cfg.ProtocolDir) {
		abs, err := filepath.Abs(cfg.ProtocolDir)
		if err != nil {
			return Config{}, false, fmt.Errorf("resolve --protocol-dir: %w", err)
		}
		cfg.ProtocolDir = filepath.Clean(abs)
	}
	if cfg.WebDir != "" {
		abs, err := filepath.Abs(cfg.WebDir)
		if err != nil {
			return Config{}, false, fmt.Errorf("resolve --web-dir: %w", err)
		}
		cfg.WebDir = filepath.Clean(abs)
	}
	if cfg.PublicRootFile != "" {
		abs, err := filepath.Abs(cfg.PublicRootFile)
		if err != nil {
			return Config{}, false, fmt.Errorf("resolve --public-root: %w", err)
		}
		cfg.PublicRootFile = filepath.Clean(abs)
	}
	if cfg.Python != "" {
		// A bare command name ("python") is resolved through PATH at launch time;
		// a path with a separator is made absolute now.
		if strings.ContainsAny(cfg.Python, `/\`) && !filepath.IsAbs(cfg.Python) {
			abs, err := filepath.Abs(cfg.Python)
			if err != nil {
				return Config{}, false, fmt.Errorf("resolve --python: %w", err)
			}
			cfg.Python = filepath.Clean(abs)
		}
	}

	if strings.TrimSpace(*protoArgs) != "" {
		parsed, err := splitArgs(*protoArgs)
		if err != nil {
			return Config{}, false, fmt.Errorf("invalid --protocol-args: %w", err)
		}
		cfg.ProtocolArgs = parsed
	}
	cfg.PydepsDirs = splitList(*pydeps)
	cfg.AllowedHosts = splitList(*allowed)
	for i, h := range cfg.AllowedHosts {
		cfg.AllowedHosts[i] = strings.ToLower(strings.TrimSuffix(h, "."))
	}
	return cfg, false, nil
}

func envOr(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok && strings.TrimSpace(v) != "" {
		return v
	}
	return fallback
}

func envBool(key string, fallback bool) bool {
	v, ok := os.LookupEnv(key)
	if !ok || strings.TrimSpace(v) == "" {
		return fallback
	}
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return fallback
	}
}

// defaultDataDir returns %LOCALAPPDATA%\Pengpai on Windows and an OS-aware
// per-user directory elsewhere.
func defaultDataDir() string {
	if v := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); v != "" {
		return filepath.Join(v, "Pengpai")
	}
	if dir, err := os.UserCacheDir(); err == nil && dir != "" {
		return filepath.Join(dir, "Pengpai")
	}
	if exe, err := os.Executable(); err == nil {
		return filepath.Join(filepath.Dir(exe), "pengpai-data")
	}
	return "pengpai-data"
}

func splitList(s string) []string {
	fields := strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ';' || r == '\n' || r == '\r' })
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if v := strings.TrimSpace(f); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// splitArgs implements a small shell-like tokenizer supporting single/double
// quotes and backslash escapes, used for --protocol-args.
func splitArgs(s string) ([]string, error) {
	var (
		args    []string
		cur     strings.Builder
		inWord  bool
		quote   rune
		escaped bool
	)
	flush := func() {
		if inWord {
			args = append(args, cur.String())
			cur.Reset()
			inWord = false
		}
	}
	runes := []rune(s)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch {
		case escaped:
			cur.WriteRune(r)
			inWord = true
			escaped = false
		case r == '\\' && quote != '\'':
			// Backslash escapes only a quote, another backslash or whitespace;
			// otherwise it is a literal path separator (Windows paths like
			// "C:\My Data\state.json" must survive --protocol-args intact).
			if i+1 < len(runes) {
				switch runes[i+1] {
				case '\\', '"', '\'', ' ', '\t', '\n', '\r':
					escaped = true
					inWord = true
					continue
				}
			}
			cur.WriteRune(r)
			inWord = true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote = r
			inWord = true
		case r == ' ' || r == '\t' || r == '\n' || r == '\r':
			flush()
		default:
			cur.WriteRune(r)
			inWord = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("unterminated quote")
	}
	if escaped {
		cur.WriteRune('\\')
	}
	flush()
	return args, nil
}

// isLoopbackListen reports whether the listen address only accepts local
// connections. Wildcard hosts ("", 0.0.0.0, ::) return false.
func isLoopbackListen(listen string) bool {
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return false
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// displayURL turns the actual listener address into a browser-friendly URL.
func displayURL(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "http://" + listen + appPrefix
	}
	host = strings.Trim(host, "[]")
	if host == "" || host == "0.0.0.0" || host == "::" {
		// Wildcard binds are reachable on loopback for the local user.
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + appPrefix
}
