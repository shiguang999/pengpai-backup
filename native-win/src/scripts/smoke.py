#!/usr/bin/env python3
"""End-to-end smoke test for native-win/src/guicang-win.exe.

Runs the real binary from a temp cwd with Chinese/space paths, a synthetic
backup tree, and a tiny fake ui_bridge.py. Verifies storage/records/files,
deletion safety, protocol child events + SSE, host/CSRF checks, single-instance
and port-conflict errors, --access-token/--web-dir, and graceful shutdown.

Usage: python scripts/smoke.py [path-to-guicang-win.exe]
"""
import base64
import http.client
import json
import os
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request
from pathlib import Path

try:
    sys.stdout.reconfigure(encoding="utf-8", errors="replace")
    sys.stderr.reconfigure(encoding="utf-8", errors="replace")
except Exception:
    pass

HERE = Path(__file__).resolve().parent
EXE = Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else (HERE.parent / "guicang-win.exe").resolve()
RECON_WEB = HERE.parents[2] / "work" / "recon" / "ui" / "web"
PY = sys.executable
FAILS = []
PASSES = []

PNG_1X1 = base64.b64decode("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==")

FAKE_BRIDGE = r'''
import base64, json, os, sys, time

def emit(event, **kw):
    print(json.dumps({"event": event, **kw}, ensure_ascii=False), flush=True)

script_dir = os.path.dirname(os.path.abspath(__file__))
first = sys.stdin.readline()
if "--logout" in sys.argv:
    sys.stderr.write("fake bridge: one-shot logout token=logoutsecret123\n"); sys.stderr.flush()
    emit("unbound")
    emit("closed")
    sys.exit(0)

emit("connecting", name="Smoke NAS", host="127.0.0.1",
     fpk=os.environ.get("GUICANG_FPK_INSTALLATION", ""),
     publicRootBytes=len(os.environ.get("PENGPAI_PUBLIC_ROOT", "")),
     protocolOnPath=script_dir in os.environ.get("PYTHONPATH", "").split(os.pathsep),
     pythonUtf8=os.environ.get("PYTHONUTF8", ""), firstLine=first.strip())
if "--resume-only" in sys.argv:
    emit("login_required")
    emit("closed")
    sys.exit(0)
png = base64.b64decode("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==")
emit("qr", image=base64.b64encode(png).decode(), expiresAt=int(time.time()) + 120)
sys.stderr.write("fake bridge: stderr token=supersecretvalue ready\n"); sys.stderr.flush()
for line in sys.stdin:
    try:
        action = json.loads(line).get("action")
    except Exception:
        continue
    if action == "stop":
        emit("unbound")
        emit("closed")
        break
    if action == "shutdown":
        emit("closed")
        break
'''


def check(name, cond, detail=""):
    if cond:
        PASSES.append(name)
        print(f"  PASS  {name}")
    else:
        FAILS.append(name)
        print(f"  FAIL  {name}  {detail}")


def free_port():
    s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    s.bind(("127.0.0.1", 0))
    p = s.getsockname()[1]
    s.close()
    return p


def run_cmd(args, cwd, timeout=30, env=None):
    return subprocess.run(args, cwd=str(cwd), capture_output=True, timeout=timeout, env=env)


def decode(b):
    return b.decode("utf-8", errors="replace")


def short_path(p):
    """Return the Windows 8.3 short path for p when available."""
    if os.name != "nt":
        return str(p)
    try:
        import ctypes
        buf = ctypes.create_unicode_buffer(2048)
        n = ctypes.windll.kernel32.GetShortPathNameW(str(p), buf, len(buf))
        if 0 < n < len(buf):
            return buf.value
    except Exception:
        pass
    return str(p)


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


class Client:
    def __init__(self, port, token=None, csrf=None):
        self.base = f"http://127.0.0.1:{port}"
        self.port = port
        self.token = token
        self.csrf = csrf
        self.opener = urllib.request.build_opener(NoRedirect)

    def call(self, method, path, body=None, headers=None, csrf=True, auth=True, raw=False, timeout=25):
        h = {"Accept": "application/json"}
        data = None
        if body is not None:
            data = json.dumps(body).encode("utf-8")
            h["Content-Type"] = "application/json"
        if method != "GET" and csrf and self.csrf:
            h["X-Guicang-Request"] = "1"
            h["X-Guicang-CSRF"] = self.csrf
        if auth and self.token:
            h["Authorization"] = "Bearer " + self.token
        if headers:
            h.update(headers)
        req = urllib.request.Request(self.base + path, data=data, headers=h, method=method)
        try:
            resp = self.opener.open(req, timeout=timeout)
            status, rh, rawbody = resp.status, dict(resp.headers), resp.read()
        except urllib.error.HTTPError as e:
            status, rh, rawbody = e.code, dict(e.headers), e.read()
        if raw:
            return status, rh, rawbody
        try:
            parsed = json.loads(rawbody.decode("utf-8"))
        except Exception:
            parsed = None
        return status, rh, parsed


