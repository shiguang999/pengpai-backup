"""Offline Windows portability tests for the native protocol runtime.

Run from the workspace root with system CPython 3.12 and the vendored deps on
PYTHONPATH:

    $env:PYTHONPATH = "$env:TEMP\\pengpai-tools\\pydeps"
    python -m unittest discover -s native-win/tests -p "test_protocol_windows.py" -v

Nothing here contacts Xiaomi or reads the real ``data/protocol`` identity.
The listener/mDNS/DFS tests use ``protocol_fixture.make_synthetic_identity``,
a throw-away local ECDSA chain trusted only via the test's own
``PENGPAI_PUBLIC_ROOT_FILE``.  Live QR testing is a separate opt-in script.
"""
from __future__ import annotations

import contextlib
import datetime
import ipaddress
import json
import os
from pathlib import Path
import queue
import shutil
import socket
import struct
import subprocess
import sys
import tempfile
import threading
import time
import unittest

TESTS = Path(__file__).resolve().parent
PROTOCOL = TESTS.parent / "protocol"
WORKSPACE = TESTS.parent.parent


def _ensure_deps():
    for entry in (str(TESTS), str(PROTOCOL)):
        if entry not in sys.path:
            sys.path.insert(0, entry)
    try:
        import cryptography  # noqa: F401
        import requests  # noqa: F401
        return
    except ImportError:
        pass
    candidates = []
    configured = os.environ.get("PENGPAI_PYDEPS") or os.environ.get("PYTHONPATH", "")
    candidates.extend(Path(part) for part in configured.split(os.pathsep) if part)
    candidates.extend([
        Path(tempfile.gettempdir()) / "pengpai-tools" / "pydeps",
        WORKSPACE / "work" / "pydeps",
        WORKSPACE / "native-win" / "pydeps",
    ])
    # The harness gives every agent a dsh-<id>/pengpai-tools/pydeps directory.
    try:
        candidates.extend(sorted(Path(tempfile.gettempdir()).parent.glob("dsh-*/pengpai-tools/pydeps")))
    except OSError:
        pass
    for candidate in candidates:
        if (candidate / "requests").is_dir() and (candidate / "cryptography").is_dir():
            sys.path.insert(0, str(candidate))
            return


_ensure_deps()

import platform_compat  # noqa: E402
import protocol_fixture  # noqa: E402
import ui_bridge  # noqa: E402
from account_pair_server import HandshakeError, public_root, verify_chain  # noqa: E402
from discovery_version import advance_discovery_version  # noqa: E402
import managed_storage  # noqa: E402


BASE = Path(tempfile.gettempdir()) / "pengpai-protocol-smoke" / (
    "unittest-%d-%d" % (os.getpid(), int(time.time())))
HOST = None


def _pick_host():
    configured = os.environ.get("PENGPAI_TEST_HOST")
    if configured:
        return configured
    try:
        return ui_bridge.local_address()
    except ui_bridge.BridgeError:
        pass
    try:
        for info in socket.getaddrinfo(socket.gethostname(), None, socket.AF_INET):
            address = info[4][0]
            if ui_bridge.usable_unicast_ipv4(ipaddress.IPv4Address(address)):
                return address
    except OSError:
        pass
    return None


HOST = _pick_host()


def setUpModule():
    BASE.mkdir(parents=True, exist_ok=True)


def tearDownModule():
    shutil.rmtree(BASE, ignore_errors=True)


def deps_paths():
    return [str(Path(entry)) for entry in sys.path
            if entry and (Path(entry) / "requests").is_dir() and (Path(entry) / "cryptography").is_dir()]


