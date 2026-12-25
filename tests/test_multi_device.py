"""Multi-phone protocol regression tests (synthetic identities, loopback only).

Run from the workspace root::

    python -m unittest discover -s tests -p "test_multi_device.py" -v

Covers the peer/logical/DFS concurrency bounds, real loopback peer-table
admission, per-device DFS channel storage routing and multi-device connection
status. No real Xiaomi account, certificate, phone or SMB daemon is used.
"""
from __future__ import annotations

import base64
import contextlib
import hashlib
import json
import os
from pathlib import Path
import shutil
import socket
import struct
import sys
import tempfile
import threading
import time
from types import SimpleNamespace
import unittest
from unittest import mock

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

from concurrency_limits import (  # noqa: E402
    DEFAULT_MAX_DFS_CHANNELS, DEFAULT_MAX_PEERS, DEFAULT_MAX_STREAMS_PER_PEER,
    MAX_MAX_DFS_CHANNELS, MAX_MAX_PEERS, MAX_MAX_STREAMS_PER_PEER,
    max_dfs_channels, max_peers, max_streams_per_peer,
)
from connection_status import connection_status, public_device_id  # noqa: E402
from dfs_channel import PeerPortRequest  # noqa: E402
from dfs_rpc_service import decode_npacket, encode_npacket  # noqa: E402
from dfs_runtime import DfsRuntime  # noqa: E402
from managed_storage import ManagedStorage, backup_device_directory_name  # noqa: E402
from native_udp_server import NativeSession, serve  # noqa: E402
from netbus_frames import UnsupportedFrame, encode_message  # noqa: E402


LIMIT_ENV = ("PENGPAI_MAX_PHONES", "PENGPAI_MAX_STREAMS_PER_PEER", "PENGPAI_MAX_DFS_CHANNELS")
DEVICE_INFO = {
    "device_id": b"01020304", "has_account": True, "account_id": b"AB",
    "device_type": 20, "name": "Synthetic NAS", "os_version": "test",
}


@contextlib.contextmanager
def patched_env(**values):
    with mock.patch.dict(os.environ, {}, clear=False) as environment:
        for key, value in values.items():
            if value is None:
                environment.pop(key, None)
            else:
                environment[key] = value
        yield


def _scratch(name):
    base = (Path(tempfile.gettempdir()) / "pengpai-multi-device-tests" /
            ("%d-%d-%s" % (os.getpid(), time.time_ns(), name)))
    base.mkdir(parents=True)
    return base


def _identity(prefix, label):
    """Return (DID, public peer short id, storage device id) for one phone."""
    raw = prefix + label.encode("ascii")
    did = base64.urlsafe_b64encode(raw).decode("ascii").rstrip("=")
    short = prefix.hex().upper()
    return did, short, public_device_id(did)


def _auth(did):
    return SimpleNamespace(peer_identity=SimpleNamespace(did=did))


class ConcurrencyLimitTests(unittest.TestCase):
    def test_defaults_raise_every_hidden_single_phone_bound(self):
        with patched_env(**{key: None for key in LIMIT_ENV}):
            self.assertEqual(max_peers(), 16)
            self.assertEqual(max_streams_per_peer(), 16)
            self.assertEqual(max_dfs_channels(), 32)
            self.assertEqual((DEFAULT_MAX_PEERS, DEFAULT_MAX_STREAMS_PER_PEER,
                              DEFAULT_MAX_DFS_CHANNELS), (16, 16, 32))
            self.assertGreater(DEFAULT_MAX_PEERS, 8)
            self.assertGreater(DEFAULT_MAX_STREAMS_PER_PEER, 8)
            self.assertGreater(DEFAULT_MAX_DFS_CHANNELS, 8)

    def test_environment_overrides_are_accepted_and_bounded(self):
        with patched_env(PENGPAI_MAX_PHONES="24", PENGPAI_MAX_STREAMS_PER_PEER="12",
                         PENGPAI_MAX_DFS_CHANNELS="48"):
            self.assertEqual((max_peers(), max_streams_per_peer(), max_dfs_channels()), (24, 12, 48))
        for raw, expected in (("0", 1), ("-3", 1), ("999", MAX_MAX_PEERS),
                              ("not-a-number", DEFAULT_MAX_PEERS), ("", DEFAULT_MAX_PEERS)):
            with self.subTest(env="PENGPAI_MAX_PHONES", raw=raw):
                with patched_env(PENGPAI_MAX_PHONES=raw):
                    self.assertEqual(max_peers(), expected)
        for raw, expected in (("0", 1), ("-3", 1), ("999", MAX_MAX_STREAMS_PER_PEER),
                              ("nonsense", DEFAULT_MAX_STREAMS_PER_PEER)):
            with self.subTest(env="PENGPAI_MAX_STREAMS_PER_PEER", raw=raw):
                with patched_env(PENGPAI_MAX_STREAMS_PER_PEER=raw):
                    self.assertEqual(max_streams_per_peer(), expected)
        for raw, expected in (("0", 1), ("-3", 1), ("999", MAX_MAX_DFS_CHANNELS),
                              ("nonsense", DEFAULT_MAX_DFS_CHANNELS)):
            with self.subTest(env="PENGPAI_MAX_DFS_CHANNELS", raw=raw):
                with patched_env(PENGPAI_MAX_DFS_CHANNELS=raw):
                    self.assertEqual(max_dfs_channels(), expected)


