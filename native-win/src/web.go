package main

import "embed"

// embeddedWeb is the clean-room fallback management UI. It is served under
// /app/pengpai-yueqihe/ unless --web-dir points at a recovered/static UI.
//
//go:embed web
var embeddedWeb embed.FS
