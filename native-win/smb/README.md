# pengpai-smbd — unprivileged SMB storage helper for the Windows port

`pengpai-smbd.exe` is a per-process, **unprivileged** SMB 2/3 file server for
the Windows port of `pengpai.yueqihe 1.1.36` (澎湃备份). It replaces the
private Samba `smbd` that the original Linux Go core launched on
`127.0.0.1:<high port>`: one directory, one share (`XiaomiStorage`), one
NTLMv2 account, on a high port chosen by the backend. It needs no
Administrator rights, installs no service, writes no registry key and creates
no machine-wide SMB share.

The SMB engine is the pure-Go
[`github.com/softwarity/smbserver`](https://github.com/softwarity/smbserver)
v0.1.2 (Apache-2.0), vendored under `internal/smbserver` with one Windows
addition (real volume capacity). See `internal/smbserver/UPSTREAM.md`. The
wrapper (`main.go`, `config.go`, `probe.go`, `linkcheck_*.go`) is ours.

> **Status:** working prototype, **55/55 tests pass** with the independent
> Python `smbprotocol` 1.18.0 client on Windows 11 (build 26300), including
> real LAN-IP access on this machine (`192.168.1.102`). A real Xiaomi phone was
> not available, and Windows' own redirector could not be exercised in the
> non-admin sandbox. See [What was measured](#what-was-measured) and the
> honest gaps list below. Detailed notes: [`work/smb-notes.md`](../../work/smb-notes.md).

---

## TL;DR for integration

* Binary: `native-win/smb/bin/pengpai-smbd.exe` (4,335,104 bytes,
  SHA-256 `8fadce95b36c8408565743a0c993c53372b2d911c80d52277d5060b79a23311e`,
  Go 1.27.5, offline-reproducible with `build.ps1`).
* Backend launches it with the existing `storage-runtime.json`; no config
  changes are required:

  ```
  pengpai-smbd.exe -config "<abs storage-runtime.json>" ^
      -listen 0.0.0.0 -allow "127.0.0.0/8,<lan-subnet>" ^
      -ready-file "<abs dir>\smb.ready.json" -log "<abs dir>\smb.log" ^
      -exit-on-stdin-eof
  ```
  Keep the child's **stdin pipe open**; closing it stops the server cleanly
  (exit 0, ready file removed). `--flag` and `-flag` are both accepted.
* Wait for one stdout line `PENGPAI_SMB_READY {json}` (or poll `-ready-file`).
  Bind failure exits non-zero before any readiness line.
* Readiness check replacing `smbclient ls`:
  `pengpai-smbd.exe -config "<abs storage-runtime.json>" -probe`
  → exit 0 only after TCP connect + SMB 2.1 negotiate + NTLMv2 login +
  response signature verify + tree connect to `XiaomiStorage` as a disk share.
  Exit 4 = endpoint/auth failure, 2 = config error, 3 = `enabled=false`.
* Default listen is **127.0.0.1 only**. For the phone pass
  `-listen 0.0.0.0` (or `-listen 0.0.0.0:<port>`); restrict sources with
  `-allow`. Loopback must stay reachable for `-probe`.
* The established SMB connection maps to the **root of `localRoot`** and the
  share name is `XiaomiStorage`; the DFS path `/XiaomiStorage/<directory>` and
  `SambaUserInfo(user, password, port, "XiaomiStorage", ("XiaomiStorage",))`
  are the protocol's business and stay as they are. The advertised port must be
  the config `port` and the port the helper listens on — the helper refuses to
  mix them.
* Do **not** run this helper and the built-in Windows share fallback at the
  same time: both would serve the same root/port.

---

## Layout

```
native-win/smb/
├─ bin/pengpai-smbd.exe       built helper (4.3 MB)
├─ main.go                    CLI, lifecycle, ready/stdout/log contract
├─ config.go                  strict storage-runtime reader + validation
├─ probe.go                   independent SMB 2.1/NTLMv2 client for -probe
├─ linkcheck_windows.go       reparse-point (junction/symlink) guard for root
├─ linkcheck_other.go
├─ internal/smbserver/        vendored engine + LICENSE + UPSTREAM.md
├─ vendor/                    only golang.org/x/crypto/md4 (+ LICENSE)
├─ build.ps1                  offline build (Go >= 1.26)
├─ scripts/
│  ├─ install-windows-share.ps1   ADMIN FALLBACK, built-in SMB, UNVERIFIED
│  └─ allow-smbd-firewall.ps1     ADMIN helper: firewall rule for the helper
└─ tests/
   ├─ setup_test_client.py    fetch test client wheels into %TEMP% (not shipped)
   ├─ test_smb.py             55-case end-to-end suite
   └─ results.json            latest measured run (55 passed)
```

---

## Quick start

```powershell
# 1. Build (offline; Go 1.26+). On this machine the toolchain was in %TEMP%.
powershell -File native-win\smb\build.ps1 -GoExe "$env:TEMP\pengpai-tools\go\bin\go.exe"

# 2. Validate a config without binding anything (prints JSON, never the password)
native-win\smb\bin\pengpai-smbd.exe -config C:\data\storage-runtime.json -check

# 3. Serve loopback only (safe local test), or LAN with an allowlist
native-win\smb\bin\pengpai-smbd.exe -config C:\data\storage-runtime.json `
    -listen 0.0.0.0 -allow "127.0.0.0/8,192.168.1.0/24" `
    -ready-file C:\data\smb.ready.json -log C:\data\smb.log -exit-on-stdin-eof

# 4. In another terminal: real SMB login + tree-connect readiness check
native-win\smb\bin\pengpai-smbd.exe -config C:\data\storage-runtime.json -probe

# 5. Tests (client is installed into %TEMP%\pengpai-tools\pydeps, never system-wide)
python native-win\smb\tests\setup_test_client.py
python native-win\smb\tests\test_smb.py
```

Windows Firewall: a listening process on a high port may still be blocked for
inbound LAN connections until a rule exists. `scripts/allow-smbd-firewall.ps1`
(previewed with `-WhatIf`; requires Administrator to apply) creates a rule
scoped to the program, the port, `LocalSubnet` and Private/Domain profiles. A
real phone was not available to confirm whether the rule is needed on a
typical home network; the LAN test from this machine to its own WLAN address
worked without any firewall change.

---

## Command-line reference

Go `flag` style; both `-name` and `--name` work.

| Flag | Meaning |
| --- | --- |
| `-config <path>` | `storage-runtime.json` written by the backend: `accountKey` (accepted, ignored), `directory`, `enabled`, `localRoot`, `password`, `port`, `share`, `user`. Unknown/duplicate-shaped JSON is rejected; unknown fields are an error. |
| `-root <dir>` | Override the root. Must already exist unless `-create-root`. |
| `-share <name>` | Override share; only `XiaomiStorage` is accepted. |
| `-user <name>` | Override the single account; must match `[a-z0-9_.-]+`. |
| `-port <n>` | Override port; `1024..65535`; also the port every `-listen` must use. |
| `-password-env <VAR>` | Read password from an environment variable (overrides config). |
| `-password-stdin` | Read one password line from stdin (overrides config and env). |
| `-listen <host[:port]>` | Repeatable. Default `127.0.0.1:<port>`. `0.0.0.0` → IPv4 wildcard; `[::]` → IPv6 only; empty host (`:port`) → dual-stack. A stated port must equal the configured port. |
| `-allow <cidr,ip,...>` | Repeatable. Source allowlist applied at accept, before any SMB byte. Bare IP becomes `/32`. Empty = any source (use only with loopback bind or a firewall). |
| `-readonly` | Refuse all modifications. Diagnostics only; phone backups need write. |
| `-log <file>` | Append timestamped (UTC) lines in addition to stderr. Never contains the password. |
| `-ready-file <file>` | Atomically write readiness JSON when all listeners are bound; removed on clean exit. |
| `-exit-on-stdin-eof` | Shut down gracefully when stdin reaches EOF. Keep stdin open to keep serving. |
| `-create-root` | Create the root (0700) if missing. Off by default. |
| `-check` | Validate config; print JSON summary (no password); bind nothing; exit. |
| `-probe` | Independent readiness probe against `-probe-host` (default `127.0.0.1`) and the configured port/user/password/share. Exit 0/4. |
| `-probe-host <host>` | Host used by `-probe`. |
| `-v` | Log notable events (already on by default via `Logf`) and per-command lines **only if** `SMBSERVER_TRACE=1` was set before launch. |
| `-version` | Print version/upstream and exit. |

Exit codes: `0` normal stop or successful `-check`/`-probe`; `1` listener/serve
failure (e.g. port in use); `2` usage/config error; `3` storage disabled
(`enabled=false`, exits before binding); `4` `-probe` failed.

Precedence: config values first, then explicit `-root/-share/-user/-port`
overrides; password priority `-password-stdin` > `-password-env` > config.

### Configuration rules (enforced by the helper)

These mirror what `protocol/managed_storage.py` and the phone require, so a
config that passes here is one the protocol can advertise:

* `share == "XiaomiStorage"`.
* `directory` equals the final component of `localRoot` (case-insensitive on
  Windows). `localRoot` is the SMB share root; the phone's `.guicang-devices`,
  `.guicang-restore`, `.AllBackup`, … live directly below it.
* `user` matches `[a-z0-9_.-]+` (≤128 chars); password non-empty, ≤4096, no
  CR/LF/NUL. These are the same character rules as the original provider.
* `port` is an int in `1024..65535`; every listener uses exactly this port.
* `localRoot` is absolute, an existing directory, not a drive root, and neither
  it nor any ancestor is a symlink/junction/reparse point. This matches the
  provider's `localRoot.resolve() == localRoot` rule and prevents the share
  target from being retargeted later. `-create-root` creates it first.
* `enabled` omitted or `true`; `enabled:false` → exit 3 without listening.

### Readiness contract

stdout carries exactly one machine-readable line once every listener is bound:

```
PENGPAI_SMB_READY {"state":"ready","version":"0.1.0","upstream":"github.com/softwarity/smbserver v0.1.2","pid":12345,"port":1445,"addresses":["0.0.0.0:1445"],"share":"XiaomiStorage","user":"pengpai","root":"C:\\...\\backups","readonly":false,"startedAt":"2026-12-24T02:46:38Z"}
```

`-ready-file` receives the same object (pretty-printed, written temp+rename).
Everything else goes to stderr / `-log`. No password, NT hash or derived key
appears in stdout, stderr, the ready file or the log. On clean stop the ready
file is removed and the log ends with `stopped`.

### Integration boundary — what the backend launches and passes

1. Ensure `localRoot` exists (plain directory; no reparse point in its path)
   and `storage-runtime.json` is written with `enabled:true` and the credentials
   the phone will be told in `SambaUserInfo`.
2. When storage is enabled and the unprivileged helper mode is chosen, launch
   the command shown in the TL;DR (Go: `exec.Command(exe, args...)`,
   `StdinPipe()` kept open). Pass only the config path — never `-password`-style
   argv (there is no such flag; the password comes from the JSON, env or stdin).
   `-listen 0.0.0.0` is recommended so the phone can use whichever LAN address
   it reaches; add `-allow 127.0.0.0/8,<lan-subnet>` and keep the firewall in
   mind. Specific addresses (`-listen 192.168.1.102`) are allowed and behave
   like the original per-LAN-IP forwarding, but each listener is a separate
   engine instance sharing the root (no shared byte-range-lock state across
   listeners); prefer one wildcard listener.
3. Wait for `PENGPAI_SMB_READY` / `-ready-file` (bounded timeout). A non-zero
   exit before that means the port is taken or the config/root is invalid; the
   stderr explains which.
4. The protocol's `ManagedStorage` readiness probe should call
   `pengpai-smbd.exe -config <same path> -probe` (or `-probe -probe-host <LAN IP>`
   if loopback is not bound) instead of just TCP-connecting. The probe is an
   independent NTLMv2 client inside the same executable and uses no external
   tools. If the helper is not discoverable by the protocol, a TCP connect is
   still better than nothing, but it does not verify credentials/share.
5. On disable/quit: close the child's stdin, wait up to ~10 s, then kill; the
   ready file is removed by the helper on a graceful stop. A killed process may
   leave a stale ready file — always validate against the live PID.
6. `storage-runtime.json` still contains the plaintext password, exactly as the
   original design. On Windows its privacy depends on the per-user data
   directory's ACL; the helper logs and ready files never echo it.

`protocol/managed_storage.py`'s own POSIX-specific bits (`statvfs`,
`os.supports_dir_fd`, `chmod` semantics, `smbclient`) must remain handled on
the protocol side; the helper only serves SMB and reports volume size on the
wire. `pengpai-smbd.exe` does not create or edit the config and does not write
to the share root except through SMB client requests.

---

## Security model and limitations

* **No privilege:** no Administrator rights, no local account, no service, no
  machine-wide share/registry change. Default binds `127.0.0.1` only.
* **Authentication:** one account, NTLMv2 only, over SPNEGO NTLMSSP; LM/NTLMv1,
  anonymous and guest sessions are refused. Measured: wrong password/user,
  guest/anonymous attempts and wrong share all fail; `WORKGROUP\pengpai`
  domain-qualified name works. (The NTLMv1/LM refusal is by inspection of the
  engine's `ntlm.go`, which only accepts an NTLMv2 blob; not separately sent.)
* **Signing is mandatory:** every post-auth request must be signed with the
  session key (HMAC-SHA256 for 2.x, AES-CMAC for 3.0); unsigned requests get
  `STATUS_ACCESS_DENIED`. Measured. This prevents tampering/replay on the LAN.
* **No encryption:** SMB 3.0.2/3.1.1, negotiate contexts, pre-auth integrity and
  SMB3 encryption are not implemented. File contents and metadata travel in
  clear on the LAN (like the original Samba config, which did not enable
  encryption). Do not expose beyond a trusted LAN; the source allowlist is
  applied at accept and should be combined with firewall rules. If encrypted
  SMB 3.1.1 is a requirement, evaluate the alternative Go helper in
  `native-win/smbgo/` instead.
* **Confinement:** wire names are split into components; `..`, absolute paths,
  embedded slashes, colons and over-long components are rejected; access then
  goes through Go's `os.Root` so even a server-side link cannot escape. Root
  and every ancestor must be free of symlinks/junctions. Measured: `..`-style
  and absolute names rejected; an outside-pointing junction returns
  `ACCESS_DENIED`. Windows `os.Root` also refuses to follow an **inside**-root
  junction (listed in its parent, `ACCESS_DENIED` when opened) — more
  restrictive than upstream's README, not an escape.
* **Resource limits (engine):** 256 connections, 16 sessions/connection, 16
  trees/session, 16 384 opens, 32 commands/compound, 8 192 credits, 128 KiB
  pre-auth frames, 8 MiB I/O, 30 s to authenticate; malformed frames close the
  connection and leave the server running (measured with garbage/truncated
  frames). Not a hardened multi-tenant server: no byte-range-lock sharing
  across listeners, no change notify, no quotas/ACLs, no share enumeration.
* **Read-only mode** is for diagnostics only.
* This is a vendored ~4 kLOC third-party engine plus our wrapper. It has
  upstream unit/fuzz/CI tests and our 55-case suite, but **no independent
  security audit**. Treat it as a prototype to harden before shipping to
  untrusted networks.

---

## What was measured

Environment: Windows 11 (`10.0.26300`), Python 3.12.10, `smbprotocol` 1.18.0 /
`pyspnego` 0.13.0 (pure-Python NTLM provider; the SSPI provider refused
arbitrary non-interactive credentials in this sandbox, so the test client
explicitly selects pyspnego's NTLM implementation). Go 1.27.5. Client wheels
live only in `%TEMP%\pengpai-tools\pydeps`. No real data; synthetic files in
`%TEMP%\pengpai-smb-test\run-*`.

`python native-win/smb/tests/test_smb.py` → **55 passed, 0 failed, 0 skipped**
(20 config, 28 main-server, 7 standalone). Latest `tests/results.json`:
exe SHA-256 `8fadce95…`, run `20261224-105053` (2026-12-24 10:50:53 +08:00).

| Area | Measured |
| --- | --- |
| SMB dialects | 2.1 negotiated by default; forced 2.0.2 and 3.0 both work (3.0 uses AES-CMAC signing); clients offering only 3.0.2 or 3.1.1 are refused at negotiate, then 2.1 works again. SMB1 multi-protocol negotiate is steered to SMB2 (`0x02FF`); SMB1-only is closed. |
| Auth | NTLMv2 with `pengpai`, `WORKGROUP\pengpai`; wrong password, wrong user, anonymous/guest attempts, wrong share rejected; auth failures logged without secrets; signing-required and unsigned-request denial verified. |
| Files | list, read, mkdir/makedirs, Unicode + spaces + Chinese paths, 100 KB write/read hash, 12 MiB write/read hash, append + random-access update, overwrite-shrink, truncate, rename, replace, move across dirs, remove, non-empty rmdir refused; 600-file listing; 4 concurrent 384 KB writer/readers; all verified on disk. |
| Capacity | `stat_volume().total_size == 320,215,248,896 == shutil.disk_usage(root).total`; SMB free space matched local free exactly in the latest run; confirms the `stat_windows.go` patch. (Without it upstream reports a fake 1 TiB.) |
| Performance (this VM, loopback, 2.1) | 12 MiB write 0.49 s, read 0.79 s (~24/15 MB/s including Python client overhead); 600-file listing 0.46 s. Not a throughput benchmark. |
| LAN | Default loopback bind: connection to `192.168.1.102:<port>` refused. `-listen 0.0.0.0 -allow 127.0.0.0/8`: LAN client refused at accept (logged) and loopback still works. `-listen 0.0.0.0 -allow 127.0.0.0/8,192.168.1.0/24`: listdir + read over `\\192.168.1.102\XiaomiStorage` succeed, session logged from `192.168.1.102`; a LAN write also landed on disk. |
| Confinement | 10 traversal/absolute names rejected with `OBJECT_NAME_INVALID`/`ACCESS_DENIED`; outside junction denied; inside-root junction denied; server session usable afterwards. |
| Config/CLI | 20 cases: unknown field, wrong share, bad port, directory mismatch, bad user, empty password, `enabled=false` (exit 3, no bind), missing root, root-is-file, junctioned root, listen/config port mismatch, invalid `-allow`, no password in output, env and stdin password modes, `-create-root`, port conflict, ready/stdout/file/log contract and clean stop. |
| Probe | `-probe` succeeds with config creds; fails rc 4 with wrong password/user or stopped server; no password echoed. |

### Not measured / honest gaps

* **A real Xiaomi phone** (or any Android SMB client): not available. The
  engine is upstream-tested against SMB clients, and our independent client is
  strict, but phone behaviour (dialect preference, whether it insists on
  encryption/3.1.1, signing/lease expectations, backup throughput) is unproven.
* **Windows native redirector** (`net use X: \\127.0.0.1\XiaomiStorage
  /tcpport:<port>`): Windows build 26300 supports `/TCPPORT`, but from this
  non-admin sandbox `net use` returned `System error 5` before opening any TCP
  connection (server log showed zero connections). So redirector compatibility
  is **not verified here**, only claimed by upstream CI on Windows 11 24H2 /
  Server 2025. `smbclient` (Samba) is not installed and was not used.
* **Admin fallback script** install/uninstall paths were not executed (not
  elevated). It parses with 0 errors; `-Check` and `-WhatIf` run non-elevated
  and were inspected. `Get-SmbShare`/firewall state is unreadable here.
* **Windows Firewall** for a real phone's inbound connection was not exercised.
  Own-machine LAN connection worked without touching the firewall.
* **SMB 3.0.2 / 3.1.1 / encryption / multichannel / leases** are not supported
  by this engine. If the phone demands them, use `native-win/smbgo/` (a fuller
  `go-filesystems/smb`-based helper built by a teammate) or the admin fallback.
* **Long-running soak / large backup sets / >12 MiB files / many concurrent
  users**: not measured. Upstream CI covers 1 GiB transfers and cut/reconnect;
  not repeated here.
* IPv6 clients, non-Windows hosts, and multiple simultaneous listeners were not
  tested. `-listen` supports several addresses but each is an independent
  engine instance.
* NTFS ACLs of the storage root are not changed by the helper; the Windows
  account running `pengpai-smbd.exe` needs read/write access to `localRoot`.

---

## Alternatives considered

| Option | Why not chosen |
| --- | --- |
| Samba `smbd` on Windows | No unprivileged/private Samba server on Windows; WSL/Docker were ruled out; shipping a Cygwin/MSYS Samba build is large and still awkward. |
| `impacket.smbserver` / `pysmbserver` in Python | Impacket 0.13.0/0.13.1 was blocked by Windows Defender on download/extraction ("contains a virus or potentially unwanted software"); not bypassed. It also needs a stack of Python crypto deps and is a lab server. `pysmbserver` is impacket-derived — not evaluated after the Defender block; same supply-chain/deps concern. |
| Clean-room Python SMB2 server | Feasible but large (NTLMv2, SPNEGO, signing, SMB3 preauth/crypto); more code and Python crypto deps than vendoring a tested pure-Go engine. |
| `github.com/malivvan/samba` | Larger SMB 3.1.1/encryption surface, less focused; not needed for the one-share prototype. |
| `github.com/go-filesystems/smb` | Chosen by the parallel `smbgo` teammate (`native-win/smbgo/`): SMB 2.1–3.1.1 + encryption, bigger dependency set/binary. Kept as the richer alternative. |
| Built-in Windows SMB (`LanmanServer`) | Needs Administrator, real local account, machine-wide share, fixed port 445; delivered as an explicitly unverified fallback script. |

The chosen engine (`softwarity/smbserver` v0.1.2) is small (single static exe,
only `x/crypto/md4` vendored), its stated threat model matches this use case
(one directory/share/user, no root, NTLMv2 + mandatory signing, `os.Root`
confinement), and its Windows redirector support was exercised in upstream CI.

---

## Admin fallback: Windows built-in SMB (`scripts/install-windows-share.ps1`)

Only use this if the unprivileged helper is rejected. It is **admin-only,
machine-wide, unverified here** (see gaps). Run elevated; preview with
`-WhatIf`; `-Check` is read-only.

```powershell
# preview without changing anything (works non-elevated)
powershell -File scripts\install-windows-share.ps1 `
    -StorageConfig C:\data\storage-runtime.json -ProxyPort 1445 -WhatIf

# elevated install: dedicated local account + NTFS Modify + share + firewall
powershell -File scripts\install-windows-share.ps1 `
    -StorageConfig C:\data\storage-runtime.json -ProxyPort 1445

# elevated removal (files are never deleted; -RemoveUser only removes the
# dedicated account this script created)
powershell -File scripts\install-windows-share.ps1 -Uninstall -RemoveUser
```

What it does when elevated: creates a dedicated local user (or with `-Force`
takes over/resets an existing one) matching the config `user`/`password`;
grants that account NTFS `Modify` on `localRoot` only; creates the
`XiaomiStorage` share limited to that account; opens inbound TCP 445 from
`LocalSubnet` on Private/Domain profiles; optionally adds a machine-wide
`netsh portproxy 0.0.0.0:<ProxyPort> → 127.0.0.1:445` (plus a matching firewall
rule and the IP Helper service) so the phone can keep using a high port.

Limitations to know before choosing it:

* Built-in SMB **always listens on 445** and is shared by all local shares. It
  has no per-process instance, no private config and no per-share port.
* A real local Windows account is required; its password equals the storage
  password, and the account may be usable for interactive logon unless a
  domain/local policy restricts it. The helper's `-probe` is not a replacement
  for Windows logon policy.
* The protocol currently validates `1024 <= port <= 65535`; without
  `-ProxyPort` the phone would have to be advertised port 445 and that check
  would need changing. With `-ProxyPort 1445` keep the protocol's advertised
  port at 1445 and **do not start `pengpai-smbd.exe`** at the same time.
* It changes machine-wide SMB/firewall/portproxy state; review the script and
  its warnings. It does not weaken signing/encryption settings, and it warns
  if the server currently requires them (the phone may not support that).
* This path was not run elevated here; treat it as a documented fallback, not
  a tested deliverable.

`scripts/allow-smbd-firewall.ps1 -Port <port>` is the admin helper for the
unprivileged helper (firewall rule scoped to `pengpai-smbd.exe`, the port,
`LocalSubnet`, Private/Domain). `-WhatIf` and `-Check` were exercised
non-elevated; applying the rule was not.

---

## Tests

```powershell
python tests\setup_test_client.py     # once: smbprotocol 1.18.0 + deps -> %TEMP%\pengpai-tools\pydeps
python tests\test_smb.py              # all 55 cases; exit 0 only if all pass
python tests\test_smb.py --list       # case names
python tests\test_smb.py --filter probe   # subset by substring
```

The suite starts/stops its own `pengpai-smbd.exe` processes on free high
ports, under `%TEMP%\pengpai-smb-test\run-<timestamp>`; it never touches
original app data. `tests/results.json` records the latest run, exe hash,
client versions, timings and per-case status. Logs/ready/outside-sentinel
artifacts remain in that temp run folder for inspection. The test client is
only a test dependency; the shipped helper is a single Go executable with no
Python runtime dependency.

## Licence / provenance

* Wrapper: project code.
* Engine: Apache-2.0, `internal/smbserver/LICENSE`, upstream `v0.1.2`, archive
  SHA-256 and local modifications in `internal/smbserver/UPSTREAM.md`.
* `golang.org/x/crypto/md4`: BSD-3-Clause, vendored with `LICENSE`/`PATENTS`.
* Test client wheels (smbprotocol, pyspnego, sspilib, cryptography, cffi,
  pycparser) are fetched from PyPI into `%TEMP%` only and are not redistributed.
