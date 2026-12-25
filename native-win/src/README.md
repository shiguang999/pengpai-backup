# guicang-win — native Windows backend for 澎湃备份 (pengpai.yueqihe 1.1.36)

A clean-room, rebuildable Go backend that replaces the closed-source Linux Go core on
Windows. It is a single static-ish `guicang-win.exe` (Go standard library only, no cgo, no
external modules) that:

- serves a namespaced management UI (`/app/pengpai-yueqihe/`) and JSON API (`/api/v1/*`);
- manages a Windows backup share/directory on disk (select, scan, browse, download, trash,
  restore, permanent delete) using the original `.guicang-devices` layout;
- supervises the Python protocol runtime (`ui_bridge.py`) as a child process, reduces its
  line-delimited JSON events and streams state to the UI via SSE.

The phone backup transport itself (Xiaomi account pairing, DFS/mDNS, SMB storage endpoint) is
owned by the protocol runtime and the optional SMB helper; this backend manages their
lifecycle and local state but does not reimplement Xiaomi protocols. **Phone backup is not
claimed to work end-to-end from this component alone.**

## Build

Go 1.27.4 (windows/amd64), stdlib only. From `native-win/src`:

```powershell
$go = "$env:TEMP\pengpai-tools\go\bin\go.exe"   # or `go` on PATH
$env:GOTOOLCHAIN = "local"; $env:GOPROXY = "off"
# In the DSH sandbox the default GOCACHE (%LOCALAPPDATA%\go-build) is not writable; point it
# at a writable directory (normal user shells do not need this):
$env:GOCACHE = "$env:TEMP\pengpai-backend-gocache"
& $go build -trimpath -o guicang-win.exe .
& $go vet ./...
& $go test -count=1 ./...
python scripts\smoke.py            # end-to-end smoke of the built exe (101 checks)
```

Output: `native-win/src/guicang-win.exe` (~11 MB).

## Run

```
guicang-win.exe [--data-dir DIR] [--share-dir DIR] [--listen 127.0.0.1:8080]
                [--python PATH] [--protocol-dir DIR] [--protocol-data-dir DIR]
                [--protocol-args "ARGS"] [--pydeps-dir DIRS]
                [--public-root FILE] [--web-dir DIR] [--no-browser]
                [--access-token TOKEN] [--csrf=true|false] [--allowed-hosts LIST]
                [--version]
```

| Flag | Env | Default | Meaning |
|---|---|---|---|
| `--data-dir` | `PENGPAI_DATA_DIR` | `%LOCALAPPDATA%\Pengpai` | persistent app data: log, `settings.json`, lock, protocol state, `storage-runtime.json` |
| `--share-dir` | `PENGPAI_SHARE_DIR` | `<data-dir>\share` | backup share root; the backup directory is selected below it |
| `--listen` | `PENGPAI_LISTEN` | `127.0.0.1:8080` | TCP listen address; loopback by default |
| `--python` | `PENGPAI_PYTHON` | auto | Python 3 interpreter for `ui_bridge.py` |
| `--protocol-dir` | `PENGPAI_PROTOCOL_DIR` | auto | directory containing `ui_bridge.py` |
| `--protocol-data-dir` | `PENGPAI_PROTOCOL_DATA_DIR` | `<data-dir>\protocol` | passed as `--root` to `ui_bridge.py` |
| `--protocol-args` | `PENGPAI_PROTOCOL_ARGS` | — | extra args appended to the bridge command line (quoted paths supported; Windows backslashes preserved) |
| `--pydeps-dir` | `PENGPAI_PYDEPS_DIR` | auto | extra dirs for `PYTHONPATH` (comma/semicolon separated) |
| `--public-root` | `PENGPAI_PUBLIC_ROOT_FILE` | auto | `public-root.json` whose contents are injected as `PENGPAI_PUBLIC_ROOT` |
| `--web-dir` | `PENGPAI_WEB_DIR` | embedded | serve a recovered/static UI instead of the embedded fallback UI |
| `--no-browser` | `PENGPAI_NO_BROWSER` | off | do not open the default browser |
| `--access-token` | `PENGPAI_ACCESS_TOKEN` | — | require a local bearer token for API requests |
| `--csrf` | `PENGPAI_CSRF` | `true` | require `X-Guicang-Request: 1` + `X-Guicang-CSRF` on writes |
| `--allowed-hosts` | `PENGPAI_ALLOWED_HOSTS` | — | extra `Host` names (LAN hostname / reverse proxy) |
| `--version` | — | — | print version (`1.1.36-native.1`) and exit |

