package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// SMBRuntime owns the optional unprivileged pure-Go SMB helper. It exports the
// managed backup directory at <share-dir>\Backup as \\<nas>\XiaomiStorage so the
// phone can write backups without Samba, Windows shares, or administrator
// rights. The account is ephemeral, random per run, and only communicated to
// the Python protocol through the private storage-runtime.json file.
type SMBRuntime struct {
	mu       sync.Mutex
	log      *AppLog
	exeDir   string
	dataDir  string
	shareDir string
	helper   string
	root     string
	config   string
	ready    string
	logFile  string
	listen   string
	port     int
	disabled string

	running  bool
	started  time.Time
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	done     chan struct{}
	waitErr  error
	warning  string
	lastInfo SMBInfo
	// stderr keeps a bounded, sanitized tail of the helper's stderr. Before
	// this existed the helper's stdio was discarded, leaving only "exit status
	// 2" with no hint that the root was refused as a filesystem root.
	stderr *boundedLineWriter
	// command builds the helper process; tests replace it to simulate helper
	// failures without a compiled helper binary.
	command func(name string, args ...string) *exec.Cmd
}

// SMBInfo is the safe, public projection of SMB state. It deliberately has no
// password, credential hash, or config contents.
type SMBInfo struct {
	Enabled   bool   `json:"enabled"`
	Available bool   `json:"available"`
	Running   bool   `json:"running"`
	Helper    string `json:"helper,omitempty"`
	Port      int    `json:"port,omitempty"`
	Listen    string `json:"listen,omitempty"`
	Share     string `json:"share,omitempty"`
	Directory string `json:"directory,omitempty"`
	Root      string `json:"root,omitempty"`
	StartedAt string `json:"startedAt,omitempty"`
	Warning   string `json:"warning,omitempty"`
	// StderrTail is a bounded, sanitized tail of the helper's stderr.
	StderrTail []string `json:"stderrTail,omitempty"`
}

type smbStorageConfig struct {
	AccountKey any    `json:"accountKey"` // nil: single-account native mode
	User       string `json:"user"`
	Password   string `json:"password"`
	Port       int    `json:"port"`
	Share      string `json:"share"`
	Directory  string `json:"directory"`
	LocalRoot  string `json:"localRoot"`
	Enabled    bool   `json:"enabled"`
}

var errSMBDisabled = errors.New("SMB helper disabled by PENGPAI_SMB")

func newSMBRuntime(cfg Config, log *AppLog) *SMBRuntime {
	// The logical storage root is the Xiaomi canonical root (base\pengpaiback in
	// the unified layout, or a legacy root kept in place). The helper serves its
	// parent and the DFS directory name is the root's basename.
	root := strings.TrimSpace(cfg.XiaomiRoot)
	if root == "" {
		if base := strings.TrimSpace(cfg.BackupRoot); base != "" {
			if l, lerr := deriveBackupLayout(base); lerr == nil {
				root = l.XiaomiRoot
			} else {
				root = base
			}
		} else {
			root = filepath.Join(cfg.ShareDir, xiaomiPlatformDirName)
		}
	}
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	root = filepath.Clean(root)
	s := &SMBRuntime{
		log:      log,
		exeDir:   executableDir(),
		dataDir:  cfg.DataDir,
		shareDir: filepath.Dir(root),
		root:     root,
		config:   filepath.Join(cfg.DataDir, "storage-runtime.json"),
		ready:    filepath.Join(cfg.DataDir, "smb-ready.json"),
		logFile:  filepath.Join(cfg.DataDir, "smb.log"),
		port:     1445,
	}
	if mode := strings.ToLower(strings.TrimSpace(os.Getenv("PENGPAI_SMB"))); mode == "0" || mode == "off" || mode == "false" || mode == "no" || mode == "disabled" {
		s.disabled = mode
		return s
	}
	helper := filepath.Join(s.exeDir, "pengpai-smbd.exe")
	if configured := strings.TrimSpace(os.Getenv("PENGPAI_SMB_HELPER")); configured != "" {
		if abs, err := filepath.Abs(configured); err == nil {
			helper = abs
		} else {
			helper = configured
		}
	}
	if info, err := os.Stat(helper); err == nil && info.Mode().IsRegular() {
		s.helper = helper
	} else {
		s.warning = "未找到原生 SMB helper（pengpai-smbd.exe）；手机写入通道未启用"
	}
	host := strings.TrimSpace(os.Getenv("PENGPAI_SMB_BIND"))
	if host == "" {
		host = "0.0.0.0"
	}
	if raw := strings.TrimSpace(os.Getenv("PENGPAI_SMB_PORT")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed >= 0 && parsed <= 65535 {
			s.port = parsed
		} else {
			s.warning = fmt.Sprintf("PENGPAI_SMB_PORT=%q 无效，使用默认 1445", raw)
		}
	}
	if s.port < 1024 {
		s.port = 0 // choose a free high port at Start
	}
	s.listen = net.JoinHostPort(host, strconv.Itoa(s.port))
	return s
}