class PeerTableTests(unittest.TestCase):
    """Start the real UDP/KCP serve loop; peers use distinct loopback ports."""

    def setUp(self):
        self.base = _scratch("peers")

    def tearDown(self):
        shutil.rmtree(self.base, ignore_errors=True)

    @staticmethod
    def _events(path):
        rows = []
        try:
            lines = path.read_text(encoding="utf-8").splitlines()
        except OSError:
            return rows
        for line in lines:
            try:
                rows.append(json.loads(line))
            except json.JSONDecodeError:
                continue  # The server may be appending the last line.
        return rows

    @staticmethod
    def _wait(predicate, timeout=10):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if predicate():
                return True
            time.sleep(0.05)
        return False

    def _run(self, name, senders, *, expected, environment):
        event_path = self.base / (name + ".jsonl")
        stop_path = self.base / (name + ".stop")
        failures = []

        def factory():
            return NativeSession(dict(DEVICE_INFO), lambda *args, **kwargs: None, lambda: {})

        def target():
            try:
                serve("127.0.0.1", 0, factory, event_path, duration=0, stop_file=stop_path)
            except BaseException as error:  # Surface serve-thread bugs in the test result.
                failures.append(error)

        thread = threading.Thread(target=target, daemon=True, name="multi-device-" + name)
        with patched_env(**environment):
            thread.start()
            try:
                self.assertTrue(self._wait(lambda: any(row.get("event") == "listener_started"
                                                       for row in self._events(event_path))),
                                "listener did not start")
                listener = next(row for row in self._events(event_path)
                                if row.get("event") == "listener_started")
                port = listener["port"]
                # KCP PUSH sn=0 carrying only the first two bytes of a mesh
                # header. KCP delivers the message; MeshDecoder buffers the
                # incomplete frame without error, so the peer stays admitted.
                packet = (struct.pack("<IBBHIIII", 0x12345678, 81, 0, 0, 0, 0, 0, 2)
                          + b"\x09\x04")
                for _ in range(3):
                    for sender in senders:
                        sender.sendto(packet, ("127.0.0.1", port))
                    time.sleep(0.05)
                self.assertTrue(self._wait(
                    lambda: len([row for row in self._events(event_path)
                                 if row.get("event") == "peer_started"]) >= expected),
                    "only %d of %d distinct peers were admitted" % (
                        len([row for row in self._events(event_path)
                             if row.get("event") == "peer_started"]), expected))
                time.sleep(0.25)
                stop_path.write_text("stop", encoding="ascii")
                thread.join(timeout=6)
                self.assertFalse(thread.is_alive(), "serve did not stop")
            finally:
                if not stop_path.exists():
                    stop_path.write_text("stop", encoding="ascii")
                thread.join(timeout=6)
                for sender in senders:
                    sender.close()
        self.assertFalse(failures, failures)
        rows = self._events(event_path)
        started_rows = [row for row in rows if row.get("event") == "peer_started"]
        self.assertEqual(len(started_rows), expected)
        stopped = next(row for row in rows if row.get("event") == "listener_stopped")
        self.assertEqual(stopped["remaining_peers"], expected)
        self.assertFalse([row for row in rows if row.get("event") == "protocol_rejected"], rows)

    def test_default_peer_table_holds_twelve_distinct_phones_simultaneously(self):
        senders = []
        for _ in range(12):
            sender = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
            sender.bind(("127.0.0.1", 0))
            senders.append(sender)
        self._run("default", senders, expected=12,
                  environment={key: None for key in LIMIT_ENV})

    def test_phone_override_caps_admission_and_stays_alive(self):
        senders = []
        for _ in range(12):
            sender = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
            sender.bind(("127.0.0.1", 0))
            senders.append(sender)
        self._run("override", senders, expected=10,
                  environment={key: None for key in LIMIT_ENV} | {"PENGPAI_MAX_PHONES": "10"})