def child_env(**overrides):
    env = os.environ.copy()
    env["PYTHONPATH"] = os.pathsep.join(dict.fromkeys([str(PROTOCOL), *deps_paths()]))
    env["PYTHONUTF8"] = "1"
    env["PYTHONIOENCODING"] = "utf-8"
    env["PENGPAI_DEBUG"] = "1"
    for name in ("PENGPAI_PUBLIC_ROOT", "PENGPAI_PUBLIC_ROOT_FILE", "PENGPAI_SMB_PROBE",
                 "PENGPAI_SMB_PROBE_EXE", "PENGPAI_SMB_HELPER", "PENGPAI_SMB_PROBE_HOST",
                 "PENGPAI_SMBCLIENT", "GUICANG_FPK_INSTALLATION"):
        env.pop(name, None)
    for name, value in overrides.items():
        if value is None:
            env.pop(name, None)
        else:
            env[name] = str(value)
    return env


@contextlib.contextmanager
def env_vars(**values):
    old = {name: os.environ.get(name) for name in values}
    try:
        for name, value in values.items():
            if value is None:
                os.environ.pop(name, None)
            else:
                os.environ[name] = str(value)
        yield
    finally:
        for name, value in old.items():
            if value is None:
                os.environ.pop(name, None)
            else:
                os.environ[name] = value


def free_udp_port(host):
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as probe:
        probe.bind((host, 0))
        return probe.getsockname()[1]


def read_events(root):
    path = Path(root) / "events.jsonl"
    if not path.is_file():
        return []
    try:
        return [json.loads(line) for line in path.read_text(encoding="utf-8").splitlines() if line.strip()]
    except (OSError, ValueError):
        return []


def kill_process(process):
    if process is None:
        return
    try:
        if process.poll() is None:
            process.kill()
        process.wait(timeout=5)
    except (OSError, subprocess.TimeoutExpired):
        pass


def run_bridge(root, arguments=(), env_extra=None, timeout=35):
    """Run ui_bridge with stdin kept open; return (events, stderr, exit code)."""
    env = child_env(**(env_extra or {}))
    process = subprocess.Popen(
        [sys.executable, "-B", "-u", "-X", "utf8", str(PROTOCOL / "ui_bridge.py"),
         "--root", str(root), *arguments],
        cwd=str(PROTOCOL), env=env, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
        stderr=subprocess.PIPE, text=True, encoding="utf-8", errors="replace")
    lines = queue.Queue()

    def pump(stream, label):
        for line in stream:
            lines.put((label, line.rstrip("\n")))
        lines.put((label, None))

    threading.Thread(target=pump, args=(process.stdout, "out"), daemon=True).start()
    threading.Thread(target=pump, args=(process.stderr, "err"), daemon=True).start()
    events, stderr = [], []
    try:
        process.stdin.write("{}\n")
        process.stdin.flush()
        deadline = time.time() + timeout
        while time.time() < deadline:
            try:
                label, line = lines.get(timeout=0.4)
            except queue.Empty:
                if process.poll() is not None:
                    break
                continue
            if label == "out" and line is not None:
                try:
                    event = json.loads(line)
                except ValueError:
                    continue
                events.append(event)
                if event.get("event") in ("qr", "login_required", "error"):
                    break
            elif label == "err" and line is not None:
                stderr.append(line)
            elif label == "out" and line is None:
                break
    finally:
        try:
            if process.poll() is None:
                process.stdin.write('{"action":"shutdown"}\n')
                process.stdin.flush()
        except OSError:
            pass
        try:
            process.stdin.close()
        except OSError:
            pass
        try:
            returncode = process.wait(timeout=10)
        except subprocess.TimeoutExpired:
            process.kill()
            returncode = process.wait()
        deadline = time.time() + 1.5
        while time.time() < deadline:
            try:
                label, line = lines.get(timeout=0.15)
            except queue.Empty:
                if process.poll() is not None:
                    break
                continue
            if label == "out" and line is not None:
                try:
                    events.append(json.loads(line))
                except ValueError:
                    pass
            elif label == "err" and line is not None:
                stderr.append(line)
            elif label == "out" and line is None:
                break
    return events, stderr, returncode


