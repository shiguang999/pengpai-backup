#!/usr/bin/env python3
"""End-to-end smoke test for the built portable Pengpai Windows bundle.

Run with the bundle's own runtime or any Python 3.10+ on Windows:

    python build/e2e_smoke.py --app-dir dist/Pengpai-Windows-x64

It uses only a fresh temporary data/share directory, never the real data folder
or an existing Xiaomi session. Test data is synthetic. The default session test
is resume-only (no QR/network side effect); pass --live-login to additionally
probe the real QR issuance path with a throwaway identity.
"""
from __future__ import annotations

import argparse
import ctypes
import json
import os
from pathlib import Path
import shutil
import socket
import subprocess
import sys
import tempfile
import time
import traceback
import urllib.error
import urllib.parse
import urllib.request


def free_port() -> int:
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def windows_pid_alive(pid: int) -> bool:
    """Read a process's exit status without sending any signal."""
    kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
    kernel32.OpenProcess.argtypes = [ctypes.c_uint32, ctypes.c_int, ctypes.c_uint32]
    kernel32.OpenProcess.restype = ctypes.c_void_p
    kernel32.GetExitCodeProcess.argtypes = [ctypes.c_void_p, ctypes.POINTER(ctypes.c_uint32)]
    kernel32.GetExitCodeProcess.restype = ctypes.c_int
    kernel32.CloseHandle.argtypes = [ctypes.c_void_p]
    handle = kernel32.OpenProcess(0x1000, 0, int(pid))
    if not handle:
        return False
    try:
        code = ctypes.c_uint32()
        return bool(kernel32.GetExitCodeProcess(handle, ctypes.byref(code))) and code.value == 259
    finally:
        kernel32.CloseHandle(handle)


class Smoke:
    def __init__(self, base: str):
        self.base = base.rstrip("/")
        self.checks: list[tuple[str, bool, str]] = []
        self.csrf = ""

    def check(self, name: str, ok: bool, detail: object = "") -> bool:
        self.checks.append((name, bool(ok), str(detail)[:300]))
        print(("PASS" if ok else "FAIL") + "  " + name + (f"  [{detail}]" if detail and not ok else ""))
        return bool(ok)

    def request(self, method: str, path: str, body: object = None, *, raw: bool = False):
        headers = {"Accept": "application/json"}
        data = None
        if body is not None:
            data = json.dumps(body, ensure_ascii=False).encode("utf-8")
            headers["Content-Type"] = "application/json"
        if method not in ("GET", "HEAD"):
            headers["X-Guicang-Request"] = "1"
            if self.csrf:
                headers["X-Guicang-CSRF"] = self.csrf
        req = urllib.request.Request(self.base + path, data=data, headers=headers, method=method)
        try:
            with urllib.request.urlopen(req, timeout=15) as resp:
                payload = resp.read()
                if raw:
                    return resp.status, payload, dict(resp.headers)
                text = payload.decode("utf-8", "replace")
                try:
                    return resp.status, json.loads(text), dict(resp.headers)
                except json.JSONDecodeError:
                    return resp.status, text, dict(resp.headers)
        except urllib.error.HTTPError as error:
            payload = error.read()
            try:
                parsed = json.loads(payload.decode("utf-8", "replace"))
            except Exception:
                parsed = payload.decode("utf-8", "replace")
            return error.code, parsed, dict(error.headers)


