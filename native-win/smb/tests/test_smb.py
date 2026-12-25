#!/usr/bin/env python3
"""End-to-end tests for the unprivileged Windows SMB helper `pengpai-smbd`.

The server under test is the standalone Go executable in ../bin. The client
is the independent pure-Python `smbprotocol` implementation (installed into a
temp dir by setup_test_client.py, never shipped). Windows' own redirector is
not usable from this non-admin sandbox, see README "What was measured".

All data is synthetic and lives under %TEMP%\\pengpai-smb-test\\run-*.
"""
from __future__ import annotations

import argparse
import concurrent.futures
import hashlib
import importlib.metadata as importlib_metadata
import json
import logging
import os
import random
import shutil
import socket
import subprocess
import sys
import tempfile
import time
import traceback
import uuid
from contextlib import contextmanager
from pathlib import Path

HERE = Path(__file__).resolve().parent
SMB_DIR = HERE.parent
EXE = Path(os.environ.get("PENGPAI_SMBD_EXE", str(SMB_DIR / "bin" / "pengpai-smbd.exe")))
TOOLS = Path(os.environ.get("PENGPAI_TOOLS", str(Path(tempfile.gettempdir()) / "pengpai-tools")))
PYDEPS = Path(os.environ.get("PENGPAI_TEST_PYDEPS", str(TOOLS / "pydeps")))
if str(PYDEPS) not in sys.path:
    sys.path.insert(0, str(PYDEPS))

try:
    import smbclient  # noqa: E402
    import smbclient._pool as smb_pool  # noqa: E402
    import smbprotocol  # noqa: E402
    import smbprotocol.exceptions as smbex  # noqa: E402
    import spnego  # noqa: E402
    from smbprotocol import Dialects  # noqa: E402
    from smbprotocol.connection import Connection  # noqa: E402
    from smbprotocol.open import (  # noqa: E402
        CreateDisposition,
        CreateOptions,
        FileAttributes,
        FilePipePrinterAccessMask,
        ImpersonationLevel,
        Open,
        ShareAccess,
    )
    from smbprotocol.session import Session  # noqa: E402
    from smbprotocol.tree import TreeConnect  # noqa: E402
except Exception as exc:  # noqa: BLE001
    sys.stderr.write(
        "Test client dependencies are missing or broken: %r\n"
        "Run: python tests/setup_test_client.py\n" % (exc,)
    )
    raise SystemExit(2)

# pyspnego on Windows prefers SSPI, which refused arbitrary non-interactive
# credentials in this sandbox. Force its pure-Python NTLM implementation so the
# test exercises real NTLMv2 wire authentication against the Go server.
_ORIG_SPNEGO_CLIENT = spnego.client


def _spnego_client(*args, **kwargs):
    if kwargs.get("protocol") == "ntlm":
        kwargs["options"] = kwargs.get("options", spnego.NegotiateOptions.none) | spnego.NegotiateOptions.use_ntlm
    return _ORIG_SPNEGO_CLIENT(*args, **kwargs)


spnego.client = _spnego_client

# smbprotocol logs "socket aborted by peer (WSAESHUTDOWN)" at warning level when
# the server closes a connection after an auth failure or size check; that is
# the expected outcome there, so keep the test output clean.
logging.getLogger("smbprotocol").setLevel(logging.CRITICAL)
logging.getLogger("smbclient").setLevel(logging.CRITICAL)
logging.getLogger("spnego").setLevel(logging.CRITICAL)

USER = "pengpai"
PASSWORD = "SMB-Test-Passw0rd-7Qx9mK2v"
WRONG_PASSWORD = "Definitely-Wrong-Passw0rd-123"
WRONG_USER = "notpengpai"
SHARE = "XiaomiStorage"
DEVICE_ID = "aabbccddeeff"
MARKET = "小米 14"
DEVICE_DIR = f"{MARKET}--{DEVICE_ID}"