def wait_health(client, timeout=20):
    deadline = time.time() + timeout
    last = None
    while time.time() < deadline:
        try:
            st, _, j = client.call("GET", "/healthz", timeout=2)
            if st == 200 and j and j.get("status") == "ok":
                return j
        except Exception as e:
            last = e
        time.sleep(0.15)
    raise RuntimeError(f"server did not become healthy: {last}")


def wait_session(client, pred, timeout=12, desc="session condition"):
    deadline = time.time() + timeout
    last = None
    while time.time() < deadline:
        st, _, snap = client.call("GET", "/api/v1/session")
        if st == 200 and snap:
            last = snap
            if pred(snap):
                return snap
        time.sleep(0.12)
    raise RuntimeError(f"timeout waiting for {desc}; last state={last and last.get('state')} error={last and last.get('error')}")


def make_fixture(root):
    share = root / "共享 share"
    backup = share / "backups"
    devroot = backup / ".guicang-devices"
    d1 = devroot / "Mi 12S--a1b2c3d4e5f6"
    r1 = d1 / ".AllBackup" / "20261213_223000"
    (r1 / "相册").mkdir(parents=True)
    (r1 / "descript.xml").write_text("<backup><item>相册</item></backup>", encoding="utf-8")
    (r1 / "notes.txt").write_text("hello smoke 你好", encoding="utf-8")
    (r1 / "相册" / "照片 1.jpg").write_bytes(b"JPEGDATA" * 300)
    (r1 / "end").write_bytes(b"")
    outside = root / "outside secret"
    outside.mkdir(parents=True, exist_ok=True)
    (outside / "secret.txt").write_text("TOP SECRET OUTSIDE", encoding="utf-8")
    junction_ok = False
    try:
        # _winapi.CreateJunction avoids cmd.exe's quoting quirks with spaced paths.
        import _winapi
        _winapi.CreateJunction(str(outside), str(r1 / "J"))
        junction_ok = (r1 / "J").exists()
    except Exception as exc:
        print(f"  note: could not create junction: {exc}")
        junction_ok = False
    r2 = d1 / ".AllBackup" / "20261214_010203"
    r2.mkdir(parents=True)
    (r2 / "descript.xml").write_text("<partial/>", encoding="utf-8")
    (r2 / "partial.bin").write_bytes(b"0123456789")
    r3 = d1 / ".AppBackup" / "20261215_120000"
    r3.mkdir(parents=True)
    (r3 / "descript.xml").write_text("<apps/>", encoding="utf-8")
    (r3 / "app.dat").write_bytes(b"A" * 77)
    (r3 / "end").write_bytes(b"")
    d2 = devroot / "R--deadbeefcafe"
    r4 = d2 / ".AllBackup" / "20261101_090000"
    r4.mkdir(parents=True)
    (r4 / "descript.xml").write_text("<redmi/>", encoding="utf-8")
    (r4 / "redmi.bin").write_bytes(b"R" * 33)
    (r4 / "end").write_bytes(b"")
    # noise that must be ignored
    (devroot / "not-a-device-dir").mkdir()
    (devroot / ".hidden--0123456789ab").mkdir()
    (d2 / ".AllBackup" / ".hidden-record").mkdir()
    return share, backup, junction_ok


