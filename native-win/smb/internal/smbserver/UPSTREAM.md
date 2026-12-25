# Upstream provenance and local changes

`native-win/smb/internal/smbserver` is a vendored copy of the protocol engine
used by `pengpai-smbd.exe`.

| | |
| --- | --- |
| Upstream | `github.com/softwarity/smbserver` |
| Version | `v0.1.2` (tag) |
| Source archive | `https://codeload.github.com/softwarity/smbserver/zip/refs/tags/v0.1.2` |
| Archive SHA-256 | `D34D4EEC42B6AE2EFE8C0E48C5486731687DBBF334AC95831F4C38C74DED01AA` |
| License | Apache-2.0 (see `LICENSE`, copied verbatim) |
| Engine dependency | `golang.org/x/crypto v0.57.0` → only `md4` is vendored under `native-win/smb/vendor` (BSD-3-Clause, licence included there) |
| Copied | all non-test `*.go`, `README.md`, `LICENSE` |
| Not copied | `*_test.go`, `cmd/`, `test/`, `.github/`, `CLAUDE.md`, `RELEASE_NOTES.md`, upstream `go.mod`/`go.sum` (our `go.mod` pins the same `x/crypto` version) |

Propagation of the upstream `smbserver.NTHash` and the SMB wire code is
unmodified. The local wrapper (`../../main.go`, `config.go`, `probe.go`,
`linkcheck_*.go`) is our code and is not part of the upstream module.

## Local changes to the copied engine

1. **`stat_other.go`** — build tag changed from `!linux && !darwin` to
   `!linux && !darwin && !windows`, so a Windows implementation can be added
   without duplicate symbols.
2. **`stat_windows.go`** (new file, marked `PENGPAI PATCH`) — implements
   `diskSpace()` for Windows with `GetDiskFreeSpaceExW`, returning block
   counts in 4 KiB units exactly as the Linux `statfs` implementation does.
   Upstream has no Windows `statfs` and silently substituted a fixed 1 TiB
   capacity. Without this patch the phone would be shown a fake 1 TiB share
   while `getPathInfo` advertises the real volume. Measured after the patch:
   `stat_volume().total_size` equals `shutil.disk_usage(root).total` exactly.
   File identity on Windows still falls back to paths in `stat.go`
   (`sysStat` returns false), which is upstream's behaviour for every
   non-Linux/Darwin build; no change there.

No other engine logic, protocol limits, name validation, NTLM code or
signing code was changed.

## Observed Windows behaviour that differs from the upstream README

The upstream README says a symlink that stays inside the root is followed.
On Windows, with Go 1.27.5 `os.Root` refused to traverse a directory junction
even when it pointed inside the share: the link name is listed in its parent
directory, but opening it or anything below it returns `STATUS_ACCESS_DENIED`.
Junctions pointing outside are refused the same way. This is more restrictive
than the README, not an escape; our tests record the measured behaviour.
`pengpai-smbd` additionally refuses a share root that is (or is below) any
reparse point; see `linkcheck_windows.go`.

## Known upstream limitations (unchanged)

- SMB dialects: 2.0.2, 2.1, and 3.0 only. SMB 3.0.2 / 3.1.1 negotiate
  contexts, pre-authentication integrity, leases, multichannel, and SMB3
  encryption are not offered. A client that offers only 3.0.2/3.1.1 receives
  `STATUS_NOT_SUPPORTED`; clients that also offer 2.1/3.0 negotiate down.
- Signing is required on every session (HMAC-SHA256 on 2.x, AES-CMAC on 3.0).
- NTLMv2 only; no Kerberos, no anonymous or guest logon.
- No share enumeration / `srvsvc`; no change notifications; no server-side
  copy, sparse files, extended attributes or quotas. Named streams are held
  in memory.
- Upstream's supported, tested target is Linux; Windows is supported by its CI
  through the kernel redirector, but our own environment could not exercise
  that redirector (non-admin sandbox); see `work/smb-notes.md`.

## Updating

To update the engine, fetch a newer tag, replace the non-test files, re-apply
the two `stat_*` changes, run `go mod tidy`/`go mod vendor`, rebuild and re-run
`tests/test_smb.py`. The engine's upstream README is kept here for reference.
