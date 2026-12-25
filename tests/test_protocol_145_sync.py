"""Offline regression tests for the 1.1.45 protocol sync on Windows.

Run from the workspace root with the vendored deps on PYTHONPATH::

python -m unittest discover -s tests -p "test_protocol_145_sync.py" -v

Covers the new diagnostic/trace modules, DFS retry scoping, async MD5 replies,
storage cleanup safety, connection-status PC classification and networking
change-notification forward compatibility. No network or real user data is used.
"""
from __future__ import annotations

import hashlib
import json
import os
from pathlib import Path
import shutil
import sys
import tempfile
import threading
import time
from types import SimpleNamespace
import unittest

TESTS = Path(__file__).resolve().parent
PROTOCOL = TESTS.parent / "protocol"
for _entry in (str(TESTS), str(PROTOCOL)):
    if _entry not in sys.path:
        sys.path.insert(0, _entry)


def _ensure_deps():
    try:
        import cryptography  # noqa: F401
        import requests  # noqa: F401
        return
    except ImportError:
        pass
    candidates = []
    configured = os.environ.get("PENGPAI_PYDEPS") or os.environ.get("PYTHONPATH", "")
    candidates.extend(Path(part) for part in configured.split(os.pathsep) if part)
    candidates.append(Path(tempfile.gettempdir()) / "pengpai-tools" / "pydeps")
    try:
        candidates.extend(sorted(Path(tempfile.gettempdir()).parent.glob("dsh-*/pengpai-tools/pydeps")))
    except OSError:
        pass
    for candidate in candidates:
        if (candidate / "requests").is_dir() and (candidate / "cryptography").is_dir():
            sys.path.insert(0, str(candidate))
            return


_ensure_deps()

from connection_cipher import ConnectionCipher  # noqa: E402
from connection_status import COMPUTER_TYPES, connection_status, public_device_id  # noqa: E402
from dfs_channel import (  # noqa: E402
    DFS_LOGICAL_SERVICE, DfsChannelServer, InvalidPeerChannel, PeerPortRequest,
    _validate_peer_channel, decode_peer_port_request, encode_channel, encode_proto,
)
from dfs_rpc_service import (  # noqa: E402
    DfsRpcService, PathInfo, SambaUserInfo, decode_npacket,
)
from diagnostic_fault import FaultWindow, fault_detail, forward_faults  # noqa: E402
from logical_control import REJECT_SERVICE, LogicalControlServer  # noqa: E402
from managed_storage import ManagedStorage  # noqa: E402
from netbus_frames import TransDataType, UnsupportedFrame, decode_message  # noqa: E402
from networking_sync import (  # noqa: E402
    PAYLOAD_MODULE, ChangeNotification, blob, receive_change_notification, uint,
)
from storage_trace import StorageTrace, TraceWindow, forward_traces, version_code  # noqa: E402