Flags override environment variables, which override defaults. All directory paths are
resolved to absolute paths at startup, so the exe runs from any cwd, including paths with
spaces and CJK characters. `--help` prints usage.

Exit codes: `0` clean shutdown; `1` runtime/startup failure; `2` usage error, single-instance
lock conflict, or listen/port conflict. Ctrl+C triggers graceful shutdown: HTTP server
drains, SSE streams are woken, the protocol child receives `shutdown` (then is force-killed
after a timeout if needed), and `shutdown complete` is logged.

Startup self-checks are written to `<data-dir>\pengpai-win.log` (also mirrored to stdout via
an async queue so an undrained stdout pipe can never block HTTP handlers): data/share
writability, Python/protocol/public-root/pydeps discovery, web mode, selected directory,
non-loopback listen warning, token/CSRF state. The log rotates at 4 MB (one `.1` backup).

## Architecture / source map

| File | Responsibility |
|---|---|
| `main.go` | flag parsing, startup self-checks, single-instance lock, TCP listen, browser launch, signal handling, graceful shutdown |
| `config.go` | `Config`, env/flag resolution, defaults, shell-like `--protocol-args` tokenizer |
| `logging.go` | file+async-console logger, secret redaction, log rotation, safe tail reader |
| `lock_windows.go` / `lock_other.go` | single-instance lock: exclusive `CreateFileW` handle on `<data-dir>\pengpai-win.lock` (released by the kernel on crash); dev fallback elsewhere |
| `disk_windows.go` / `disk_other.go` | volume capacity via `GetDiskFreeSpaceExW` (no admin) / `statfs` |
| `reparse_windows.go` / `reparse_other.go` | symlink/junction/reparse-point detection (`FILE_ATTRIBUTE_REPARSE_POINT`) |
| `fsutil.go` | API path validation, Lstat-walk + `EvalSymlinks` containment, reparse-safe `RemoveAll`, atomic file writes, random hex |
| `storage.go` | share-root candidates, persisted directory selection, capacity/writability view, `Select(create)` |
| `records.go` | `.guicang-devices` scanning, record/devices views and filters, trash/restore/purge, permanent delete |
| `files.go` | safe directory listing and open-for-download |
| `session.go` | session state types + pure event reducer (`applyEvent`), exit semantics, sanitization, cloning |
| `protocol.go` | toolchain discovery, env/args construction, `SessionManager` (start/stop/logout, pipes, stdout/stderr readers, SSE fan-out, one-shot `--logout`) |
| `proc_windows.go` / `proc_other.go` | hidden child processes, `taskkill /T /F` process-tree termination |
| `server.go` | `App`, middleware (security headers/CSP, Host check, token auth, origin/CSRF, access log, panic recovery), static UI serving with CSRF meta injection, routing |
| `api.go` | JSON handlers, SSE endpoint, log tail, error shapes |
| `web/` | embedded clean-room fallback UI (`index.html`, `app.css`, `app.js`, `favicon.svg`); `//go:embed web` in `web.go` |
| `scripts/smoke.py` | end-to-end test of the built exe with a synthetic backup tree + fake `ui_bridge.py` |
| `*_test.go` | unit tests: path safety, scan, trash, reducer, env/args, HTTP handlers, real child-process protocol lifecycle |
| `smbruntime.go` + SMB hooks in `main.go`/`server.go`/`api.go` | **root-owned integration**, added/wired by root after backend handoff: starts the optional SMB helper, preselects the managed backup dir, appends `--storage-config <file>` to the bridge args, exports `PENGPAI_SMB_PROBE_EXE`, and surfaces `smb` in health/capabilities. Backend teammate did not author or e2e-test this wiring; the final `go build`/`go vet`/`go test` include it and pass |

`go.mod` is `module pengpai-win`, `go 1.23`; no `require` entries.

## HTTP surface

