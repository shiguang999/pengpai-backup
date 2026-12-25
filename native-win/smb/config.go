package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const (
	shareName = "XiaomiStorage"
	// accountKey is not part of this executable's trust boundary: the storage
	// runtime owns the account binding and only launches us for the right one.
	// It is accepted in the JSON and deliberately ignored.
	maxConfigBytes = 64 << 10
)

var (
	userPattern  = regexp.MustCompile(`^[a-z0-9_.-]+$`)
	portRange    = [2]int{1024, 65535}
	driveRootReg = regexp.MustCompile(`^[A-Za-z]:[\\/]?$`)
)

// storageRuntime mirrors the JSON written by the original core and read by
// protocol/managed_storage.py. Unknown or duplicate fields are refused, just
// like the Python reader refuses them.
type storageRuntime struct {
	AccountKey json.RawMessage `json:"accountKey"`
	Directory  string          `json:"directory"`
	Enabled    *bool           `json:"enabled"`
	LocalRoot  string          `json:"localRoot"`
	Password   string          `json:"password"`
	Port       int             `json:"port"`
	Share      string          `json:"share"`
	User       string          `json:"user"`
}

type options struct {
	configPath     string
	root           string
	serveRoot      string
	share          string
	user           string
	port           int
	passwordEnv    string
	passwordStdin  bool
	listen         []string
	allow          []string
	readOnly       bool
	logPath        string
	readyFile      string
	exitOnStdinEOF bool
	check          bool
	createRoot     bool
	probe          bool
	probeHost      string
	verbose        bool
	version        bool
}

type resolved struct {
	root           string
	localRoot      string
	share          string
	user           string
	password       string
	port           int
	listen         []string
	allow          []netip.Prefix
	readOnly       bool
	fromFile       string
	passwordInFile bool
}