class DiagnosticTests(unittest.TestCase):
    def test_fault_detail_is_literal_and_sanitized(self):
        detail = fault_detail(ValueError("Invalid local storage directory"))
        self.assertEqual(detail["type"], "ValueError")
        self.assertEqual(detail["text"], "Invalid_local_storage_directory")
        secret = fault_detail(ValueError("token=abc password=hunter2 C:\\Users\\me\\phone"))
        self.assertEqual(secret, {"type": "ValueError"})
        for needle in ("token", "password", "hunter2", "Users"):
            self.assertNotIn(needle, repr(secret))

        try:
            raise ValueError("Invalid local storage directory") from OSError(5, "C:\\secret-path")
        except ValueError as error:
            chained = fault_detail(error)
        self.assertEqual(chained["type"], "ValueError")
        self.assertEqual(chained["cause"], "OSError")
        self.assertEqual(chained["errno"], 5)
        self.assertNotIn("secret-path", repr(chained))
        for frame in chained.get("stack", "").split("-"):
            self.assertFalse(frame.startswith("test_protocol_145_sync"), frame)

    def test_fault_window_dedupes_and_forwarding_is_ordered(self):
        window = FaultWindow()
        window.add("rpc_checksum", {"type": "ValueError"})
        window.add("rpc_checksum", {"type": "ValueError"})
        window.add("listener_exit", {"exit": 3})
        snapshot = window.snapshot()
        self.assertEqual([item["seq"] for item in snapshot], [1, 2])
        emitted = []
        last = forward_faults({"faults": snapshot}, 0,
                              lambda event, **values: emitted.append((event, values)))
        self.assertEqual(last, 2)
        self.assertEqual([event for event, _ in emitted], ["diagnostic_error", "diagnostic_error"])
        self.assertEqual(emitted[0][1], {"code": "rpc_checksum", "detail": {"type": "ValueError"}})
        self.assertEqual(forward_faults({"faults": snapshot}, last,
                                       lambda event, **values: emitted.append((event, values))), 2)
        self.assertEqual(len(emitted), 2)

    def test_storage_trace_is_bounded_and_redacted(self):
        window = TraceWindow()
        trace = StorageTrace(1, window)
        identity = SimpleNamespace(did="peer-did-that-must-not-leak", device_type=2)
        result = SimpleNamespace(peer_identity=identity)
        trace.authenticated(result, 2, {"osVersion": "OS2.0.123"})
        trace.begin_channel(DFS_LOGICAL_SERVICE)
        trace.note("backup_view", attempt=1, scope="own", phase="empty")
        trace.note("backup_view", attempt=1, scope="own", phase="empty")
        trace.note("backup_view", attempt=1, scope="own", phase="incomplete")
        trace.queued()
        events = list(window.events)
        stages = [event["stage"] for event in events]
        self.assertEqual(stages.count("backup_view"), 2)
        self.assertIn("dfs_requested", stages)
        self.assertIn("authenticated", stages)
        serialized = json.dumps(events)
        self.assertNotIn("peer-did-that-must-not-leak", serialized)
        self.assertIn(public_device_id("peer-did-that-must-not-leak"), serialized)
        self.assertEqual(version_code("OS2.0.123"), "OS2_0_123")
        self.assertEqual(version_code("OS2.0; token=abc"), "redacted")
        emitted = []
        last = forward_traces({"storageTrace": events}, 0,
                              lambda event, **values: emitted.append((event, values)))
        self.assertEqual(last, events[-1]["seq"])
        self.assertEqual(emitted[0][0], "storage_trace")
        for index in range(80):
            window.add({"link": 1, "stage": "probe", "index": index})
        self.assertEqual(len(window.events), 64)
        self.assertEqual(window.events[-1]["seq"], window.sequence)


class DfsChannelTests(unittest.TestCase):
    @staticmethod
    def _request(channel_id=5, trans=b"t" * 32, user=b"u" * 16, *, id_present=True):
        return PeerPortRequest(channel_id, 0, 0, trans, user, id_present=id_present)

    def test_channel_id_validation_reasons(self):
        cases = (
            (self._request(0, id_present=False), "missing_id"),
            (self._request(0), "zero_id"),
            (self._request(-2), "negative_id"),
            (self._request(0x80000000), "invalid_id"),
        )
        for request, reason in cases:
            with self.assertRaises(InvalidPeerChannel) as caught:
                _validate_peer_channel(request)
            self.assertEqual(caught.exception.reason, reason)
        self.assertFalse(decode_peer_port_request(b"").id_present)

    def test_retry_is_idempotent_and_conflict_is_scoped(self):
        ports = []
        server = DfsChannelServer(11, lambda request: ports.append(request) or 40000)
        first = self._request()
        self.assertEqual(len(server._port_request(first)), 1)
        self.assertEqual(len(ports), 1)
        self.assertEqual(server._port_request(self._request()), [])
        self.assertEqual(len(ports), 1)
        with self.assertRaises(InvalidPeerChannel) as caught:
            server._port_request(self._request(channel_id=6))
        self.assertEqual(caught.exception.reason, "changed_id")
        with self.assertRaises(InvalidPeerChannel) as caught:
            server._port_request(self._request(trans=b"x" * 32))
        self.assertEqual(caught.exception.reason, "binding_mismatch")
        self.assertEqual(len(ports), 1)

        other = DfsChannelServer(12, lambda request: ports.append(request) or 40001)
        other._port_request(first)
        with self.assertRaises(InvalidPeerChannel) as caught:
            other._port_request(self._request(user=b"v" * 16))
        self.assertEqual(caught.exception.reason, "binding_mismatch")

    def test_zero_quick_route_waits_for_regular_channel_id(self):
        ports = []
        server = DfsChannelServer(13, lambda request: ports.append(request) or 40002)
        quick = encode_proto("RequestOfPeerPort", {
            "client_channel_id": 0, "trans_key": b"t" * 32, "user_security_key": b"u" * 16,
        })
        user_info = encode_proto("UserInfo", {"quick_peer_port_wire": quick})
        reply = server.accept_logical({"service_name": DFS_LOGICAL_SERVICE, "private_data": user_info}, object())
        self.assertIsInstance(reply, bytes)
        self.assertIsNotNone(server.pending_quick_port)
        self.assertIsNone(server.peer_port_request)
        self.assertEqual(ports, [])
        self.assertEqual(server.drain_outbound(), [])

        ordinary = encode_channel(2, encode_proto("RequestOfPeerPort", {
            "client_channel_id": 9, "unknown_2": 1, "connection_id": 2,
            "trans_key": b"t" * 32, "user_security_key": b"u" * 16,
        }))
        outbound = server.receive(ordinary)
        self.assertEqual(len(outbound), 1)
        self.assertIsNone(server.pending_quick_port)
        self.assertEqual(server.peer_port_request.client_channel_id, 9)
        self.assertEqual(len(ports), 1)


