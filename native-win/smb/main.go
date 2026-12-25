// Command pengpai-smbd is a private, unprivileged SMB 2/3 file server for the
// Windows port of pengpai.yueqihe (澎湃备份). It serves exactly one directory
// as the single share XiaomiStorage to one NTLMv2 account on a high port, in
// the same spirit as the private smbd the original Go core started on
// 127.0.0.1. It needs no administrator rights, no system service and no
// machine-wide SMB configuration.
//
// The SMB protocol implementation is github.com/softwarity/smbserver v0.1.2
// (Apache-2.0), vendored under internal/smbserver with one Windows addition
// (real filesystem capacity). See README.md and third_party notes.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"pengpai-smbd/internal/smbserver"
)

const (
	version  = "0.1.0"
	upstream = "github.com/softwarity/smbserver v0.1.2"
	// readyPrefix introduces the one machine-readable line this program writes
	// to stdout once every listener is bound.
	readyPrefix = "PENGPAI_SMB_READY "
)

// multiFlag collects a repeatable flag.
type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

var (
	stdinOnce sync.Once
	stdinBuf  *bufio.Reader
)

func stdinReader() *bufio.Reader {
	stdinOnce.Do(func() { stdinBuf = bufio.NewReader(os.Stdin) })
	return stdinBuf
}