// loadStorageRuntime reads and strictly validates a storage-runtime JSON
// document. It never returns the password in an error string.
func loadStorageRuntime(path string) (*storageRuntime, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("storage config: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("storage config is not a regular file")
	}
	if info.Size() <= 0 || info.Size() > maxConfigBytes {
		return nil, fmt.Errorf("storage config has implausible size %d", info.Size())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("storage config: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var cfg storageRuntime
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("storage config: invalid JSON: %w", err)
	}
	if dec.More() {
		return nil, errors.New("storage config: trailing data after JSON object")
	}
	return &cfg, nil
}

// parseAllow accepts comma separated CIDRs. A bare address is the prefix that
// holds only itself. IPv4-mapped IPv6 prefixes are rejected rather than
// silently reinterpreted.
func parseAllow(items []string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, chunk := range items {
		for _, item := range strings.Split(chunk, ",") {
			item = strings.TrimSpace(item)
			if item == "" {
				continue
			}
			if strings.Contains(item, "/") {
				p, err := netip.ParsePrefix(item)
				if err != nil {
					return nil, fmt.Errorf("-allow %q: %w", item, err)
				}
				if p.Addr().Is4In6() {
					return nil, fmt.Errorf("-allow %q: IPv4-mapped IPv6 prefix is not supported", item)
				}
				out = append(out, p.Masked())
				continue
			}
			a, err := netip.ParseAddr(item)
			if err != nil {
				return nil, fmt.Errorf("-allow %q: %w", item, err)
			}
			if a.Is4In6() {
				a = a.Unmap()
			}
			out = append(out, netip.PrefixFrom(a, a.BitLen()))
		}
	}
	return out, nil
}

// listenSpecs normalises -listen values against the single advertised port.
// A value without a port ("0.0.0.0", "127.0.0.1", "::1") gets the configured
// port appended. A value that names a different port is refused: the port
// announced to the phone (SambaUserInfo) is the configured one, and a server
// listening anywhere else would make the probe succeed against an endpoint
// the phone cannot reach.
func listenSpecs(values []string, port int) ([]string, error) {
	if len(values) == 0 {
		values = []string{"127.0.0.1"}
	}
	seen := make(map[string]bool, len(values))
	var out []string
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		host, p, err := net.SplitHostPort(v)
		if err != nil {
			// No port: a bare IPv4/IPv6 host or the wildcard.
			host, p = strings.Trim(v, "[]"), strconv.Itoa(port)
		} else {
			if p == "" {
				p = strconv.Itoa(port)
			}
			n, perr := strconv.Atoi(p)
			if perr != nil || n != port {
				return nil, fmt.Errorf("-listen %q: port must equal the configured storage port %d", v, port)
			}
		}
		spec := net.JoinHostPort(host, strconv.Itoa(port))
		if host == "" {
			spec = ":" + strconv.Itoa(port)
		}
		if !seen[spec] {
			seen[spec] = true
			out = append(out, spec)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("no listen address")
	}
	return out, nil
}

func validateShare(s string) error {
	if s != shareName {
		return fmt.Errorf("share must be %q, got %q", shareName, s)
	}
	return nil
}

func validateUser(u string) error {
	if u == "" || len(u) > 128 || !userPattern.MatchString(u) {
		return fmt.Errorf("user must match [a-z0-9_.-]+ (got %d characters)", len(u))
	}
	return nil
}

func validatePassword(p string) error {
	if p == "" {
		return errors.New("password is empty")
	}
	if len(p) > 4096 {
		return errors.New("password is implausibly long")
	}
	if strings.ContainsAny(p, "\r\n\x00") {
		return errors.New("password contains a line break or NUL")
	}
	return nil
}

func validatePort(port int) error {
	if port < portRange[0] || port > portRange[1] {
		return fmt.Errorf("port must be in %d..%d, got %d", portRange[0], portRange[1], port)
	}
	return nil
}

// validateRoot requires an existing directory that is not itself a symlink
// or junction. Resolve the path (which follows reparse points) and compare it
// to the cleaned absolute path. Directories inside the root may be links: the
// SMB library confines them with os.Root.
func validateRoot(root string) (string, error) {
	if root == "" {
		return "", errors.New("root is empty")
	}
	if strings.ContainsAny(root, "\x00") {
		return "", errors.New("root contains NUL")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("root: %w", err)
	}
	abs = filepath.Clean(abs)
	if driveRootReg.MatchString(abs) {
		return "", fmt.Errorf("root %q is a filesystem root; refusing to share it", abs)
	}
	// The root and every existing ancestor must be a plain directory. A
	// junction or symlink anywhere in the path could later be retargeted at
	// another directory, silently changing what the share exposes; the
	// protocol's POSIX rule (localRoot.resolve() == localRoot) forbids the
	// same thing.
	for p := abs; ; p = filepath.Dir(p) {
		link, err := isReparsePoint(p)
		if err != nil {
			return "", fmt.Errorf("root path %q: %w", p, err)
		}
		if link {
			return "", fmt.Errorf("root path %q is or traverses a symlink/junction (reparse point); refusing to share it", p)
		}
		parent := filepath.Dir(p)
		if parent == p {
			break
		}
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("root: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("root %q is not a directory", abs)
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("root: %w", err)
	}
	real = filepath.Clean(real)
	if !strings.EqualFold(real, abs) {
		return "", fmt.Errorf("root %q resolves to %q; refusing a symlinked or junctioned share root", abs, real)
	}
	return abs, nil
}

// baseNoCase compares a directory name with the final component of root in a
// Windows-friendly way. The Python provider compares exactly; a mismatch there
// is a configuration the phone could never reach, so it is refused here too.
func validateDirectory(directory, root string) error {
	if directory == "" || strings.ContainsAny(directory, `/\`) || directory == "." || directory == ".." {
		return fmt.Errorf("invalid storage directory name %q", directory)
	}
	if !strings.EqualFold(filepath.Base(root), directory) {
		return fmt.Errorf("directory %q is not the base name of root %q", directory, root)
	}
	return nil
}

// pathContains reports whether child is root itself or lies below it. Both
// arguments must already be cleaned absolute paths (as validateRoot returns).
func pathContains(root, child string) bool {
	rel, err := filepath.Rel(root, child)
	if err != nil || filepath.IsAbs(rel) {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// resolve merges the optional JSON document with explicit CLI overrides.
func resolve(opts options) (*resolved, error) {
	var cfg *storageRuntime
	if opts.configPath != "" {
		c, err := loadStorageRuntime(opts.configPath)
		if err != nil {
			return nil, err
		}
		cfg = c
	}
	var r resolved
	// cfg.LocalRoot is the protocol's logical storage root (e.g. ...\Backup),
	// while r.root is the directory actually exported by SMB. The phone uses
	// its DFS path as the SMB path, which includes directory (Backup), so the
	// share normally has to export the parent of the logical root. Serving a
	// parent must not relax validation of the logical root or its directory.
	logicalRoot := ""
	r.fromFile = opts.configPath
	if cfg != nil {
		if cfg.Enabled != nil && !*cfg.Enabled {
			return nil, errStorageDisabled
		}
		logicalRoot = cfg.LocalRoot
		r.share = cfg.Share
		r.user = cfg.User
		r.password = cfg.Password
		r.passwordInFile = true
		r.port = cfg.Port
	}
	if opts.root != "" && opts.serveRoot != "" {
		return nil, errors.New("-root and -serve-root cannot both be set")
	}
	servedOverride := opts.root
	if opts.serveRoot != "" {
		servedOverride = opts.serveRoot
	}
	if opts.share != "" {
		r.share = opts.share
	}
	if opts.user != "" {
		r.user = opts.user
	}
	if opts.port != 0 {
		r.port = opts.port
	}
	if opts.passwordStdin {
		line, err := readPasswordLine()
		if err != nil {
			return nil, err
		}
		r.password = line
		r.passwordInFile = false
	} else if opts.passwordEnv != "" {
		v, ok := os.LookupEnv(opts.passwordEnv)
		if !ok || v == "" {
			return nil, fmt.Errorf("environment variable %s is unset or empty", opts.passwordEnv)
		}
		r.password = v
		r.passwordInFile = false
	}
	// Overrides for fields that came from no source at all.
	if r.share == "" {
		r.share = shareName
	}
	if err := validateShare(r.share); err != nil {
		return nil, err
	}
	if err := validateUser(r.user); err != nil {
		return nil, err
	}
	if err := validatePassword(r.password); err != nil {
		return nil, err
	}
	if err := validatePort(r.port); err != nil {
		return nil, err
	}
	served := servedOverride
	if served == "" {
		if cfg != nil {
			served = logicalRoot
		} else {
			served = opts.root
		}
	}
	// Only an explicit request creates directories; they are created with a
	// mode the current user owns, never shared with other users.
	createIfRequested := func(dir string) error {
		if !opts.createRoot || dir == "" {
			return nil
		}
		if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return fmt.Errorf("create root: %w", err)
			}
		}
		return nil
	}
	if cfg != nil {
		if err := createIfRequested(logicalRoot); err != nil {
			return nil, err
		}
		logical, err := validateRoot(logicalRoot)
		if err != nil {
			return nil, err
		}
		if err := validateDirectory(cfg.Directory, logical); err != nil {
			return nil, err
		}
		r.localRoot = logical
	}
	if err := createIfRequested(served); err != nil {
		return nil, err
	}
	root, err := validateRoot(served)
	if err != nil {
		return nil, err
	}
	r.root = root
	if cfg != nil && !pathContains(root, r.localRoot) {
		return nil, fmt.Errorf("served root %q does not contain the configured storage root %q", r.root, r.localRoot)
	}
	if r.localRoot == "" {
		r.localRoot = r.root
	}
	specs, err := listenSpecs(opts.listen, r.port)
	if err != nil {
		return nil, err
	}
	r.listen = specs
	allow, err := parseAllow(opts.allow)
	if err != nil {
		return nil, err
	}
	r.allow = allow
	r.readOnly = opts.readOnly
	return &r, nil
}

var errStorageDisabled = errors.New("storage is disabled in the configuration (enabled=false)")
