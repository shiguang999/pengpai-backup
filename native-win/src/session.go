package main

import (
	"encoding/base64"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Session states surfaced to the UI.
const (
	StateIdle         = "idle"
	StateStarting     = "starting"
	StateConnecting   = "connecting"
	StateAwaitingScan = "awaiting_scan"
	StateAuthorizing  = "authorizing"
	StateAuthorized   = "authorized"
	StatePublishing   = "publishing"
	StatePublished    = "published"
	StateLoginNeeded  = "login_required"
	StateExpired      = "expired"
	StateError        = "error"
	StateStopping     = "stopping"
	StateStopped      = "stopped"
	StateClosed       = "closed"
	StateExited       = "exited"
)

const maxQRImageBytes = 4 << 20

type EventRecord struct {
	Seq   uint64         `json:"seq"`
	At    string         `json:"at"`
	Event string         `json:"event"`
	Data  map[string]any `json:"data,omitempty"`
}

type QRState struct {
	Image      string `json:"image,omitempty"`
	DataURL    string `json:"dataUrl,omitempty"`
	ExpiresAt  int64  `json:"expiresAt,omitempty"` // unix seconds, as emitted by ui_bridge.py
	ReceivedAt string `json:"receivedAt,omitempty"`
}

type AuthorizedState struct {
	ExpiresAt  int64  `json:"expiresAt,omitempty"`
	IDLastFour string `json:"idLastFour,omitempty"`
	At         string `json:"at,omitempty"`
}

type PublishedState struct {
	Name     string `json:"name,omitempty"`
	DFSReady bool   `json:"dfsReady"`
	At       string `json:"at,omitempty"`
}

type ErrorState struct {
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
	At      string `json:"at,omitempty"`
}

type RetryState struct {
	Code  string `json:"code,omitempty"`
	Count int    `json:"count"`
	At    string `json:"at,omitempty"`
}

// SessionState is the reduced view of the protocol child process. It contains
// only whitelisted/sanitized event fields and never account secrets.
type SessionState struct {
	State            string           `json:"state"`
	Phase            string           `json:"phase,omitempty"`
	Mode             string           `json:"mode,omitempty"` // "login" or "resume"
	Running          bool             `json:"running"`
	PID              int              `json:"pid,omitempty"`
	StartedAt        string           `json:"startedAt,omitempty"`
	UpdatedAt        string           `json:"updatedAt,omitempty"`
	LastEventAt      string           `json:"lastEventAt,omitempty"`
	Seq              uint64           `json:"seq"`
	QR               *QRState         `json:"qr,omitempty"`
	Authorized       *AuthorizedState `json:"authorized,omitempty"`
	Published        *PublishedState  `json:"published,omitempty"`
	Phone            map[string]any   `json:"phone,omitempty"`
	Discovery        map[string]any   `json:"discovery,omitempty"`
	Network          map[string]any   `json:"network,omitempty"`
	Error            *ErrorState      `json:"error,omitempty"`
	PublicationRetry *RetryState      `json:"publicationRetry,omitempty"`
	ExitCode         *int             `json:"exitCode,omitempty"`
	ExitedAt         string           `json:"exitedAt,omitempty"`
	StopReason       string           `json:"stopReason,omitempty"` // "stop" | "logout"
	Events           []EventRecord    `json:"events"`
	StderrTail       []string         `json:"stderrTail"`
}

func newSessionState() SessionState {
	return SessionState{State: StateIdle, Events: []EventRecord{}, StderrTail: []string{}}
}

func ts(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func isFinishedState(state string) bool {
	return state == StateStopped || state == StateExited
}

// beginRun resets per-run fields while keeping event history and stderr tail.
func beginRun(st *SessionState, now time.Time, mode string) {
	st.State = StateStarting
	st.Phase = ""
	st.Mode = mode
	st.Running = true
	st.PID = 0
	st.StartedAt = ts(now)
	st.UpdatedAt = ts(now)
	st.LastEventAt = ""
	st.QR = nil
	st.Authorized = nil
	st.Published = nil
	st.Phone = nil
	st.Discovery = nil
	st.Network = nil
	st.Error = nil
	st.PublicationRetry = nil
	st.ExitCode = nil
	st.ExitedAt = ""
	st.StopReason = ""
}

func markStopping(st *SessionState, now time.Time, logout bool) {
	if st.StopReason == "" {
		if logout {
			st.StopReason = "logout"
		} else {
			st.StopReason = "stop"
		}
	}
	if st.State != StateStopping {
		st.State = StateStopping
	}
	st.UpdatedAt = ts(now)
}

// applyExit is called once the child process has been reaped. If a stop/logout
// was requested the final state is "stopped". A clean exit (code 0) preserves
// the outcome reported by events: "closed", "login_required" (e.g. --resume-only
// without saved credentials), "expired" or an explicit bridge error. Anything
// else becomes "exited" with a process_exit error.
func applyExit(st *SessionState, code int, now time.Time) {
	st.Running = false
	c := code
	st.ExitCode = &c
	st.ExitedAt = ts(now)
	st.UpdatedAt = ts(now)
	st.QR = nil
	if st.StopReason != "" {
		st.State = StateStopped
		return
	}
	if code == 0 {
		switch st.State {
		case StateClosed, StateLoginNeeded, StateExpired, StateError:
			return
		}
	}
	st.State = StateExited
	if st.Error == nil {
		msg := fmt.Sprintf("协议进程已退出（退出码 %d）", code)
		if code == 0 {
			msg = "协议进程已结束（退出码 0），但未发送 closed 事件"
		}
		st.Error = &ErrorState{Code: "process_exit", Message: msg, At: ts(now)}
	}
}

func markLoggedOut(st *SessionState, now time.Time) {
	st.Running = false
	st.PID = 0
	st.State = StateLoginNeeded
	st.Phase = ""
	st.QR = nil
	st.Authorized = nil
	st.Published = nil
	st.PublicationRetry = nil
	st.StopReason = "logout"
	st.Error = nil
	st.UpdatedAt = ts(now)
}

func toInt64(v any) (int64, bool) {
	switch x := v.(type) {
	case float64:
		return int64(x), true
	case int:
		return int64(x), true
	case int64:
		return x, true
	case interface{ Int64() (int64, error) }:
		if n, err := x.Int64(); err == nil {
			return n, true
		}
	}
	return 0, false
}

func toBool(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x == "true" || x == "1"
	case float64:
		return x != 0
	}
	return false
}

func strField(data map[string]any, key string) string {
	if data == nil {
		return ""
	}
	if s, ok := data[key].(string); ok {
		return s
	}
	return ""
}

var secretKeyRE = regexp.MustCompile(`(?i)(token|secret|password|passwd|cookie|authorization|credential|private[_-]?key|session[_-]?key|access[_-]?token|refresh[_-]?token|account[_-]?session)`)

// sanitizeValue deep-copies a decoded JSON value, redacting secret-looking keys
// and long strings. The QR `image` field is handled separately by the caller.
func sanitizeValue(v any, depth int) any {
	if depth > 8 {
		return "[truncated]"
	}
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			if secretKeyRE.MatchString(k) {
				out[k] = "[redacted]"
				continue
			}
			out[k] = sanitizeValue(val, depth+1)
		}
		return out
	case []any:
		if len(x) > 200 {
			x = x[:200]
		}
		out := make([]any, 0, len(x))
		for _, val := range x {
			out = append(out, sanitizeValue(val, depth+1))
		}
		return out
	case string:
		return truncateRunes(redactSecrets(x), 800)
	default:
		return x
	}
}