class LogicalStreamLimitTests(unittest.TestCase):
    """Exercise NativeSession.receive's per-peer stream table directly."""

    @staticmethod
    def _session():
        session = NativeSession(dict(DEVICE_INFO), lambda *args, **kwargs: None, lambda: {})
        session.physical.state = "synced"
        return session

    @staticmethod
    def _fill(session, count):
        # Disconnect frames never authenticate anything; these stand in only
        # for already-established logical table entries.
        for index in range(1, count + 1):
            session.logical[index] = SimpleNamespace(local_net_id=index, trusted=False)

    @staticmethod
    def _disconnect(session, stream):
        inner = encode_message("LogiConnInnerFrame", {"frame_type": 4, "disconnect": {"status": 0}})
        payload = encode_message("MiConnectFrame", {"v0": {"logical": [{
            "local_id": stream, "remote_id": 0, "logical_connection_id": 7,
            "inner_wire": inner,
        }]}})
        return session.receive(2, payload)

    def test_ninth_stream_is_accepted_per_phone_with_default_limit(self):
        with patched_env(**{key: None for key in LIMIT_ENV}):
            first, second = self._session(), self._session()
        self.assertEqual((first.max_streams, second.max_streams), (16, 16))
        self._fill(first, 8)
        self._fill(second, 8)
        # Old code rejected this at len(logical) >= 8. Each transport has its
        # own table, so using the ninth stream on one peer must not consume
        # or disconnect the other peer's allowance.
        self.assertEqual(self._disconnect(first, 9), [])
        self.assertEqual(len(first.logical), 8)
        self.assertEqual(first.state, "logical_closed")
        self.assertEqual(len(second.logical), 8)
        self.assertEqual(second.state, "await_sync")
        self.assertEqual(self._disconnect(second, 9), [])
        self.assertEqual(second.state, "logical_closed")
        self.assertEqual(len(second.logical), 8)

    def test_stream_limit_is_still_enforced_and_configurable(self):
        with patched_env(**{key: None for key in LIMIT_ENV}):
            session = self._session()
        self._fill(session, session.max_streams)
        with self.assertRaisesRegex(UnsupportedFrame, "Too many logical streams"):
            self._disconnect(session, session.max_streams + 1)
        self.assertEqual(len(session.logical), 16)

        with patched_env(PENGPAI_MAX_STREAMS_PER_PEER="3"):
            small = self._session()
        self.assertEqual(small.max_streams, 3)
        self._fill(small, 2)
        self.assertEqual(self._disconnect(small, 3), [])
        self._fill(small, 3)
        with self.assertRaisesRegex(UnsupportedFrame, "Too many logical streams"):
            self._disconnect(small, 4)
        self.assertEqual(len(small.logical), 3)