// readPasswordLine reads exactly one line from stdin, without trimming the
// password itself beyond the line terminator.
func readPasswordLine() (string, error) {
	line, err := stdinReader().ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("read password from stdin: %w", err)
	}
	if line == "" && errors.Is(err, io.EOF) {
		return "", errors.New("stdin closed before a password line was read")
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func parseFlags(args []string) (options, error) {
	var opts options
	fs := flag.NewFlagSet("pengpai-smbd", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.StringVar(&opts.configPath, "config", "", "storage-runtime JSON (user, password, port, share, localRoot, directory, enabled)")
	fs.StringVar(&opts.root, "root", "", "override: directory to serve (with -config, decoupled from cfg localRoot/directory; must already exist unless -create-root)")
	fs.StringVar(&opts.serveRoot, "serve-root", "", "override: export this ancestor of the configured localRoot (e.g. parent for DFS paths prefixed with directory); -probe ignores it")
	fs.StringVar(&opts.share, "share", "", "override: share name (only XiaomiStorage is accepted)")
	fs.StringVar(&opts.user, "user", "", "override: the only SMB account")
	fs.IntVar(&opts.port, "port", 0, "override: TCP port, 1024..65535 (the port advertised to the phone)")
	fs.StringVar(&opts.passwordEnv, "password-env", "", "override: read the password from this environment variable")
	fs.BoolVar(&opts.passwordStdin, "password-stdin", false, "override: read the password as one line from stdin")
	fs.Var((*multiFlag)(&opts.listen), "listen", "host[:port] to bind; repeatable (default 127.0.0.1:<port>; port must equal the configured port)")
	fs.Var((*multiFlag)(&opts.allow), "allow", "comma separated source CIDRs or IPs; repeatable (default any source; e.g. 127.0.0.0/8,192.168.1.0/24)")
	fs.BoolVar(&opts.readOnly, "readonly", false, "refuse every modification (diagnostics only: phone backups need write access)")
	fs.StringVar(&opts.logPath, "log", "", "append timestamped log lines to this file as well as stderr")
	fs.StringVar(&opts.readyFile, "ready-file", "", "atomically write a JSON readiness record here once all listeners are bound")
	fs.BoolVar(&opts.exitOnStdinEOF, "exit-on-stdin-eof", false, "shut down when stdin reaches EOF (lets a supervisor stop us by closing the pipe)")
	fs.BoolVar(&opts.createRoot, "create-root", false, "create the share root (mode 0700) if it does not exist")
	fs.BoolVar(&opts.check, "check", false, "validate the configuration, print a JSON summary without the password, and exit")
	fs.BoolVar(&opts.probe, "probe", false, "readiness probe: connect, log in with NTLMv2, verify signing and open the share; exit 0 only on success")
	fs.StringVar(&opts.probeHost, "probe-host", "127.0.0.1", "host the -probe connects to (the server must listen there too)")
	fs.BoolVar(&opts.verbose, "v", false, "log every connection, session and command status")
	fs.BoolVar(&opts.version, "version", false, "print version and exit")
	if err := fs.Parse(args); err != nil {
		return opts, err
	}
	if fs.NArg() != 0 {
		return opts, fmt.Errorf("unexpected positional arguments: %q", fs.Args())
	}
	return opts, nil
}

type readyState struct {
	State     string   `json:"state"`
	Version   string   `json:"version"`
	Upstream  string   `json:"upstream"`
	PID       int      `json:"pid"`
	Port      int      `json:"port"`
	Addresses []string `json:"addresses"`
	Share     string   `json:"share"`
	User      string   `json:"user"`
	Root      string   `json:"root"`
	LocalRoot string   `json:"localRoot,omitempty"`
	ReadOnly  bool     `json:"readonly"`
	StartedAt string   `json:"startedAt"`
}

func writeReadyFile(path string, state readyState) error {
	raw, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("ready-file directory: %w", err)
	}
	tmp := fmt.Sprintf("%s.tmp-%d", path, os.Getpid())
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return fmt.Errorf("ready-file: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("ready-file: %w", err)
	}
	return nil
}

func run(r *resolved, opts options) error {
	var out io.Writer = os.Stderr
	if opts.logPath != "" {
		f, err := os.OpenFile(opts.logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return fmt.Errorf("log file: %w", err)
		}
		defer f.Close()
		out = io.MultiWriter(os.Stderr, f)
	}
	lg := log.New(out, "pengpai-smbd: ", log.LstdFlags|log.LUTC|log.Lmicroseconds)

	// Bind every listener before announcing readiness. The caller owns the
	// port selection; this process never falls back to another port.
	listeners := make([]net.Listener, 0, len(r.listen))
	addresses := make([]string, 0, len(r.listen))
	closeAll := func() {
		for _, ln := range listeners {
			_ = ln.Close()
		}
	}
	for _, spec := range r.listen {
		// Pin an IPv4 literal (including 0.0.0.0) to tcp4 so "0.0.0.0" is a
		// real IPv4 wildcard rather than Go's dual-stack wildcard, and so the
		// address reported in the readiness record is the one requested.
		// "[::]" is IPv6 only; an empty host (":port") stays dual-stack.
		network := "tcp"
		if host, _, err := net.SplitHostPort(spec); err == nil {
			if ip := net.ParseIP(host); ip != nil {
				if ip.To4() != nil {
					network = "tcp4"
				} else {
					network = "tcp6"
				}
			}
		}
		ln, err := net.Listen(network, spec)
		if err != nil {
			closeAll()
			return fmt.Errorf("listen %s: %w", spec, err)
		}
		listeners = append(listeners, ln)
		addresses = append(addresses, ln.Addr().String())
	}

	cfg := smbserver.Config{
		Root:     r.root,
		Share:    r.share,
		User:     r.user,
		NTHash:   smbserver.NTHash(r.password),
		Allow:    r.allow,
		ReadOnly: r.readOnly,
		// Notable events (sessions opened, authentication failures, refused
		// sources, panics) are always logged. They never contain the password.
		// Setting SMBSERVER_TRACE=1 in the environment adds per-command lines
		// when -v is also given.
		Logf: lg.Printf,
	}
	// The password has done its job once the NT hash exists. Drop our copy so
	// it is not sitting in a reachable string for the lifetime of the process.
	r.password = ""

	// A preflight open catches an unreadable root before we announce ready.
	if root, err := os.OpenRoot(r.root); err != nil {
		closeAll()
		return fmt.Errorf("open root: %w", err)
	} else {
		_ = root.Close()
	}

	rootCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	ctx, cancel := context.WithCancel(rootCtx)
	defer cancel()

	mode := "read-write"
	if r.readOnly {
		mode = "read-only"
	}
	allowText := "any source"
	if len(r.allow) > 0 {
		parts := make([]string, len(r.allow))
		for i, p := range r.allow {
			parts[i] = p.String()
		}
		allowText = strings.Join(parts, ",")
	}
	lg.Printf("serving //<host>:%d/%s rooted at %s as user %s (%s, NTLMv2; SMB 2.0.2/2.1/3.0; allow %s)",
		r.port, r.share, r.root, r.user, mode, allowText)

	results := make(chan error, len(listeners))
	for _, ln := range listeners {
		go func(ln net.Listener) {
			results <- smbserver.Serve(ctx, ln, cfg)
		}(ln)
	}

	state := readyState{
		State:     "ready",
		Version:   version,
		Upstream:  upstream,
		PID:       os.Getpid(),
		Port:      r.port,
		Addresses: addresses,
		Share:     r.share,
		User:      r.user,
		Root:      r.root,
		LocalRoot: r.localRoot,
		ReadOnly:  r.readOnly,
		StartedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if opts.readyFile != "" {
		if err := writeReadyFile(opts.readyFile, state); err != nil {
			cancel()
			closeAll()
			return err
		}
	}
	if compact, err := json.Marshal(state); err == nil {
		fmt.Fprintf(os.Stdout, "%s%s\n", readyPrefix, compact)
	}
	lg.Printf("ready: pid=%d port=%d listeners=%s", os.Getpid(), r.port, strings.Join(addresses, ","))

	if opts.exitOnStdinEOF {
		go func() {
			_, _ = io.Copy(io.Discard, stdinReader())
			lg.Printf("stdin reached EOF; shutting down")
			cancel()
		}()
	}

	// Serve until the context is cancelled or a listener fails. Each Serve
	// closes its listener and every connection on cancellation and returns
	// nil, so a normal shutdown collects len(listeners) nil results.
	remaining := len(listeners)
	var firstErr error
	for remaining > 0 {
		err := <-results
		remaining--
		if err != nil && firstErr == nil {
			firstErr = err
			lg.Printf("serve error: %v", err)
			cancel()
		}
	}
	if opts.readyFile != "" {
		_ = os.Remove(opts.readyFile)
	}
	if firstErr != nil {
		return firstErr
	}
	lg.Printf("stopped")
	return nil
}

func printCheck(r *resolved, opts options) {
	allow := make([]string, len(r.allow))
	for i, p := range r.allow {
		allow[i] = p.String()
	}
	passwordFrom := "none"
	switch {
	case opts.passwordStdin:
		passwordFrom = "stdin"
	case opts.passwordEnv != "":
		passwordFrom = "environment:" + opts.passwordEnv
	case r.passwordInFile:
		passwordFrom = "config"
	}
	summary := map[string]any{
		"state":        "ok",
		"version":      version,
		"upstream":     upstream,
		"root":         r.root,
		"localRoot":    r.localRoot,
		"share":        r.share,
		"user":         r.user,
		"port":         r.port,
		"listen":       r.listen,
		"allow":        allow,
		"readonly":     r.readOnly,
		"passwordFrom": passwordFrom,
		"passwordSet":  r.password != "",
		"config":       r.fromFile,
	}
	raw, _ := json.MarshalIndent(summary, "", "  ")
	fmt.Println(string(raw))
}

func main() {
	opts, err := parseFlags(os.Args[1:])
	if errors.Is(err, flag.ErrHelp) {
		os.Exit(0)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "pengpai-smbd:", err)
		os.Exit(2)
	}
	if opts.version {
		fmt.Printf("pengpai-smbd %s (upstream %s)\n", version, upstream)
		return
	}
	r, err := resolve(opts)
	if errors.Is(err, errStorageDisabled) {
		fmt.Fprintln(os.Stderr, "pengpai-smbd: storage is disabled (enabled=false); not serving")
		os.Exit(3)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "pengpai-smbd:", err)
		os.Exit(2)
	}
	if opts.probe {
		if err := probeEndpoint(opts.probeHost, r.port, r.user, r.password, r.share); err != nil {
			fmt.Fprintf(os.Stderr, "pengpai-smbd: probe %s:%d failed: %v\n", opts.probeHost, r.port, err)
			os.Exit(4)
		}
		raw, _ := json.Marshal(map[string]any{
			"probe": "ok", "host": opts.probeHost, "port": r.port, "share": r.share,
			"user": r.user, "dialect": "2.1", "auth": "NTLMv2", "signed": true,
		})
		fmt.Println(string(raw))
		return
	}
	if opts.check {
		printCheck(r, opts)
		return
	}
	if err := run(r, opts); err != nil {
		fmt.Fprintln(os.Stderr, "pengpai-smbd:", err)
		os.Exit(1)
	}
}
