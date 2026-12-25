package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// AppleRunner executes one upstream libimobiledevice tool. name is the logical
// tool name ("idevice_id", "ideviceinfo", "idevicebackup2"); the production
// implementation maps it to the resolved executable and runs it directly with
// exec.Command (never through a shell). args are passed verbatim as separate
// argv entries. onLine receives stdout and stderr lines (and carriage-return
// progress fragments) in order; it may be called from two reader goroutines and
// must be safe for concurrent use (appleExecRunner serializes the calls).
//
// The interface is the unit-test injection point: tests provide a fake runner
// instead of real tools/phones.
type AppleRunner interface {
	Run(ctx context.Context, name string, args []string, onLine func(string)) (int, error)
}

// appleRunnerFor returns the injected runner when present, else a real exec
// runner bound to the resolved tool paths.
func appleRunnerFor(override AppleRunner, bins map[string]string) AppleRunner {
	if override != nil {
		return override
	}
	return &appleExecRunner{bin: bins}
}

type appleExecRunner struct {
	bin map[string]string
}

const appleWaitDelay = 5 * time.Second

func (r *appleExecRunner) Run(ctx context.Context, name string, args []string, onLine func(string)) (int, error) {
	path := ""
	if r != nil && r.bin != nil {
		path = r.bin[name]
	}
	if path == "" {
		return -1, fmt.Errorf("Apple tool %q is not installed", name)
	}
	// No shell is involved, so UDIDs / paths cannot inject commands. The
	// executable path is resolved by apple resolveTools from a fixed candidate
	// list and passed to exec.Command verbatim.
	cmd := exec.CommandContext(ctx, path, args...)
	// Stdin is nil: os/exec attaches the null device, so any password/passcode
	// read gets immediate EOF instead of waiting for operator input. Password
	// environment variables are removed from the child environment as well, so
	// the MVP never supplies credentials implicitly.
	cmd.Stdin = nil
	cmd.Env = appleChildEnv(os.Environ())
	cmd.WaitDelay = appleWaitDelay
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return -1, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return -1, err
	}
	if err := cmd.Start(); err != nil {
		return -1, err
	}
	var mu sync.Mutex
	emit := func(line string) {
		if onLine == nil {
			return
		}
		mu.Lock()
		onLine(line)
		mu.Unlock()
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		appleReadLines(stdout, appleMaxOutputLineBytes, emit)
	}()
	go func() {
		defer wg.Done()
		appleReadLines(stderr, appleMaxOutputLineBytes, emit)
	}()
	wg.Wait()
	waitErr := cmd.Wait()
	code := 0
	if waitErr != nil {
		var ee *exec.ExitError
		if errors.As(waitErr, &ee) {
			code = ee.ExitCode()
		} else {
			code = -1
		}
	}
	return code, waitErr
}

// appleChildEnv copies env, removing any backup-password variables so a parent
// environment can never smuggle credentials into the tool. This is defensive:
// the manager itself never sets these variables and never logs passwords.
func appleChildEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		name := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			name = kv[:i]
		}
		switch strings.ToUpper(name) {
		case "BACKUP_PASSWORD", "BACKUP_PASSWORD_NEW":
			continue
		}
		out = append(out, kv)
	}
	return out
}

const appleMaxOutputLineBytes = 512 << 10

// appleReadLines splits r into lines terminated by '\n' or '\r' (idevicebackup2
// prints progress as "...] 42%\r" on one physical line). Lines longer than max
// are truncated and the remainder discarded so a broken tool cannot cause
// unbounded memory use. Output is bounded by the caller's line callback.
func appleReadLines(r io.Reader, max int, emit func(string)) {
	if max <= 0 {
		max = 4 << 10
	}
	br := bufio.NewReaderSize(r, 16<<10)
	var buf []byte
	truncated := false
	add := func(p []byte) {
		if len(p) == 0 {
			return
		}
		if len(buf) < max {
			n := max - len(buf)
			if n > len(p) {
				n = len(p)
			}
			buf = append(buf, p[:n]...)
			if n < len(p) {
				truncated = true
			}
		} else {
			truncated = true
		}
	}
	flush := func() {
		if len(buf) > 0 || truncated {
			s := string(buf)
			if truncated {
				s += "…"
			}
			emit(s)
		}
		buf = buf[:0]
		truncated = false
	}
	for {
		frag, err := br.ReadSlice('\n')
		for {
			i := bytes.IndexAny(frag, "\r\n")
			if i < 0 {
				add(frag)
				break
			}
			add(frag[:i])
			flush()
			frag = frag[i+1:]
			if len(frag) == 0 {
				break
			}
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil {
			flush()
			return
		}
	}
}

var applePercentRE = regexp.MustCompile(`(\d{1,3}(?:\.\d+)?)\s*%`)

// appleParsePercent extracts a 0..100 percentage from a tool output line. The
// real idevicebackup2 progress format ends with "] 42%"; other lines without a
// percentage are ignored. Values above 100 are rejected rather than clamped.
func appleParsePercent(line string) (int, bool) {
	m := applePercentRE.FindStringSubmatch(line)
	if m == nil {
		return 0, false
	}
	f, err := strconv.ParseFloat(m[1], 64)
	if err != nil || f < 0 || f > 100 {
		return 0, false
	}
	// Truncate rather than round so 99.6% never reads as 100% before exit.
	return int(f), true
}

// appleLineNeedsPassword reports whether a tool output line indicates that the
// tool wants a backup password / device passcode or is operating on an
// encrypted backup. The MVP does not support encrypted backups: the caller
// aborts the process and records apple_backup_needs_password instead of
// hanging on an interactive prompt. Detection intentionally errs on the safe
// side (any mention of password/passcode, or "encrypted backup").
func appleLineNeedsPassword(line string) bool {
	l := strings.ToLower(line)
	if strings.Contains(l, "password") || strings.Contains(l, "passcode") {
		return true
	}
	if strings.Contains(l, "encrypted backup") || strings.Contains(l, "backup is encrypted") {
		return true
	}
	return false
}