// sanitizeEventData prepares the copy stored in the recent-events ring. The QR
// image is intentionally replaced by its byte length: the live QR lives only
// in state.qr and is never written to the event history.
func sanitizeEventData(event string, data map[string]any) map[string]any {
	if len(data) == 0 {
		return nil
	}
	out := make(map[string]any, len(data))
	for k, v := range data {
		if secretKeyRE.MatchString(k) {
			out[k] = "[redacted]"
			continue
		}
		if k == "image" && event == "qr" {
			n := 0
			if s, ok := v.(string); ok {
				n = len(s)
			}
			out["imageBytes"] = n
			continue
		}
		out[k] = sanitizeValue(v, 0)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func appendEventRecord(st *SessionState, event string, data map[string]any, now time.Time) {
	st.Seq++
	rec := EventRecord{Seq: st.Seq, At: ts(now), Event: event, Data: sanitizeEventData(event, data)}
	st.Events = append(st.Events, rec)
	if len(st.Events) > maxRecentEvents {
		st.Events = append([]EventRecord(nil), st.Events[len(st.Events)-maxRecentEvents:]...)
	}
	st.LastEventAt = ts(now)
	st.UpdatedAt = ts(now)
}

// applyEvent is the pure event reducer. It mutates st according to one
// line-delimited JSON event from ui_bridge.py. Unknown events are recorded in
// the ring but do not change the state. Events arriving after a terminal state
// (stopped/exited) are ignored.
func applyEvent(st *SessionState, event string, data map[string]any, now time.Time) {
	// Ignore events after the child has been reaped. The exit code is set by
	// applyExit; without this check a clean exit that preserved login_required /
	// expired / error could still be mutated by a late stdout line.
	if isFinishedState(st.State) || (!st.Running && st.ExitCode != nil) {
		return
	}
	if data == nil {
		data = map[string]any{}
	}
	appendEventRecord(st, event, data, now)
	switch event {
	case "connecting":
		st.State = StateConnecting
		st.Phase = ""
		st.Error = nil
	case "qr":
		image := strField(data, "image")
		st.QR = nil
		if image != "" && len(image) <= maxQRImageBytes {
			if decoded, err := base64.StdEncoding.DecodeString(image); err == nil && len(decoded) > 0 {
				exp, _ := toInt64(data["expiresAt"])
				st.QR = &QRState{
					Image:      image,
					DataURL:    "data:image/png;base64," + image,
					ExpiresAt:  exp,
					ReceivedAt: ts(now),
				}
			}
		}
		st.State = StateAwaitingScan
		st.Phase = ""
		st.Error = nil
		st.Published = nil
		st.PublicationRetry = nil
	case "authorizing":
		st.State = StateAuthorizing
		st.Phase = strField(data, "phase")
		st.QR = nil
		st.Error = nil
	case "authorized":
		exp, _ := toInt64(data["expiresAt"])
		st.Authorized = &AuthorizedState{ExpiresAt: exp, IDLastFour: strField(data, "idLastFour"), At: ts(now)}
		st.State = StateAuthorized
		st.Phase = ""
		st.QR = nil
		st.PublicationRetry = nil
		st.Error = nil
	case "login_required":
		st.State = StateLoginNeeded
		st.Phase = ""
		st.QR = nil
		st.Authorized = nil
		st.Published = nil
		st.PublicationRetry = nil
	case "published":
		st.Published = &PublishedState{Name: strField(data, "name"), DFSReady: toBool(data["dfsReady"]), At: ts(now)}
		st.State = StatePublished
		st.Phase = ""
		st.PublicationRetry = nil
		st.Error = nil
	case "publication_retry":
		code := strField(data, "code")
		if st.PublicationRetry == nil {
			st.PublicationRetry = &RetryState{}
		}
		st.PublicationRetry.Code = code
		st.PublicationRetry.Count++
		st.PublicationRetry.At = ts(now)
		st.State = StatePublishing
		st.Phase = ""
	case "discovery_status":
		st.Discovery = sanitizeValue(data, 0).(map[string]any)
	case "network":
		st.Network = sanitizeValue(data, 0).(map[string]any)
	case "status":
		st.Phone = sanitizeValue(data, 0).(map[string]any)
	case "error":
		code := strField(data, "code")
		if code == "" {
			code = "bridge_error"
		}
		st.Error = &ErrorState{Code: code, Message: strField(data, "message"), At: ts(now)}
		if st.State != StateStopping && st.State != StateStopped && st.State != StateClosed {
			st.State = StateError
		}
	case "closed":
		st.QR = nil
		st.Authorized = nil
		st.Published = nil
		st.PublicationRetry = nil
		// Keep the reason a run ended (login required / expired / error) so a
		// clean process exit does not mask it with a generic "closed".
		switch st.State {
		case StateStopping, StateLoginNeeded, StateExpired, StateError:
			// keep current state
		default:
			st.State = StateClosed
		}
	case "expired":
		st.State = StateExpired
		st.QR = nil
		st.Authorized = nil
		st.Published = nil
		st.PublicationRetry = nil
	case "unbound":
		st.State = StateLoginNeeded
		st.Phase = ""
		st.QR = nil
		st.Authorized = nil
		st.Published = nil
		st.PublicationRetry = nil
	case "account_candidate", "storage_scope", "connection_diagnostics", "expired_credentials":
		// Informational; keep state as-is (already recorded in Events).
	default:
		// Unknown future events are recorded only.
	}
}

// cloneState returns a snapshot that is safe to marshal without holding the
// manager lock. Slices and pointed-to structs are copied; maps are never
// mutated in place by the reducer so sharing them is safe.
func cloneState(st SessionState) SessionState {
	out := st
	// Use non-nil slices so JSON clients always see [] instead of null.
	out.Events = append([]EventRecord{}, st.Events...)
	out.StderrTail = append([]string{}, st.StderrTail...)
	if st.QR != nil {
		v := *st.QR
		out.QR = &v
	}
	if st.Authorized != nil {
		v := *st.Authorized
		out.Authorized = &v
	}
	if st.Published != nil {
		v := *st.Published
		out.Published = &v
	}
	if st.Error != nil {
		v := *st.Error
		out.Error = &v
	}
	if st.PublicationRetry != nil {
		v := *st.PublicationRetry
		out.PublicationRetry = &v
	}
	if st.ExitCode != nil {
		v := *st.ExitCode
		out.ExitCode = &v
	}
	return out
}

func trimStderrLine(line string) string {
	line = strings.TrimRight(line, "\r\n")
	line = redactSecrets(line)
	return truncateRunes(line, 500)
}
