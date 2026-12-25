# Third-party notices — pengpai-desktop

The desktop shell is CGO-free. Its only third-party code is vendored under
`native-win/desktop/vendor/` (Go module vendoring; no network is needed to build).

| Component | Version / source | License | Vendored at |
| --- | --- | --- | --- |
| `github.com/jchv/go-webview2` (incl. `pkg/edge`, `internal/w32`, `webviewloader`) | `v0.0.0-20260205173254-56598839c808` — https://github.com/jchv/go-webview2 | MIT (see `vendor/github.com/jchv/go-webview2/LICENSE`) | `vendor/github.com/jchv/go-webview2/` — **locally patched**, see `vendor/PATCHES.md` |
| `github.com/jchv/go-winloader` | `v0.0.0-20250406163304-c1995be93bd1` — https://github.com/jchv/go-winloader | MIT (see `vendor/github.com/jchv/go-winloader/LICENSE.md`) | `vendor/github.com/jchv/go-winloader/` |
| `golang.org/x/sys/windows` | `v0.0.0-20210218145245-beda7e5e158e` — https://cs.opensource.google/go/x/sys | BSD-3-Clause (see `vendor/golang.org/x/sys/LICENSE`) | `vendor/golang.org/x/sys/` |
| Microsoft Edge WebView2 SDK — `WebView2Loader.dll` (x86/x64/arm64) | shipped inside `go-webview2/webviewloader/sdk/`; runtime installed separately by Microsoft Edge WebView2 Runtime | Microsoft WebView2 SDK license (see `vendor/github.com/jchv/go-webview2/webviewloader/sdk/LICENSE.txt`) | `vendor/github.com/jchv/go-webview2/webviewloader/sdk/` — embedded into the EXE by `webviewloader` |

Notes:

- `WebView2Loader.dll` is loaded from memory by `webviewloader` (via `go-winloader`);
  no DLL needs to be shipped next to `pengpai-desktop.exe`. The installed WebView2
  Runtime (`C:\Program Files (x86)\Microsoft\EdgeWebView\Application\...`) is a
  prerequisite provided by Microsoft, not redistributed here.
- Sources were fetched from the Go module proxy mirror `https://goproxy.cn` on
  2026-12-24 because `proxy.golang.org` was unreachable from the build session.
  `go.sum` records the module hashes.
- `vendor/github.com/jchv/go-webview2/webviewloader/sdk/LICENSE.txt` is copied from
  the upstream module cache (go mod vendor omits non-embedded license text files).
- No Electron, Node.js, Chromium binaries or other large runtimes are bundled.