def control_request(ready, request, timeout=4):
    with socket.create_connection((ready.get("control_host", "127.0.0.1"), ready["control_port"]), timeout=timeout) as client:
        client.sendall((json.dumps(request) + "\n").encode("utf-8"))
        client.settimeout(timeout)
        data = bytearray()
        while b"\n" not in data:
            part = client.recv(8192)
            if not part:
                break
            data.extend(part)
    return json.loads(data.decode("utf-8"))


def wait_for(predicate, timeout=10, interval=0.1):
    deadline = time.time() + timeout
    while time.time() < deadline:
        value = predicate()
        if value:
            return value
        time.sleep(interval)
    return predicate()


def listener_ready(root, timeout=12):
    def check():
        path = Path(root) / "runtime-ready.json"
        if not path.is_file():
            return None
        try:
            return json.loads(path.read_text(encoding="utf-8"))
        except (OSError, ValueError):
            return None
    return wait_for(check, timeout=timeout)


class CompatTests(unittest.TestCase):
    def test_portable_tempdir_is_accessible(self):
        with platform_compat.portable_tempdir(prefix="pp-test-") as folder:
            path = Path(folder)
            self.assertTrue(path.is_dir())
            (path / "marker.txt").write_text("ok", encoding="utf-8")
            self.assertEqual((path / "marker.txt").read_text(encoding="utf-8"), "ok")
            self.assertIn("marker.txt", os.listdir(path))
        self.assertFalse(path.exists())

    def test_ensure_dir_creates_accessible_private_dir(self):
        target = BASE / "ensure-dir" / "identity"
        platform_compat.ensure_dir(target, 0o700)
        self.assertTrue(target.is_dir())
        (target / "device-hash.bin").write_bytes(b"x" * 32)
        self.assertEqual(len(list(target.iterdir())), 1)

    def test_disk_usage(self):
        total, available = platform_compat.disk_usage(BASE)
        self.assertGreater(total, 0)
        self.assertGreaterEqual(available, 0)
        self.assertLessEqual(available, total)

    def test_process_liveness_and_creation_time(self):
        self.assertTrue(platform_compat.is_pid_alive(os.getpid()))
        self.assertFalse(platform_compat.is_pid_alive(0))
        self.assertFalse(platform_compat.is_pid_alive(2_000_000_000))
        if platform_compat.IS_WINDOWS:
            started = platform_compat.process_started_at()
            self.assertIsInstance(started, int)
            self.assertGreater(started, 0)
            self.assertTrue(platform_compat.process_started_same(os.getpid(), started))
            self.assertFalse(platform_compat.process_started_same(os.getpid(), started + 42))

    def test_public_root_bootstraps_from_bundled_json(self):
        with env_vars(PENGPAI_PUBLIC_ROOT=None, PENGPAI_PUBLIC_ROOT_FILE=None):
            anchor = public_root()
            self.assertEqual(type(anchor).__name__, "PublicAnchor")
            self.assertEqual(anchor.max_path_len, -1)
            self.assertTrue(anchor.subject_der)
            self.assertTrue(os.environ.get("PENGPAI_PUBLIC_ROOT", "").startswith("{"))
            self.assertEqual(anchor.key.curve.name, "secp256r1")

    def test_synthetic_chain_verifies_only_against_its_own_anchor(self):
        root = BASE / "compat-chain"
        details = protocol_fixture.make_synthetic_identity(root)
        moment = datetime.datetime.now(datetime.timezone.utc)
        with env_vars(PENGPAI_PUBLIC_ROOT=details["anchor_text"], PENGPAI_PUBLIC_ROOT_FILE=None):
            anchor = public_root()
            verify_chain(details["leaf_cert"], [details["intermediate_cert"]], [anchor], moment)
        with env_vars(PENGPAI_PUBLIC_ROOT=None, PENGPAI_PUBLIC_ROOT_FILE=None):
            pinned = public_root()
            with self.assertRaises(HandshakeError):
                verify_chain(details["leaf_cert"], [details["intermediate_cert"]], [pinned], moment)

    def test_smbclient_resolution_is_explicit_or_clear_error(self):
        with env_vars(PENGPAI_SMBCLIENT=str(BASE / "does-not-exist-smbclient.exe")):
            with self.assertRaises(OSError):
                platform_compat.smbclient_executable()
        dummy = BASE / "fake-smbclient.exe"
        dummy.write_bytes(b"MZ")
        with env_vars(PENGPAI_SMBCLIENT=str(dummy)):
            self.assertEqual(platform_compat.smbclient_executable(), str(dummy))

    @unittest.skipUnless(platform_compat.IS_WINDOWS, "Windows SMB probe helper integration")
    def test_smb_probe_helper_is_preferred_and_strict(self):
        share = (BASE / "helper-probe-share" / "XiaomiStorage").resolve()
        share.mkdir(parents=True, exist_ok=True)
        config = {"user": "pengpai_test", "password": "not-a-real-password", "port": 45999,
                  "share": "XiaomiStorage", "directory": share.name, "localRoot": str(share)}
        path = BASE / "helper-probe-storage.json"
        path.write_text(json.dumps(config), encoding="utf-8")
        ok = BASE / "probe-ok.cmd"
        ok.write_text("@echo off\r\nexit /b 0\r\n", encoding="ascii", newline="")
        failed = BASE / "probe-fail.cmd"
        failed.write_text("@echo off\r\nexit /b 7\r\n", encoding="ascii", newline="")
        with env_vars(PENGPAI_SMB_PROBE="auto", PENGPAI_SMB_PROBE_EXE=str(ok), PENGPAI_SMBCLIENT=None):
            storage = managed_storage.ManagedStorage(path, None)
            self.assertEqual(storage.port, 45999)
        with env_vars(PENGPAI_SMB_PROBE="auto", PENGPAI_SMB_PROBE_EXE=str(failed), PENGPAI_SMBCLIENT=None):
            with self.assertRaises(ValueError):
                managed_storage.ManagedStorage(path, None)
        # off overrides even a failing helper; a missing helper falls back to TCP.
        with env_vars(PENGPAI_SMB_PROBE="off", PENGPAI_SMB_PROBE_EXE=str(failed), PENGPAI_SMBCLIENT=None):
            self.assertEqual(managed_storage.ManagedStorage(path, None).port, 45999)
        with env_vars(PENGPAI_SMB_PROBE="auto", PENGPAI_SMB_PROBE_EXE=str(BASE / "missing-helper.exe"),
                      PENGPAI_SMBCLIENT=None):
            with self.assertRaises(ValueError):
                managed_storage.ManagedStorage(path, None)

    def test_discovery_version_increments_under_concurrency(self):
        root = BASE / "discovery-version"
        identity = root / "identity"
        identity.mkdir(parents=True, exist_ok=True)
        target = identity / "discovery-version.json"
        target.write_text(json.dumps({"state_version": 1}), encoding="utf-8")
        self.assertEqual(advance_discovery_version(root), 2)
        workers, per_worker = 4, 8
        command = (
            "import sys; sys.path.insert(0, %r); "
            "from discovery_version import advance_discovery_version; "
            "[advance_discovery_version(%r) for _ in range(%d)]"
            % (str(PROTOCOL), str(root), per_worker)
        )
        env = child_env()
        processes = [subprocess.Popen([sys.executable, "-c", command], env=env,
                                      stdout=subprocess.PIPE, stderr=subprocess.PIPE) for _ in range(workers)]
        for process in processes:
            _, error = process.communicate(timeout=40)
            self.assertEqual(process.returncode, 0, error.decode("utf-8", "replace"))
        final = json.loads(target.read_text(encoding="utf-8"))["state_version"]
        self.assertEqual(final, 2 + workers * per_worker)

    @unittest.skipUnless(platform_compat.IS_WINDOWS, "runtime_entry Windows mode")
    def test_runtime_entry_check_bootstraps_anchor(self):
        env = child_env()
        result = subprocess.run(
            [sys.executable, "-B", "-X", "utf8", str(PROTOCOL / "runtime_entry.py"), "--check"],
            cwd=str(PROTOCOL), env=env, capture_output=True, timeout=40)
        self.assertEqual(result.returncode, 0, (result.stdout + result.stderr).decode("utf-8", "replace")[:2000])


