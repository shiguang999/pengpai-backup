# Local patches to vendored code

Only one vendored file is modified: `github.com/jchv/go-webview2/pkg/edge/chromium.go`.

**Do not run `go mod vendor` again** unless you re-apply this patch (it would be
overwritten with upstream). The `vendor/` tree is committed as-is.

## Why

Upstream `edge.Chromium` aborts the whole host process with `log.Fatalf` when
WebView2 environment or controller creation fails, and its `Embed` message loop
blocks forever if a callback fails before setting `inited`. The desktop shell
must survive a WebView2 initialization failure: it shows a native Chinese
message box with the diagnostic and the backend URL and offers to open the UI
in the system browser.

## What changed

1. Added an `initErr error` field to `Chromium` plus `setInitErr`/`getInitErr`.
2. Added `EmbedErr(hwnd uintptr) error`:
   - reports loader call failures and non-zero HRESULTs as errors;
   - pumps messages with `PeekMessageW` (PM_REMOVE) + `TranslateMessage` +
     `DispatchMessageW` + 10 ms sleeps instead of a blocking `GetMessageW` loop;
   - checks `initErr` every iteration, bounds the wait to 20 s, and returns the
     error instead of calling `log.Fatalf`;
   - keeps `Embed(hwnd) bool` as a thin compatibility wrapper.
3. `EnvironmentCompleted`: on failure or nil environment, sets `initErr` and
   returns 0; checks the `CreateCoreWebView2Controller` return HRESULT.
4. `CreateCoreWebView2ControllerCompleted`: on failure or nil controller, sets
   `initErr` and returns 0 instead of calling `log.Fatalf` or dereferencing nil.
5. HRESULT checks use `int32(res) < 0` / `int32(hr) < 0` (32-bit HRESULTs
   returned through `uintptr` may be zero-extended on amd64).
6. `controller creation returned nil` diagnostics include the raw `res` value.

Everything else in `vendor/` is unmodified upstream code (plus licenses and the
Microsoft WebView2 SDK `LICENSE.txt` copied from the module cache).

Our shell only calls `EmbedErr`, `GetSettings`, `Resize`, `Navigate`,
`NavigateToString`, `Focus`, `NotifyParentWindowPositionChanged`,
`GetController().PutIsVisible` and `SetPermission` from this package.