class LogicalControlTests(unittest.TestCase):
    def test_reject_service_returns_encrypted_status_without_raising(self):
        key = b"k" * 32
        server = LogicalControlServer(
            lambda *args, **kwargs: None, "peer", 2,
            accept_service=lambda request, auth: REJECT_SERVICE,
            peer_confirm_services=())
        server.cipher = ConnectionCipher(key)
        server.trusted = True
        server.request = {"service_name": "00150323"}
        server.auth_result = object()
        server._check_header({"local_id": 3, "remote_id": 1, "logical_connection_id": 7})
        replies = server._accept_pending()
        self.assertEqual(len(replies), 1)
        self.assertEqual(replies[0][0], int(TransDataType.LOGICAL))
        self.assertEqual(server.state, "closed")
        self.assertFalse(server.service_accepted)
        outer = decode_message("MiConnectFrame", replies[0][1])
        entry = outer["v0"]["logical"][0]
        self.assertTrue(entry["encrypted"])
        inner = decode_message("LogiConnInnerFrame", server.cipher.decrypt(entry["inner_wire"]))
        self.assertEqual(inner, {"frame_type": 2, "response": {"status": 1}})


class RpcChecksumTests(unittest.TestCase):
    PEER = "A1B2C3D4"
    PATH = "/XiaomiStorage/XiaomiStorage/.AllBackup/20260101_010203/photo.bak"

    def _rpc(self, provider, faults=None):
        smb = SambaUserInfo("u1", "p1", 1445, "XiaomiStorage", ("XiaomiStorage",))
        return DfsRpcService(
            "NASDEV01", smb,
            lambda peer: [PathInfo(0, "XiaomiStorage", "/XiaomiStorage/XiaomiStorage", 1, 1)],
            expected_peer_device_id=self.PEER,
            on_fault=None if faults is None else (lambda stage, detail: faults.append((stage, detail))),
            checksum_provider=provider,
        )

    @staticmethod
    def _call(rpc, method, params, request_id):
        raw = json.dumps({"jsonrpc": "2.0", "id": request_id, "method": method, "params": params}).encode()
        return [json.loads(item) for item in rpc.handle_json(raw)]

    @staticmethod
    def _wait_checksum(rpc, limit=400):
        for _ in range(limit):
            replies = rpc.poll_checksum("data")
            if replies:
                return json.loads(decode_npacket(replies[0]).payload)
            time.sleep(0.01)
        return None

    def test_async_rejected_busy_and_async_digest_reply(self):
        gate = threading.Event()
        faults = []
        rpc = self._rpc(lambda peer, path, cancelled: (gate.wait(5), "a" * 32)[1], faults)
        async_reply = self._call(rpc, "distributedfile.getFileMd5Async", [self.PEER, self.PATH, "req-1"], 1)
        self.assertEqual(async_reply[0]["error"]["code"], -32601)
        self.assertEqual(async_reply[0]["error"]["message"], "Use getFileMd5")
        self.assertIsNone(rpc._checksum)

        invalid = self._call(rpc, "distributedfile.getFileMd5", ["nothex", self.PATH], 2)
        self.assertEqual(invalid[0]["error"]["code"], -32602)
        self.assertEqual(rpc.peer_device_id, self.PEER)

        self.assertEqual(self._call(rpc, "distributedfile.getFileMd5", [self.PEER, self.PATH], 3), [])
        self.assertIsNotNone(rpc._checksum)
        busy = self._call(rpc, "distributedfile.getFileMd5", [self.PEER, self.PATH], 4)
        self.assertEqual(busy[0]["error"]["code"], -32603)
        self.assertEqual(busy[0]["error"]["message"], "Checksum busy")

        gate.set()
        reply = self._wait_checksum(rpc)
        self.assertEqual(reply, {"jsonrpc": "2.0", "id": 3, "result": "a" * 32})
        self.assertIsNone(rpc._checksum)
        self.assertEqual(rpc.poll_checksum("data"), [])

    def test_folder_monitor_and_checksum_faults_are_sanitized(self):
        faults = []
        rpc = self._rpc(lambda peer, path, cancelled: "a" * 32, faults)
        accepted = self._call(rpc, "distributedfile.sendCustomRequest",
                              [self.PEER, "android_type_monitor_folder", "1"], 1)
        self.assertEqual(accepted[0]["result"], -1)
        rejected = self._call(rpc, "distributedfile.sendCustomRequest",
                              [self.PEER, "android_type_monitor_folder", 123], 2)
        self.assertEqual(rejected[0]["error"]["code"], -32602)
        stage, detail = faults[-1]
        self.assertEqual(stage, "rpc_unknown")
        self.assertEqual(detail["text"], "Unsupported_folder_monitoring")
        self.assertNotIn("123", repr(detail))

        failing = self._rpc(lambda peer, path, cancelled: (_ for _ in ()).throw(
            RuntimeError("secret=/etc/passwd token=abc")), faults)
        self.assertEqual(self._call(failing, "distributedfile.getFileMd5", [self.PEER, self.PATH], 7), [])
        error = self._wait_checksum(failing)
        self.assertEqual(error["error"]["code"], -32603)
        self.assertEqual(error["error"]["message"], "Checksum unavailable")
        self.assertEqual(error["id"], 7)
        stage, detail = faults[-1]
        self.assertEqual(stage, "rpc_checksum")
        self.assertEqual(detail["type"], "RuntimeError")
        self.assertEqual(detail["rpc"], -32603)
        self.assertNotIn("text", detail)
        for needle in ("secret", "passwd", "token"):
            self.assertNotIn(needle, repr(detail))

        bad_digest = self._rpc(lambda peer, path, cancelled: "not-a-digest", faults)
        self.assertEqual(self._call(bad_digest, "distributedfile.getFileMd5", [self.PEER, self.PATH], 8), [])
        error = self._wait_checksum(bad_digest)
        self.assertEqual(error["error"]["code"], -32603)
        self.assertNotIn("not-a-digest", repr(faults[-1]))