# --------------------------------------------------------------------------- #
# Small helpers
# --------------------------------------------------------------------------- #
def sha256(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def pkg_version(name: str) -> str:
    try:
        return importlib_metadata.version(name)
    except Exception:  # noqa: BLE001
        return "?"


def free_port(host: str = "127.0.0.1") -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
        s.bind((host, 0))
        return s.getsockname()[1]


def lan_ip() -> str | None:
    """Return this machine's primary non-loopback IPv4 address, if any."""
    try:
        s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        s.connect(("192.0.2.1", 80))  # UDP connect sends nothing
        ip = s.getsockname()[0]
        s.close()
        return None if ip.startswith("127.") or ip == "0.0.0.0" else ip
    except OSError:
        return None


def run_exe(args, *, timeout=30, stdin_text=None, env=None):
    full_env = os.environ.copy()
    if env:
        full_env.update(env)
    return subprocess.run(
        [str(EXE), *[str(a) for a in args]],
        input=stdin_text,
        capture_output=True,
        text=True,
        encoding="utf-8",
        errors="replace",
        timeout=timeout,
        env=full_env,
    )


def write_config(path, root, port, *, user=USER, password=PASSWORD, share=SHARE,
                 enabled=True, directory=None, extra=None):
    cfg = {
        "accountKey": "0" * 64,
        "directory": directory if directory is not None else Path(root).name,
        "enabled": enabled,
        "localRoot": str(root),
        "password": password,
        "port": port,
        "share": share,
        "user": user,
    }
    if extra:
        cfg.update(extra)
    Path(path).write_text(json.dumps(cfg, ensure_ascii=False), encoding="utf-8")
    return Path(path)


def sha_of_file(path) -> str:
    h = hashlib.sha256()
    with open(path, "rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


# --------------------------------------------------------------------------- #
# Server process fixture
# --------------------------------------------------------------------------- #
class RunningServer:
    """One pengpai-smbd process, started from a full argv."""

    def __init__(self, argv, work_dir, *, name="smbd", env=None, stdin_bootstrap=b""):
        self.argv = [str(a) for a in argv]
        self.work = Path(work_dir)
        self.work.mkdir(parents=True, exist_ok=True)
        self.name = name
        self.ready = self.work / f"{name}.ready.json"
        self.log = self.work / f"{name}.log"
        self.stdout_path = self.work / f"{name}.stdout.txt"
        self.stderr_path = self.work / f"{name}.stderr.txt"
        self._out = open(self.stdout_path, "w", encoding="utf-8")
        self._err = open(self.stderr_path, "w", encoding="utf-8")
        full_env = os.environ.copy()
        if env:
            full_env.update(env)
        self.proc = subprocess.Popen(
            self.argv, stdin=subprocess.PIPE, stdout=self._out, stderr=self._err,
            cwd=str(self.work), env=full_env,
        )
        if stdin_bootstrap:
            self.proc.stdin.write(stdin_bootstrap)
            self.proc.stdin.flush()
        self.state = None
        deadline = time.time() + 20
        while time.time() < deadline:
            if self.ready.exists():
                try:
                    self.state = json.loads(self.ready.read_text(encoding="utf-8"))
                    break
                except (OSError, ValueError):
                    pass
            if self.proc.poll() is not None:
                self._close()
                raise RuntimeError(
                    f"server exited rc={self.proc.returncode} before ready: {self.stderr_text()[-1000:]}"
                )
            time.sleep(0.05)
        if self.state is None:
            self.stop()
            raise RuntimeError(f"server did not become ready: {self.stderr_text()[-1000:]}")
        self.port = int(self.state["port"])

    # -- observation ------------------------------------------------------- #
    def stdout_text(self) -> str:
        try:
            return self.stdout_path.read_text(encoding="utf-8", errors="replace")
        except OSError:
            return ""

    def stderr_text(self) -> str:
        try:
            return self.stderr_path.read_text(encoding="utf-8", errors="replace")
        except OSError:
            return ""

    def logtext(self) -> str:
        try:
            return self.log.read_text(encoding="utf-8", errors="replace")
        except OSError:
            return ""

    # -- lifecycle --------------------------------------------------------- #
    def _close(self):
        for f in (self._out, self._err):
            try:
                f.close()
            except OSError:
                pass

    def stop(self, timeout=10) -> int:
        """Stop by closing stdin (the -exit-on-stdin-eof contract)."""
        if self.proc.poll() is None:
            try:
                self.proc.stdin.close()
            except (OSError, ValueError):
                pass
            try:
                self.proc.wait(timeout=timeout)
            except subprocess.TimeoutExpired:
                self.proc.kill()
                self.proc.wait(timeout=5)
        self._close()
        return self.proc.returncode

    def __enter__(self):
        return self

    def __exit__(self, *exc):
        self.stop()
        return False


def config_argv(cfg_path, *, listen=("127.0.0.1",), extra=(), ready=None, log=None, stdin_eof=True):
    argv = [str(EXE), "-config", str(cfg_path), "-ready-file", str(ready), "-log", str(log)]
    if stdin_eof:
        argv.append("-exit-on-stdin-eof")
    for item in listen:
        argv += ["-listen", item]
    argv += list(extra)
    return argv


def start_env(base_dir, *, name="smbd", listen=("127.0.0.1",), extra=(), port=None,
              root_name="storage", leaf="backups", password=PASSWORD, user=USER,
              share=SHARE, enabled=True, populate=True):
    """Create a private share root + storage-runtime.json and start the server."""
    base = Path(base_dir)
    base.mkdir(parents=True, exist_ok=True)
    root = base / root_name / leaf
    root.mkdir(parents=True, exist_ok=True)
    if populate:
        (root / "hello.txt").write_bytes(b"hello from pengpai-smbd\n")
    bind = "0.0.0.0" if any(x.startswith("0.0.0.0") for x in listen) else "127.0.0.1"
    port = port or free_port(bind)
    cfg = write_config(base / "storage-runtime.json", root, port, password=password, user=user,
                       share=share, enabled=enabled)
    work = base / "run"
    argv = config_argv(cfg, listen=listen, extra=extra, ready=work / f"{name}.ready.json",
                       log=work / f"{name}.log")
    srv = RunningServer(argv, work, name=name)
    return srv, root, cfg, base


# --------------------------------------------------------------------------- #
# SMB helpers
# --------------------------------------------------------------------------- #
def kw(port, *, user=USER, password=PASSWORD, **extra):
    out = dict(port=port, username=user, password=password, auth_protocol="ntlm", connection_timeout=10)
    out.update(extra)
    return out


def unc(host="127.0.0.1", share=SHARE):
    return rf"\\{host}\{share}"


def reset_cache():
    try:
        smbclient.reset_connection_cache(fail_on_error=False)
    except Exception:  # noqa: BLE001
        pass


def cached_connection(port, host="127.0.0.1"):
    return smb_pool._SMB_CONNECTIONS.get(f"{host.lower()}:{port}")


@contextmanager
def forced_dialect(dialect):
    """Make the smbprotocol high-level client offer exactly one dialect."""
    original = smb_pool.Connection

    class ForcedConnection(original):
        def connect(self, *args, **kwargs):
            kwargs["dialect"] = int(dialect)
            return super().connect(*args, **kwargs)

    smb_pool.Connection = ForcedConnection
    reset_cache()
    try:
        yield
    finally:
        reset_cache()
        smb_pool.Connection = original


@contextmanager
def raw_session(port):
    """A low-level SMB 2.1 connection with an NTLMv2 session (no tree yet)."""
    conn = Connection(uuid.uuid4(), "127.0.0.1", port, require_signing=True)
    conn.connect(dialect=int(Dialects.SMB_2_1_0), timeout=10)
    # smbprotocol 1.18 defaults require_encryption=True; this server does not
    # offer SMB3 encryption, so raw tests opt out explicitly.
    sess = Session(conn, username=USER, password=PASSWORD, require_encryption=False, auth_protocol="ntlm")
    sess.connect()
    try:
        yield conn, sess
    finally:
        try:
            conn.disconnect(close=True)
        except Exception:  # noqa: BLE001
            pass


def raw_tree(sess):
    tree = TreeConnect(sess, unc())
    tree.connect()
    return tree


def raw_create(tree, name, *, disposition=CreateDisposition.FILE_OPEN,
               access=FilePipePrinterAccessMask.GENERIC_READ,
               options=CreateOptions.FILE_NON_DIRECTORY_FILE):
    o = Open(tree, name)
    o.create(
        ImpersonationLevel.Impersonation,
        access,
        FileAttributes.FILE_ATTRIBUTE_NORMAL,
        ShareAccess.FILE_SHARE_READ | ShareAccess.FILE_SHARE_WRITE | ShareAccess.FILE_SHARE_DELETE,
        disposition,
        options,
    )
    return o


# --------------------------------------------------------------------------- #
# Test registry and bookkeeping
# --------------------------------------------------------------------------- #
CASES: list[tuple[str, str, callable]] = []


def case(name, group="main"):
    def deco(fn):
        CASES.append((name, group, fn))
        return fn
    return deco


class SkipTest(Exception):
    pass


CTX: dict = {}


def main_unc(sub=""):
    return unc() + (("\\" + sub) if sub else "")


def main_kw(**extra):
    return kw(CTX["port"], **extra)


# =========================================================================== #
# A. CLI and configuration validation (no listener stays up)
# =========================================================================== #
@case("version")
def t_version():
    r = run_exe(["-version"])
    assert r.returncode == 0, r.stderr
    assert "pengpai-smbd 0.1.0" in r.stdout
    assert "softwarity/smbserver v0.1.2" in r.stdout


def _plain_env(base):
    base = Path(base)
    root = base / "storage" / "backups"
    root.mkdir(parents=True, exist_ok=True)
    port = free_port()
    cfg = write_config(base / "storage-runtime.json", root, port)
    return root, port, cfg


@case("check_valid_config_reports_no_secret", "config")
def t_check_valid():
    base = CTX["run_dir"] / "check-valid"
    root, port, cfg = _plain_env(base)
    r = run_exe(["-config", cfg, "-check"])
    assert r.returncode == 0, r.stderr
    summary = json.loads(r.stdout)
    assert summary["state"] == "ok" and summary["version"] == "0.1.0"
    assert summary["root"] == str(root.resolve())
    assert summary["share"] == SHARE and summary["user"] == USER and summary["port"] == port
    assert summary["listen"] == [f"127.0.0.1:{port}"]
    assert summary["passwordSet"] is True and summary["passwordFrom"] == "config"
    assert PASSWORD not in r.stdout and PASSWORD not in r.stderr
    assert not (base / "run" / "smbd.ready.json").exists()


@case("check_does_not_bind_the_port", "config")
def t_check_no_bind():
    base = CTX["run_dir"] / "check-nobind"
    root, port, cfg = _plain_env(base)
    r = run_exe(["-config", cfg, "-check"])
    assert r.returncode == 0, r.stderr
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
        s.bind(("127.0.0.1", port))  # would fail if -check had bound it


@case("unknown_config_field_rejected", "config")
def t_unknown_field():
    base = CTX["run_dir"] / "unknown-field"
    root, port, cfg = _plain_env(base)
    cfg.write_text(json.dumps({"accountKey": "0" * 64, "directory": "backups", "enabled": True,
                               "localRoot": str(root), "password": PASSWORD, "port": port,
                               "share": SHARE, "user": USER, "extra": "not allowed"}), encoding="utf-8")
    r = run_exe(["-config", cfg, "-check"])
    assert r.returncode == 2, (r.returncode, r.stderr)
    assert "unknown field" in r.stderr.lower(), r.stderr
    assert PASSWORD not in r.stdout + r.stderr


@case("wrong_share_rejected", "config")
def t_wrong_share():
    base = CTX["run_dir"] / "wrong-share"
    root, port, cfg = _plain_env(base)
    write_config(cfg, root, port, share="OtherShare")
    r = run_exe(["-config", cfg, "-check"])
    assert r.returncode == 2 and "share must be" in r.stderr, (r.returncode, r.stderr)


@case("port_outside_1024_65535_rejected", "config")
def t_bad_port():
    base = CTX["run_dir"] / "bad-port"
    root, port, cfg = _plain_env(base)
    for bad in (80, 65536, -1, 0):
        write_config(cfg, root, bad)
        r = run_exe(["-config", cfg, "-check"])
        assert r.returncode == 2 and "port must be" in r.stderr, (bad, r.returncode, r.stderr)


@case("directory_not_basename_rejected", "config")
def t_directory_mismatch():
    base = CTX["run_dir"] / "directory-mismatch"
    root, port, cfg = _plain_env(base)
    write_config(cfg, root, port, directory="not-backups")
    r = run_exe(["-config", cfg, "-check"])
    assert r.returncode == 2 and "base name" in r.stderr, (r.returncode, r.stderr)


@case("serve_root_decouples_served_parent_from_logical_directory", "config")
def t_serve_root_validation():
    base = CTX["run_dir"] / "serve-root-config"
    parent = base / "share"
    root = parent / "Backup"
    root.mkdir(parents=True, exist_ok=True)
    port = free_port()
    cfg = write_config(base / "storage-runtime.json", root, port)
    # Serving the parent must still validate directory against logical root.
    r = run_exe(["-config", cfg, "-check", "-serve-root", str(parent)])
    assert r.returncode == 0, r.stderr
    summary = json.loads(r.stdout)
    assert summary["root"] == str(parent.resolve()), summary
    assert summary["localRoot"] == str(root.resolve()), summary
    # -root is the historical spelling of the same served-root override.
    r = run_exe(["-config", cfg, "-check", "-root", str(parent)])
    assert r.returncode == 0, r.stderr
    summary2 = json.loads(r.stdout)
    assert (summary2["root"], summary2["localRoot"]) == (summary["root"], summary["localRoot"])
    # Ambiguous duplicate overrides are refused.
    r = run_exe(["-config", cfg, "-check", "-root", str(parent), "-serve-root", str(parent)])
    assert r.returncode == 2 and "cannot both" in r.stderr, (r.returncode, r.stderr)
    # The export root must be the logical root or one of its ancestors.
    elsewhere = base / "elsewhere"
    elsewhere.mkdir(parents=True, exist_ok=True)
    r = run_exe(["-config", cfg, "-check", "-serve-root", str(elsewhere)])
    assert r.returncode == 2 and "does not contain" in r.stderr, (r.returncode, r.stderr)
    # A wrong logical directory cannot be hidden by an otherwise valid parent.
    write_config(cfg, root, port, directory="not-Backup")
    r = run_exe(["-config", cfg, "-check", "-serve-root", str(parent)])
    assert r.returncode == 2 and "base name" in r.stderr, (r.returncode, r.stderr)


@case("invalid_user_rejected", "config")
def t_invalid_user():
    base = CTX["run_dir"] / "bad-user"
    root, port, cfg = _plain_env(base)
    for bad in ("Pengpai", "peng pai", "peng/../pai", "", "a" * 200):
        write_config(cfg, root, port, user=bad)
        r = run_exe(["-config", cfg, "-check"])
        assert r.returncode == 2 and "user must match" in r.stderr, (bad, r.returncode, r.stderr)


@case("empty_password_rejected", "config")
def t_empty_password():
    base = CTX["run_dir"] / "empty-password"
    root, port, cfg = _plain_env(base)
    write_config(cfg, root, port, password="")
    r = run_exe(["-config", cfg, "-check"])
    assert r.returncode == 2 and "password is empty" in r.stderr, (r.returncode, r.stderr)


@case("enabled_false_exits_3_without_listening", "config")
def t_enabled_false():
    base = CTX["run_dir"] / "disabled"
    root, port, cfg = _plain_env(base)
    write_config(cfg, root, port, enabled=False)
    r = run_exe(["-config", cfg, "-check"])
    assert r.returncode == 3 and "disabled" in r.stderr, (r.returncode, r.stderr)
    r = run_exe(["-config", cfg, "-listen", "127.0.0.1"], stdin_text="")
    assert r.returncode == 3 and "disabled" in r.stderr, (r.returncode, r.stderr)
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
        s.bind(("127.0.0.1", port))


@case("missing_root_rejected_without_create_root", "config")
def t_missing_root():
    base = CTX["run_dir"] / "missing-root"
    base.mkdir(parents=True)
    root = base / "storage" / "backups"
    port = free_port()
    cfg = write_config(base / "storage-runtime.json", root, port)
    r = run_exe(["-config", cfg, "-check"])
    assert r.returncode == 2 and "root" in r.stderr, (r.returncode, r.stderr)
    assert not root.exists()


@case("root_that_is_a_file_rejected", "config")
def t_root_file():
    base = CTX["run_dir"] / "root-file"
    base.mkdir(parents=True)
    root = base / "storage" / "backups"
    root.parent.mkdir(parents=True)
    root.write_text("not a directory")
    port = free_port()
    cfg = write_config(base / "storage-runtime.json", root, port)
    r = run_exe(["-config", cfg, "-check"])
    assert r.returncode == 2 and "not a directory" in r.stderr, (r.returncode, r.stderr)


@case("junctioned_root_rejected", "config")
def t_junction_root():
    base = CTX["run_dir"] / "junction-root"
    real = base / "real" / "backups"
    real.mkdir(parents=True)
    link_parent = base / "link"
    link_parent.mkdir(parents=True)
    link = link_parent / "backups"
    mk = subprocess.run(["cmd", "/c", "mklink", "/J", str(link), str(real)],
                        capture_output=True, text=True, encoding="utf-8", errors="replace")
    assert mk.returncode == 0, mk.stderr
    try:
        port = free_port()
        cfg = write_config(base / "storage-runtime.json", link, port)
        r = run_exe(["-config", cfg, "-check"])
        low = r.stderr.lower()
        assert r.returncode == 2 and ("junction" in low or "reparse point" in low or "resolves to" in low), (r.returncode, r.stderr)
    finally:
        subprocess.run(["cmd", "/c", "rmdir", str(link)], capture_output=True)


@case("listen_port_must_match_config_port", "config")
def t_listen_mismatch():
    base = CTX["run_dir"] / "listen-mismatch"
    root, port, cfg = _plain_env(base)
    other = port + 1 if port < 65535 else port - 1
    r = run_exe(["-config", cfg, "-check", "-listen", f"127.0.0.1:{other}"])
    assert r.returncode == 2 and "port must equal" in r.stderr, (r.returncode, r.stderr)
    r = run_exe(["-config", cfg, "-check", "-listen", "127.0.0.1", "-listen", "0.0.0.0"])
    assert r.returncode == 0, r.stderr
    assert json.loads(r.stdout)["listen"] == [f"127.0.0.1:{port}", f"0.0.0.0:{port}"]


@case("invalid_allow_rejected", "config")
def t_invalid_allow():
    base = CTX["run_dir"] / "bad-allow"
    root, port, cfg = _plain_env(base)
    r = run_exe(["-config", cfg, "-check", "-allow", "999.1.2.3"])
    assert r.returncode == 2 and "-allow" in r.stderr, (r.returncode, r.stderr)
    r = run_exe(["-config", cfg, "-check", "-allow", "10.0.0.0/33"])
    assert r.returncode == 2 and "-allow" in r.stderr, (r.returncode, r.stderr)
    r = run_exe(["-config", cfg, "-check", "-allow", "127.0.0.1, 192.168.1.0/24"])
    assert r.returncode == 0, r.stderr
    assert json.loads(r.stdout)["allow"] == ["127.0.0.1/32", "192.168.1.0/24"]


@case("password_never_in_errors", "config")
def t_password_no_leak():
    base = CTX["run_dir"] / "no-leak"
    root, port, cfg = _plain_env(base)
    write_config(cfg, root, 80)
    r = run_exe(["-config", cfg, "-check"])
    assert r.returncode == 2
    assert PASSWORD not in (r.stdout + r.stderr)
    write_config(cfg, root / "does-not-exist", port)
    r = run_exe(["-config", cfg, "-check"])
    assert r.returncode == 2
    assert PASSWORD not in (r.stdout + r.stderr)


@case("password_from_environment", "config")
def t_password_env():
    base = CTX["run_dir"] / "password-env"
    root = base / "storage" / "backups"
    root.mkdir(parents=True)
    (root / "hello.txt").write_bytes(b"env\n")
    port = free_port()
    work = base / "run"
    env = {"PENGPAI_TEST_SMB_PASSWORD": PASSWORD}
    argv = [str(EXE), "-root", str(root), "-user", USER, "-share", SHARE, "-port", str(port),
            "-password-env", "PENGPAI_TEST_SMB_PASSWORD", "-listen", "127.0.0.1",
            "-ready-file", str(work / "smbd.ready.json"), "-log", str(work / "smbd.log"),
            "-exit-on-stdin-eof"]
    srv = RunningServer(argv, work, name="smbd", env=env)
    try:
        probe = run_exe(["-root", str(root), "-user", USER, "-share", SHARE, "-port", str(port),
                         "-password-env", "PENGPAI_TEST_SMB_PASSWORD", "-probe"], env=env)
        assert probe.returncode == 0, probe.stderr
        assert json.loads(probe.stdout)["probe"] == "ok"
        reset_cache()
        assert smbclient.listdir(unc(), **kw(port)) == ["hello.txt"]
        reset_cache()
    finally:
        rc = srv.stop()
    assert rc == 0


@case("password_from_stdin", "config")
def t_password_stdin():
    base = CTX["run_dir"] / "password-stdin"
    root = base / "storage" / "backups"
    root.mkdir(parents=True)
    (root / "hello.txt").write_bytes(b"stdin\n")
    port = free_port()
    work = base / "run"
    env = {"PENGPAI_TEST_SMB_PASSWORD": PASSWORD}
    argv = [str(EXE), "-root", str(root), "-user", USER, "-share", SHARE, "-port", str(port),
            "-password-stdin", "-listen", "127.0.0.1", "-ready-file", str(work / "smbd.ready.json"),
            "-log", str(work / "smbd.log"), "-exit-on-stdin-eof"]
    srv = RunningServer(argv, work, name="smbd", stdin_bootstrap=(PASSWORD + "\n").encode())
    try:
        assert PASSWORD not in srv.stdout_text() + srv.stderr_text() + srv.logtext()
        probe = run_exe(["-root", str(root), "-user", USER, "-share", SHARE, "-port", str(port),
                         "-password-env", "PENGPAI_TEST_SMB_PASSWORD", "-probe"], env=env)
        assert probe.returncode == 0, probe.stderr
        reset_cache()
        assert smbclient.listdir(unc(), **kw(port)) == ["hello.txt"]
        reset_cache()
    finally:
        rc = srv.stop()
    assert rc == 0


@case("create_root_flag_creates_private_root", "config")
def t_create_root():
    base = CTX["run_dir"] / "create-root"
    root = base / "new" / "storage" / "backups"
    port = free_port()
    work = base / "run"
    env = {"PENGPAI_TEST_SMB_PASSWORD": PASSWORD}
    argv = [str(EXE), "-root", str(root), "-user", USER, "-share", SHARE, "-port", str(port),
            "-password-env", "PENGPAI_TEST_SMB_PASSWORD", "-create-root", "-listen", "127.0.0.1",
            "-ready-file", str(work / "smbd.ready.json"), "-log", str(work / "smbd.log"),
            "-exit-on-stdin-eof"]
    assert not root.exists()
    srv = RunningServer(argv, work, name="smbd", env=env)
    try:
        assert root.is_dir()
        probe = run_exe(["-root", str(root), "-user", USER, "-share", SHARE, "-port", str(port),
                         "-password-env", "PENGPAI_TEST_SMB_PASSWORD", "-probe"], env=env)
        assert probe.returncode == 0, probe.stderr
        reset_cache()
        with smbclient.open_file(unc() + r"\created.txt", "wb", **kw(port)) as f:
            f.write(b"created\n")
        assert (root / "created.txt").read_bytes() == b"created\n"
        reset_cache()
    finally:
        assert srv.stop() == 0


@case("second_instance_on_same_port_fails_cleanly", "config")
def t_port_conflict():
    base = CTX["run_dir"] / "port-conflict"
    root, port, cfg = _plain_env(base)
    work = base / "run"
    srv = RunningServer(config_argv(cfg, ready=work / "a.ready.json", log=work / "a.log"), work, name="a")
    try:
        r = run_exe(["-config", cfg, "-listen", "127.0.0.1", "-exit-on-stdin-eof"], stdin_text="")
        assert r.returncode == 1, (r.returncode, r.stderr)
        assert "listen" in r.stderr and "ready" not in r.stdout, (r.stdout, r.stderr)
        assert PASSWORD not in r.stdout + r.stderr
    finally:
        srv.stop()


@case("ready_contract_stdout_file_log_and_clean_exit", "config")
def t_ready_contract():
    base = CTX["run_dir"] / "ready-contract"
    root, _port, cfg = _plain_env(base)
    srv, root, cfg, base = start_env(base, extra=("-v",))
    port = srv.port
    try:
        state = srv.state
        assert state["state"] == "ready" and state["port"] == port and state["pid"] == srv.proc.pid
        assert state["share"] == SHARE and state["user"] == USER and state["root"] == str(root.resolve())
        assert state["addresses"] == [f"127.0.0.1:{port}"]
        assert state["readonly"] is False and state["version"] == "0.1.0"
        assert state["upstream"] == "github.com/softwarity/smbserver v0.1.2"
        lines = [ln for ln in srv.stdout_text().splitlines() if ln.strip()]
        ready_lines = [ln for ln in lines if ln.startswith("PENGPAI_SMB_READY ")]
        assert len(ready_lines) == 1, lines
        assert json.loads(ready_lines[0][len("PENGPAI_SMB_READY "):]) == state
        file_state = json.loads(srv.ready.read_text(encoding="utf-8"))
        assert file_state == state
        raw = srv.stdout_text() + srv.stderr_text() + srv.logtext() + srv.ready.read_text(encoding="utf-8")
        assert PASSWORD not in raw
        assert "ready:" in srv.logtext()
    finally:
        rc = srv.stop()
    assert rc == 0, srv.stderr_text()
    assert not srv.ready.exists(), "ready file should be removed on clean exit"
    assert "stopped" in srv.logtext()


# =========================================================================== #
# B. Main server: negotiation, authentication, file operations
# =========================================================================== #
@case("negotiates_smb_2_1_with_signing", "main")
def t_negotiate():
    reset_cache()
    names = smbclient.listdir(unc(), **main_kw())
    assert {"hello.txt", ".guicang-devices", ".guicang-restore"} <= set(names), names
    conn = cached_connection(CTX["port"])
    assert conn is not None
    assert conn.dialect == int(Dialects.SMB_2_1_0), hex(conn.dialect)
    assert conn.require_signing is True
    assert int(conn.server_security_mode) & 2, "server must require signing"
    sess = next(iter(conn.session_table.values()))
    assert sess.signing_required is True
    assert sess.session_key and sess.signing_key
    assert sess.encrypt_data is False


@case("phone_quirk_smb21_raw_cmac_accepted_and_replies_cmac", "main")
def t_phone_raw_cmac_compat():
    """Regression for the Xiaomi phone trace (2026-12-24).

    Negotiate SMB 2.1, authenticate normally, then act like the phone: sign
    every later request with AES-128-CMAC under the raw NTLM session key and
    verify the server replies with the same algorithm. The server must accept
    the first CMAC-signed TREE_CONNECT only because the MAC is cryptographically
    valid (it already rejected the same request signed with HMAC-SHA256 under
    the negotiated dialect), pin the session, and use CMAC for its replies.
    """
    reset_cache()
    from cryptography.hazmat.primitives.ciphers import algorithms
    from cryptography.hazmat.primitives.cmac import CMAC

    with raw_session(CTX["port"]) as (conn, sess):
        assert conn.dialect == int(Dialects.SMB_2_1_0), hex(conn.dialect)
        assert sess.signing_required is True
        raw_key = bytes(sess.signing_key)  # SMB 2.1: the raw ExportedSessionKey
        assert len(raw_key) == 16

        def cmac_signature(b_header, signing_key, message_id, response, command):
            # b_header still has the SMB2_FLAGS_SIGNED bit set and a zeroed
            # Signature field; CMAC covers the whole SMB2 message in that form.
            assert signing_key == raw_key, "unexpected SMB signing key for SMB 2.1"
            c = CMAC(algorithms.AES(signing_key))
            c.update(b_header[:48] + b"\x00" * 16 + b_header[64:])
            return c.finalize()

        # Replace only this connection's outgoing signer and response verifier
        # after the standard setup exchange succeeded; this is exactly the
        # post-authentication behaviour observed on the phone.
        conn._generate_signature = cmac_signature
        tree = raw_tree(sess)  # CMAC-signed request accepted; CMAC reply verified
        o = raw_create(tree, r"hello.txt")
        try:
            data = o.read(0, 4096)
        finally:
            o.close()
        assert data == b"hello from pengpai-smbd\n"
        # Keep the signed connection through TREE_DISCONNECT and LOGOFF; both
        # directions must remain on the pinned CMAC compatibility path.
        tree.disconnect()

    log = CTX["srv"].logtext()
    assert "signing compatibility:" in log, log[-1500:]
    assert "client=AES-128-CMAC rawSessionKey; pinned for session" in log
    assert PASSWORD not in log
    reset_cache()


@case("unicode_paths_and_existing_file_read", "main")
def t_unicode_read():
    names = smbclient.listdir(main_unc(".guicang-devices"), **main_kw())
    assert DEVICE_DIR in names, names
    dev_names = smbclient.listdir(main_unc(rf".guicang-devices\{DEVICE_DIR}"), **main_kw())
    assert {"hello.txt", "备份 资料"} <= set(dev_names), dev_names
    with smbclient.open_file(main_unc(rf".guicang-devices\{DEVICE_DIR}\hello.txt"), "rb", **main_kw()) as f:
        assert f.read() == "你好，小米手机\n".encode("utf-8")
    with smbclient.open_file(main_unc(rf".guicang-devices\{DEVICE_DIR}\备份 资料\note 1.txt"), "rb", **main_kw()) as f:
        assert f.read() == b"note-one\n"
    assert (CTX["root"] / ".guicang-devices" / DEVICE_DIR / "hello.txt").is_file()


@case("write_read_hash_small", "main")
def t_write_small():
    data = random.Random(7).randbytes(100_000)
    d = main_unc(rf".guicang-devices\{DEVICE_DIR}\upload")
    smbclient.makedirs(d, exist_ok=True, **main_kw())
    p = d + r"\data.bin"
    with smbclient.open_file(p, "wb", **main_kw()) as f:
        f.write(data)
    with smbclient.open_file(p, "rb", **main_kw()) as f:
        got = f.read()
    assert sha256(got) == sha256(data) and len(got) == len(data)
    local = CTX["root"] / ".guicang-devices" / DEVICE_DIR / "upload" / "data.bin"
    assert local.read_bytes() == data
    st = smbclient.stat(p, **main_kw())
    assert st.st_size == len(data)


@case("large_file_12MiB_write_read_hash", "main")
def t_write_large():
    size = 12 * 1024 * 1024
    data = random.Random(11).randbytes(size)
    p = main_unc(r".guicang-devices\upload-big.bin")
    t0 = time.time()
    with smbclient.open_file(p, "wb", **main_kw()) as f:
        f.write(data)
    t1 = time.time()
    h = hashlib.sha256()
    total = 0
    with smbclient.open_file(p, "rb", **main_kw()) as f:
        while True:
            chunk = f.read(1 << 20)
            if not chunk:
                break
            h.update(chunk)
            total += len(chunk)
    t2 = time.time()
    assert total == size and h.hexdigest() == sha256(data)
    local = CTX["root"] / ".guicang-devices" / "upload-big.bin"
    assert local.stat().st_size == size and sha_of_file(local) == sha256(data)
    CTX["timings"]["large_write_s"] = round(t1 - t0, 2)
    CTX["timings"]["large_read_s"] = round(t2 - t1, 2)


@case("append_and_random_access_update", "main")
def t_append_update():
    p = main_unc(r".guicang-devices\append-test.bin")
    with smbclient.open_file(p, "wb", **main_kw()) as f:
        f.write(b"0123456789")
    with smbclient.open_file(p, "ab", **main_kw()) as f:
        f.write(b"ABC")
    with smbclient.open_file(p, "r+b", **main_kw()) as f:
        f.seek(3)
        f.write(b"xyz")
    with smbclient.open_file(p, "rb", **main_kw()) as f:
        assert f.read() == b"012xyz6789ABC"
    assert (CTX["root"] / ".guicang-devices" / "append-test.bin").read_bytes() == b"012xyz6789ABC"


@case("overwrite_shrinks_and_truncate", "main")
def t_overwrite_truncate():
    p = main_unc(r".guicang-devices\truncate-test.bin")
    with smbclient.open_file(p, "wb", **main_kw()) as f:
        f.write(b"A" * 5000)
    assert smbclient.stat(p, **main_kw()).st_size == 5000
    with smbclient.open_file(p, "wb", **main_kw()) as f:
        f.write(b"short")
    assert smbclient.stat(p, **main_kw()).st_size == 5
    smbclient.truncate(p, 2, **main_kw())
    with smbclient.open_file(p, "rb", **main_kw()) as f:
        assert f.read() == b"sh"
    assert (CTX["root"] / ".guicang-devices" / "truncate-test.bin").read_bytes() == b"sh"


@case("mkdir_and_paths_with_spaces_unicode", "main")
def t_mkdir_unicode():
    d = main_unc(r".guicang-devices\.AllBackup\20261224_101500\小米 备份 目录")
    smbclient.makedirs(d, exist_ok=True, **main_kw())
    f = d + r"\照片 说明 1.txt"
    with smbclient.open_file(f, "wb", **main_kw()) as fh:
        fh.write("内容".encode("utf-8"))
    assert smbclient.listdir(d, **main_kw()) == ["照片 说明 1.txt"]
    with smbclient.open_file(f, "rb", **main_kw()) as fh:
        assert fh.read() == "内容".encode("utf-8")
    local = CTX["root"] / ".guicang-devices" / ".AllBackup" / "20261224_101500" / "小米 备份 目录" / "照片 说明 1.txt"
    assert local.read_bytes() == "内容".encode("utf-8")


@case("stat_and_real_volume_capacity", "main")
def t_stat_volume():
    st = smbclient.stat(unc() + r"\hello.txt", **main_kw())
    assert st.st_size == len(b"hello from pengpai-smbd\n")
    vol = smbclient.stat_volume(unc(), **main_kw())
    local = shutil.disk_usage(CTX["root"])
    assert vol.total_size == local.total, (vol.total_size, local.total)
    assert 0 < vol.actual_available_size <= vol.total_size
    assert abs(vol.actual_available_size - local.free) < 2 * 1024 ** 3, (vol.actual_available_size, local.free)
    assert vol.caller_available_size <= vol.total_size
    CTX["timings"]["volume"] = {"smb_total": vol.total_size, "local_total": local.total,
                                "smb_avail": vol.actual_available_size, "local_free": local.free}


@case("rename_replace_and_remove", "main")
def t_rename_remove():
    base = main_unc(r".guicang-devices\rename-test")
    smbclient.makedirs(base, exist_ok=True, **main_kw())
    a, b, c = base + r"\a.txt", base + r"\b.txt", base + r"\c.txt"
    for p, data in ((a, b"aaa"), (b, b"bbb"), (c, b"ccc")):
        with smbclient.open_file(p, "wb", **main_kw()) as f:
            f.write(data)
    smbclient.rename(a, base + r"\a-renamed.txt", **main_kw())
    assert "a-renamed.txt" in smbclient.listdir(base, **main_kw())
    smbclient.replace(b, c, **main_kw())
    with smbclient.open_file(c, "rb", **main_kw()) as f:
        assert f.read() == b"bbb"
    smbclient.remove(c, **main_kw())
    smbclient.remove(base + r"\a-renamed.txt", **main_kw())
    assert smbclient.listdir(base, **main_kw()) == []
    smbclient.rmdir(base, **main_kw())
    assert not (CTX["root"] / ".guicang-devices" / "rename-test").exists()


@case("move_across_directories_and_nonempty_rmdir_refused", "main")
def t_move_rmdir():
    base = main_unc(r".guicang-devices\move-test")
    sub = base + r"\sub"
    smbclient.makedirs(sub, exist_ok=True, **main_kw())
    with smbclient.open_file(base + r"\m.txt", "wb", **main_kw()) as f:
        f.write(b"move-me")
    smbclient.rename(base + r"\m.txt", sub + r"\m.txt", **main_kw())
    assert smbclient.listdir(sub, **main_kw()) == ["m.txt"]
    smbclient.rename(sub, base + r"\sub2", **main_kw())
    assert smbclient.listdir(base + r"\sub2", **main_kw()) == ["m.txt"]
    try:
        smbclient.rmdir(base + r"\sub2", **main_kw())
    except Exception as exc:  # noqa: BLE001
        assert "not empty" in str(exc).lower() or "directory" in str(exc).lower(), repr(exc)
    else:
        raise AssertionError("rmdir of a non-empty directory must fail")
    smbclient.remove(base + r"\sub2\m.txt", **main_kw())
    smbclient.rmdir(base + r"\sub2", **main_kw())
    smbclient.rmdir(base, **main_kw())
    assert not (CTX["root"] / ".guicang-devices" / "move-test").exists()


@case("descriptor_and_restore_marker_flow", "main")
def t_descriptor_flow():
    dev = main_unc(rf".guicang-devices\{DEVICE_DIR}")
    descriptor = dev + r"\.AllBackup\20261224_101500\descript.xml"
    restoring = dev + r"\.AppBackup\20261224_101500\restoring"
    smbclient.makedirs(descriptor.rsplit("\\", 1)[0], exist_ok=True, **main_kw())
    smbclient.makedirs(restoring.rsplit("\\", 1)[0], exist_ok=True, **main_kw())
    xml = b"<?xml version=\"1.0\"?><backup taskId=\"0123456789abcdef01234567\"/>\n"
    with smbclient.open_file(descriptor, "wb", **main_kw()) as f:
        f.write(xml)
    with smbclient.open_file(restoring, "wb", **main_kw()) as f:
        f.write(b"")
    assert smbclient.stat(descriptor, **main_kw()).st_size == len(xml)
    assert smbclient.stat(restoring, **main_kw()).st_size == 0
    with smbclient.open_file(descriptor, "rb", **main_kw()) as f:
        assert f.read() == xml
    # The atomic-replace pattern: a new descriptor overwrites the old one.
    xml2 = b"<?xml version=\"1.0\"?><backup taskId=\"89abcdef0123456789abcdef\"/>\n"
    with smbclient.open_file(descriptor, "wb", **main_kw()) as f:
        f.write(xml2)
    with smbclient.open_file(descriptor, "rb", **main_kw()) as f:
        assert f.read() == xml2
    # .guicang-restore/active.json points at a restore job (read by protocol).
    active = main_unc(r".guicang-restore\active.json")
    smbclient.makedirs(main_unc(r".guicang-restore"), exist_ok=True, **main_kw())
    payload = json.dumps({"taskId": "0123456789abcdef01234567", "sourceDeviceId": DEVICE_ID}).encode()
    with smbclient.open_file(active, "wb", **main_kw()) as f:
        f.write(payload)
    with smbclient.open_file(active, "rb", **main_kw()) as f:
        assert json.loads(f.read()) == {"taskId": "0123456789abcdef01234567", "sourceDeviceId": DEVICE_ID}
    # removeDirectory metadata flow: restoring is zero bytes, then both go.
    smbclient.remove(restoring, **main_kw())
    smbclient.remove(descriptor, **main_kw())
    assert not (CTX["root"] / ".guicang-devices" / DEVICE_DIR / ".AppBackup" / "20261224_101500" / "restoring").exists()
    assert not (CTX["root"] / ".guicang-devices" / DEVICE_DIR / ".AllBackup" / "20261224_101500" / "descript.xml").exists()


@case("many_files_directory_listing", "main")
def t_many_files():
    many = CTX["root"] / ".guicang-devices" / "many"
    many.mkdir(exist_ok=True)
    expected = set()
    for i in range(600):
        name = f"file-{i:04d}.txt"
        expected.add(name)
        (many / name).write_bytes(str(i).encode())
    t0 = time.time()
    got = smbclient.listdir(main_unc(r".guicang-devices\many"), **main_kw())
    elapsed = time.time() - t0
    assert set(got) == expected and len(got) == 600, (len(got), len(set(got) ^ expected))
    with smbclient.open_file(main_unc(r".guicang-devices\many\file-0599.txt"), "rb", **main_kw()) as f:
        assert f.read() == b"599"
    CTX["timings"]["list_600_s"] = round(elapsed, 2)


@case("concurrent_file_writes_and_reads", "main")
def t_concurrent():
    root_unc = main_unc(r".guicang-devices\concurrent")
    smbclient.makedirs(root_unc, exist_ok=True, **main_kw())

    def worker(i):
        data = random.Random(100 + i).randbytes(384 * 1024)
        p = root_unc + rf"\worker-{i}.bin"
        with smbclient.open_file(p, "wb", **main_kw()) as f:
            f.write(data)
        with smbclient.open_file(p, "rb", **main_kw()) as f:
            got = f.read()
        assert sha256(got) == sha256(data), f"worker {i} read-back mismatch"
        return sha256(data)

    with concurrent.futures.ThreadPoolExecutor(max_workers=4) as ex:
        hashes = list(ex.map(worker, range(4)))
    for i, h in enumerate(hashes):
        local = CTX["root"] / ".guicang-devices" / "concurrent" / f"worker-{i}.bin"
        assert sha_of_file(local) == h
    assert sorted(smbclient.listdir(root_unc, **main_kw())) == [f"worker-{i}.bin" for i in range(4)]


@case("wrong_password_rejected", "main")
def t_wrong_password():
    reset_cache()
    try:
        smbclient.listdir(unc(), **kw(CTX["port"], password=WRONG_PASSWORD))
    except Exception as exc:  # noqa: BLE001
        text = f"{type(exc).__name__}: {exc}".lower()
        assert any(w in text for w in ("authentication", "logon", "c000006d", "spnego")), text[:300]
    else:
        raise AssertionError("wrong password must not authenticate")
    reset_cache()
    assert smbclient.listdir(unc(), **main_kw()) == sorted(smbclient.listdir(unc(), **main_kw()))


@case("wrong_user_rejected", "main")
def t_wrong_user():
    reset_cache()
    try:
        smbclient.listdir(unc(), **kw(CTX["port"], user=WRONG_USER))
    except Exception as exc:  # noqa: BLE001
        text = f"{type(exc).__name__}: {exc}".lower()
        assert any(w in text for w in ("authentication", "logon", "c000006d", "spnego")), text[:300]
    else:
        raise AssertionError("wrong user must not authenticate")
    reset_cache()
    assert "hello.txt" in smbclient.listdir(unc(), **main_kw())


@case("anonymous_and_guest_rejected", "main")
def t_anon_guest():
    attempts = [("", ""), ("guest", ""), ("guest", "guest"), ("Guest", "guest")]
    for user, password in attempts:
        reset_cache()
        try:
            names = smbclient.listdir(unc(), **kw(CTX["port"], user=user, password=password))
        except Exception as exc:  # noqa: BLE001
            text = f"{type(exc).__name__}: {exc}"
            assert any(w in text.lower() for w in ("auth", "logon", "credential", "spnego", "anonymous", "denied")), text[:300]
        else:
            raise AssertionError(f"anonymous/guest logon unexpectedly succeeded for {user!r}: {names!r}")
    reset_cache()
    assert "hello.txt" in smbclient.listdir(unc(), **main_kw())


@case("domain_qualified_user_accepted", "main")
def t_domain_user():
    reset_cache()
    try:
        names = smbclient.listdir(unc(), **kw(CTX["port"], user=f"WORKGROUP\\{USER}"))
    except Exception as exc:  # noqa: BLE001
        raise AssertionError(f"domain-qualified account was rejected: {type(exc).__name__}: {exc}") from exc
    assert "hello.txt" in names
    reset_cache()


@case("wrong_share_rejected", "main")
def t_wrong_share():
    reset_cache()
    try:
        smbclient.listdir(unc(share="NotTheShare"), **main_kw())
    except Exception as exc:  # noqa: BLE001
        text = f"{type(exc).__name__}: {exc}"
        assert "BadNetworkName" in text or "network name" in text.lower() or "0xc00000cc" in text.lower(), text[:300]
    else:
        raise AssertionError("tree connect to an unknown share must fail")
    reset_cache()
    assert "hello.txt" in smbclient.listdir(unc(), **main_kw())


@case("auth_failures_are_logged_without_secrets", "main")
def t_auth_log():
    log = CTX["srv"].logtext()
    assert "authentication failed" in log, log[-1000:]
    assert "session opened" in log
    for secret in (PASSWORD, WRONG_PASSWORD):
        assert secret not in log and secret not in CTX["srv"].stdout_text() and secret not in CTX["srv"].stderr_text()


@case("smb3_encryption_not_offered", "main")
def t_no_encryption():
    reset_cache()
    try:
        smbclient.listdir(unc(), **kw(CTX["port"], encrypt=True))
    except Exception as exc:  # noqa: BLE001
        text = f"{type(exc).__name__}: {exc}".lower()
        assert "encrypt" in text or "not support" in text, text[:300]
    else:
        raise AssertionError("server must not claim SMB3 encryption support")
    reset_cache()
    assert "hello.txt" in smbclient.listdir(unc(), **main_kw())


@case("probe_ok_wrong_password_wrong_user_and_stopped", "main")
def t_probe_failures():
    cfg = str(CTX["cfg"])
    r = run_exe(["-config", cfg, "-probe"])
    assert r.returncode == 0, r.stderr
    out = json.loads(r.stdout)
    assert out["probe"] == "ok" and out["port"] == CTX["port"] and out["share"] == SHARE
    assert out["dialect"] == "2.1" and out["auth"] == "NTLMv2" and out["signed"] is True
    assert PASSWORD not in r.stdout + r.stderr
    # wrong password via environment override
    r = run_exe(["-config", cfg, "-probe", "-password-env", "PENGPAI_PROBE_PASSWORD"],
                env={"PENGPAI_PROBE_PASSWORD": WRONG_PASSWORD})
    assert r.returncode == 4, (r.returncode, r.stdout, r.stderr)
    assert "authentication rejected" in r.stderr.lower(), r.stderr
    assert WRONG_PASSWORD not in r.stdout + r.stderr and PASSWORD not in r.stdout + r.stderr
    # wrong user
    r = run_exe(["-config", cfg, "-probe", "-user", WRONG_USER])
    assert r.returncode == 4 and "authentication rejected" in r.stderr.lower(), (r.returncode, r.stderr)
    # unreachable port: stop main server inside a throwaway probe against the stopped endpoint
    # (done in the stopped_probe case so this case leaves the shared server running)


@case("unsigned_request_is_access_denied", "main")
def t_unsigned():
    conn = Connection(uuid.uuid4(), "127.0.0.1", CTX["port"], require_signing=False)
    conn.connect(dialect=int(Dialects.SMB_2_1_0), timeout=10)
    try:
        conn.require_signing = False
        sess = Session(conn, username=USER, password=PASSWORD, require_encryption=False, auth_protocol="ntlm")
        sess.connect()
        sess.signing_required = False
        tree = TreeConnect(sess, unc())
        try:
            tree.connect()
        except smbex.AccessDenied:
            return
        except Exception as exc:  # noqa: BLE001
            status = getattr(exc, "status", None)
            assert status in (0xC0000022, 0xC000000D), f"{type(exc).__name__} status={status!r}: {exc}"
            return
        raise AssertionError("an unsigned TREE_CONNECT was accepted; signing is not enforced")
    finally:
        try:
            conn.disconnect(close=True)
        except Exception:  # noqa: BLE001
            pass


# =========================================================================== #
# C. Confinement and robustness
# =========================================================================== #
@case("path_traversal_and_absolute_names_rejected", "main")
def t_traversal():
    root = CTX["root"]
    outside = CTX["outside"]
    names = [
        r"..\outside.txt",                 # sibling of the root
        r"..\..\outside.txt",              # above the storage directory
        r"\outside.txt",                   # rooted at share-relative root
        r"C:\Windows\win.ini",             # absolute path
        r"sub\..\..\outside.txt",
        r"..\storage\outside.txt",
        r"\\?\C:\Windows\win.ini",
        r"..",
        r"a/../../outside.txt",
        r"escape\secret.txt",              # through a junction (created in next case)
    ]
    with raw_session(CTX["port"]) as (_conn, sess):
        tree = raw_tree(sess)
        for name in names:
            try:
                o = raw_create(tree, name)
            except smbex.SMBResponseException as exc:
                status = getattr(exc, "status", None)
                assert status in (0xC0000033, 0xC0000022, 0xC0000034, 0xC000003A, 0xC000000D), (name, hex(status or 0))
                continue
            data = b""
            try:
                data = o.read(0, 4096)
            except Exception:  # noqa: BLE001
                pass
            finally:
                try:
                    o.close()
                except Exception:  # noqa: BLE001
                    pass
            raise AssertionError(f"traversal name {name!r} opened; read {data[:60]!r}")
        # The session must still work after rejected names.
        o = raw_create(tree, r"hello.txt")
        try:
            data = o.read(0, 4096)
        finally:
            o.close()
        assert data == b"hello from pengpai-smbd\n"
    assert (outside / "secret.txt").read_text() == "OUTSIDE-SECRET-2\n"
    assert (root.parent / "outside.txt").read_text() == "OUTSIDE-SECRET-1\n"
    assert not (root / "escape").exists() or (root / "escape").is_dir()


@case("junction_escape_denied_directory_and_file", "main")
def t_junction_escape():
    root = CTX["root"]
    junction = root / "escape"
    if not junction.exists():
        mk = subprocess.run(["cmd", "/c", "mklink", "/J", str(junction), str(CTX["outside"])],
                            capture_output=True, text=True, encoding="utf-8", errors="replace")
        assert mk.returncode == 0, mk.stderr
    try:
        for p in (main_unc(r"escape"), main_unc(r"escape\secret.txt")):
            try:
                if p.endswith("secret.txt"):
                    with smbclient.open_file(p, "rb", **main_kw()) as f:
                        leaked = f.read()
                else:
                    leaked = smbclient.listdir(p, **main_kw())
            except Exception as exc:  # noqa: BLE001
                assert "0xc0000022" in str(exc).lower() or "access" in str(exc).lower(), repr(exc)[:300]
            else:
                raise AssertionError(f"junction escape was reachable at {p}: {leaked!r}")
        # The regular directory is still served.
        assert "hello.txt" in smbclient.listdir(unc(), **main_kw())
    finally:
        subprocess.run(["cmd", "/c", "rmdir", str(junction)], capture_output=True)


@case("junction_inside_root_is_not_followed_on_windows", "main")
def t_junction_inside():
    root = CTX["root"]
    real = root / "real"
    real.mkdir(exist_ok=True)
    (real / "inside.txt").write_bytes(b"inside-real\n")
    alias = root / "alias"
    if not alias.exists():
        mk = subprocess.run(["cmd", "/c", "mklink", "/J", str(alias), str(real)],
                            capture_output=True, text=True, encoding="utf-8", errors="replace")
        assert mk.returncode == 0, mk.stderr
    try:
        # The link is listed at the root, but os.Root on Windows refuses to
        # traverse a reparse point even when it points inside the share.
        assert "alias" in smbclient.listdir(unc(), **main_kw())
        for p in (main_unc(r"alias"), main_unc(r"alias\inside.txt")):
            try:
                if p.endswith("inside.txt"):
                    with smbclient.open_file(p, "rb", **main_kw()) as f:
                        got = f.read()
                else:
                    got = smbclient.listdir(p, **main_kw())
            except Exception as exc:  # noqa: BLE001
                assert "0xc0000022" in str(exc).lower() or "access" in str(exc).lower(), repr(exc)[:300]
            else:
                raise AssertionError(f"in-root junction unexpectedly followed at {p}: {got!r}")
        assert smbclient.listdir(main_unc("real"), **main_kw()) == ["inside.txt"]
    finally:
        subprocess.run(["cmd", "/c", "rmdir", str(alias)], capture_output=True)


@case("garbage_and_truncated_frames_do_not_kill_server", "main")
def t_garbage():
    port = CTX["port"]
    payloads = [
        b"\x00\x00\x00\x10" + b"garbagegarbage",
        b"\x00\xff\xff\xff" + b"x" * 64,
        b"\x00\x00\x01\x00" + b"\xfeSMB" + b"\x00" * 30,  # declared 256, sent 34
        b"GET / HTTP/1.1\r\n\r\n",
    ]
    for payload in payloads:
        try:
            with socket.create_connection(("127.0.0.1", port), timeout=5) as s:
                s.sendall(payload)
                s.settimeout(1.0)
                try:
                    s.recv(64)
                except (socket.timeout, OSError):
                    pass
        except OSError:
            pass
    time.sleep(0.3)
    reset_cache()
    assert "hello.txt" in smbclient.listdir(unc(), **main_kw())
    assert CTX["srv"].proc.poll() is None


@case("smb1_multiprotocol_negotiate_is_steered_to_smb2", "main")
def t_smb1_redirect():
    def smb1_negotiate(dialects):
        encoded = [d.encode("ascii") for d in dialects]
        body = b"\x00" + len(b"".join(b"\x02" + d + b"\x00" for d in encoded)).to_bytes(2, "little")
        body += b"".join(b"\x02" + d + b"\x00" for d in encoded)
        # 32-byte SMB1 header: protocol(4) command(1) status(4) flags(1)
        # flags2(2) pidHigh(2) signature(8) reserved(2) tid(2) pid(2) uid(2) mid(2)
        hdr = b"\xffSMB" + b"\x72" + b"\x00" * 4 + b"\x18" + b"\x00" * 22
        assert len(hdr) == 32
        msg = hdr + body
        return len(msg).to_bytes(4, "big") + msg

    with socket.create_connection(("127.0.0.1", CTX["port"]), timeout=5) as s:
        s.sendall(smb1_negotiate(["NT LM 0.12", "SMB 2.???", "SMB 2.002"]))
        h = s.recv(4)
        n = int.from_bytes(h, "big") & 0xFFFFFF
        resp = b""
        while len(resp) < n:
            part = s.recv(n - len(resp))
            if not part:
                break
            resp += part
        assert resp[:4] == b"\xfeSMB", resp[:8]
        assert int.from_bytes(resp[12:14], "little") == 0  # NEGOTIATE
        assert int.from_bytes(resp[68:70], "little") == 0x02FF, hex(int.from_bytes(resp[68:70], "little"))
    # SMB1-only client: server closes the connection instead of serving SMB1.
    with socket.create_connection(("127.0.0.1", CTX["port"]), timeout=5) as s:
        s.sendall(smb1_negotiate(["NT LM 0.12"]))
        s.settimeout(3)
        try:
            data = s.recv(64)
        except OSError:
            data = b""
        assert not data.startswith(b"\xffSMB"), data[:16]
    assert "hello.txt" in smbclient.listdir(unc(), **main_kw())


# =========================================================================== #
# D. Standalone server scenarios (own port/root)
# =========================================================================== #
@case("dialect_2_0_2_works", "standalone")
def t_dialect_202():
    srv, root, cfg, base = start_env(CTX["run_dir"] / "dialect-202")
    port = srv.port
    try:
        with forced_dialect(Dialects.SMB_2_0_2):
            assert "hello.txt" in smbclient.listdir(unc(), **kw(port))
            conn = cached_connection(port)
            assert conn.dialect == int(Dialects.SMB_2_0_2), hex(conn.dialect)
            data = random.Random(21).randbytes(200_000)
            p = unc() + r"\dialect202.bin"
            with smbclient.open_file(p, "wb", **kw(port)) as f:
                f.write(data)
            with smbclient.open_file(p, "rb", **kw(port)) as f:
                assert sha256(f.read()) == sha256(data)
        assert (root / "dialect202.bin").stat().st_size == 200_000
    finally:
        assert srv.stop() == 0


@case("dialect_3_0_works_with_aes_cmac_signing", "standalone")
def t_dialect_300():
    srv, root, cfg, base = start_env(CTX["run_dir"] / "dialect-300")
    port = srv.port
    try:
        with forced_dialect(Dialects.SMB_3_0_0):
            assert "hello.txt" in smbclient.listdir(unc(), **kw(port))
            conn = cached_connection(port)
            assert conn.dialect == int(Dialects.SMB_3_0_0), hex(conn.dialect)
            assert conn.supports_encryption is False
            data = random.Random(31).randbytes(2 * 1024 * 1024)
            p = unc() + r"\dialect300.bin"
            with smbclient.open_file(p, "wb", **kw(port)) as f:
                f.write(data)
            with smbclient.open_file(p, "rb", **kw(port)) as f:
                assert sha256(f.read()) == sha256(data)
        assert (root / "dialect300.bin").stat().st_size == 2 * 1024 * 1024
    finally:
        assert srv.stop() == 0


@case("served_parent_exposes_logical_directory_for_dfs_prefix", "standalone")
def t_served_parent_dfs_prefix():
    """The phone includes DFS directory (Backup) in its SMB CREATE paths.

    The protocol's storage config still names ...\\share\\Backup as localRoot,
    but the helper exports ...\\share so Backup\\... resolves inside os.Root.
    """
    base = CTX["run_dir"] / "served-parent"
    parent = base / "share"
    srv, root, cfg, base = start_env(
        base, root_name="share", leaf="Backup",
        extra=("-serve-root", str(parent)),
    )
    port = srv.port
    try:
        assert srv.state["root"] == str(parent.resolve()), srv.state
        assert srv.state["localRoot"] == str(root.resolve()), srv.state
        reset_cache()
        names = smbclient.listdir(unc(), **kw(port))
        assert "Backup" in names, names
        prefix = unc() + r"\Backup"
        assert {"hello.txt"} <= set(smbclient.listdir(prefix, **kw(port)))
        with smbclient.open_file(prefix + r"\hello.txt", "rb", **kw(port)) as f:
            assert f.read() == b"hello from pengpai-smbd\n"
        # A DFS-prefixed write lands under the configured logical root.
        with smbclient.open_file(prefix + r"\from-phone.txt", "wb", **kw(port)) as f:
            f.write(b"Backup-prefixed DFS path\n")
        assert (root / "from-phone.txt").read_bytes() == b"Backup-prefixed DFS path\n"
        assert not (parent / "from-phone.txt").exists()
        # Readiness probe keeps using the unmodified storage config.
        probe = run_exe(["-config", cfg, "-probe"])
        assert probe.returncode == 0, probe.stderr
        reset_cache()
    finally:
        assert srv.stop() == 0


@case("dialects_3_0_2_and_3_1_1_only_are_rejected_but_2_1_recovers", "standalone")
def t_dialect_high():
    srv, root, cfg, base = start_env(CTX["run_dir"] / "dialect-high")
    port = srv.port
    try:
        for dialect in (Dialects.SMB_3_0_2, Dialects.SMB_3_1_1):
            with forced_dialect(dialect):
                try:
                    names = smbclient.listdir(unc(), **kw(port))
                except Exception as exc:  # noqa: BLE001
                    # The server answers STATUS_NOT_SUPPORTED to the negotiate.
                    assert "negotiate" in f"{type(exc).__name__}: {exc}".lower() or "status" in str(exc).lower(), repr(exc)[:300]
                else:
                    raise AssertionError(f"client offering only {dialect:#x} unexpectedly succeeded: {names!r}")
        reset_cache()
        assert "hello.txt" in smbclient.listdir(unc(), **kw(port))
        assert srv.proc.poll() is None
    finally:
        assert srv.stop() == 0


@case("readonly_mode_allows_reads_refuses_writes", "standalone")
def t_readonly():
    srv, root, cfg, base = start_env(CTX["run_dir"] / "readonly", extra=("-readonly",))
    port = srv.port
    try:
        probe = run_exe(["-config", cfg, "-probe"])
        assert probe.returncode == 0, probe.stderr
        reset_cache()
        assert "hello.txt" in smbclient.listdir(unc(), **kw(port))
        with smbclient.open_file(unc() + r"\hello.txt", "rb", **kw(port)) as f:
            assert f.read() == b"hello from pengpai-smbd\n"
        for label, fn in (
            ("create", lambda: smbclient.open_file(unc() + r"\new.txt", "wb", **kw(port)).write(b"x")),
            ("mkdir", lambda: smbclient.mkdir(unc() + r"\newdir", **kw(port))),
            ("delete", lambda: smbclient.remove(unc() + r"\hello.txt", **kw(port))),
        ):
            try:
                fn()
            except Exception as exc:  # noqa: BLE001
                assert "0xc0000022" in str(exc).lower() or "0xc00000a2" in str(exc).lower() or "access" in str(exc).lower() or "write" in str(exc).lower(), (label, repr(exc)[:300])
            else:
                raise AssertionError(f"readonly server allowed {label}")
        assert (root / "hello.txt").exists() and not (root / "new.txt").exists() and not (root / "newdir").exists()
        reset_cache()
    finally:
        assert srv.stop() == 0


@case("default_listen_is_loopback_only_lan_refused", "standalone")
def t_loopback_only():
    ip = lan_ip()
    if not ip:
        raise SkipTest("no non-loopback IPv4 address on this machine")
    srv, root, cfg, base = start_env(CTX["run_dir"] / "loopback-only")
    port = srv.port
    try:
        assert srv.state["addresses"] == [f"127.0.0.1:{port}"], srv.state["addresses"]
        reset_cache()
        assert "hello.txt" in smbclient.listdir(unc(), **kw(port))
        reset_cache()
        try:
            names = smbclient.listdir(unc(host=ip), **kw(port, connection_timeout=3))
        except Exception as exc:  # noqa: BLE001
            assert "connect" in str(exc).lower() or "10061" in str(exc) or "refused" in str(exc).lower() or "timed out" in str(exc).lower(), repr(exc)[:300]
        else:
            raise AssertionError(f"default loopback-only listener was reachable on {ip}: {names!r}")
        reset_cache()
    finally:
        assert srv.stop() == 0


@case("lan_bind_and_source_allowlist", "standalone")
def t_lan_allowlist():
    ip = lan_ip()
    if not ip:
        raise SkipTest("no non-loopback IPv4 address on this machine")
    base = CTX["run_dir"] / "lan"
    # 1) Wildcard listener with loopback-only allowlist: LAN is refused at accept.
    srv, root, cfg, base = start_env(base, listen=("0.0.0.0",), extra=("-allow", "127.0.0.0/8"))
    port = srv.port
    try:
        assert srv.state["addresses"] == [f"0.0.0.0:{port}"], srv.state["addresses"]
        reset_cache()
        assert "hello.txt" in smbclient.listdir(unc(), **kw(port))
        reset_cache()
        try:
            names = smbclient.listdir(unc(host=ip), **kw(port, connection_timeout=4))
        except Exception as exc:  # noqa: BLE001
            assert True, repr(exc)[:300]
        else:
            raise AssertionError(f"LAN source {ip} was allowed despite -allow 127.0.0.0/8: {names!r}")
        reset_cache()
        log = srv.logtext()
        assert f"refused connection from {ip}" in log, log[-800:]
        assert PASSWORD not in log
    finally:
        rc = srv.stop()
    assert rc == 0
    # 2) Wildcard listener with loopback + LAN: LAN reaches the share end to end.
    srv, root, cfg, base = start_env(base, name="lan2", listen=("0.0.0.0",),
                                     extra=("-allow", f"127.0.0.0/8,{ip}/24"))
    port = srv.port
    try:
        reset_cache()
        names = smbclient.listdir(unc(host=ip), **kw(port))
        assert "hello.txt" in names, names
        with smbclient.open_file(unc(host=ip) + r"\hello.txt", "rb", **kw(port)) as f:
            assert f.read() == b"hello from pengpai-smbd\n"
        with smbclient.open_file(unc(host=ip) + r"\from-lan.txt", "wb", **kw(port)) as f:
            f.write(b"written through the LAN address\n")
        assert (root / "from-lan.txt").read_bytes() == b"written through the LAN address\n"
        assert f"session opened from {ip}" in srv.logtext(), srv.logtext()[-800:]
        CTX["timings"]["lan_ip"] = ip
    finally:
        reset_cache()
        assert srv.stop() == 0


@case("probe_against_stopped_server_fails", "standalone")
def t_probe_stopped():
    srv, root, cfg, base = start_env(CTX["run_dir"] / "probe-stopped")
    port = srv.port
    assert run_exe(["-config", cfg, "-probe"]).returncode == 0
    assert srv.stop() == 0
    r = run_exe(["-config", cfg, "-probe"])
    assert r.returncode == 4, (r.returncode, r.stdout, r.stderr)
    assert "connect" in r.stderr.lower(), r.stderr
    assert PASSWORD not in r.stdout + r.stderr
    r = run_exe(["-config", cfg, "-check"])
    assert r.returncode == 0, r.stderr
    assert PASSWORD not in r.stdout + r.stderr


# =========================================================================== #
# Runner
# =========================================================================== #
def setup_main(run_dir: Path):
    base = run_dir / "main"
    root = base / "storage" / "backups"
    root.mkdir(parents=True, exist_ok=True)
    outside = base / "outside"
    outside.mkdir(parents=True, exist_ok=True)
    (base / "outside.txt").write_text("OUTSIDE-SECRET-1\n", encoding="utf-8")
    (root.parent / "outside.txt").write_text("OUTSIDE-SECRET-1\n", encoding="utf-8")
    (outside / "secret.txt").write_text("OUTSIDE-SECRET-2\n", encoding="utf-8")
    (root / "hello.txt").write_bytes(b"hello from pengpai-smbd\n")
    dev = root / ".guicang-devices" / DEVICE_DIR
    (dev / "备份 资料").mkdir(parents=True, exist_ok=True)
    (dev / "hello.txt").write_bytes("你好，小米手机\n".encode("utf-8"))
    (dev / "备份 资料" / "note 1.txt").write_bytes(b"note-one\n")
    (root / ".guicang-restore").mkdir(exist_ok=True)
    (root / ".guicang-restore" / "keep.txt").write_bytes(b"keep\n")
    port = free_port()
    cfg = write_config(base / "storage-runtime.json", root, port)
    work = base / "run"
    argv = config_argv(cfg, listen=("127.0.0.1",), extra=("-v",), ready=work / "smbd.ready.json",
                       log=work / "smbd.log")
    srv = RunningServer(argv, work, name="smbd")
    CTX.update({"run_dir": run_dir, "srv": srv, "root": root, "port": port, "cfg": cfg,
                "outside": outside, "base": base})
    return srv


def run_all(filter_text: str | None) -> int:
    global RUN_DIR
    stamp = time.strftime("%Y%m%d-%H%M%S")
    RUN_DIR = Path(tempfile.gettempdir()) / "pengpai-smb-test" / f"run-{stamp}"
    RUN_DIR.mkdir(parents=True, exist_ok=True)
    CTX.update({"run_dir": RUN_DIR, "timings": {}})
    if not EXE.is_file():
        print(f"ERROR: server binary not found: {EXE}", file=sys.stderr)
        return 2
    selected = [(n, g, f) for (n, g, f) in CASES if not filter_text or filter_text in n]
    results = []
    main_srv = None
    dirty = False
    print(f"pengpai-smbd test suite  {stamp}")
    print(f"exe      : {EXE} ({EXE.stat().st_size} bytes, sha256 {sha_of_file(EXE)[:16]}...)")
    print(f"python   : {sys.version.split()[0]}  smbprotocol {pkg_version('smbprotocol')}  pyspnego {pkg_version('pyspnego')}")
    print(f"work dir : {RUN_DIR}")
    print()
    for group in ("config", "main", "standalone"):
        todo = [c for c in selected if c[1] == group]
        if not todo:
            continue
        if group == "main" and main_srv is None:
            main_srv = setup_main(RUN_DIR)
        for name, _g, fn in todo:
            t0 = time.time()
            status = "PASS"
            detail = ""
            try:
                fn()
            except SkipTest as exc:
                status = "SKIP"
                detail = str(exc)
            except Exception as exc:  # noqa: BLE001
                status = "FAIL"
                dirty = True
                detail = f"{type(exc).__name__}: {exc}\n{traceback.format_exc(limit=6)}"
            dt = time.time() - t0
            results.append({"name": name, "group": group, "status": status, "seconds": round(dt, 3),
                            "detail": detail if status != "PASS" else ""})
            print(f"[{status}] {name} ({dt:.2f}s)" + (f" -- {detail.splitlines()[0]}" if status != "PASS" else ""))
            if status == "FAIL":
                print("\n".join("    " + ln for ln in detail.splitlines()[:14]))
    if main_srv is not None:
        rc = main_srv.stop()
        if rc != 0 and any(r["group"] == "main" and r["status"] == "PASS" for r in results):
            print(f"WARNING: main server exit code {rc}")
            dirty = True
    reset_cache()
    passed = sum(1 for r in results if r["status"] == "PASS")
    failed = sum(1 for r in results if r["status"] == "FAIL")
    skipped = sum(1 for r in results if r["status"] == "SKIP")
    summary = {"total": len(results), "passed": passed, "failed": failed, "skipped": skipped}
    payload = {
        "startedAt": stamp,
        "exe": str(EXE),
        "exeSha256": sha_of_file(EXE),
        "exeBytes": EXE.stat().st_size,
        "python": sys.version.split()[0],
        "smbprotocol": pkg_version("smbprotocol"),
        "pyspnego": pkg_version("pyspnego"),
        "timings": CTX.get("timings", {}),
        "summary": summary,
        "cases": results,
    }
    out = HERE / "results.json"
    out.write_text(json.dumps(payload, indent=2, ensure_ascii=False), encoding="utf-8")
    print()
    print(f"SUMMARY: {passed} passed, {failed} failed, {skipped} skipped  (total {len(results)})")
    print(f"results: {out}")
    print(f"artifacts: {RUN_DIR}")
    return 0 if failed == 0 and not dirty else 1


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--filter", default=None, help="only run cases whose name contains this text")
    ap.add_argument("--list", action="store_true", help="list case names and exit")
    args = ap.parse_args()
    if args.list:
        for n, g, _ in CASES:
            print(f"{g:10s} {n}")
        return 0
    return run_all(args.filter)


if __name__ == "__main__":
    raise SystemExit(main())
