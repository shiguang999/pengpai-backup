"""Opt-in live Xiaomi login-QR probe for the Windows protocol runtime.

Starts ``ui_bridge.py`` against a brand-new temporary state directory with
``GUICANG_FPK_INSTALLATION=1`` and waits for the official ``qr`` event.  It
NEVER scans, approves or submits the QR code; it only proves the Windows
bridge reaches the real Xiaomi login-QR stage and then shuts down cleanly.

Requires outbound HTTPS to account.xiaomi.com (environmental; may be blocked).

    $env:PYTHONPATH = "$env:TEMP\\pengpai-tools\\pydeps"
    python native-win/tests/live_qr_probe.py --timeout 60
"""
from __future__ import annotations

import argparse
import base64
import json
import os
from pathlib import Path
import shutil
import sys
import time

TESTS = Path(__file__).resolve().parent
if str(TESTS) not in sys.path:
    sys.path.insert(0, str(TESTS))
import test_protocol_windows as harness  # noqa: E402  (also puts protocol/deps on sys.path)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--timeout", type=float, default=60)
    parser.add_argument("--keep-root", action="store_true", help="Keep the temporary state root (contains fresh identity, no credentials)")
    arguments = parser.parse_args()
    base = Path(os.environ.get("TEMP", str(Path.home()))) / "pengpai-protocol-smoke"
    root = base / ("live-qr-%d-%d" % (os.getpid(), int(time.time())))
    if root.exists():
        shutil.rmtree(root)
    root.mkdir(parents=True)
    started = time.time()
    try:
        args = ["--hosts", harness.HOST] if harness.HOST else []
        events, stderr, code = harness.run_bridge(
            root, args, {"GUICANG_FPK_INSTALLATION": "1"}, timeout=arguments.timeout)
        names = [event.get("event") for event in events]
        qr = next((event for event in events if event.get("event") == "qr"), None)
        summary = {"events": names, "exit": code, "elapsed_seconds": round(time.time() - started, 1),
                   "stderr_tail": stderr[-5:]}
        if qr is not None:
            image = base64.b64decode(qr.get("image", ""), validate=True)
            summary.update({"qr_png_bytes": len(image), "qr_png_magic_ok": image.startswith(b"\x89PNG\r\n\x1a\n"),
                            "expiresAt": qr.get("expiresAt")})
        print(json.dumps(summary, ensure_ascii=True))
        if qr is None or code != 0 or "closed" not in names:
            return 1
        return 0
    finally:
        if not arguments.keep_root:
            shutil.rmtree(root, ignore_errors=True)


if __name__ == "__main__":
    raise SystemExit(main())