func executableDir() string {
	if exe, err := os.Executable(); err == nil {
		return filepath.Dir(exe)
	}
	if cwd, err := os.Getwd(); err == nil {
		return cwd
	}
	return "."
}

// ConfigPath is the private JSON file shared with ui_bridge/native_udp_server
// and the helper. It is meaningful only after Start succeeded.
func (s *SMBRuntime) ConfigPath() string {
	if s == nil || !s.Ready() {
		return ""
	}
	return s.config
}

func (s *SMBRuntime) HelperPath() string {
	if s == nil {
		return ""
	}
	return s.helper
}

func (s *SMBRuntime) Ready() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
}

func (s *SMBRuntime) Info() SMBInfo {
	if s == nil {
		return SMBInfo{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	info := SMBInfo{
		Enabled:    s.disabled == "",
		Available:  s.helper != "",
		Running:    s.running,
		Helper:     s.helper,
		Port:       s.port,
		Listen:     s.listen,
		Share:      "XiaomiStorage",
		Directory:  filepath.Base(s.root),
		Root:       s.root,
		Warning:    s.warning,
		StderrTail: s.stderr.Lines(),
	}
	if s.helper == "" {
		info.Enabled = false
	}
	if s.running && !s.started.IsZero() {
		info.StartedAt = s.started.UTC().Format(time.RFC3339)
	}
	if s.waitErr != nil && s.disabled == "" && s.helper != "" {
		info.Warning = "SMB helper 已退出：" + s.waitErr.Error()
		if last := s.stderr.Last(); last != "" {
			info.Warning += "：" + last
		}
	}
	return info
}

func (s *SMBRuntime) logf(format string, args ...any) {
	if s != nil && s.log != nil {
		s.log.Infof(format, args...)
	}
}

func (s *SMBRuntime) warnf(format string, args ...any) {
	if s != nil && s.log != nil {
		s.log.Warnf(format, args...)
	}
}

func pickSMBPort(host string, preferred int) int {
	// Use the explicit tcp4 network: on Windows net.Listen("tcp", "0.0.0.0:P")
	// can open a dual-stack [::]:P socket and report success even when another
	// process already owns IPv4 0.0.0.0:P. The SMB helper binds tcp4, so the
	// availability check must use tcp4 as well.
	network := "tcp4"
	if strings.Contains(host, ":") {
		network = "tcp6"
	}
	if preferred >= 1024 {
		ln, err := net.Listen(network, net.JoinHostPort(host, strconv.Itoa(preferred)))
		if err == nil {
			_ = ln.Close()
			return preferred
		}
	}
	// A wildcard/loopback bind with port 0 asks the OS for a free high port.
	ln, err := net.Listen(network, net.JoinHostPort(host, "0"))
	if err != nil {
		// Some hosts reject an explicit wildcard string but accept an empty one.
		ln, err = net.Listen(network, ":0")
		if err != nil {
			return 0
		}
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

// smbAllowedSources limits the LAN listener to loopback and the directly
// attached interface subnets (the phone is normally on one of those). A routed
// VLAN can be added with PENGPAI_SMB_ALLOW=127.0.0.0/8,10.20.0.0/16, or set
// PENGPAI_SMB_ALLOW=any to omit the allow-list altogether.
func smbAllowedSources() []string {
	if raw := strings.TrimSpace(os.Getenv("PENGPAI_SMB_ALLOW")); raw != "" {
		if strings.EqualFold(raw, "any") || raw == "*" {
			return nil
		}
		var out []string
		for _, item := range strings.Split(raw, ",") {
			if item = strings.TrimSpace(item); item != "" {
				out = append(out, item)
			}
		}
		return out
	}
	// Always admit private/link-local ranges. At boot (or while Wi-Fi is
	// reconnecting) Go may enumerate only the loopback and link-local
	// interfaces; computing the list from that snapshot alone wrongly rejected
	// a phone on 192.168.1.0/24 that connected a few minutes later. The helper
	// still requires a random per-run password, so this remains an allow-list
	// for local networks, not an authentication bypass.
	seen := map[string]bool{
		"127.0.0.0/8":    true, // loopback
		"10.0.0.0/8":     true, // RFC1918
		"172.16.0.0/12":  true, // RFC1918
		"192.168.0.0/16": true, // RFC1918 (typical Wi-Fi/LAN)
		"169.254.0.0/16": true, // IPv4 link-local
		"100.64.0.0/10":  true, // CGNAT / Tailscale-style private overlays
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		out := make([]string, 0, len(seen))
		for item := range seen {
			out = append(out, item)
		}
		sort.Strings(out)
		return out
	}
	for _, iface := range interfaces {
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok || ipNet.IP.To4() == nil {
				continue
			}
			network := ipNet.IP.Mask(ipNet.Mask)
			if network == nil || network.IsUnspecified() {
				continue
			}
			ones, _ := ipNet.Mask.Size()
			seen[fmt.Sprintf("%s/%d", network.String(), ones)] = true
		}
	}
	out := make([]string, 0, len(seen))
	for item := range seen {
		out = append(out, item)
	}
	sort.Strings(out)
	return out
}

// Start writes the per-run private config and launches the helper. A missing
// or unhealthy helper is non-fatal: local backup management still works.
func (s *SMBRuntime) Start() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	if s.disabled != "" {
		warn := s.disabled
		s.mu.Unlock()
		s.logf("smb: disabled by PENGPAI_SMB=%s", warn)
		return nil
	}
	if s.helper == "" {
		s.mu.Unlock()
		s.warnf("smb: %s", s.warning)
		return nil
	}
	host, _, err := net.SplitHostPort(s.listen)
	if err != nil {
		s.mu.Unlock()
		return fmt.Errorf("SMB listen %q: %w", s.listen, err)
	}
	s.mu.Unlock()

	if host == "" {
		host = "0.0.0.0"
	}
	port := pickSMBPort(host, s.port)
	if port == 0 {
		return errors.New("SMB: no free TCP port available")
	}
	if err := os.MkdirAll(s.root, 0o755); err != nil {
		return fmt.Errorf("SMB: create backup root: %w", err)
	}
	absRoot, err := filepath.Abs(s.root)
	if err != nil {
		return fmt.Errorf("SMB: resolve backup root: %w", err)
	}
	s.root = filepath.Clean(absRoot)
	s.shareDir = filepath.Dir(s.root)
	password := randomHex(24)
	config := smbStorageConfig{
		AccountKey: nil,
		User:       "pengpai",
		Password:   password,
		Port:       port,
		Share:      "XiaomiStorage",
		Directory:  filepath.Base(s.root),
		LocalRoot:  s.root,
		Enabled:    true,
	}
	data, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return fmt.Errorf("SMB: encode config: %w", err)
	}
	data = append(data, '\n')
	if err := writeFileAtomic(s.config, data, 0o600); err != nil {
		return fmt.Errorf("SMB: write storage config: %w", err)
	}
	_ = os.Remove(s.ready)

	listen := net.JoinHostPort(host, strconv.Itoa(port))
	args := []string{
		"-config", s.config,
		"-listen", listen,
		// The phone uses the DFS path /XiaomiStorage/Backup/... on SMB, so the
		// share root must be the parent of the logical backup root. The helper
		// still validates the protocol's logical localRoot/directory from the
		// config and confines every request beneath this served parent.
		"-serve-root", filepath.Dir(s.root),
		"-ready-file", s.ready,
		"-log", s.logFile,
		"-exit-on-stdin-eof",
	}
	if allow := smbAllowedSources(); len(allow) > 0 {
		args = append(args, "-allow", strings.Join(allow, ","))
	}
	cmd := exec.Command(s.helper, args...)
	if s.command != nil {
		cmd = s.command(s.helper, args...)
	}
	cmd.Dir = s.exeDir
	cmd.Env = os.Environ()
	if envBool("PENGPAI_SMB_TRACE", false) {
		// Diagnostic switch: the vendored engine traces every SMB command and
		// NT status through Config.Logf when this environment variable is set.
		cmd.Env = append(cmd.Env, "SMBSERVER_TRACE=1")
	}
	// The helper writes full logs to -log and the readiness JSON to -ready-file.
	// stdout stays discarded; stderr is drained into a bounded, sanitized ring
	// so an early exit (e.g. exit 2 because -serve-root is a filesystem root)
	// leaves an actionable diagnostic in the backend warning/log.
	ring := newBoundedLineWriter(20)
	cmd.Stdout = io.Discard
	cmd.Stderr = ring
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("SMB: stdin pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return fmt.Errorf("SMB: start %s: %w", s.helper, err)
	}
	done := make(chan struct{})
	s.mu.Lock()
	s.cmd, s.stdin, s.done = cmd, stdin, done
	s.started = time.Now()
	s.waitErr = nil
	s.warning = ""
	s.stderr = ring
	s.port = port
	s.listen = listen
	s.mu.Unlock()
	go s.waitHelper(cmd, done)

	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-done:
			_ = stdin.Close()
			s.mu.Lock()
			waitErr := s.waitErr
			ring := s.stderr
			s.mu.Unlock()
			if waitErr == nil {
				waitErr = errors.New("退出码未知")
			}
			diag := ""
			if last := ring.Last(); last != "" {
				diag = "：" + last
			}
			return fmt.Errorf("SMB helper exited before ready: %v%s", waitErr, diag)
		default:
		}
		if raw, err := os.ReadFile(s.ready); err == nil && len(raw) > 0 {
			// Wait until the whole JSON object has been atomically published.
			var probe map[string]any
			if json.Unmarshal(raw, &probe) == nil {
				if _, ok := probe["port"]; ok {
					s.mu.Lock()
					s.running = true
					s.mu.Unlock()
					s.logf("smb: ready helper=%q listen=%q port=%d root=%q share=XiaomiStorage", s.helper, listen, port, s.root)
					return nil
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	// Timed out: close stdin first, then kill if it refuses to exit.
	_ = stdin.Close()
	select {
	case <-done:
	case <-time.After(1500 * time.Millisecond):
		_ = cmd.Process.Kill()
		<-done
	}
	return errors.New("SMB helper did not become ready within 8s")
}

func (s *SMBRuntime) waitHelper(cmd *exec.Cmd, done chan struct{}) {
	err := cmd.Wait()
	s.mu.Lock()
	ring := s.stderr
	s.mu.Unlock()
	if ring != nil {
		// cmd.Wait has returned, so the stderr copy goroutine is finished; a
		// final line without a newline can now be committed.
		ring.Flush()
	}
	lines := ring.Lines()
	s.mu.Lock()
	wasRunning := s.running
	s.waitErr = err
	s.running = false
	if s.cmd == cmd {
		s.cmd = nil
		s.stdin = nil
	}
	s.mu.Unlock()
	if err != nil && len(lines) > 0 {
		for _, line := range lines {
			s.warnf("smb: helper stderr: %s", line)
		}
	}
	if wasRunning {
		if err != nil {
			s.warnf("smb: helper exited unexpectedly: %v", err)
		} else {
			s.logf("smb: helper exited")
		}
	} else if err != nil && len(lines) == 0 {
		s.warnf("smb: helper exited before ready: %v (no stderr captured; see smb.log)", err)
	}
	close(done)
}

// Stop closes the helper's stdin (its cooperative shutdown signal) and falls
// back to terminating it after timeout. The private config file is retained so
// the protocol can still inspect it during session shutdown, but the ready file
// is no longer trusted.
func (s *SMBRuntime) Stop(timeout time.Duration) {
	if s == nil {
		return
	}
	s.mu.Lock()
	stdin, cmd, done, running := s.stdin, s.cmd, s.done, s.running
	s.mu.Unlock()
	if stdin == nil || done == nil {
		return
	}
	_ = stdin.Close()
	if running || cmd != nil {
		select {
		case <-done:
		case <-time.After(timeout):
			if cmd != nil && cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			select {
			case <-done:
			case <-time.After(2 * time.Second):
			}
		}
	}
	_ = os.Remove(s.ready)
	s.logf("smb: helper stopped")
}