@unittest.skipUnless(HOST, "no usable non-loopback IPv4 interface")
class BridgeTests(unittest.TestCase):
    def test_clean_root_resume_only_creates_identity_then_login_required(self):
        root = BASE / "clean-resume"
        events, stderr, code = run_bridge(
            root, ["--resume-only", "--hosts", HOST],
            {"GUICANG_FPK_INSTALLATION": "1"})
        names = [event.get("event") for event in events]
        self.assertIn("connecting", names, stderr)
        self.assertIn("login_required", names, stderr)
        self.assertEqual(code, 0)
        self.assertTrue((root / "identity" / "device-hash.bin").is_file())
        self.assertEqual(len((root / "identity" / "device-hash.bin").read_bytes()), 32)
        self.assertTrue((root / "identity" / "signing-key.pem").is_file())
        self.assertTrue((root / "identity" / "uni-did.txt").is_file())
        self.assertFalse((root / "identity" / "account-uid.json").exists())

    def test_clean_root_without_installation_flag_reports_identity_missing(self):
        root = BASE / "clean-no-flag"
        events, stderr, code = run_bridge(root, ["--resume-only", "--hosts", HOST], {})
        names = [event.get("event") for event in events]
        self.assertIn("error", names, stderr)
        errors = [event for event in events if event.get("event") == "error"]
        self.assertEqual(errors[-1].get("code"), "identity_missing", stderr)
        self.assertEqual(code, 1)

    def test_synthetic_identity_resume_only_passes_preflight(self):
        root = BASE / "synth-resume"
        protocol_fixture.make_synthetic_identity(root)
        # No GUICANG_FPK_INSTALLATION: preflight must accept the existing identity.
        events, stderr, code = run_bridge(root, ["--resume-only", "--hosts", HOST], {})
        names = [event.get("event") for event in events]
        self.assertIn("connecting", names, stderr)
        self.assertIn("login_required", names, stderr)
        self.assertNotIn("error", names, stderr)
        self.assertEqual(code, 0)

    def test_logout_without_saved_session_reports_login_required(self):
        root = BASE / "synth-logout"
        protocol_fixture.make_synthetic_identity(root)
        events, stderr, code = run_bridge(root, ["--logout"], {})
        errors = [event for event in events if event.get("event") == "error"]
        self.assertTrue(errors, stderr)
        self.assertEqual(errors[0].get("code"), "logout_login_required", stderr)
        self.assertEqual(code, 0)
        # No cloud deletion is attempted without a valid saved session.
        self.assertTrue((root / "identity").is_dir())