Base: `/api/v1/*` **and** `/app/pengpai-yueqihe/api/v1/*` (same handlers; lets relative calls
from the app prefix work). `/` → `302 /app/pengpai-yueqihe/`; `/app` and `/app/` redirect too.
`/healthz` and `/api/v1/health` (also prefixed variants) are always unauthenticated.

Security headers on every response: `X-Content-Type-Options: nosniff`, `X-Frame-Options:
DENY`, `Referrer-Policy: no-referrer`, `Cross-Origin-Opener-Policy: same-origin`,
`Cross-Origin-Resource-Policy: same-origin`, `Permissions-Policy`, and `Content-Security-Policy`.

### Health / meta

- `GET /healthz`, `GET /api/v1/health` → `{status:"ok", name, version:"1.1.36-native.1", upstream:"1.1.36", goVersion, os, arch, pid, time, uptimeSeconds, listen, web:{mode}, storage:{shareDir, selected, selectedPath, selectedExists}, protocol:{available, running, state}}`
- `GET /api/v1/capabilities` → `{name, version, upstreamVersion, apiVersion:"v1", platform, arch, appBase, apiBase, web:{mode,dir}, auth:{accessTokenRequired, csrfRequired, csrfHeader:"X-Guicang-CSRF", requestHeader:"X-Guicang-Request", csrfToken, note}, features:{...}, endpoints:[...], protocol:{...}, notes:[...]}`. `csrfToken` is `""` when CSRF is disabled. The same token is injected into the served `index.html` as `<meta name="guicang-csrf">` and `<meta name="guicang-csrf-token">`.

### Storage / records / files (all disk-backed, read live)

- `GET /api/v1/storage` → `StorageView`: `{shareDir, selected, selectedPath, selectedExists, candidates:[{rel,name,absPath,hasDevices,selected}], capacity:{path,totalBytes,freeBytes,usedBytes,usedPercent,error?}, writable, warnings?, generatedAt}`. `selected` is the slash-relative path under the share root, `"."` for the root itself, `""` when none. On first run with exactly one candidate containing `.guicang-devices`, it is auto-selected and persisted; a share root that itself contains `.guicang-devices` is auto-selected as `"."`.
- `POST /api/v1/storage/select` body `{rel:"backups", create:false}` (or `{path:"<abs or rel under share>"}`) → `StorageView`. `create:true` creates missing directories plus an empty `.guicang-devices` and selects it. Paths escaping the share root, crossing a symlink/junction, or pointing at non-directories are rejected. Selection is persisted in `<data-dir>\settings.json` (`{"selectedRel":"backups"}`).
- `GET /api/v1/devices` → `{selected, selectedPath, generatedAt, devices:[Device], summary, warnings?}`
- `GET /api/v1/records?device=<deviceDir|12hexId>&kind=all|app&status=complete|incomplete` → `{selected, selectedPath, generatedAt, devices:[Device], records:[Record], summary, warnings?}`. Devices are always the full list; records/summary are filtered.
- `POST /api/v1/records/delete` body `{ids:[recordId...], mode:"trash"|"permanent", confirm?}` → `{mode, results:[{id,name,action,ok,error?,trashId?}], deleted, succeeded, failed, ok}`. `mode:"trash"` moves the record directory into `<selected>\.guicang-trash\<timestamp>-<name>-<hex>\record` with a `meta.json`; same volume, no following of links. `mode:"permanent"` **requires `confirm:"PERMANENT"`** or returns `400 confirm_required`. Item-level failures are reported per result; request-level failures (no selection, bad JSON) use HTTP error status.
- `GET /api/v1/trash` → `{selected, selectedPath, entries:[{id,originalRelPath,name,deviceDirectory,deviceName,deviceId,kind,deletedAt,sizeBytes,fileCount}], count, totalBytes, warnings?, generatedAt}`
- `POST /api/v1/trash/restore` `{ids:[trashId...]}` → restores `record` to its original path if the parent still exists and the destination is free; `{action:"restore", results, succeeded, failed, ok}`
- `POST /api/v1/trash/purge` `{ids:[trashId...], confirm:"PERMANENT"}` → permanently removes trash entries; `{action:"purge", results, succeeded, failed, ok}`
- `GET /api/v1/files?path=.` → `{path, parent, entries:[{name,path,type:"dir"|"file",size,modifiedAt}], warnings?}`. Path is relative to the selected backup directory; `"."` is its root. Links/reparse points are omitted and reported as warnings; hidden directories are listed normally (needed to reach `.guicang-devices`). `parent` is `""` at the root.
- `GET /api/v1/files/download?path=<rel>` → `200` file stream with `Content-Type: application/octet-stream`, `Content-Disposition: attachment; filename="ascii"; filename*=UTF-8''<pct-encoded>` (Chinese names work), `Cache-Control: private, no-store`; supports `Range` via `http.ServeContent`. Links/reparse points, directories, traversal, absolute/volume paths are refused with `400`.