class MultiDeviceChannelTests(unittest.TestCase):
    ACCOUNT_KEY = "multi-device-test-account-key"
    STAMP = "20260101_010203"

    def setUp(self):
        self.previous_probe = os.environ.get("PENGPAI_SMB_PROBE")
        os.environ["PENGPAI_SMB_PROBE"] = "off"
        self.base = _scratch("channels")
        self.storage_root = self.base / "XiaomiStorage"
        self.storage_root.mkdir()
        self.config = self.base / "storage.json"
        self.config.write_text(json.dumps({
            "accountKey": self.ACCOUNT_KEY, "user": "u1", "password": "p1", "port": 1445,
            "share": "XiaomiStorage", "directory": self.storage_root.name,
            "localRoot": str(self.storage_root), "enabled": True,
        }), encoding="utf-8")
        self.saved_env = {key: os.environ.get(key) for key in LIMIT_ENV if key in os.environ}
        for key in LIMIT_ENV:
            os.environ.pop(key, None)
        self.runtimes = []

    def tearDown(self):
        for runtime in self.runtimes:
            runtime.close()
        if self.previous_probe is None:
            os.environ.pop("PENGPAI_SMB_PROBE", None)
        else:
            os.environ["PENGPAI_SMB_PROBE"] = self.previous_probe
        for key in LIMIT_ENV:
            os.environ.pop(key, None)
        os.environ.update(self.saved_env)
        shutil.rmtree(self.base, ignore_errors=True)

    def _runtime(self, name):
        directory = self.base / ("runtime-" + name)
        directory.mkdir()
        records = []
        runtime = DfsRuntime("127.0.0.1", "A1B2C3D4", directory,
                             lambda stage, **details: records.append((stage, details)),
                             storage_config=self.config, account_key=self.ACCOUNT_KEY)
        runtime.test_records = records
        self.runtimes.append(runtime)
        return runtime

    @staticmethod
    def _rpc(channel, method, params, request_id=1):
        raw = json.dumps({"jsonrpc": "2.0", "id": request_id, "method": method, "params": params}).encode()
        replies = channel.packet_handler(encode_npacket(raw), 0)
        assert isinstance(replies, list) and len(replies) == 1, replies
        message_id, wire = replies[0]
        assert message_id == 0
        return json.loads(decode_npacket(wire).payload.decode("utf-8"))

    def _exist(self, channel, short, path):
        return self._rpc(channel, "distributedfile.isExist", [short, path], request_id=2)

    def test_two_phones_get_independent_channels_and_backup_roots(self):
        runtime = self._runtime("default")
        storage = runtime.smb
        self.assertIsInstance(storage, ManagedStorage)
        did_a, short_a, dev_a = _identity(b"\x11\x22\x33\x44", "phone-a")
        did_b, short_b, dev_b = _identity(b"\x55\x66\x77\x88", "phone-b")
        self.assertNotEqual(dev_a, dev_b)
        self.assertNotEqual(short_a, short_b)
        # Same advertised model name must still produce two distinct roots.
        metadata = {"marketName": "Xiaomi 15"}
        channel_a = runtime.make_channel(_auth(did_a), "192.0.2.11", device_metadata=dict(metadata))
        channel_b = runtime.make_channel(_auth(did_b), "192.0.2.12", device_metadata=dict(metadata))
        self.assertEqual(len(runtime.channels), 2)
        self.assertNotEqual(channel_a.server_channel_id, channel_b.server_channel_id)
        self.assertEqual(runtime.channels[channel_a.server_channel_id], channel_a)
        self.assertEqual(runtime.channels[channel_b.server_channel_id], channel_b)
        self.assertEqual((channel_a.device_id, channel_b.device_id), (dev_a, dev_b))

        info_a = self._rpc(channel_a, "distributedfile.getPathInfo", [short_a])
        info_b = self._rpc(channel_b, "distributedfile.getPathInfo", [short_b])
        path_a = info_a["result"][0]["mAbsolutePath"]
        path_b = info_b["result"][0]["mAbsolutePath"]
        expected_a = storage.dfs_root + "/.guicang-devices/" + backup_device_directory_name("Xiaomi 15", dev_a)
        expected_b = storage.dfs_root + "/.guicang-devices/" + backup_device_directory_name("Xiaomi 15", dev_b)
        self.assertEqual(path_a, expected_a)
        self.assertEqual(path_b, expected_b)
        self.assertNotEqual(path_a, path_b)
        root_a = storage.device_root(dev_a)
        root_b = storage.device_root(dev_b)
        self.assertEqual(root_a.name, backup_device_directory_name("Xiaomi 15", dev_a))
        self.assertEqual(root_b.name, backup_device_directory_name("Xiaomi 15", dev_b))
        self.assertTrue(root_a.is_dir() and root_b.is_dir())
        self.assertNotEqual(root_a, root_b)
        # A path lookup for a different device id cannot select the other root.
        self.assertEqual(storage.path_info("peer", device_id=dev_a)[0].absolute_path, path_a)
        self.assertEqual(storage.path_info("peer", device_id=dev_b)[0].absolute_path, path_b)

        backup_a = root_a / ".AllBackup" / self.STAMP
        backup_b = root_b / ".AllBackup" / self.STAMP
        backup_a.mkdir(parents=True)
        backup_b.mkdir(parents=True)
        (backup_b / "only-b.bak").write_bytes(b"phone-b")
        phone_path = lambda target: storage.dfs_root + "/" + target.relative_to(storage.root).as_posix()

        reply_a = self._exist(channel_a, short_a, phone_path(backup_a))
        reply_b = self._exist(channel_b, short_b, phone_path(backup_b))
        self.assertEqual((reply_a.get("result"), reply_b.get("result")), (True, True))
        # Attribution comes only from lookups of a not-yet-existing backup
        # directory (existing-only lookups are ignored by design). Each
        # channel's evidence is keyed to its own DID-derived device id and
        # directory, so the two phones do not overwrite one another.
        missing_a = root_a / ".AllBackup" / "20260201_010203"
        missing_b = root_b / ".AllBackup" / "20260202_020304"
        self.assertFalse(missing_a.exists() or missing_b.exists())
        absent_a = self._exist(channel_a, short_a, phone_path(missing_a))
        absent_b = self._exist(channel_b, short_b, phone_path(missing_b))
        self.assertEqual((absent_a.get("result"), absent_b.get("result")), (False, False))
        key_a = hashlib.sha256(os.fsencode(missing_a)).hexdigest()[:24]
        key_b = hashlib.sha256(os.fsencode(missing_b)).hexdigest()[:24]
        self.assertEqual(runtime.backup_lookups.entries[key_a]["deviceIds"], [dev_a])
        self.assertEqual(runtime.backup_lookups.entries[key_b]["deviceIds"], [dev_b])
        self.assertNotIn(dev_b, runtime.backup_lookups.entries[key_a]["deviceIds"])
        # Phone A cannot probe phone B's backup directory through its own channel.
        denied = self._exist(channel_a, short_a, phone_path(backup_b))
        denied_missing = self._exist(channel_a, short_a, phone_path(missing_b))
        self.assertNotIn("result", denied)
        self.assertNotIn("result", denied_missing)
        self.assertEqual(denied["error"]["code"], -32603)
        self.assertEqual(denied["error"]["message"], "Filesystem lookup failed")
        # The attempt did not add phone A's id to phone B's attribution record.
        self.assertEqual(runtime.backup_lookups.entries[key_b]["deviceIds"], [dev_b])

        # Both channels can own their real ephemeral DFS data listener at the
        # same time. Releasing one closes only that channel's endpoint.
        port_a = channel_a.ready_port(PeerPortRequest(101, 0, 0, b"a" * 32, b"a" * 16))
        port_b = channel_b.ready_port(PeerPortRequest(102, 0, 0, b"b" * 32, b"b" * 16))
        self.assertNotEqual(port_a, port_b)
        endpoint_a = runtime.channel_endpoints[channel_a.server_channel_id][0]
        endpoint_b = runtime.channel_endpoints[channel_b.server_channel_id][0]
        self.assertEqual(endpoint_a.device_id, dev_a)
        self.assertEqual(endpoint_b.device_id, dev_b)
        self.assertEqual(runtime.endpoints, [endpoint_a, endpoint_b])

        runtime.release(channel_a)
        self.assertNotIn(channel_a.server_channel_id, runtime.channels)
        self.assertEqual(runtime.channels, {channel_b.server_channel_id: channel_b})
        self.assertTrue(endpoint_a.closed)
        self.assertFalse(endpoint_b.closed)
        self.assertNotIn(channel_a.server_channel_id, runtime.channel_endpoints)
        self.assertEqual(runtime.channel_endpoints[channel_b.server_channel_id], [endpoint_b])
        self.assertEqual(runtime.endpoints, [endpoint_b])
        self.assertIs(runtime.smb, storage)
        still_b = self._rpc(channel_b, "distributedfile.getPathInfo", [short_b])
        self.assertEqual(still_b["result"][0]["mAbsolutePath"], path_b)
        exists_b = self._exist(channel_b, short_b, phone_path(backup_b))
        self.assertEqual(exists_b.get("result"), True)

    def test_global_dfs_cap_counts_channels_across_phones_and_releases(self):
        os.environ["PENGPAI_MAX_DFS_CHANNELS"] = "3"
        runtime = self._runtime("small")
        self.assertEqual(runtime.max_channels, 3)
        identities = [_identity(bytes((base + index, 0, 0, index)), "phone") for index, base in enumerate((1, 2, 3, 4))]
        channels = [runtime.make_channel(_auth(identities[index][0]), "192.0.2.%d" % (index + 20))
                    for index in range(3)]
        self.assertEqual(len(runtime.channels), 3)
        with self.assertRaisesRegex(ValueError, "DFS is unavailable or at capacity"):
            runtime.make_channel(_auth(identities[3][0]), "192.0.2.23")
        self.assertEqual(len(runtime.channels), 3)
        runtime.release(channels[1])
        self.assertEqual(set(runtime.channels), {channels[0].server_channel_id, channels[2].server_channel_id})
        replacement = runtime.make_channel(_auth(identities[3][0]), "192.0.2.23")
        self.assertEqual(len(runtime.channels), 3)
        self.assertEqual(runtime.channels[replacement.server_channel_id], replacement)
        self.assertIn(channels[0].server_channel_id, runtime.channels)
        self.assertIn(channels[2].server_channel_id, runtime.channels)