@unittest.skipUnless(HOST, "no usable non-loopback IPv4 interface")
class ListenerTests(unittest.TestCase):
    maxDiff = None

    def _make_root(self, name):
        root = BASE / name
        protocol_fixture.make_synthetic_identity(root)
        return root

    def test_udp_listener_control_mdns_and_graceful_stop(self):
        root = self._make_root("listener-e2e")
        port = free_udp_port(HOST)
        environment = {
            "PENGPAI_PUBLIC_ROOT": None,
            "PENGPAI_PUBLIC_ROOT_FILE": str(root / "public-root.json"),
            "PENGPAI_SMB_PROBE": None,
            "PENGPAI_SMBCLIENT": None,
            "GUICANG_FPK_INSTALLATION": None,
        }
        listener = mdns = None
        discoveries = {}
        with env_vars(**environment):
            try:
                listener = ui_bridge.start_process(root, "native_udp_server.py", [
                    "--host", HOST, "--port", str(port), "--identity", str(root / "identity"),
                    "--events", str(root / "events.jsonl"), "--duration", "0", "--listen-hosts", HOST])
                ui_bridge.wait_listener(root, listener, threading.Event())
                ready = listener_ready(root)
                self.assertIsNotNone(ready)
                self.assertEqual(ready["pid"], listener.pid)
                self.assertEqual(ready["role"], "native_udp_server")
                self.assertEqual(ready["control_transport"], "tcp")
                self.assertEqual(ready["control_host"], "127.0.0.1")
                self.assertGreater(ready["control_port"], 0)
                self.assertEqual(ready["identity"].lower(), str((root / "identity").resolve()).lower())
                if platform_compat.IS_WINDOWS:
                    self.assertFalse((root / "runtime-control.sock").exists())

                self.assertEqual(control_request(ready, {"action": "storage-status"}),
                                 {"state": "storage_status", "channels": 0, "ready": False})

                # The listener is live and owns this identity: preflight must say busy.
                with self.assertRaises(ui_bridge.BridgeError) as caught:
                    ui_bridge.preflight(root)
                self.assertEqual(caught.exception.code, "service_busy")

                # Valid KCP PUSH initial packet (conv, cmd=81, sn=0, len=1) must reach the peer table.
                packet = struct.pack("<IBBHIIII", 0x12345678, 81, 0, 0, 0, 0, 0, 1) + b"\x00"
                with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as sender:
                    sender.bind((HOST, 0))
                    for _ in range(3):
                        sender.sendto(packet, (HOST, port))
                        time.sleep(0.15)
                self.assertTrue(wait_for(lambda: any(e.get("event") == "peer_started" for e in read_events(root)), 5),
                                read_events(root))
                started = [e for e in read_events(root) if e.get("event") == "listener_started"]
                self.assertEqual(started[0]["port"], port)
                self.assertEqual(started[0]["interfaces"], 1)

                # Start the real mDNS advertiser through the same helper the bridge uses.
                ui_bridge.sync_discoveries(root, discoveries, {HOST: 0}, None, port)
                mdns = discoveries.get(HOST, (None, None))[1]
                self.assertIsNotNone(mdns)
                self.assertTrue(wait_for(lambda: mdns.poll() is None, 1.0))
                time.sleep(1.0)
                self.assertIsNone(mdns.poll(), "mdns_advertiser exited early (UDP 5353 bind/join failure?)")

                # Query the Lyra service over multicast and require a real response.
                from mdns_wire import encode_name
                query = struct.pack(">HHHHHH", 0x4242, 0, 1, 0, 0, 0) + encode_name("_lyra-mdns._udp.local.") + struct.pack(">HH", 12, 1)
                responses = []
                with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as client:
                    client.bind((HOST, 0))
                    client.settimeout(0.5)
                    client.setsockopt(socket.IPPROTO_IP, socket.IP_MULTICAST_IF, socket.inet_aton(HOST))
                    client.setsockopt(socket.IPPROTO_IP, socket.IP_MULTICAST_TTL, 255)
                    client.setsockopt(socket.IPPROTO_IP, socket.IP_MULTICAST_LOOP, 1)
                    client.sendto(query, ("224.0.0.251", 5353))
                    deadline = time.time() + 4
                    while time.time() < deadline:
                        try:
                            data, address = client.recvfrom(9000)
                        except socket.timeout:
                            continue
                        if b"AppData=" in data and b"MediumType=" in data:
                            responses.append((address, data))
                            break
                self.assertTrue(responses, "no Lyra mDNS response received; is UDP 5353 usable?")
                address, data = responses[0]
                self.assertEqual(address[1], 5353)
                self.assertGreater(len(data), 100)
                self.assertEqual(struct.unpack_from(">H", data, 6)[0], 4)  # ANCOUNT: PTR/SRV/TXT/A
                self.assertTrue(read_events(root))

                failed = ui_bridge.stop_processes(mdns, listener)
                self.assertFalse(failed)
                self.assertEqual(listener.wait(timeout=6), 0)
                self.assertEqual(mdns.wait(timeout=6), 0)
                self.assertFalse((root / "runtime-ready.json").exists())
                self.assertFalse([p for p in root.iterdir() if p.name.startswith(".bridge-stop-")])
                self.assertIn("listener_stopped", [e.get("event") for e in read_events(root)])
            finally:
                mdns_process = discoveries.get(HOST, (None, None))[1]
                for process in (mdns_process, listener):
                    kill_process(process)

    def test_dfs_runtime_tcp_control_and_storage_config(self):
        root = self._make_root("dfs-storage")
        storage_root = (BASE / "dfs-storage-share" / "XiaomiStorage").resolve()
        storage_root.mkdir(parents=True, exist_ok=True)
        config = {"enabled": True, "user": "pengpai_test", "password": "not-a-real-password",
                  "port": 4455, "share": "XiaomiStorage", "directory": storage_root.name,
                  "localRoot": str(storage_root)}
        config_path = root / "storage.json"
        config_path.write_text(json.dumps(config), encoding="utf-8")
        port = free_udp_port(HOST)
        environment = {
            "PENGPAI_PUBLIC_ROOT": None,
            "PENGPAI_PUBLIC_ROOT_FILE": str(root / "public-root.json"),
            "PENGPAI_SMB_PROBE": "off",  # no real smbclient / SMB daemon in this unit test
            "PENGPAI_SMBCLIENT": None,
            "GUICANG_FPK_INSTALLATION": None,
        }
        listener = None
        with env_vars(**environment):
            try:
                # Direct managed-storage metadata path (disk usage fallback).
                storage = managed_storage.ManagedStorage(config_path, None)
                info = storage.path_info(None)[0]
                self.assertEqual(info.disk_name, "XiaomiStorage")
                self.assertGreater(info.total_size, 0)
                self.assertGreaterEqual(info.available_size, 0)

                listener = ui_bridge.start_process(root, "native_udp_server.py", [
                    "--host", HOST, "--port", str(port), "--identity", str(root / "identity"),
                    "--events", str(root / "events.jsonl"), "--duration", "0",
                    "--listen-hosts", HOST, "--storage-config", str(config_path)])
                ui_bridge.wait_listener(root, listener, threading.Event())
                ready = listener_ready(root)
                self.assertIsNotNone(ready)
                self.assertIs(ready["dfs_ready"], True)
                self.assertEqual(control_request(ready, {"action": "storage-status"}),
                                 {"state": "storage_status", "channels": 0, "ready": True})
                self.assertEqual(control_request(ready, {"action": "reload-storage"}),
                                 {"state": "smb_ready", "credentials_persisted": False})
                time.sleep(0.3)
                ready = listener_ready(root)
                self.assertIs(ready["dfs_ready"], True)
                events = [e.get("event") for e in read_events(root)]
                self.assertIn("dfs_runtime_ready", events)
            finally:
                kill_process(listener)

    def test_smb_tcp_probe_fallback(self):
        share = (BASE / "tcp-probe-share" / "XiaomiStorage").resolve()
        share.mkdir(parents=True, exist_ok=True)
        # Dummy loopback TCP endpoint standing in for the native SMB service.
        server = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        server.bind(("127.0.0.1", 0))
        server.listen(2)
        port = server.getsockname()[1]
        config = {"user": "pengpai_test", "password": "not-a-real-password", "port": port,
                  "share": "XiaomiStorage", "directory": share.name, "localRoot": str(share)}
        path = BASE / "tcp-probe-storage.json"
        path.write_text(json.dumps(config), encoding="utf-8")
        try:
            with env_vars(PENGPAI_SMB_PROBE="tcp", PENGPAI_SMBCLIENT=None):
                storage = managed_storage.ManagedStorage(path, None)
                self.assertEqual(storage.port, port)
        finally:
            server.close()