### Protocol session

- `GET /api/v1/session` → session snapshot (below), includes `protocol` info. Never returns account tokens, passwords or QR in logs; `qr.image`/`qr.dataUrl` are only in the live snapshot while awaiting scan.
- `POST /api/v1/session/start` body optional `{resumeOnly:false}` or `{mode:"resume"}` → `200` snapshot. `409 session_running` if already running; `503 protocol_unavailable` when Python/`ui_bridge.py` are missing; `502 spawn_failed` on spawn errors. Errors include `{error:{code,message}, code, message, session}`.
- `POST /api/v1/session/stop` body optional `{}` → sends `{"action":"shutdown"}` to stdin, waits up to 5 s, then kills the process tree; returns snapshot (`stopped`, `exitCode`, `stopReason:"stop"`).
- `POST /api/v1/session/logout` → if running, sends `{"action":"stop"}` (logout + unbind) and waits; if not running, spawns `ui_bridge.py --logout` one-shot (`{}` handshake, waits for exit). Returns snapshot (`stopped` or `login_required`) or `502` with an error + snapshot.
- `GET /api/v1/events` → Server-Sent Events: `retry: 3000`, then `event: session\ndata: <SessionView JSON>` immediately and on every state change, plus `: keep-alive` every 15 s. The stream ends on client disconnect or server shutdown.
- `GET /api/v1/logs?source=backend|protocol&lines=200` (`lines` 1–500) → `{source, lines:[...], count, truncated, file?}`. Backend reads `<data-dir>\pengpai-win.log` tail (max 512 KB read); protocol reads the in-memory redacted stderr/stdout-noise ring (last 80 lines).

Error shape: `{"error":{"code":"...","message":"..."}, "code":"...", "message":"..."}`. The
top-level `message`/`code` mirror keeps compatibility with the recovered original UI's
`result.message` handling.

### Session snapshot

`SessionState` fields (embedded in the snapshot alongside `protocol`):

```
state, phase, mode("login"|"resume"), running, pid, startedAt, updatedAt, lastEventAt, seq,
qr:{image, dataUrl, expiresAt(unix seconds), receivedAt} | null,
authorized:{expiresAt, idLastFour, at} | null,
published:{name, dfsReady, at} | null,
phone, discovery, network (sanitized event payloads),
error:{code, message, at} | null, publicationRetry:{code, count, at} | null,
exitCode, exitedAt, stopReason("stop"|"logout"),
events:[{seq, at, event, data}]  (most recent 60, non-null array),
stderrTail:[...]                  (most recent 80, non-null array)
```

`protocol` (`ProtocolInfo`): `{available, python, pythonSource("configured"|"bundled"|"PATH"), embeddedPython, protocolDir, script, dataDir, pydeps[], publicRoot(file|"environment"), extraArgs[], missing, warnings[]}`.

State machine (pure reducer in `session.go`):

`idle → starting → connecting → awaiting_scan → authorizing → authorized → publishing → published`
plus `login_required`, `expired`, `error`, `stopping → stopped`, `closed`, `exited`.

Event mapping: `connecting→connecting`; `qr→awaiting_scan` (+data URL; invalid/oversized base64
images are dropped); `authorizing→authorizing` (+phase); `authorized→authorized`; `published→published`;
`publication_retry→publishing` (increment counter); `login_required→login_required` (clears QR/auth/published);
`expired→expired`; `unbound→login_required`; `error→error` (with code; does not override a
stopping/stopped/closed flow); `closed→closed` **unless** the state is `stopping`, `login_required`,
`expired` or `error` (those reasons are preserved); `status`/`discovery_status`/`network`/
`connection_diagnostics`/`account_candidate`/`storage_scope` update payloads only; unknown events are
recorded in `events` without changing state. Events after the process is reaped are ignored.