def main():
    if not EXE.is_file():
        print(f"exe not found: {EXE}")
        return 2
    # The DSH file sandbox denies non-ASCII directory creation directly under the
    # session TEMP; the workspace is writable, so keep the smoke tree there and
    # remove it afterwards. Names are kept short so even deep fixture paths stay
    # under MAX_PATH for Python's non-long-path filesystem calls, while still
    # exercising spaces + CJK in data/share/cwd/protocol/device/file names.
    smoke_base = HERE.parent / ".s"
    smoke_base.mkdir(parents=True, exist_ok=True)
    # NB: tempfile.mkdtemp() directories reject child creation in this sandbox;
    # a plain mkdir works and keeps the same depth/short names.
    root = smoke_base / ("g" + os.urandom(3).hex())
    root.mkdir()
    print(f"exe: {EXE}")
    print(f"temp root: {root}")
    data_dir = root / "数据 1"
    data_dir2 = root / "数据 2"
    share, backup, junction_ok = make_fixture(root)
    print(f"  junction fixture created: {junction_ok}")
    cwd = root / "cwd 目录"
    cwd.mkdir(parents=True, exist_ok=True)
    proto_dir = root / "协议 p"
    proto_dir.mkdir(parents=True)
    (proto_dir / "ui_bridge.py").write_text(FAKE_BRIDGE, encoding="utf-8")
    pub = root / "pub.json"
    pub.write_text('{"publicKey":"smoke-public-root"}', encoding="utf-8")
    port = free_port()
    env = dict(os.environ)
    env.pop("PENGPAI_PUBLIC_ROOT", None)
    env.pop("PYTHONPATH", None)
    env["PYTHONUTF8"] = "1"
    log_path = data_dir / "pengpai-win.log"
    args = [
        str(EXE), "--data-dir", str(data_dir), "--share-dir", str(share),
        "--listen", f"127.0.0.1:{port}", "--no-browser",
        "--python", PY, "--protocol-dir", str(proto_dir),
        "--protocol-data-dir", str(data_dir / "protocol"),
        "--public-root", str(pub),
    ]
    flags = subprocess.CREATE_NEW_PROCESS_GROUP if os.name == "nt" else 0
    out_file = open(root / "server.out.log", "wb")
    err_file = open(root / "server.err.log", "wb")
    proc = subprocess.Popen(args, cwd=str(cwd), env=env, stdout=out_file, stderr=err_file, creationflags=flags)
    proc_rc = None
    try:
        client = Client(port)
        health = wait_health(client)
        print(f"  server health: version={health.get('version')} listen={health.get('listen')} web={health.get('web')}")
        check("version is 1.1.36-native.x", str(health.get("version", "")).startswith("1.1.36-native"), str(health.get("version")))
        check("health reports embedded fallback UI", (health.get("web") or {}).get("mode") == "embedded")
        check("protocol reported available", (health.get("protocol") or {}).get("available") is True, str(health.get("protocol")))

        # ---- static / security headers / redirects ----
        st, rh, raw = client.call("GET", "/", raw=True)
        check("root redirects to app prefix", st == 302 and rh.get("Location") == "/app/pengpai-yueqihe/", f"{st} {rh.get('Location')}")
        st, rh, raw = client.call("GET", "/app/pengpai-yueqihe/", raw=True)
        html = decode(raw)
        check("fallback index served at app prefix", st == 200 and "澎湃备份" in html and "app.js" in html, f"{st} len={len(raw)}")
        csp = rh.get("Content-Security-Policy", "")
        check("strict CSP on embedded UI", "script-src 'self'" in csp and "unsafe-inline" not in csp, csp)
        check("security headers present", rh.get("X-Content-Type-Options") == "nosniff" and rh.get("X-Frame-Options") == "DENY" and rh.get("Referrer-Policy") == "no-referrer", str({k: rh.get(k) for k in ("X-Content-Type-Options", "X-Frame-Options", "Referrer-Policy")}))
        meta = None
        import re
        m = re.search(r'<meta name="guicang-csrf" content="([^"]+)"', html)
        if m:
            meta = m.group(1)
        caps_st, _, caps = client.call("GET", "/api/v1/capabilities")
        csrf = (caps.get("auth") or {}).get("csrfToken", "")
        check("capabilities reachable", caps_st == 200 and caps.get("apiVersion") == "v1")
        check("CSRF token injected into index and capabilities", bool(meta) and meta == csrf and len(csrf) >= 32, f"meta={bool(meta)} len={len(csrf)}")
        client.csrf = csrf
        for asset, ctype_part in (("app.js", "javascript"), ("app.css", "text/css"), ("favicon.svg", "image/svg+xml")):
            st, rh, raw = client.call("GET", "/app/pengpai-yueqihe/" + asset, raw=True)
            check(f"asset {asset} served ({ctype_part})", st == 200 and ctype_part in rh.get("Content-Type", "") and len(raw) > 200, f"{st} {rh.get('Content-Type')} {len(raw)}")
        st, _, _ = client.call("GET", "/app/pengpai-yueqihe/does-not-exist.js", raw=True)
        check("missing static asset returns 404", st == 404, str(st))

        # ---- host check ----
        conn = http.client.HTTPConnection("127.0.0.1", port, timeout=6)
        conn.putrequest("GET", "/healthz", skip_host=True, skip_accept_encoding=True)
        conn.putheader("Host", "evil.example")
        conn.endheaders()
        resp = conn.getresponse()
        body = resp.read()
        conn.close()
        check("Host: evil.example rejected with 403", resp.status == 403 and b"invalid_host" in body, f"{resp.status} {body[:80]}")
        conn = http.client.HTTPConnection("127.0.0.1", port, timeout=6)
        conn.putrequest("GET", "/healthz", skip_host=True, skip_accept_encoding=True)
        conn.putheader("Host", f"localhost:{port}")
        conn.endheaders()
        resp = conn.getresponse()
        resp.read()
        conn.close()
        check("Host: localhost:<port> accepted", resp.status == 200, str(resp.status))

        # ---- storage ----
        st, _, storage = client.call("GET", "/api/v1/storage")
        check("storage overview 200", st == 200 and storage and storage.get("shareDir"), str(st))
        cands = {c["rel"]: c for c in (storage or {}).get("candidates", [])}
        check("candidate 'backups' discovered with layout", "backups" in cands and cands["backups"].get("hasDevices") is True, str(list(cands)))
        cap = (storage or {}).get("capacity") or {}
        check("capacity reported (total>0, free<=total)", cap.get("totalBytes", 0) > 0 and 0 <= cap.get("freeBytes", -1) <= cap.get("totalBytes", 0), str({k: cap.get(k) for k in ("totalBytes", "freeBytes", "usedBytes", "usedPercent", "error")}))
        check("share root writable", (storage or {}).get("writable") is True)

        # CSRF enforcement
        st, _, j = client.call("POST", "/api/v1/storage/select", body={"rel": "backups"}, csrf=False)
        check("write without CSRF rejected (403)", st == 403 and (j or {}).get("code") in ("csrf_required", "csrf_failed"), f"{st} {j}")
        st, _, j = client.call("POST", "/api/v1/storage/select", body={"rel": "backups"}, csrf=False, headers={"X-Guicang-Request": "1"})
        check("write without token rejected (403)", st == 403 and (j or {}).get("code") == "csrf_failed", f"{st} {j}")
        st, _, storage = client.call("POST", "/api/v1/storage/select", body={"rel": "backups"})
        check("select backup dir with CSRF succeeds", st == 200 and storage.get("selected") == "backups" and storage.get("selectedExists") is True, f"{st} {storage and storage.get('selected')}")
        check("selection persisted to settings.json", (data_dir / "settings.json").is_file() and "backups" in (data_dir / "settings.json").read_text(encoding="utf-8"))
        st, _, j = client.call("POST", "/api/v1/storage/select", body={"rel": "../outside secret"})
        check("select traversal rejected (400)", st == 400, f"{st} {j}")
        st, _, j = client.call("POST", "/api/v1/storage/select", body={"rel": "新建 备份", "create": True})
        check("create+select new backup dir works", st == 200 and (share / "新建 备份" / ".guicang-devices").is_dir() and j.get("selected") == "新建 备份", f"{st} {j and j.get('error')}")
        st, _, storage = client.call("POST", "/api/v1/storage/select", body={"rel": "backups"})
        check("re-select backups after create", st == 200 and storage.get("selected") == "backups")

        # ---- devices & records ----
        st, _, devs = client.call("GET", "/api/v1/devices")
        dev_ids = sorted(d["id"] for d in (devs or {}).get("devices", []))
        check("devices scanned from .guicang-devices", st == 200 and dev_ids == ["a1b2c3d4e5f6", "deadbeefcafe"], str(dev_ids))
        st, _, recs = client.call("GET", "/api/v1/records")
        records = (recs or {}).get("records", [])
        summary = (recs or {}).get("summary", {})
        check("four valid records found (noise ignored)", st == 200 and len(records) == 4, f"n={len(records)} names={[r['name'] for r in records]}")
        check("summary: 3 complete, 1 incomplete", summary.get("complete") == 3 and summary.get("incomplete") == 1, str(summary))
        r1rec = next((r for r in records if r["name"] == "20261213_223000"), None)
        r2rec = next((r for r in records if r["name"] == "20261214_010203"), None)
        r3rec = next((r for r in records if r["name"] == "20261215_120000"), None)
        check("record metadata: kind/label/descriptor/end", bool(r1rec) and r1rec["kind"] == "all" and r1rec["kindLabel"] == "全部备份" and r1rec["hasDescriptor"] is True and r1rec["complete"] is True and r1rec["deviceId"] == "a1b2c3d4e5f6" and r1rec["deviceName"] == "Mi 12S", str(r1rec))
        check("incomplete record detected (no end)", bool(r2rec) and r2rec["complete"] is False and r2rec["status"] == "incomplete")
        check("app backup record classified", bool(r3rec) and r3rec["kind"] == "app" and r3rec["kindLabel"] == "应用备份")
        expected_r1_size = len("<backup><item>相册</item></backup>".encode()) + len("hello smoke 你好".encode()) + 8 * 300 + 0
        check("record size/fileCount excludes junction target", bool(r1rec) and r1rec["sizeBytes"] == expected_r1_size and r1rec["fileCount"] == 4 and r1rec.get("skippedLinks", 0) == (1 if junction_ok else 0), f"size={r1rec and r1rec['sizeBytes']} expected={expected_r1_size} files={r1rec and r1rec['fileCount']} skipped={r1rec and r1rec.get('skippedLinks')} junction_ok={junction_ok}")
        st, _, recs2 = client.call("GET", "/api/v1/records?kind=app&status=complete")
        check("filters: kind=app&status=complete -> 1", st == 200 and len(recs2.get("records", [])) == 1 and recs2["records"][0]["name"] == "20261215_120000", f"{st} n={len((recs2 or {}).get('records', []))}")
        st, _, recs3 = client.call("GET", "/api/v1/records?device=deadbeefcafe")
        check("filter device by 12-hex id", st == 200 and len(recs3.get("records", [])) == 1 and recs3["records"][0]["name"] == "20261101_090000")
        st, _, _ = client.call("GET", "/api/v1/records?kind=bogus")
        check("invalid records filter -> 400", st == 400, str(st))

        # ---- files ----
        st, _, listing = client.call("GET", "/api/v1/files?path=.")
        names = [e["name"] for e in (listing or {}).get("entries", [])]
        check("root listing contains .guicang-devices", st == 200 and ".guicang-devices" in names, str(names))
        rec_path = r1rec["relPath"]
        st, _, listing = client.call("GET", "/api/v1/files?path=" + urllib.parse.quote(rec_path))
        lnames = [e["name"] for e in (listing or {}).get("entries", [])]
        check("record dir listing shows files, skips junction", st == 200 and "notes.txt" in lnames and "相册" in lnames and "J" not in lnames, str(lnames))
        check("junction ignored with warning", junction_ok and any("已忽略链接/重解析点" in w and "J" in w for w in (listing or {}).get("warnings", [])), f"junction_ok={junction_ok} warnings={(listing or {}).get('warnings')}")
        st, _, raw = client.call("GET", "/api/v1/files/download?path=" + urllib.parse.quote(rec_path + "/notes.txt"), raw=True)
        check("download text file content ok", st == 200 and raw == "hello smoke 你好".encode("utf-8"), f"{st} len={len(raw)}")
        st, rh, raw = client.call("GET", "/api/v1/files/download?path=" + urllib.parse.quote(rec_path + "/相册/照片 1.jpg"), raw=True)
        cd = rh.get("Content-Disposition", "")
        check("download Chinese filename + attachment header", st == 200 and raw == b"JPEGDATA" * 300 and "attachment" in cd and "filename*=UTF-8''" in cd and rh.get("Content-Type") == "application/octet-stream", f"{st} cd={cd}")
        for bad in ("../outside secret/secret.txt", "..%2F..%2FWindows%2Fwin.ini", "/etc/passwd", "C:/Windows/win.ini", ".guicang-devices\\..\\x", "a//b", rec_path + "/J/secret.txt"):
            st, _, j = client.call("GET", "/api/v1/files/download?path=" + urllib.parse.quote(bad, safe="%"))
            check(f"download traversal/link blocked: {bad[:38]}", st in (400, 404), f"{st} {j and j.get('error')}")
        st, _, j = client.call("GET", "/api/v1/files?path=" + urllib.parse.quote(rec_path + "/J"))
        check("listing through junction rejected (400 unsafe_path)", st == 400 and j.get("code") == "unsafe_path", f"{st} {j}")
        st, _, j = client.call("GET", "/api/v1/files?path=" + urllib.parse.quote("a/../b"))
        check("dot-dot path rejected", st == 400, f"{st} {j}")

        # ---- trash / restore / permanent delete ----
        st, _, j = client.call("POST", "/api/v1/records/delete", body={"ids": [r2rec["id"]], "mode": "trash"})
        ok = st == 200 and (j or {}).get("ok") is True and j["deleted"] == 1
        check("trash record succeeds", ok, f"{st} {j}")
        trash_root = backup / ".guicang-trash"
        trash_dirs = [p for p in trash_root.iterdir() if p.is_dir()] if trash_root.is_dir() else []
        check("record moved under .guicang-trash with meta+payload", len(trash_dirs) == 1 and (trash_dirs[0] / "meta.json").is_file() and (trash_dirs[0] / "record").is_dir() and not (backup / ".guicang-devices" / r2rec["deviceDirectory"] / ".AllBackup" / r2rec["name"]).exists(), str(trash_dirs))
        meta = json.loads((trash_dirs[0] / "meta.json").read_text(encoding="utf-8"))
        check("trash meta records original path/name", meta.get("originalRelPath") == r2rec["relPath"] and meta.get("name") == r2rec["name"], str(meta))
        st, _, recs = client.call("GET", "/api/v1/records")
        check("trashed record no longer listed", st == 200 and len(recs["records"]) == 3 and all(r["name"] != r2rec["name"] for r in recs["records"]))
        st, _, trash = client.call("GET", "/api/v1/trash")
        check("trash listing shows 1 entry", st == 200 and trash.get("count") == 1 and trash["entries"][0]["originalRelPath"] == r2rec["relPath"], f"{st} {trash}")
        trash_id = trash["entries"][0]["id"]
        st, _, j = client.call("POST", "/api/v1/trash/restore", body={"ids": [trash_id]})
        check("restore from trash succeeds", st == 200 and j.get("ok") is True and (backup / ".guicang-devices" / r2rec["deviceDirectory"] / ".AllBackup" / r2rec["name"] / "partial.bin").is_file() and not trash_dirs[0].exists(), f"{st} {j}")
        st, _, recs = client.call("GET", "/api/v1/records")
        check("restored record listed again", len(recs["records"]) == 4)

        # permanent delete confirmation
        st, _, j = client.call("POST", "/api/v1/records/delete", body={"ids": [r3rec["id"]], "mode": "permanent"})
        check("permanent delete without confirm -> 400", st == 400 and j.get("code") == "confirm_required", f"{st} {j}")
        check("record still exists after refused permanent delete", (backup / ".guicang-devices" / r3rec["deviceDirectory"] / ".AppBackup" / r3rec["name"]).is_dir())
        st, _, j = client.call("POST", "/api/v1/records/delete", body={"ids": [r3rec["id"]], "mode": "permanent", "confirm": "PERMANENT"})
        check("permanent delete with explicit confirm succeeds", st == 200 and j.get("ok") is True and not (backup / ".guicang-devices" / r3rec["deviceDirectory"] / ".AppBackup" / r3rec["name"]).exists(), f"{st} {j}")
        bad_id = base64.urlsafe_b64encode(b".guicang-devices/../../outside secret").decode().rstrip("=")
        st, _, j = client.call("POST", "/api/v1/records/delete", body={"ids": [bad_id], "mode": "permanent", "confirm": "PERMANENT"})
        check("tampered record id rejected without touching target", st == 200 and j.get("ok") is False and (root / "outside secret" / "secret.txt").exists(), f"{st} {j}")
        st, _, j = client.call("POST", "/api/v1/records/delete", body={"ids": [r3rec["id"]], "mode": "explode"})
        check("invalid delete mode -> 400", st == 400 and j.get("code") == "invalid_mode", f"{st} {j}")

        # ---- protocol session ----
        st, _, snap = client.call("GET", "/api/v1/session")
        check("session starts idle & not running", st == 200 and snap.get("state") == "idle" and snap.get("running") is False, f"{st} {snap and snap.get('state')}")
        st, _, j = client.call("POST", "/api/v1/session/start", body={"resumeOnly": False}, csrf=False)
        check("session start without CSRF rejected", st == 403, str(st))
        st, _, j = client.call("POST", "/api/v1/session/start", body={"resumeOnly": False})
        check("session start accepted", st == 200 and j.get("running") is True, f"{st} {j and j.get('error')}")
        snap = wait_session(client, lambda s: s.get("state") == "awaiting_scan" and bool((s.get("qr") or {}).get("dataUrl")), 12, "awaiting_scan + qr")
        qr = snap.get("qr") or {}
        check("qr event reduced with data URL PNG", qr.get("dataUrl", "").startswith("data:image/png;base64,") and base64.b64decode(qr["dataUrl"].split(",", 1)[1]) == PNG_1X1, qr.get("dataUrl", "")[:40])
        events = snap.get("events", [])
        evnames = [e["event"] for e in events]
        check("connecting + qr events recorded in order", evnames[-2:] == ["connecting", "qr"], str(evnames))
        conndata = next((e.get("data") or {} for e in events if e["event"] == "connecting"), {})
        check("env: GUICANG_FPK_INSTALLATION=1 injected", conndata.get("fpk") == "1", str(conndata))
        check("env: PENGPAI_PUBLIC_ROOT injected from --public-root", conndata.get("publicRootBytes", 0) == len('{"publicKey":"smoke-public-root"}'), str(conndata.get("publicRootBytes")))
        check("env: PYTHONPATH includes protocol dir", conndata.get("protocolOnPath") is True and conndata.get("pythonUtf8") == "1", str(conndata))
        check("env: stdin handshake is exactly {}", conndata.get("firstLine") == "{}", str(conndata.get("firstLine")))
        qrev = next((e for e in events if e["event"] == "qr"), {})
        check("qr image stripped from events history", "image" not in (qrev.get("data") or {}) and (qrev.get("data") or {}).get("imageBytes", 0) > 0, str(qrev.get("data")))
        stderr_tail = "\n".join(snap.get("stderrTail", []))
        check("stderr tail captured and secret redacted", "fake bridge" in stderr_tail and "supersecretvalue" not in stderr_tail and "[redacted]" in stderr_tail, stderr_tail[:200])
        check("protocol process pid exposed", isinstance(snap.get("pid"), int) and snap["pid"] > 0)
        check("protocol info lists python/protocol/data dirs", (snap.get("protocol") or {}).get("available") is True and (snap["protocol"].get("pythonSource") == "configured"), str({k: snap["protocol"].get(k) for k in ("available", "pythonSource", "protocolDir", "publicRoot")}))

        # SSE
        conn = http.client.HTTPConnection("127.0.0.1", port, timeout=8)
        conn.request("GET", "/api/v1/events", headers={"Accept": "text/event-stream"})
        sse = conn.getresponse()
        sse_ct = sse.getheader("Content-Type", "")
        frame_event, frame_data, lines_seen = None, None, 0
        while lines_seen < 40:
            rawline = sse.fp.readline()
            if not rawline:
                break
            lines_seen += 1
            line = rawline.decode("utf-8", errors="replace").rstrip("\r\n")
            if line.startswith("event:"):
                frame_event = line.split(":", 1)[1].strip()
            elif line.startswith("data:"):
                try:
                    frame_data = json.loads(line.split(":", 1)[1].strip())
                except Exception:
                    frame_data = None
            elif line == "" and frame_data is not None:
                break
        conn.close()
        check("SSE endpoint streams initial session snapshot", sse.status == 200 and "text/event-stream" in sse_ct and frame_event == "session" and isinstance(frame_data, dict) and frame_data.get("state") == "awaiting_scan" and bool((frame_data.get("qr") or {}).get("dataUrl")), f"{sse.status} {sse_ct} event={frame_event} state={frame_data and frame_data.get('state')}")

        # stop (shutdown action, keeps auth)
        st, _, snap = client.call("POST", "/api/v1/session/stop", body={})
        check("session stop -> stopped with exit code", st == 200 and snap.get("state") == "stopped" and snap.get("running") is False and snap.get("exitCode") == 0 and snap.get("stopReason") == "stop", f"{st} state={snap and snap.get('state')} exit={snap and snap.get('exitCode')} reason={snap and snap.get('stopReason')}")
        check("stop clears qr from state", snap.get("qr") is None)

        # resume-only path -> login_required
        st, _, j = client.call("POST", "/api/v1/session/start", body={"resumeOnly": True})
        check("resume-only start accepted", st == 200 and j.get("running") is True and j.get("mode") == "resume", f"{st} {j and j.get('error')}")
        snap = wait_session(client, lambda s: s.get("state") == "login_required", 10, "resume-only login_required")
        check("resume-only emits login_required", snap.get("state") == "login_required" and snap.get("running") is False, str(snap.get("state")))
        st, _, _ = client.call("POST", "/api/v1/session/start", body={})
        check("start after exited/closed allowed", st == 200, str(st))
        wait_session(client, lambda s: s.get("state") == "awaiting_scan", 10, "second login awaiting_scan")
        # logout while running (sends "stop" action -> unbound/closed)
        st, _, snap = client.call("POST", "/api/v1/session/logout", body={})
        check("logout while running -> stopped", st == 200 and snap.get("state") == "stopped" and snap.get("stopReason") == "logout" and snap.get("exitCode") == 0, f"{st} state={snap and snap.get('state')} reason={snap and snap.get('stopReason')} exit={snap and snap.get('exitCode')}")
        # one-shot logout when not running (--logout)
        st, _, snap = client.call("POST", "/api/v1/session/logout", body={})
        check("one-shot logout (--logout) -> login_required", st == 200 and snap.get("state") == "login_required" and snap.get("running") is False, f"{st} state={snap and snap.get('state')} err={snap and snap.get('error')}")

        # ---- logs ----
        st, _, j = client.call("GET", "/api/v1/logs?source=backend&lines=300")
        logtext = "\n".join(j.get("lines", [])) if j else ""
        check("backend log tail includes startup + shutdown-independent lines", st == 200 and "listening url=" in logtext and "self-check" in logtext, f"{st} lines={len(j.get('lines', [])) if j else 0}")
        check("backend log has no access token / qr payload / bridge secret", "supersecretvalue" not in logtext and "logoutsecret123" not in logtext)
        st, _, j = client.call("GET", "/api/v1/logs?source=protocol&lines=100")
        ptext = "\n".join(j.get("lines", [])) if j else ""
        check("protocol log tail returns redacted stderr", st == 200 and "fake bridge" in ptext and "supersecretvalue" not in ptext, f"{st} {ptext[:120]}")
        st, _, _ = client.call("GET", "/api/v1/logs?source=bogus")
        check("invalid logs source -> 400", st == 400)

        # ---- single instance & port conflict ----
        r = run_cmd([str(EXE), "--data-dir", str(data_dir), "--share-dir", str(share), "--listen", f"127.0.0.1:{free_port()}", "--no-browser"], cwd, timeout=20, env=env)
        err = decode(r.stderr)
        check("second instance on same data-dir exits 2 with clear error", r.returncode == 2 and ("实例" in err or "instance" in err.lower()), f"rc={r.returncode} stderr={err[:160]}")
        r = run_cmd([str(EXE), "--data-dir", str(data_dir2), "--share-dir", str(share), "--listen", f"127.0.0.1:{port}", "--no-browser"], cwd, timeout=20, env=env)
        err = decode(r.stderr)
        check("port conflict exits 2 with clear error", r.returncode == 2 and ("占用" in err or "in use" in err.lower()), f"rc={r.returncode} stderr={err[:160]}")

        # ---- graceful shutdown via Ctrl+Break (or documented fallback) ----
        try:
            proc.send_signal(signal.CTRL_BREAK_EVENT)
        except Exception as e:
            print(f"  note: CTRL_BREAK_EVENT not deliverable: {e}")
        try:
            proc_rc = proc.wait(timeout=12)
        except subprocess.TimeoutExpired:
            proc_rc = None
        if proc_rc is None:
            print("  note: Ctrl+Break did not terminate process in this environment; will report")
        logtext = log_path.read_text(encoding="utf-8", errors="replace") if log_path.is_file() else ""
        check("graceful shutdown exits 0 on Ctrl+Break", proc_rc == 0, f"rc={proc_rc}")
        check("log records graceful shutdown", "shutdown complete exitCode=0" in logtext, "missing 'shutdown complete'")
        check("log contains no secrets", "supersecretvalue" not in logtext and "logoutsecret123" not in logtext)

        # ---- optional token mode + recovered UI (second server) ----
        if RECON_WEB.is_dir():
            port2 = free_port()
            data3 = root / "数据 3"
            token = "Smoke-Token-123456"
            args2 = [str(EXE), "--data-dir", str(data3), "--share-dir", str(share), "--listen", f"127.0.0.1:{port2}", "--no-browser",
                     "--access-token", token, "--web-dir", str(RECON_WEB)]
            p2 = subprocess.Popen(args2, cwd=str(cwd), env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, creationflags=flags)
            try:
                c2 = Client(port2)
                h2 = wait_health(c2)
                check("token mode: health is exempt from token", h2.get("status") == "ok")
                check("--web-dir uses recovered UI (mode=dir)", (h2.get("web") or {}).get("mode") == "dir", str(h2.get("web")))
                st, rh, raw = c2.call("GET", "/app/pengpai-yueqihe/", raw=True, auth=False)
                h2html = decode(raw)
                check("recovered UI index served with injected CSRF meta", st == 200 and 'name="guicang-csrf-token"' in h2html and len(raw) > 1000, f"{st} len={len(raw)}")
                csp2 = rh.get("Content-Security-Policy", "")
                check("web-dir CSP permits inline original UI assets but stays same-origin", "unsafe-inline" in csp2 and "default-src 'self'" in csp2 and "frame-ancestors 'none'" in csp2, csp2[:120])
                st, _, j = c2.call("GET", "/api/v1/session", auth=False)
                check("token mode: API without token -> 401", st == 401 and (j or {}).get("code") == "unauthorized", f"{st} {j}")
                st, _, _ = c2.call("GET", "/api/v1/session", headers={"X-Guicang-Token": token}, auth=False)
                check("token mode: X-Guicang-Token accepted", st == 200, str(st))
                c2.token = token
                st, _, j = c2.call("GET", "/api/v1/capabilities")
                csrf2 = (j.get("auth") or {}).get("csrfToken", "")
                check("token mode: capabilities returns CSRF token with bearer", st == 200 and len(csrf2) >= 32, f"{st} {j and j.get('code')}")
                c2.csrf = csrf2
                st, _, j = c2.call("POST", "/api/v1/session/start", body={})
                check("token mode: write with token+CSRF accepted (protocol absent -> 503)", st in (200, 503), f"{st} {j and j.get('code')}")
                st, _, _ = c2.call("POST", "/api/v1/session/start", body={}, auth=False)
                check("token mode: write without token -> 401", st == 401, str(st))
            finally:
                try:
                    p2.send_signal(signal.CTRL_BREAK_EVENT)
                    p2.wait(timeout=10)
                except Exception:
                    try:
                        p2.kill()
                    except Exception:
                        pass
                try:
                    p2.communicate(timeout=3)
                except Exception:
                    pass
        else:
            print(f"  note: recovered UI not found at {RECON_WEB}; skipping --web-dir phase")
    finally:
        if proc.poll() is None:
            try:
                proc.send_signal(signal.CTRL_BREAK_EVENT)
                proc.wait(timeout=8)
            except Exception:
                pass
        if proc.poll() is None:
            try:
                proc.kill()
            except Exception:
                pass
        try:
            proc.communicate(timeout=5)
        except Exception:
            pass
        try:
            out_file.close()
            err_file.close()
        except Exception:
            pass
        if FAILS:
            for label, fp in (("stdout", root / "server.out.log"), ("stderr", root / "server.err.log")):
                try:
                    txt = fp.read_text(encoding="utf-8", errors="replace")
                except Exception:
                    txt = ""
                if txt.strip():
                    print(f"--- server {label} (tail) ---")
                    print("\n".join(txt.splitlines()[-25:]))
            try:
                logtxt = log_path.read_text(encoding="utf-8", errors="replace")
                if logtxt.strip():
                    print("--- pengpai-win.log (tail) ---")
                    print("\n".join(logtxt.splitlines()[-20:]))
            except Exception:
                pass
        try:
            shutil.rmtree(root, ignore_errors=True)
        except Exception:
            pass
        try:
            smoke_base.rmdir()
        except Exception:
            pass

    print(f"\n==== smoke summary: {len(PASSES)} passed, {len(FAILS)} failed ====")
    if FAILS:
        print("failed checks:")
        for f in FAILS:
            print("  -", f)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
