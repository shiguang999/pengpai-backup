# Building the native Windows port

The end-user bundle is self-contained: `pengpai-win.exe` is a Windows amd64 PE
compiled from the Go sources in `../src`, and the protocol runs on the bundled
official Windows embeddable CPython. Neither WSL, Docker, Go, nor a system
Python is required to run the packaged bundle.

## Pinned inputs

| Input | Version / file | SHA-256 |
|---|---|---|
| Go toolchain | `go1.27.4.windows-amd64.zip` | `178ab98950ac69ab25069307dc6ade79f3816e414cce95b4da166a115cde1e7e` |
| CPython embeddable | `python-3.12.10-embed-amd64.zip` | `4acbed6dd1c744b0376e3b1cf57ce906f9dc9e95e68824584c8099a63025a3c3` |
| Python wheels | exact filenames/hashes in `bootstrap_tools.py`, versions in `requirements.txt` | see script |

The Go backend imports only the standard library. Python runtime dependencies
are Windows amd64 wheels (`cryptography`, `cffi`, `pycparser`, `requests`,
`urllib3`, `certifi`, `charset_normalizer`, `idna`), not the Linux shared
objects from the original FPK's embedded runtime.

## Rebuild

From the repository root on Windows, with an existing Python 3.10+ used only
for the developer helper:

```powershell
python native-win/build/bootstrap_tools.py
powershell -NoProfile -ExecutionPolicy Bypass -File native-win/build/build.ps1
```

`bootstrap_tools.py` writes to `%TEMP%\pengpai-tools` by default. You can
override the cache with `PENGPAI_TOOL_CACHE` and pass `-GoExe`,
`-PythonEmbedDir`, `-PythonPackagesDir` to `build.ps1`. `build.ps1` stages in a
fresh temporary directory, writes the portable folder and zip under
`native-win/dist`, and creates per-file `SHA256SUMS.txt` plus a zip checksum.

To include the recovered original frontend as static files instead of relying
only on the embedded fallback UI:

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File native-win/build/build.ps1 -WebDir work\recon\ui\web
```

The recovered UI speaks the closed-source Linux core's API contract. The
clean-room backend may support only a subset; the fallback UI embedded in the
Go executable is the default management interface in the verified bundle.

## Go-only rebuild

Once the tool cache exists, rebuilding just the PE is:

```powershell
$env:GOCACHE = "$env:TEMP\pengpai-tools\gocache"
Set-Location native-win\src
& "$env:TEMP\pengpai-tools\go\bin\go.exe" build -trimpath -buildvcs=false -ldflags "-s -w" -o pengpai-win.exe .
```

Run `go test ./...` and `go vet ./...` from `native-win/src` for the backend's
unit tests. End-to-end Windows smoke tests live under `native-win/tests` and
`native-win/build`.