Exit handling: `stopped` if stop/logout was requested; a clean exit (code 0) preserves
`closed`/`login_required`/`expired`/`error`; otherwise `exited` with `error.code="process_exit"`.
A crash/exit never crashes the backend; exit code and stderr tail are surfaced.

Sanitization: event copies stored in `events` redact keys matching `token|secret|password|cookie|
authorization|credential|private_key|session_key|access_token|refresh_token|account_session`; long
strings are truncated and rune-level bearer/token patterns redacted; the `qr` event's `image` is
replaced by `imageBytes` and never stored in event history (the image lives only in `state.qr`).
Raw QR images are never written to logs. Best-effort redaction also applies to stderr/log lines.

## Protocol child process integration

Spawned as: `<python> -B -u -X utf8 <protocol-dir>\ui_bridge.py --root <protocol-data-dir>
[--resume-only | --logout] [extra --protocol-args]`, cwd = protocol data root (created if
missing), hidden window, new process group (`CREATE_NEW_PROCESS_GROUP | CREATE_NO_WINDOW`).

Environment overrides (inherited env is preserved): `GUICANG_FPK_INSTALLATION=1`,
`PYTHONUTF8=1`, `PYTHONIOENCODING=utf-8`, `PYTHONUNBUFFERED=1`, `PYTHONPATH` = protocol dir +
discovered pydeps + inherited `PYTHONPATH`, and `PENGPAI_PUBLIC_ROOT` = contents of the
resolved `public-root.json`.

`public-root.json` resolution order: inherited `PENGPAI_PUBLIC_ROOT` → explicit
`--public-root` file → `<protocol-dir>/public-root.json` → `<protocol-dir>/../public-root.json`
→ `<exe-dir>/public-root.json` → `<exe-dir>/../public-root.json` → `<data-dir>/public-root.json`.
If none is found, a warning is logged and the child starts without it (protocol has a fallback).

Python discovery: explicit `--python` (path or PATH name) → `<exe-dir>\runtime\python.exe` →
`<exe-dir>\python.exe` → `<exe-dir>\python\python.exe` → `<exe-dir>\..\runtime\python.exe` →
`<exe-dir>\..\python.exe` → `<cwd>\runtime\python.exe` → PATH `python`, `python3`.
Protocol dir: `--protocol-dir` → `<exe-dir>\protocol` → `<exe-dir>\..\protocol` →
`<exe-dir>\resources\protocol` → `<exe-dir>\..\native-win\protocol` → `<exe-dir>\..\..\native-win\protocol`
→ `<cwd>\protocol` → `<cwd>\native-win\protocol`.
Pydeps candidates include `<exe-dir>\pydeps`, `<exe-dir>\..\pydeps`, `<exe-dir>\runtime\pydeps`,
`<exe-dir>\Lib\site-packages`, `<exe-dir>\runtime\Lib\site-packages`, `<cwd>\work\pydeps`, `<data-dir>\pydeps`
(only existing directories are added; explicit `--pydeps-dir` first).

The bundled embeddable CPython's `._pth` already adds `..\protocol` and its site-packages; the
backend therefore launches it directly with `-B -u -X utf8` (no `-I`/`-IS`, no bootstrap) and
does not rely on `PYTHONPATH` being honoured by embedded Python. For system Python the
`PYTHONPATH` injection supplies `requests`/`cryptography` (e.g. from `<exe-dir>\pydeps`).

stdin/stdout contract (original bridge contract): first stdin line is exactly `{}\n`; the pipe
**stays open** for newline-delimited commands `{"action":"stop"}` (logout + unbind),
`{"action":"shutdown"}` (stop without unbind), plus protocol-specific `storage-scope-ready`,
`account-candidate-ready`, `account-candidate-rejected`. On stop the backend writes the action
and waits; on timeout it runs `taskkill /PID <pid> /T /F` and falls back to `Process.Kill()`.
stdout is parsed line-by-line as JSON objects with an `event` field (4 MB line cap); non-JSON
stdout and stderr go to the redacted diagnostics tail. A child that exits without `closed` is
surfaced as `exited` with its exit code and stderr tail; the backend stays up.