class ConnectionStatusMultiDeviceTests(unittest.TestCase):
    @staticmethod
    def _peer(did, ip, *, kind=2, model="Xiaomi 15", state="synced", trusted=True, last_seen=0.0):
        identity = SimpleNamespace(did=did, device_type=kind)
        control = SimpleNamespace(trusted=True, auth_result=SimpleNamespace(peer_identity=identity))
        session = SimpleNamespace(
            physical=SimpleNamespace(state=state), trusted=trusted,
            logical={"c1": control} if trusted else {}, peer_type=kind, peer_ip=ip,
            device_metadata={"model": model, "osVersion": "OS2.0.1", "secret": "must-not-appear"},
        )
        return SimpleNamespace(last_seen=last_seen, session=session)

    def test_two_phones_are_listed_together_with_distinct_ids(self):
        peers = {
            ("127.0.0.1", ("192.0.2.11", 20001)): self._peer("did-phone-a", "192.0.2.11", model="Xiaomi 15"),
            ("127.0.0.1", ("192.0.2.12", 20002)): self._peer("did-phone-b", "192.0.2.12", model="Redmi K80"),
        }
        transfer = {}
        status = connection_status(peers, 10.0, 1000.0, transfer_peers=transfer)
        self.assertEqual(status["state"], "connected")
        self.assertTrue(status["authenticated"])
        self.assertEqual(len(status["devices"]), 2)
        by_id = {device["id"]: device for device in status["devices"]}
        self.assertEqual(set(by_id), {public_device_id("did-phone-a"), public_device_id("did-phone-b")})
        self.assertEqual(by_id[public_device_id("did-phone-a")]["model"], "Xiaomi 15")
        self.assertEqual(by_id[public_device_id("did-phone-b")]["model"], "Redmi K80")
        for device in status["devices"]:
            self.assertTrue(device["authenticated"])
            self.assertNotIn("secret", device)
        self.assertEqual(transfer[public_device_id("did-phone-a")], ["192.0.2.11"])
        self.assertEqual(transfer[public_device_id("did-phone-b")], ["192.0.2.12"])

    def test_one_untrusted_phone_does_not_hide_another_authenticated_phone(self):
        peers = {
            ("127.0.0.1", ("192.0.2.11", 20001)): self._peer("did-phone-a", "192.0.2.11"),
            ("127.0.0.1", ("192.0.2.12", 20002)): self._peer("did-phone-b", "192.0.2.12",
                                                              trusted=False),
        }
        status = connection_status(peers, 10.0, 1000.0)
        self.assertEqual(status["state"], "connected")
        self.assertEqual([device["id"] for device in status["devices"]],
                         [public_device_id("did-phone-a")])

    def test_reconnect_transport_from_same_phone_is_not_listed_twice(self):
        peers = {
            ("127.0.0.1", ("192.0.2.11", 20001)): self._peer("did-phone-a", "192.0.2.11",
                                                              model="Old metadata", last_seen=1.0),
            ("127.0.0.1", ("192.0.2.11", 20002)): self._peer("did-phone-a", "192.0.2.11",
                                                              model="Fresh metadata", last_seen=2.0),
            ("127.0.0.1", ("192.0.2.12", 20003)): self._peer("did-phone-b", "192.0.2.12", last_seen=1.5),
        }
        transfer = {}
        status = connection_status(peers, 10.0, 1000.0, transfer_peers=transfer)
        self.assertEqual(len(status["devices"]), 2)
        by_id = {device["id"]: device for device in status["devices"]}
        phone_a = by_id[public_device_id("did-phone-a")]
        self.assertEqual(phone_a["model"], "Fresh metadata")
        self.assertEqual(phone_a["lastSeen"], 992)
        self.assertEqual(transfer[public_device_id("did-phone-a")], ["192.0.2.11"])
        self.assertEqual(set(by_id), {public_device_id("did-phone-a"), public_device_id("did-phone-b")})


