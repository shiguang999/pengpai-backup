#!/usr/bin/env python3
"""End-to-end API smoke for retention, tasks, cloud and restore APIs.

Runs the packaged Windows executable against throwaway data, in the same spirit
as e2e_smoke.py. It never uses the real %LOCALAPPDATA%\\Pengpai data.
"""
from __future__ import annotations

import argparse
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import time

sys.path.insert(0, str(Path(__file__).resolve().parent))
from e2e_smoke import Smoke, free_port  # noqa: E402

DEV1 = "deadbeefcafe"
DEV2 = "aabbccddeeff"


def record(root: Path, devdir: str, kinddir: str, name: str, size: int, *, complete=True) -> None:
    base = root / ".guicang-devices" / devdir / kinddir / name
    base.mkdir(parents=True, exist_ok=True)
    (base / "descript.xml").write_text(
        f"<MIUI-backup><bakFile><displayName>{name}</displayName></bakFile></MIUI-backup>", encoding="utf-8"
    )
    payload = (name + "-payload").encode("ascii")
    (base / "data.bak").write_bytes((payload * ((size // len(payload)) + 1))[:size])
    if complete:
        (base / "end").write_bytes(b"")


def find_record(payload, name):
    return next(r for r in payload["records"] if r["name"] == name)


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--app-dir", required=True)
    args = ap.parse_args()
    app = Path(args.app_dir).resolve()
    exe = app / "pengpai-win.exe"
    if not exe.is_file():
        print("missing", exe)
        return 2
    base = Path(tempfile.gettempdir()) / f"pengpai-features-{os.getpid()}-{int(time.time())}"
    ws = base / "澎湃 功能 测试"
    data, share = ws / "data", ws / "share"
    ws.mkdir(parents=True)
    port = free_port()
    cmd = [str(exe), "--listen", f"127.0.0.1:{port}", "--data-dir", str(data), "--share-dir", str(share), "--no-browser", "--csrf=true"]
    print("starting:", subprocess.list2cmdline(cmd))
    out = (ws / "stdout.log").open("wb")
    err = (ws / "stderr.log").open("wb")
    p = subprocess.Popen(cmd, cwd=str(base), stdout=out, stderr=err, stdin=subprocess.DEVNULL)
    s = Smoke(f"http://127.0.0.1:{port}")
    try:
        health = None
        deadline = time.time() + 15
        while time.time() < deadline and p.poll() is None:
            try:
                st, health, _ = s.request("GET", "/healthz")
                if st == 200:
                    break
            except Exception:
                pass
            time.sleep(0.2)
        s.check("native.9 server healthy", isinstance(health, dict) and health.get("version") == "1.1.36-native.9" and health.get("status") == "ok", health)
        _, caps, _ = s.request("GET", "/api/v1/capabilities")
        s.csrf = (caps.get("auth") or {}).get("csrfToken", "")
        feat = caps.get("features") or {}
        s.check("capabilities advertise retention/tasks/cloud/restore", all(feat.get(k) is True for k in ("retention", "autoCleanup", "tasks", "cloudDevices", "crossDeviceRestore")), feat)
        _, html, _ = s.request("GET", "/")
        s.check("UI contains four new tabs", isinstance(html, str) and all(x in html for x in ("自动保留", "任务", "云设备", "跨设备还原")), "missing tab label")

        # Unified native.8 layout: fresh base is share-dir; Xiaomi lives under pengpaiback.
        root = share / "pengpaiback"
        d1 = "Xiaomi 15 Ultra--" + DEV1
        d2 = "Redmi Note--" + DEV2
        for name, kind, size in (
            ("20261220_010000", ".AllBackup", 1100),
            ("20261221_010000", ".AllBackup", 1200),
            ("20261222_010000", ".AllBackup", 1300),
        ):
            record(root, d1, kind, name, size)
        record(root, d1, ".AllBackup", "20261224_010000", 1400, complete=False)  # never eligible
        record(root, d1, ".AppBackup", "20261219_010000", 2100)
        record(root, d1, ".AppBackup", "20261223_010000", 2200)
        record(root, d2, ".AllBackup", "20261218_010000", 3100)
        record(root, d2, ".AllBackup", "20261223_110000", 3200)

        st, settings, _ = s.request("GET", "/api/v1/settings")
        s.check("automation settings defaults", st == 200 and settings.get("retention") == 7 and settings.get("autoCleanup") is False and settings.get("cleanupTime") == "03:30", settings)
        st, bad, _ = s.request("PUT", "/api/v1/settings", {"retention": 101})
        s.check("invalid retention rejected", st == 400 and (bad.get("code") == "invalid_settings"), bad)
        st, bad, _ = s.request("PUT", "/api/v1/settings", {"cleanupTime": "25:99"})
        s.check("invalid cleanup time rejected", st == 400, bad)
        # Missing CSRF on a new write route.
        import urllib.error, urllib.request
        req = urllib.request.Request(s.base + "/api/v1/cleanup", data=b"{}", headers={"Content-Type": "application/json"}, method="POST")
        try:
            urllib.request.urlopen(req, timeout=10)
            no_csrf = 200
        except urllib.error.HTTPError as e:
            no_csrf = e.code
        s.check("new cleanup write requires CSRF/request header", no_csrf == 403, no_csrf)
        st, settings, _ = s.request("PUT", "/api/v1/settings", {"retention": 1, "autoCleanup": False, "cleanupTime": "03:30", "notify": True})
        s.check("retention setting saved", st == 200 and settings.get("retention") == 1 and settings.get("autoCleanup") is False, settings)
        s.check("disabled auto cleanup has no nextCleanupAt", "nextCleanupAt" not in settings or settings.get("nextCleanupAt") in (None, 0), settings.get("nextCleanupAt"))

        st, preview, _ = s.request("GET", "/api/v1/cleanup/preview")
        eligible = preview.get("eligibleRecords") or []
        got_names = sorted(x["name"] for x in eligible)
        want = sorted(["20261220_010000", "20261221_010000", "20261219_010000", "20261218_010000"])
        s.check("retention preview per device+kind keeps newest 1", st == 200 and preview.get("eligibleCount") == 4 and got_names == want and preview.get("eligibleBytes") == 7852, {"count": preview.get("eligibleCount"), "names": got_names, "bytes": preview.get("eligibleBytes")})
        s.check("incomplete backup excluded from preview", all("20261224_010000" != x["name"] for x in eligible), got_names)
        s.check("preview does not move files", all((root / ".guicang-devices" / d1 / ".AllBackup" / n).is_dir() for n in ("20261220_010000", "20261221_010000")), "source missing after preview")

        st, cleanup, _ = s.request("POST", "/api/v1/cleanup", {})
        s.check("manual cleanup completes as task", st == 200 and cleanup.get("state") == "completed" and cleanup.get("moved") == 4 and cleanup.get("failed") == 0 and cleanup.get("movedBytes") == 7852, {k: cleanup.get(k) for k in ("state", "moved", "failed", "movedBytes", "taskId", "summary")})
        cleanup_id = cleanup.get("taskId")
        _, trash, _ = s.request("GET", "/api/v1/trash")
        entries = trash.get("entries") or []
        s.check("cleanup moves old records to recoverable trash", len(entries) == 4, len(entries))
        st, recs, _ = s.request("GET", "/api/v1/records")
        rlist = recs.get("records") or []
        s.check("newest records and incomplete record remain", len(rlist) == 4 and sorted(r["name"] for r in rlist) == sorted(["20261222_010000", "20261223_010000", "20261224_010000", "20261223_110000"]), [r["name"] for r in rlist])

        st, tasks, _ = s.request("GET", "/api/v1/tasks")
        ts = tasks.get("tasks") or []
        ctask = next((t for t in ts if t.get("id") == cleanup_id), None)
        backup_tasks = [t for t in ts if t.get("kind") == "backup"]
        s.check("tasks history lists cleanup and backup tasks", st == 200 and ctask and ctask.get("state") == "completed" and len(backup_tasks) >= 4, {"total": len(ts), "cleanup": ctask, "backups": len(backup_tasks)})
        receiving = next((t for t in backup_tasks if t.get("state") == "receiving"), None)
        s.check("in-progress phone backup shown as receiving task", receiving is not None and receiving.get("bytes") == 1488, receiving)
        if receiving:
            st, unsupported, _ = s.request("POST", f"/api/v1/tasks/{receiving['id']}/pause", {})
            s.check("pause on phone backup returns explicit unsupported", st == 409 and unsupported.get("code") == "task_unsupported", {"status": st, "code": unsupported.get("code")})
            st, cancelled, _ = s.request("POST", f"/api/v1/tasks/{receiving['id']}/cancel", {})
            s.check("cancel marks only task history", st == 200 and (cancelled.get("task") or {}).get("state") == "cancelled" and (root / ".guicang-devices" / d1 / ".AllBackup" / "20261224_010000" / "data.bak").is_file(), cancelled)
        terminal_backup = next((t for t in backup_tasks if t.get("state") == "completed"), None)
        if terminal_backup:
            st, deleted, _ = s.request("DELETE", f"/api/v1/tasks/{terminal_backup['id']}", {})
            _, tasks2, _ = s.request("GET", "/api/v1/tasks")
            s.check("delete terminal task keeps files and dismisses history", st == 200 and deleted.get("ok") is True and all(t.get("id") != terminal_backup["id"] for t in tasks2.get("tasks", [])) and any((root / ".guicang-devices" / d1 / ".AllBackup" / n / "data.bak").is_file() for n in ("20261222_010000",)), deleted)

        st, cloud, _ = s.request("GET", "/api/v1/cloud-devices")
        ccode = ((cloud.get("error") or {}).get("code") if isinstance(cloud, dict) else None) or (cloud.get("code") if isinstance(cloud, dict) else None)
        s.check("cloud devices fails safely without authorized temp identity", st in (409, 502) and ccode in ("identity_missing", "login_required", "cloud_failed"), {"status": st, "body": cloud})
        st, cloudbad, _ = s.request("POST", "/api/v1/cloud-devices/delete", {"id": "x", "version": "v", "confirmed": False})
        s.check("cloud delete requires explicit confirmation", st == 400 and cloudbad.get("code") == "confirmation_required", {"status": st, "body": cloudbad})

        st, rv, _ = s.request("GET", "/api/v1/restore-shares")
        sources = rv.get("sources") or [] if isinstance(rv, dict) else []
        s1 = next((x for x in sources if x.get("deviceId") == DEV1), None)
        s2 = next((x for x in sources if x.get("deviceId") == DEV2), None)
        s.check("restore view lists eligible sources without active share", st == 200 and rv.get("active") is None and s1 and s1.get("eligibleRecords") == 2 and s1.get("eligibleBytes") == 3676 and s2 and s2.get("eligibleRecords") == 1, rv)
        # Snapshot source content before staging.
        src_hashes = {}
        for pr in (root / ".guicang-devices" / d1 / ".AllBackup" / "20261222_010000" / "data.bak", root / ".guicang-devices" / d1 / ".AppBackup" / "20261223_010000" / "data.bak"):
            import hashlib
            src_hashes[str(pr)] = hashlib.sha256(pr.read_bytes()).hexdigest()
        st, started, _ = s.request("POST", "/api/v1/restore-shares", {"sourceDeviceId": DEV1})
        s.check("start cross-device restore share", st == 200 and isinstance(started, dict) and started.get("active") and started["active"].get("sourceDeviceId") == DEV1, {"status": st, "body": started})
        deadline = time.time() + 20
        final = started
        while time.time() < deadline:
            _, final, _ = s.request("GET", "/api/v1/restore-shares")
            a = final.get("active") or {}
            if a.get("state") in ("waiting_phone", "failed", "completed", "cancelled"):
                break
            time.sleep(0.2)
        active = final.get("active") or {}
        s.check("restore staging completes and publishes active pointer", active.get("state") == "waiting_phone" and active.get("ready") is True and active.get("stagedRecords") == 2 and active.get("stagedBytes") == 3676 and active.get("sourceDeviceName") == "Xiaomi 15 Ultra", active)
        task_id = active.get("taskId", "")
        pointer = root / ".guicang-restore" / "active.json"
        view_root = root / ".guicang-restore" / DEV1 / task_id
        ptr = json.loads(pointer.read_text("utf-8")) if pointer.is_file() else {}
        s.check("active.json has taskId/sourceDeviceId", ptr == {"taskId": task_id, "sourceDeviceId": DEV1}, ptr)
        copied_all = view_root / ".AllBackup" / "20261222_010000" / "data.bak"
        copied_app = view_root / ".AppBackup" / "20261223_010000" / "data.bak"
        s.check("restore view contains private copies of eligible payloads", copied_all.is_file() and copied_app.is_file() and copied_all.stat().st_size == 1300 and copied_app.stat().st_size == 2200 and (view_root / ".AllBackup" / "20261222_010000" / "descript.xml").is_file(), str(view_root))
        s.check("restore staging is independent copy, not hardlink to source", copied_all.stat().st_ino != (root / ".guicang-devices" / d1 / ".AllBackup" / "20261222_010000" / "data.bak").stat().st_ino if hasattr(copied_all.stat(), "st_ino") else True, "stat st_ino unavailable or same")
        import hashlib
        s.check("source backups unchanged by staging", all(hashlib.sha256(Path(k).read_bytes()).hexdigest() == v for k, v in src_hashes.items()), src_hashes)
        _, tasks3, _ = s.request("GET", "/api/v1/tasks")
        rt = next((t for t in tasks3.get("tasks", []) if t.get("kind") == "restore-share" and t.get("id") == task_id), None)
        s.check("restore share task appears in shared tasks history", rt is not None and rt.get("state") == "waiting_phone", rt)
        st, conflict, _ = s.request("POST", "/api/v1/restore-shares", {"sourceDeviceId": DEV2})
        s.check("second restore share refused while one active", st == 409 and conflict.get("code") == "restore_share_active", {"status": st, "body": conflict})
        st, stopped, _ = s.request("DELETE", f"/api/v1/restore-shares/{DEV1}", {})
        active2 = stopped.get("active") if isinstance(stopped, dict) else "missing"
        s.check("finish restore share clears active pointer/view", st == 200 and active2 is None and not pointer.exists() and not view_root.exists(), {"status": st, "active": active2, "pointer": pointer.exists(), "view": view_root.exists()})
        s.check("finish restore share keeps source backups intact", all(Path(k).is_file() and hashlib.sha256(Path(k).read_bytes()).hexdigest() == v for k, v in src_hashes.items()), "source changed")
        _, finaltasks, _ = s.request("GET", "/api/v1/tasks")
        rt2 = next((t for t in finaltasks.get("tasks", []) if t.get("id") == task_id), None)
        s.check("restore task terminal after finish", rt2 is not None and rt2.get("state") in ("completed", "cancelled"), rt2)
    except Exception as e:
        import traceback
        traceback.print_exc()
        s.check("unexpected exception", False, f"{type(e).__name__}: {e}")
    finally:
        if p.poll() is None:
            p.terminate()
            try:
                p.wait(timeout=8)
            except subprocess.TimeoutExpired:
                p.kill(); p.wait(timeout=5)
        out.close(); err.close()
    failed = [c for c in s.checks if not c[1]]
    if failed:
        print("--- stderr ---"); print((ws / "stderr.log").read_text("utf-8", "replace")[-2500:])
        lp = data / "pengpai-win.log"
        if lp.exists(): print("--- backend log ---"); print(lp.read_text("utf-8", "replace")[-7000:])
        print("kept:", ws)
    else:
        shutil.rmtree(base, ignore_errors=True)
    print(f"\nSUMMARY: {len(s.checks)-len(failed)}/{len(s.checks)} feature checks passed")
    return 0 if not failed else 1


if __name__ == "__main__":
    raise SystemExit(main())