**SMB storage-config wiring:** root-owned `smbruntime.go` plus edits to `main.go`/`server.go`/
`api.go` (made after the backend handoff) start the optional helper, append
`--storage-config <file>` to the protocol args held in `SessionConfig.ExtraArgs`, export
`PENGPAI_SMB_PROBE_EXE`, preselect the managed backup directory, and expose `smb` in health/
capabilities. The backend's own `--protocol-args` path remains a zero-code alternative for
passing `--storage-config`. The Windows protocol runtime also publishes a loopback TCP DFS
control endpoint in `<protocol-data-dir>\runtime-ready.json` (`control_host`, `control_port`,
`control:{transport,host,port}`, `role`, `identity`, `processStartedAt`, `dfs_ready`); this
backend does not read or proxy it yet (remaining work for root if the console should show DFS
service status or send `reload-storage`).

## Storage layout and safety model

```
<share-dir>/
  backups/                                  <- selected backup directory ("backups")
    .guicang-devices/
      <label>--<12 lowercase hex>/          <- device directory (label 1–32 chars: A-Za-z0-9_ space - CJK)
        .AllBackup/<YYYYMMDD_HHMMSS>/       <- "all" record
          descript.xml  ...  end            <- regular file "end" => complete
        .AppBackup/<YYYYMMDD_HHMMSS>/       <- "app" record
    .guicang-trash/<timestamp>-<name>-<hex>/{meta.json,record/}
```

- A missing `.guicang-devices` is an empty result (not an error). Hidden entries, invalid
  device names, symlinks/junctions and non-directories are skipped; warnings explain ignored
  links. `end` must be a regular non-reparse file for a record to be `complete`; `descript.xml`
  presence is reported separately. Size/file count is a walk that never descends into reparse
  points; `skippedLinks` counts them. Record timestamp is parsed in local time from the
  directory name, falling back to mtime.
- Record IDs are `base64url(relPath)` with no padding; every operation decodes and re-validates
  the path against the current selection (`.guicang-devices/<device>/<.AllBackup|.AppBackup>/<record>`).
- Every API path is validated by `cleanRelPath`: rejects NUL, backslash, absolute/volume paths,
  `.`/`..` segments, empty segments, control chars, `:*?"<>|`, trailing dot/space, reserved
  Windows device names (CON, NUL, COM1…), overlong segments. Then every existing component is
  `Lstat`-checked for symlink/reparse (`FILE_ATTRIBUTE_REPARSE_POINT`); the root is trusted and
  may itself live behind a junction. A final `EvalSymlinks` containment check is performed.
- Deletion uses `safeRemoveAll`: it unlinks reparse points and never recurses into their
  targets (verified by tests with a junction pointing outside the share). Trash moves stay on
  the same volume via `os.Rename`.
- `--share-dir` is auto-created if missing; selecting/creating directories is restricted to
  below the share root. Network/UNC shares are not explicitly tested; `EvalSymlinks`/`os.Rename`
  semantics may differ on SMB-mounted shares.

## Web UI

Default: embedded clean-room fallback UI (`web/`, embedded with `//go:embed web`) — a
single-page Chinese management console with tabs: 存储与目录 (capacity bar, candidates,
create/select, device chips), 备份记录 (filters, records table, trash with restore/purge,
delete confirmation with explicit permanent checkbox), 文件浏览 (breadcrumb, download),
小米登录 (state badge, steps, QR data URL with expiry countdown, start/resume/stop/logout,
protocol runtime info, status/published payloads, stderr tail, recent events), 运行日志.
State updates via SSE with polling fallback; all content is escaped; no inline JS styles; strict
CSP (`script-src 'self'`, `style-src 'self'`, `img-src 'self' data:`). CSRF token is read from
the injected meta tag; write requests send `X-Guicang-Request: 1` and `X-Guicang-CSRF`.
If the backend was started with `--access-token`, the UI shows a token gate on 401, stores the
token in a `guicang_token` SameSite=Strict cookie and reloads.