SMB_HELPER = WORKSPACE / "native-win" / "smb" / "bin" / "pengpai-smbd.exe"


@unittest.skipUnless(HOST and platform_compat.IS_WINDOWS and SMB_HELPER.is_file(),
                     "native SMB helper not present / no LAN interface")
class SmbHelperIntegrationTests(unittest.TestCase):
    """Real helper probe + listener DFS readiness over loopback only."""

    def test_real_helper_probe_reaches_dfs_ready(self):
        root = BASE / "smb-real"
        protocol_fixture.make_synthetic_identity(root)
        share = (BASE / "smb-real-share" / "XiaomiStorage").resolve()
        share.mkdir(parents=True, exist_ok=True)
        with socket.socket() as probe:
            probe.bind(("127.0.0.1", 0))
            port = probe.getsockname()[1]
        config = {"enabled": True, "user": "pengpai_test", "password": "not-a-real-password",
                  "port": port, "share": "XiaomiStorage", "directory": share.name,
                  "localRoot": str(share)}
        config_path = root / "storage-runtime.json"
        config_path.write_text(json.dumps(config), encoding="utf-8")
        helper = listener = None
        environment = {
            "PENGPAI_PUBLIC_ROOT": None,
            "PENGPAI_PUBLIC_ROOT_FILE": str(root / "public-root.json"),
            "PENGPAI_SMB_PROBE": "auto",
            "PENGPAI_SMB_PROBE_EXE": None,
            "PENGPAI_SMB_HELPER": None,
            "PENGPAI_SMBCLIENT": None,
            "GUICANG_FPK_INSTALLATION": None,
        }
        with env_vars(**environment):
            try:
                helper = subprocess.Popen(
                    [str(SMB_HELPER), "-config", str(config_path), "-listen", "127.0.0.1:%d" % port,
                     "-exit-on-stdin-eof"],
                    stdin=subprocess.PIPE, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)

                def listening():
                    if helper.poll() is not None:
                        return False
                    try:
                        with socket.create_connection(("127.0.0.1", port), timeout=0.2):
                            return True
                    except OSError:
                        return False

                self.assertTrue(wait_for(listening, 10), "pengpai-smbd did not listen")
                direct = subprocess.run([str(SMB_HELPER), "-config", str(config_path), "-probe"],
                                        capture_output=True, timeout=15)
                self.assertEqual(direct.returncode, 0, direct.stderr.decode("utf-8", "replace")[:500])
                self.assertEqual(managed_storage._smb_probe_helper(), SMB_HELPER)
                storage = managed_storage.ManagedStorage(config_path, None)
                self.assertEqual(storage.port, port)

                kcp_port = free_udp_port(HOST)
                listener = ui_bridge.start_process(root, "native_udp_server.py", [
                    "--host", HOST, "--port", str(kcp_port), "--identity", str(root / "identity"),
                    "--events", str(root / "events.jsonl"), "--duration", "0", "--listen-hosts", HOST,
                    "--storage-config", str(config_path)])
                ui_bridge.wait_listener(root, listener, threading.Event())
                ready = listener_ready(root)
                self.assertIsNotNone(ready)
                self.assertIs(ready["dfs_ready"], True)
                self.assertEqual(control_request(ready, {"action": "storage-status"}),
                                 {"state": "storage_status", "channels": 0, "ready": True})
                self.assertIsNone(listener.poll())
            finally:
                kill_process(listener)
                if helper is not None:
                    try:
                        helper.stdin.close()
                    except OSError:
                        pass
                    try:
                        helper.wait(timeout=8)
                    except subprocess.TimeoutExpired:
                        kill_process(helper)


if __name__ == "__main__":
    unittest.main(verbosity=2)