class ConnectionStatusTests(unittest.TestCase):
    @staticmethod
    def _peer(kind, *, trusted=True, peer_type=None, did="peer-did", state="synced"):
        identity = SimpleNamespace(did=did, device_type=kind)
        control = SimpleNamespace(trusted=True, auth_result=SimpleNamespace(peer_identity=identity))
        session = SimpleNamespace(
            physical=SimpleNamespace(state=state), trusted=trusted,
            logical={"c1": control} if trusted else {}, peer_type=kind if peer_type is None else peer_type,
            peer_ip="192.0.2.10",
            device_metadata={"model": "M", "osVersion": "OS2.0.1", "secret": "must-not-appear"},
        )
        return SimpleNamespace(last_seen=0.0, session=session)

    def test_pc_peers_leave_phone_list_but_are_reported(self):
        status = connection_status({"pc": self._peer(4)}, 1.0, 1000.0)
        self.assertEqual(status["devices"], [])
        self.assertEqual(status["state"], "waiting")
        self.assertFalse(status["authenticated"])
        self.assertEqual(status["peerTypes"], [4])
        self.assertEqual(status["computerIds"], [public_device_id("peer-did")])
        for kind in COMPUTER_TYPES:
            self.assertIn(kind, COMPUTER_TYPES)

        phone = connection_status({"phone": self._peer(2, did="phone-did")}, 1.0, 1000.0)
        self.assertEqual(phone["state"], "connected")
        self.assertTrue(phone["authenticated"])
        self.assertEqual(phone["devices"][0]["id"], public_device_id("phone-did"))
        self.assertNotIn("secret", phone["devices"][0])
        self.assertNotIn("computerIds", phone)

    def test_pc_handshake_does_not_show_authenticating(self):
        pc_waiting = connection_status({"pc": self._peer(4, trusted=False, peer_type=4)}, 1.0, 1000.0)
        self.assertEqual(pc_waiting["state"], "waiting")
        self.assertFalse(pc_waiting["authenticated"])
        self.assertEqual(pc_waiting["devices"], [])
        phone_waiting = connection_status({"phone": self._peer(2, trusted=False, peer_type=2)}, 1.0, 1000.0)
        self.assertEqual(phone_waiting["state"], "authenticating")