class ManagedStorageMultiDeviceTests(unittest.TestCase):
    def setUp(self):
        self.previous_probe = os.environ.get("PENGPAI_SMB_PROBE")
        os.environ["PENGPAI_SMB_PROBE"] = "off"
        self.base = _scratch("storage")
        self.root = self.base / "XiaomiStorage"
        self.root.mkdir()
        config = self.base / "storage.json"
        config.write_text(json.dumps({
            "accountKey": "key", "user": "u1", "password": "p1", "port": 1445,
            "share": "XiaomiStorage", "directory": self.root.name,
            "localRoot": str(self.root), "enabled": True,
        }), encoding="utf-8")
        self.storage = ManagedStorage(config, "key")

    def tearDown(self):
        if self.previous_probe is None:
            os.environ.pop("PENGPAI_SMB_PROBE", None)
        else:
            os.environ["PENGPAI_SMB_PROBE"] = self.previous_probe
        shutil.rmtree(self.base, ignore_errors=True)

    def test_two_xiaomi_device_ids_get_separate_directories_and_path_info(self):
        dev_a, dev_b = "a1b2c3d4e5f6", "0f1e2d3c4b5a"
        root_a = self.storage.ensure_device_root(dev_a, "Xiaomi 15")
        root_b = self.storage.ensure_device_root(dev_b, "Xiaomi 15")
        self.assertNotEqual(root_a, root_b)
        self.assertEqual(root_a.name, "Xiaomi 15--" + dev_a)
        self.assertEqual(root_b.name, "Xiaomi 15--" + dev_b)
        self.assertTrue(root_a.is_dir() and root_b.is_dir())
        (root_a / ".AllBackup" / "20260101_010203").mkdir(parents=True)
        (root_b / ".AllBackup" / "20260102_020304").mkdir(parents=True)
        info_a = self.storage.path_info("peer", device_id=dev_a, market_name="Xiaomi 15")
        info_b = self.storage.path_info("peer", device_id=dev_b, market_name="Xiaomi 15")
        self.assertTrue(info_a[0].absolute_path.endswith("/Xiaomi 15--" + dev_a))
        self.assertTrue(info_b[0].absolute_path.endswith("/Xiaomi 15--" + dev_b))
        self.assertNotEqual(info_a[0].absolute_path, info_b[0].absolute_path)
        # Existing found roots are reused for the same id even if the label changes.
        self.assertEqual(self.storage.ensure_device_root(dev_a, "Another Name"), root_a)
        # A path below the storage root but below the other phone's directory is refused.
        lookups = []
        target = root_b / ".AllBackup" / "20260102_020304"
        path = self.storage.dfs_root + "/" + target.relative_to(self.root).as_posix()
        self.assertTrue(self.storage.exists("peer", path, device_id=dev_b,
                                            observe_backup=lambda d, e: lookups.append((d, e))))
        self.assertEqual(lookups, [(target, True)])
        with self.assertRaisesRegex(ValueError, "Path outside phone backup directory"):
            self.storage.exists("peer", path, device_id=dev_a)
        with self.assertRaisesRegex(ValueError, "Invalid backup device ID"):
            self.storage.ensure_device_root("not-a-device")


if __name__ == "__main__":
    unittest.main()