`--web-dir DIR`: if `DIR\index.html` exists, it is served instead of the embedded UI (with
`<meta name="guicang-csrf">`/`guicang-csrf-token` injected before `</head>` if absent and
`__CSRF_TOKEN__`/`__VERSION__` placeholders replaced). CSP in this mode is relaxed to allow
inline script/style for the recovered original UI: `default-src 'self'; img-src 'self' data:
blob:; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline'; connect-src 'self';
font-src 'self' data:; media-src 'self' blob:; worker-src 'self' blob:; object-src 'none';
base-uri 'self'; frame-ancestors 'none'`. The web-dir must exist at startup; a missing/invalid
dir logs a warning and falls back to the embedded UI.

**Compatibility note:** the recovered original UI (`work/recon/ui/web`) speaks a much broader,
different original Go API (`session` shape with `account/runtime`, `records/{id}/contents`,
`directories`, `app`, `settings`, `trash`, `cleanup/preview`, `cloud-devices`, `notifications`,
`session/qr`, `session/accounts/*`, `phone-artwork`, …). This backend implements the common
names but not that full contract; `--web-dir` serves the assets and injects the CSRF meta
(`guicang-csrf-token` matches the original header contract) but the original UI is **not**
expected to be functional end-to-end against these endpoints. Use the embedded fallback UI
unless/until an adapter is written; this is documented in `work/backend-notes.md`.

## Security notes

- Loopback bind by default. Non-loopback `--listen` logs warnings (and a stronger warning when no
  access token is set). There is no TLS; use a TLS reverse proxy for anything beyond a trusted LAN.
- `Host` allow-list (DNS-rebinding guard): `localhost`, loopback IP literals, IP literals of
  local interfaces, the listen IP, and `--allowed-hosts` names. Other Host values → `403 invalid_host`.
  Behind a reverse proxy with a different hostname, pass `--allowed-hosts`.
- Writes: same-origin `Origin`/`Sec-Fetch-Site` check (cross-origin rejected even with CSRF off),
  plus `X-Guicang-Request: 1` + `X-Guicang-CSRF` token when CSRF is enabled (default). `--csrf=false`
  is only for compatibility with a trusted local proxy/UI.
- Optional `--access-token`: all API routes except health require `Authorization: Bearer`,
  `X-Guicang-Token`, `?access_token=` (SSE convenience) or the `guicang_token` cookie; static UI
  is still served so the token gate can load. Token is never logged (the startup "config" line
  logs only `accessToken=true/false`). Over plain HTTP the token is only as private as the
  loopback/LAN link.
- No account tokens/session secrets are ever read by this backend from `data/protocol` or
  `data/state`; it only passes `--root` to the protocol runtime. `ui_bridge.py` events are
  sanitized before storage/SSE.
- `--data-dir` and `--share-dir` are trusted operator inputs (not arbitrary HTTP input).

## Tests & evidence (backend handoff)

Latest runs on the delivered exe (Go 1.27.4, windows/amd64):

- `go vet ./...` — clean.
- `go test -count=1 -v ./...` — **26 tests, 26 PASS, 0 FAIL, 0 SKIP** (includes real child
  process lifecycle with system Python and junction-based safety tests; junction tests skip only
  if the environment disallows junction creation). Final build was re-run after root wired
  `smbruntime.go` into `main`/`server`/`api` (exe 11,449,856 bytes); all checks still pass.
  - `fsutil_test.go`: path validation matrix, traversal/containment, junction rejection,
    reparse-safe removal (outside target untouched), arg tokenizer, redaction.
  - `records_test.go`: device-dir parsing, layout scan (complete/incomplete, kinds, sizes,
    file counts, ordering, noise), junction exclusion from scan, selection/candidates/create/
    persistence/filters, trash→restore→purge→permanent delete (incl. junction target safety and
    tampered IDs), file listing/open safety.
  - `session_test.go`: reducer happy path + login_required/expired/unbound/error/closed/exit
    semantics, stop/logout, publication retry, unknown events, clone/null-array behaviour,
    sanitization, args/env/public-root/pydeps, discovery without runtime.
  - `protocol_integration_test.go`: real `ui_bridge.py` fake child — handshake, env injection,
    QR event, stderr capture + redaction, subscriber notification, double-start refusal,
    graceful stop (`shutdown`), resume-only `login_required`, one-shot `--logout`.
  - `server_test.go`: static UI/CSP/CSRF meta, Host validation, SSE initial frame, storage/
    records/files/download/traversal/trash/permanent-confirm/logs flow, protocol-unavailable
    503, access-token mode, cross-origin rejection.
