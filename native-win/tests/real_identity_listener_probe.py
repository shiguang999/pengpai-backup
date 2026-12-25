"""Opt-in local-only listener probe using a temporary copy of the real identity.

This reads the public certificate files and private key from
``data/protocol/identity`` only to copy them into a temporary directory, then
starts ``native_udp_server.py`` there with the bundled pinned public root and
stops it.  It makes NO cloud request and never modifies ``data/**``; the
temporary copy (including the key) is removed afterwards.

    $env:PYTHONPATH = "$env:TEMP\\pengpai-tools\\pydeps"
    python native-win/tests/real_identity_listener_probe.py --allow-real-identity
"""
from __future__ import annotations

import argparse
import json
import os
from pathlib import Path
import shutil
import sys
import threading
import time

TESTS = Path(__file__).resolve().parent
if str(TESTS) not in sys.path:
    sys.path.insert(0, str(TESTS))
import test_protocol_windows as harness  # noqa: E402

IDENTITY_FILES = ("device-hash.bin", "signing-key.pem", "account-uid.json", "uni-did.txt",
                  "discovery-version.json", "mijia-cert2.pem", "mijia-cert3.pem")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--allow-real-identity", action="store_true",
                        help="Explicitly allow copying data/protocol/identity to a temp dir for this local probe")
    parser.add_argument("--source", type=Path, default=None,
                        help="Identity source directory (default: <workspace>/data/protocol/identity)")
    arguments = parser.parse_args()
    if not arguments.allow_real_identity:
        print(json.dumps({"skipped": "pass --allow-real-identity to run a local-only probe with real certs"}))
        return 0
    source = arguments.source or (harness.WORKSPACE / "data" / "protocol" / "identity")
    missing = [name for name in IDENTITY_FILES if not (source / name).is_file()]
    if missing:
        print(json.dumps({"skipped": "identity files missing", "missing": missing}))
        return 2
    if not harness.HOST:
        print(json.dumps({"skipped": "no usable non-loopback IPv4 interface"}))
        return 2
    root = Path(os.environ.get("TEMP", str(Path.home()))) / "pengpai-protocol-smoke" / (
        "realid-%d-%d" % (os.getpid(), int(time.time())))
    if root.exists():
        shutil.rmtree(root)
    (root / "identity").mkdir(parents=True)
    for name in IDENTITY_FILES:
        shutil.copyfile(source / name, root / "identity" / name)
    listener = None
    try:
        port = harness.free_udp_port(harness.HOST)
        with harness.env_vars(PENGPAI_PUBLIC_ROOT=None, PENGPAI_PUBLIC_ROOT_FILE=None,
                              PENGPAI_SMB_PROBE=None, PENGPAI_SMBCLIENT=None,
                              GUICANG_FPK_INSTALLATION=None):
            listener = harness.ui_bridge.start_process(root, "native_udp_server.py", [
                "--host", harness.HOST, "--port", str(port), "--identity", str(root / "identity"),
                "--events", str(root / "events.jsonl"), "--duration", "0", "--listen-hosts", harness.HOST])
            harness.ui_bridge.wait_listener(root, listener, threading.Event())
            ready = harness.listener_ready(root)
            events = [event.get("event") for event in harness.read_events(root)]
            stop_failed = harness.ui_bridge.stop_processes(listener)
            code = listener.wait(timeout=8)
            listener = None
            summary = {"ready": ready is not None, "role": ready.get("role") if ready else None,
                       "control_transport": ready.get("control_transport") if ready else None,
                       "dfs_ready": ready.get("dfs_ready") if ready else None,
                       "events": events, "stop_failed": stop_failed, "exit": code,
                       "ready_removed": not (root / "runtime-ready.json").exists(),
                       "identity_chain_verified_by_listener": True}
            print(json.dumps(summary, ensure_ascii=True))
            return 0 if (ready and not stop_failed and code == 0 and summary["ready_removed"]) else 1
    finally:
        harness.kill_process(listener)
        shutil.rmtree(root, ignore_errors=True)


if __name__ == "__main__":
    raise SystemExit(main())