class NetworkingSyncTests(unittest.TestCase):
    @staticmethod
    def _payload(notify):
        return bytes([PAYLOAD_MODULE]) + uint(1, 3) + blob(7, notify)

    def test_unknown_change_kind_is_forward_compatible(self):
        notify = uint(1, 9) + uint(2, 1) + blob(3, b"x") + uint(8, 1)
        result = receive_change_notification(self._payload(notify))
        self.assertEqual(result, ChangeNotification(None))

    def test_known_kind_inconsistency_is_still_rejected(self):
        inconsistent = uint(1, 1) + blob(5, b"x") + blob(6, b"y")
        with self.assertRaises(UnsupportedFrame):
            receive_change_notification(self._payload(inconsistent))
        unknown_without_extension = uint(1, 9) + uint(2, 1) + blob(3, b"x")
        with self.assertRaises(UnsupportedFrame):
            receive_change_notification(self._payload(unknown_without_extension))


class ManagedStorageTests(unittest.TestCase):
    ACCOUNT_KEY = "test-account-key"
    DEVICE_ID = "a1b2c3d4e5f6"
    STAMP = "20260101_010203"

    def setUp(self):
        self._previous_probe = os.environ.get("PENGPAI_SMB_PROBE")
        os.environ["PENGPAI_SMB_PROBE"] = "off"
        # tempfile.mkdtemp creates an owner-inaccessible 0o700 directory on
        # Windows CPython 3.12; use an explicitly created scratch directory.
        self.base = (Path(tempfile.gettempdir()) / "pengpai-145-sync-tests" /
                     ("%d-%d" % (os.getpid(), time.time_ns())))
        self.base.mkdir(parents=True)
        self.root = self.base / "XiaomiStorage"
        self.root.mkdir()
        config = self.base / "storage.json"
        config.write_text(json.dumps({
            "accountKey": self.ACCOUNT_KEY, "user": "u1", "password": "p1", "port": 1445,
            "share": "XiaomiStorage", "directory": self.root.name,
            "localRoot": str(self.root), "enabled": True,
        }), encoding="utf-8")
        self.storage = ManagedStorage(config, self.ACCOUNT_KEY)
        self.device_root = self.storage.ensure_device_root(self.DEVICE_ID)
        self.backup = self.device_root / ".AllBackup" / self.STAMP
        self.backup.mkdir(parents=True)

    def tearDown(self):
        if self._previous_probe is None:
            os.environ.pop("PENGPAI_SMB_PROBE", None)
        else:
            os.environ["PENGPAI_SMB_PROBE"] = self._previous_probe
        shutil.rmtree(self.base, ignore_errors=True)

    def _phone(self, target):
        return self.storage.dfs_root + "/" + target.relative_to(self.root).as_posix()

    def _remove(self, target):
        return self.storage.remove_backup_metadata("peer", self._phone(target), device_id=self.DEVICE_ID)

    def test_metadata_cleanup_refuses_live_payloads_and_finished_markers(self):
        payload = self.backup / "photo.bak"
        payload.write_bytes(b"partial-data")
        with self.assertRaisesRegex(ValueError, "Backup payload cleanup refused"):
            self._remove(payload)
        self.assertTrue(payload.exists())
        archive = self.backup / "photo.zip"
        archive.write_bytes(b"PK-not-empty")
        with self.assertRaisesRegex(ValueError, "Backup archive cleanup refused"):
            self._remove(archive)
        self.assertTrue(archive.exists())
        end = self.backup / "end"
        end.write_bytes(b"1")
        with self.assertRaisesRegex(ValueError, "Backup end marker cleanup refused"):
            self._remove(end)
        self.assertTrue(end.exists())
        with self.assertRaisesRegex(ValueError, "Backup directory cleanup refused"):
            self._remove(self.backup)
        self.assertTrue(self.backup.is_dir())

        descriptor = self.backup / "descript.xml"
        descriptor.write_bytes(b"<descriptor/>")
        with self.assertRaisesRegex(ValueError, "Cannot replace a finished backup descriptor"):
            self._remove(descriptor)
        self.assertTrue(descriptor.exists())
        end.unlink()
        self._remove(descriptor)
        self.assertFalse(descriptor.exists())

        empty = self.backup / "empty.bak"
        empty.write_bytes(b"")
        self._remove(empty)
        self.assertFalse(empty.exists())

        restoring = self.backup / "restoring"
        restoring.write_bytes(b"in-progress")
        with self.assertRaisesRegex(ValueError, "Invalid backup metadata"):
            self._remove(restoring)
        outside = self.backup / "notes.txt"
        outside.write_bytes(b"x")
        with self.assertRaisesRegex(ValueError, "Unexpected backup metadata path"):
            self._remove(outside)
        # An already absent metadata file is clean.
        self._remove(self.backup / "missing.bak")

    def test_file_md5_streams_windows_fallback_and_checks_cancellation(self):
        target = self.backup / "photo.bak"
        content = b"0123456789abcdef" * 131072  # 2 MiB: crosses the 1 MiB read block.
        target.write_bytes(content)
        digest = self.storage.file_md5("peer", self._phone(target), threading.Event(), device_id=self.DEVICE_ID)
        self.assertEqual(digest, hashlib.md5(content, usedforsecurity=False).hexdigest())
        cancelled = threading.Event()
        cancelled.set()
        with self.assertRaisesRegex(ValueError, "Checksum cancelled"):
            self.storage.file_md5("peer", self._phone(target), cancelled, device_id=self.DEVICE_ID)
        with self.assertRaisesRegex(ValueError, "Unexpected backup metadata path"):
            self.storage.file_md5("peer", self._phone(self.device_root / "notes.txt"),
                                  threading.Event(), device_id=self.DEVICE_ID)

    def test_backup_view_is_bounded_and_metadata_only(self):
        self.assertEqual(ManagedStorage._backup_view(self.base / "absent"), "missing")
        view = self.base / "view"
        view.mkdir()
        self.assertEqual(ManagedStorage._backup_view(view), "empty")
        folder = view / self.STAMP
        folder.mkdir()
        self.assertEqual(ManagedStorage._backup_view(view), "incomplete")
        (folder / "descript.xml").write_bytes(b"<descriptor/>")
        self.assertEqual(ManagedStorage._backup_view(view), "descriptor")
        hidden = view / ".hidden"
        hidden.mkdir()
        self.assertEqual(ManagedStorage._backup_view(view), "descriptor")
        crowded = self.base / "crowded"
        crowded.mkdir()
        for index in range(33):
            (crowded / ("d%02d" % index)).mkdir()
        self.assertEqual(ManagedStorage._backup_view(crowded), "unknown")

    def test_path_info_uses_windows_disk_usage(self):
        infos = self.storage.path_info("peer", device_id=self.DEVICE_ID)
        self.assertEqual(len(infos), 1)
        self.assertTrue(infos[0].absolute_path.startswith(self.storage.dfs_root + "/"))
        self.assertEqual(infos[0].absolute_path, self._phone(self.device_root))
        self.assertGreater(infos[0].total_size, 0)
        self.assertGreaterEqual(infos[0].available_size, 0)


if __name__ == "__main__":
    unittest.main()