- `python scripts/smoke.py` — **101/101 checks PASS** against `guicang-win.exe` started from a
  temp cwd with Chinese/space directory names, a synthetic backup tree including a real
  junction, and a fake `ui_bridge.py`. Covers health/UI/assets/CSP, Host check (evil vs
  localhost), storage candidates + capacity + select/create + traversal, records/devices/
  filters, files/download incl. Chinese filename and Range-capable headers, junction
  blocking (400 unsafe_path) and exclusion from counts, trash/restore/permanent confirm/
  tampered IDs, session start→QR→SSE→stop→resume-only→logout (running)→one-shot logout,
  env/public-root/PYTHONPATH assertions, redaction in stderr/logs, single-instance exit 2,
  port-conflict exit 2, Ctrl+Break graceful shutdown exit 0 + `shutdown complete`, access
  token mode (401/200), and `--web-dir` against `work/recon/ui/web` (index + injected meta +
  relaxed CSP).
- Root's final packaged e2e (`native-win/build/e2e_smoke.py`) exercised the bundled embedded
  CPython runtime, automatic SMB helper startup and shutdown, the generated storage config plus
  real NTLMv2 `-probe`, a LAN-interface probe, and a live Xiaomi QR through `/api/v1/session`:
  **39/39 checks passed** in the native.4 package. A non-live smoke from the published long
  workspace path passed **36/36**. The backend's own
  Go tests and 101-check smoke use a fake protocol child for deterministic lifecycle coverage.

The smoke script writes its fixture under `native-win/src/.s` (plain mkdir, short names to stay
under MAX_PATH) and removes it; it avoids `tempfile.mkdtemp` because directories created that
way in this DSH sandbox reject child creation and cannot be removed afterwards.

## Known limits / not done

- A real Xiaomi 15 Ultra on the same LAN scanned the native app's QR, authorized, connected over
  UDP/mDNS and wrote real `.bak` files through the SMB helper on 2026-12-24. Recovery remains
  unverified. The protocol runtime's tests and root e2e also cover live QR, UDP/mDNS and native
  SMB helper integration with synthetic data. SMB helper supervision,
  `storage-runtime.json` generation, `--storage-config` / `PENGPAI_SMB_PROBE_EXE` wiring, and the
  source-range allow-list are root-owned (`smbruntime.go` plus the root's edits to `main.go`,
  `server.go`, `api.go`). Root e2e verifies helper readiness, real NTLMv2 login probe, auto
  selection of `Backup`, and stdin-EOF cleanup; the protocol suite separately verifies
  `native_udp_server --storage-config` reaches `dfs_ready:true` with the real helper.
- Original recovered UI is not API-compatible (above). No export ZIP/CSV, cleanup preview,
  notifications, settings/display-name persistence, cloud-devices, cross-device restore, FUSE,
  scheduled cleanup/retention, multi-account switching, or Windows service/installer are
  implemented here. `settings.json` only stores the selected backup directory.
- No TLS; no user accounts beyond the optional shared access token.
- `runtime-ready.json` (DFS control TCP endpoint) is not read/proxied by the backend. SMB
  `storage-runtime.json` generation/passing is done by root-owned `smbruntime.go`; real-helper
  loopback `dfs_ready:true` is covered by the protocol tests, not by the backend's fake-child
  tests. Real-phone DFS connection and SMB writes were verified separately in live联调.
- Trash/restore rename operations assume the selected directory and `.guicang-trash` are on the
  same volume (they always are in this layout) and that no other process is mutating the same
  record concurrently; there is no cross-process lock on record contents (the single-instance
  lock only guards one backend per data dir).
- The log tail and protocol tail are diagnostic only; stderr comes from the child process and
  redaction is best-effort.
- Leftover empty directories `native-win/src/.s/` and `native-win/src/.smoke-tmp/` (from early
  smoke attempts using `tempfile.mkdtemp`) are ACL-locked in this sandbox and could not be
  deleted; they contain no files and are not used by the build. Root can remove them or ignore.
