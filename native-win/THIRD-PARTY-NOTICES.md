# Third-party components in the Windows bundle

This file summarizes third-party components redistributed in the portable
bundle. The full license texts installed by the packages are also present in
the staged files; when in doubt, the original license text controls.

| Component | Version | License | Location in bundle |
|---|---|---|---|
| Go standard library / runtime | Go 1.27.4 | BSD-3-Clause | compiled into `pengpai-win.exe`, `pengpai-desktop.exe`, `pengpai-smbd.exe`; Go license at https://go.dev/LICENSE |
| Python embeddable runtime | 3.12.10 (Windows amd64) | PSF-2.0 | `runtime/LICENSE.txt` |
| certifi | 2026.7.22 | MPL-2.0 | `runtime/Lib/site-packages/certifi-2026.7.22.dist-info` |
| cffi | 2.1.1 | MIT | `runtime/Lib/site-packages/cffi-2.1.1.dist-info` |
| charset-normalizer | 3.5.2 | MIT | `runtime/Lib/site-packages/charset_normalizer-3.5.2.dist-info` |
| cryptography | 51.0.1 | Apache-2.0 OR BSD-3-Clause | `runtime/Lib/site-packages/cryptography-51.0.1.dist-info` |
| idna | 3.20 | BSD-3-Clause | `runtime/Lib/site-packages/idna-3.20.dist-info` |
| pycparser | 3.0 | BSD-3-Clause | `runtime/Lib/site-packages/pycparser-3.0.dist-info` |
| requests | 2.34.2 | Apache-2.0 | `runtime/Lib/site-packages/requests-2.34.2.dist-info` |
| urllib3 | 2.8.0 | MIT | `runtime/Lib/site-packages/urllib3-2.8.0.dist-info` |
| softwarity/smbserver | v0.1.2 (vendored into helper with one Windows storage-capacity patch) | Apache-2.0 | `licenses/smbserver-LICENSE.txt` |
| golang.org/x/crypto (md4 subset) | v0.57.0 | BSD-3-Clause | `licenses/golang-x-crypto-LICENSE.txt`, `...-PATENTS.txt` |
| github.com/jchv/go-webview2 (incl. pkg/edge, webviewloader; one local error-handling patch) | v0.0.0-20260205173254-56598839c808 | MIT | compiled into `pengpai-desktop.exe`; `licenses/go-webview2-LICENSE.txt` |
| github.com/jchv/go-winloader | v0.0.0-20250406163304-c1995be93bd1 | MIT | compiled into `pengpai-desktop.exe`; `licenses/go-winloader-LICENSE.txt` |
| golang.org/x/sys/windows | v0.0.0-20210218145245-beda7e5e158e | BSD-3-Clause | compiled into `pengpai-desktop.exe`; `licenses/golang-x-sys-LICENSE.txt`, `...-PATENTS.txt` |
| Microsoft Edge WebView2 SDK loader | bundled by go-webview2 | Microsoft WebView2 SDK license | `WebView2Loader.dll` embedded in `pengpai-desktop.exe`; runtime itself is a Microsoft-provided prerequisite, not redistributed |
| KCP reference license | supplied in the original `app.tgz` | as supplied | `protocol/kcp-reference/LICENSE` |

The protocol scripts and any recovered original web assets come from the
user-supplied `pengpai.yueqihe` 1.1.36 package. No license or notice for the
closed-source Go console or its embedded artwork was present in that package;
the original frontend assets are kept outside the default runtime bundle.

The helper is an independent pure-Go implementation and does not contain
Impacket/pysmbserver code. The optional `smbgo` research prototype is not
staged in the runtime. Its own `README.md`, `LICENSE`, `NOTICE`, and
`THIRD-PARTY-NOTICES.txt` are kept in `native-win/smbgo/`.

The original Pengpai app icon was drawn procedurally for this native port
(`native-win/assets/generate_icons.py`); no third-party artwork, fonts or
trademarks are embedded. Desktop third-party source versions, local patch notes
and licenses live under `native-win/desktop/`.