def create_fake_backup(share: Path) -> None:
    # Unified layout: fresh base is share-dir; Xiaomi canonical is <base>/pengpaiback.
    root = share / "pengpaiback"
    device = root / ".guicang-devices" / "Xiaomi 12S--a1b2c3d4e5f6"
    all_backup = device / ".AllBackup" / "20261224_101010"
    app_backup = device / ".AppBackup" / "20261223_090000"
    all_backup.mkdir(parents=True, exist_ok=True)
    (all_backup / "descript.xml").write_text("<backup><file>photo.txt</file></backup>", encoding="utf-8")
    (all_backup / "photo.txt").write_bytes(b"pengpai-native-smoke-payload\n")
    (all_backup / "end").write_bytes(b"")
    app_backup.mkdir(parents=True, exist_ok=True)
    (app_backup / "app.bin").write_bytes(b"app-data" * 64)
    # No `end` marker: this second record must be reported as incomplete.


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--app-dir", required=True)
    parser.add_argument("--web-dir", default="")
    parser.add_argument("--live-login", action="store_true")
    parser.add_argument("--keep", action="store_true")
    args = parser.parse_args()

    app_dir = Path(args.app_dir).resolve()
    exe = app_dir / "pengpai-win.exe"
    if not exe.is_file():
        print(f"missing exe: {exe}")
        return 2
    base_temp = Path(tempfile.gettempdir()) / f"pengpai-e2e-{os.getpid()}-{int(time.time())}"
    workspace = base_temp / "澎湃 测试 空格"
    data_dir = workspace / "data"
    share_dir = workspace / "share"
    stdout_path = workspace / "stdout.log"
    stderr_path = workspace / "stderr.log"
    workspace.mkdir(parents=True)
    port = free_port()
    cmd = [str(exe), "--listen", f"127.0.0.1:{port}", "--data-dir", str(data_dir), "--share-dir", str(share_dir), "--no-browser", "--csrf=true"]
    if args.web_dir:
        cmd += ["--web-dir", args.web_dir]
    print("starting:", subprocess.list2cmdline(cmd))
    out_handle = stdout_path.open("wb")
    err_handle = stderr_path.open("wb")
    proc = subprocess.Popen(cmd, cwd=str(base_temp), stdout=out_handle, stderr=err_handle, stdin=subprocess.DEVNULL)
    smoke = Smoke(f"http://127.0.0.1:{port}")
    unexpected = None
    helper_pid = 0
    helper_pid_file = data_dir / "smb-helper.pid"
    try:
        health = None
        deadline = time.time() + 15
        while time.time() < deadline:
            if proc.poll() is not None:
                break
            try:
                status, health, _ = smoke.request("GET", "/healthz")
                if status == 200:
                    break
            except Exception:
                pass
            time.sleep(0.2)
        smoke.check("process stays alive", proc.poll() is None, proc.poll())
        smoke.check("health 200", isinstance(health, dict) and health.get("status") == "ok", health)
        if isinstance(health, dict):
            smoke.check("health reports native windows", health.get("name") == "guicang-win" and health.get("os") == "windows" and health.get("arch") == "amd64", health)
        status, api_health, _ = smoke.request("GET", "/api/v1/health")
        smoke.check("namespaced api health 200", status == 200 and api_health.get("status") == "ok", api_health)
        status, payload, _ = smoke.request("GET", "/", raw=False)
        smoke.check("root redirects/serves management HTML", status == 200 and isinstance(payload, str) and "<!doctype html>" in payload.lower(), status)
        smoke.check("UI contains title", isinstance(payload, str) and ("澎湃" in payload or "Pengpai" in payload), "no title marker")
        status, caps, _ = smoke.request("GET", "/api/v1/capabilities")
        smoke.check("capabilities 200 windows", status == 200 and caps.get("platform") == "windows" and caps.get("apiVersion") == "v1", caps)
        smoke.check("protocol available in bundled runtime", isinstance(caps.get("protocol"), dict) and caps["protocol"].get("available") is True, caps.get("protocol"))
        smoke.csrf = (caps.get("auth") or {}).get("csrfToken", "")
        smoke.check("csrf token issued", bool(smoke.csrf))
        smb_info = caps.get("smb") or {}
        smoke.check("native SMB helper running on loopback/LAN", smb_info.get("running") is True and smb_info.get("share") == "XiaomiStorage", smb_info)
        ready_file = data_dir / "smb-ready.json"
        if ready_file.is_file():
            try:
                helper_pid = int(json.loads(ready_file.read_text("utf-8")).get("pid", 0))
            except Exception as error:
                smoke.check("read SMB helper readiness pid", False, repr(error))
        smoke.check("SMB helper readiness has a live pid", helper_pid > 0 and windows_pid_alive(helper_pid), helper_pid)
        if helper_pid:
            helper_pid_file.write_text(str(helper_pid), encoding="ascii")
        storage_config = data_dir / "storage-runtime.json"
        if helper_pid and (app_dir / "pengpai-smbd.exe").is_file():
            probe = subprocess.run([str(app_dir / "pengpai-smbd.exe"), "-config", str(storage_config), "-probe"], capture_output=True, timeout=15)
            try:
                probe_json = json.loads(probe.stdout)
            except Exception:
                probe_json = {}
            smoke.check("SMB helper real protocol login probe works", probe.returncode == 0 and probe_json.get("probe") == "ok" and probe_json.get("auth") == "NTLMv2", {"rc": probe.returncode, "out": probe.stdout[:200], "err": probe.stderr[:200]})
            try:
                lan_ip = socket.gethostbyname(socket.gethostname())
            except OSError:
                lan_ip = ""
            if lan_ip and not lan_ip.startswith("127."):
                lan_probe = subprocess.run([str(app_dir / "pengpai-smbd.exe"), "-config", str(storage_config), "-probe", "-probe-host", lan_ip], capture_output=True, timeout=15)
                try:
                    lan_json = json.loads(lan_probe.stdout)
                except Exception:
                    lan_json = {}
                smoke.check("SMB helper accepts a LAN-interface probe", lan_probe.returncode == 0 and lan_json.get("probe") == "ok", {"lanIp": lan_ip, "rc": lan_probe.returncode, "out": lan_probe.stdout[:160], "err": lan_probe.stderr[:300]})
        else:
            smoke.check("SMB helper real protocol login probe works", False, "helper not running")
        status, storage, _ = smoke.request("GET", "/api/v1/storage")
        smoke.check("fresh storage selects managed pengpaiback dir", status == 200 and str(storage.get("selected", "")).replace("\\", "/") == "pengpaiback", storage.get("selected"))
        status, selected, _ = smoke.request("POST", "/api/v1/storage/select", {"rel": "pengpaiback", "create": True})
        smoke.check("create/select native backup directory", status == 200 and str(selected.get("selected", "")).replace("\\", "/") == "pengpaiback", selected)
        create_fake_backup(share_dir)
        status, devices, _ = smoke.request("GET", "/api/v1/devices")
        smoke.check("device discovered", status == 200 and len(devices.get("devices", [])) == 1 and devices["devices"][0].get("id") == "a1b2c3d4e5f6", devices.get("summary"))
        status, records, _ = smoke.request("GET", "/api/v1/records")
        recs = records.get("records", []) if isinstance(records, dict) else []
        smoke.check("complete and incomplete records discovered", status == 200 and len(recs) == 2 and sum(1 for r in recs if r.get("complete")) == 1, records.get("summary"))
        record = next((r for r in recs if r.get("complete")), None)
        smoke.check("record has stable id and kind", bool(record and record.get("id") and record.get("kind") == "all"), record)
        status, listing, _ = smoke.request("GET", "/api/v1/files?path=.")
        smoke.check("browse selected backup root", status == 200 and any(e.get("name") == ".guicang-devices" for e in listing.get("entries", [])), listing)
        file_path = "."
        found = False
        for name in (".guicang-devices", "Xiaomi 12S--a1b2c3d4e5f6", ".AllBackup", "20261224_101010", "photo.txt"):
            listing = smoke.request("GET", "/api/v1/files?" + urllib.parse.urlencode({"path": file_path}))[1]
            entry = next((e for e in listing.get("entries", []) if e.get("name") == name), None)
            if not entry:
                break
            file_path = entry["path"]
            found = True
        smoke.check("browse nested synthetic backup file", found and file_path.endswith("photo.txt"), file_path)
        status, payload, headers = smoke.request("GET", "/api/v1/files/download?" + urllib.parse.urlencode({"path": file_path}), raw=True)
        smoke.check("download exact file bytes", status == 200 and payload == b"pengpai-native-smoke-payload\n", payload[:80])
        smoke.check("download attachment header", "attachment" in headers.get("Content-Disposition", ""), headers.get("Content-Disposition"))
        for label, bad in (("files", "/api/v1/files?path=" + urllib.parse.quote("../../Windows")), ("download", "/api/v1/files/download?path=" + urllib.parse.quote("../data/pengpai-win.log"))):
            status, body, _ = smoke.request("GET", bad)
            smoke.check(f"path traversal rejected ({label})", status in (400, 403, 404) and payload != b"", {"status": status, "body": body})
        status, writes_without_header, _ = smoke.request("POST", "/api/v1/storage/select", {"rel": "noop"})
        # request() supplies the CSRF header; explicitly test missing-request-header protection separately.
        req = urllib.request.Request(smoke.base + "/api/v1/records/delete", data=b'{"ids":["x"],"mode":"trash"}', headers={"Content-Type": "application/json", "X-Guicang-CSRF": smoke.csrf}, method="POST")
        try:
            urllib.request.urlopen(req, timeout=10)
            missing_header_status = 200
        except urllib.error.HTTPError as error:
            missing_header_status = error.code
        smoke.check("write without X-Guicang-Request rejected", missing_header_status == 403, missing_header_status)
        if record:
            status, deleted, _ = smoke.request("POST", "/api/v1/records/delete", {"ids": [record["id"]], "mode": "trash"})
            smoke.check("record moves to trash", status == 200 and deleted.get("deleted") == 1, deleted)
            status, trash, _ = smoke.request("GET", "/api/v1/trash")
            entries = trash.get("entries", []) if isinstance(trash, dict) else []
            smoke.check("trash lists moved record", status == 200 and len(entries) == 1, trash)
            if entries:
                status, restored, _ = smoke.request("POST", "/api/v1/trash/restore", {"ids": [entries[0].get("id")]})
                smoke.check("restore from trash", status == 200 and restored.get("succeeded") == 1, restored)
            status, records, _ = smoke.request("GET", "/api/v1/records")
            recs2 = records.get("records", []) if isinstance(records, dict) else []
            smoke.check("restored record scanned again", any(r.get("complete") for r in recs2), records.get("summary"))
        status, session, _ = smoke.request("POST", "/api/v1/session/stop", {})
        smoke.check("session stop endpoint works idle", status == 200, status)
        status, started, _ = smoke.request("POST", "/api/v1/session/start", {"resumeOnly": True})
        smoke.check("launch bundled Python protocol (resume-only)", status == 200 and isinstance(started, dict), started if status != 200 else status)
        final_session = {}
        if status == 200:
            deadline = time.time() + 25
            while time.time() < deadline:
                _, final_session, _ = smoke.request("GET", "/api/v1/session")
                events = [e.get("event") for e in (final_session.get("events") or []) if isinstance(e, dict)]
                if "login_required" in events or final_session.get("state") in ("error", "stopped", "exited"):
                    break
                time.sleep(0.25)
            events = [e.get("event") for e in (final_session.get("events") or []) if isinstance(e, dict)]
            smoke.check("protocol emitted login_required without prior identity", "login_required" in events, {"state": final_session.get("state"), "events": events, "stderr": (final_session.get("stderrTail") or [])[-5:]})
            state = final_session.get("state")
            smoke.check("protocol child exits cleanly in resume-only", state in ("closed", "stopped", "exited", "login_required"), {"state": state, "exit": final_session.get("exitCode"), "error": final_session.get("error")})
            if "error" in events and "login_required" not in events:
                smoke.check("protocol error detail", False, final_session.get("error") or (final_session.get("stderrTail") or [])[-8:])
            # A closed event is emitted just before the child is reaped. Give the
            # session manager a moment to mark the process as no longer running.
            for _ in range(50):
                _, final_session, _ = smoke.request("GET", "/api/v1/session")
                if not final_session.get("running"):
                    break
                time.sleep(0.1)
            smoke.check("protocol process reaped after resume-only", not final_session.get("running"), {"running": final_session.get("running"), "state": final_session.get("state")})
        if args.live_login and status == 200:
            status, started, _ = smoke.request("POST", "/api/v1/session/start", {})
            smoke.check("start live QR login session", status == 200, {"status": status, "body": started if status != 200 else ""})
            qr_seen = False
            deadline = time.time() + 45
            live = {}
            while time.time() < deadline and status == 200:
                _, live, _ = smoke.request("GET", "/api/v1/session")
                if live.get("qr") or live.get("state") == "awaiting_scan":
                    qr_seen = True
                    break
                if live.get("state") in ("error", "stopped", "exited"):
                    break
                time.sleep(0.5)
            smoke.check("Xiaomi QR generated by bundled protocol", qr_seen, {"state": live.get("state"), "error": live.get("error"), "events": [e.get("event") for e in (live.get("events") or [])[-10:]], "stderr": (live.get("stderrTail") or [])[-8:]})
            if qr_seen:
                image = (live.get("qr") or {}).get("dataUrl") or (live.get("qr") or {}).get("image") or ""
                smoke.check("QR image payload is PNG data", "iVBOR" in image or image.startswith("data:image/png"), image[:60])
            smoke.request("POST", "/api/v1/session/stop", {})
        status, logs, _ = smoke.request("GET", "/api/v1/logs?source=backend&lines=20")
        smoke.check("backend log endpoint returns sanitized tail", status == 200 and len(logs.get("lines", [])) > 0, status)
    except Exception as error:
        unexpected = error
        smoke.check("unexpected test exception", False, f"{type(error).__name__}: {error}")
        traceback.print_exc()
    finally:
        if proc.poll() is None:
            proc.terminate()
            try:
                proc.wait(timeout=8)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait(timeout=5)
        if helper_pid:
            helper_gone = False
            for _ in range(80):
                if not windows_pid_alive(helper_pid):
                    helper_gone = True
                    break
                time.sleep(0.1)
            smoke.check("SMB helper exits after parent stops (stdin EOF)", helper_gone, {"helperPid": helper_pid})
        out_handle.close()
        err_handle.close()
        failed = [c for c in smoke.checks if not c[1]]
        if failed:
            print("\n--- stderr tail ---")
            print(stderr_path.read_text("utf-8", "replace")[-3000:])
            log_path = data_dir / "pengpai-win.log"
            if log_path.is_file():
                print("--- backend log tail ---")
                print(log_path.read_text("utf-8", "replace")[-4000:])
            session_log = data_dir / "protocol"
            if session_log.exists():
                print("protocol state files:", sorted(p.name for p in session_log.iterdir()))
    failed = [c for c in smoke.checks if not c[1]]
    print(f"\nSUMMARY: {len(smoke.checks) - len(failed)}/{len(smoke.checks)} checks passed; server exit={proc.poll()}")
    if args.keep or failed:
        print("kept temp workspace:", workspace)
    else:
        shutil.rmtree(base_temp, ignore_errors=True)
    return 0 if not failed else 1


if __name__ == "__main__":
    raise SystemExit(main())
