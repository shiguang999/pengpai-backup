"""Portable OS helpers shared by the native protocol runtime.

The original runtime was written for a small Linux NAS.  This module keeps the
POSIX behaviour and centralises the few platform decisions that Windows cannot
make the same way: private directory creation, file permission checks, process
liveness, inter-process locking, atomic replace retries and the location of the
pinned public trust anchor.

It deliberately depends only on the standard library so it can be imported
before the vendored ``requests``/``cryptography`` packages are on ``sys.path``.
"""
from __future__ import annotations

import contextlib
import hashlib
import json
import os
from pathlib import Path
import secrets
import shutil
import stat
import sys
import tempfile
import time

IS_WINDOWS = os.name == "nt"
IS_POSIX = os.name == "posix"

# ``os.O_NOFOLLOW`` is POSIX-only.  Windows does not follow reparse points for
# these files in practice, and the callers already reject symlinks explicitly.
O_NOFOLLOW = getattr(os, "O_NOFOLLOW", 0)


def default_state_root():
    """Return the default state/protocol root for manual (non-console) runs."""
    configured = os.environ.get("PENGPAI_STATE_ROOT")
    if configured:
        return Path(configured)
    if IS_WINDOWS:
        base = os.environ.get("LOCALAPPDATA") or str(Path.home() / "AppData" / "Local")
        return Path(base) / "Pengpai" / "protocol"
    return Path("/opt/guicang-native-bridge")


def default_identity(root=None):
    return Path(root if root is not None else default_state_root()) / "identity"


def canonical_root(root):
    """Resolve a root path without ever following a symlink at the root itself."""
    root = Path(root)
    if root.is_symlink():
        return root
    if not root.is_absolute():
        root = Path.cwd() / root
    if not root.exists():
        return root
    try:
        return root.resolve()
    except OSError:
        return root


# ---------------------------------------------------------------------------
# Permissions and directories
# ---------------------------------------------------------------------------

def chmod(path, mode):
    """Apply a POSIX permission mode; on Windows only enforce read-only bits.

    Windows ``os.chmod`` only controls the read-only attribute.  Runtime files
    are created writable and private by their location (``%LOCALAPPDATA%`` /
    per-user data directory), so applying POSIX modes is a no-op rather than a
    risky attribute change.
    """
    if IS_WINDOWS:
        return
    os.chmod(path, mode)


def ensure_dir(path, mode=0o700, *, parents=True):
    """Create ``path`` if needed and apply ``mode`` on POSIX.

    CPython 3.12.10 on Windows creates an inaccessible directory when
    ``os.mkdir(path, 0o700)`` is used (``PermissionError: [WinError 5]``).
    Windows therefore always creates directories with the default mode and the
    per-user location provides the protection.  Existing directories are never
    re-chmodded, matching the original ``mkdir(..., exist_ok=True)`` semantics.
    """
    path = Path(path)
    if path.is_dir():
        return path
    if IS_WINDOWS:
        path.mkdir(mode=0o777, parents=parents, exist_ok=True)
        return path
    path.mkdir(mode=mode, parents=parents, exist_ok=True)
    try:
        os.chmod(path, mode)
    except OSError:
        pass
    return path


def private_directory_ok(path):
    """Whether an identity directory has acceptable ownership/permissions."""
    if IS_WINDOWS:
        return True
    info = Path(path).stat()
    return info.st_uid == os.geteuid()


def private_file_ok(info):
    """Whether a stat result describes a regular, non-group/other-readable file."""
    if not stat.S_ISREG(info.st_mode):
        return False
    if IS_WINDOWS:
        return True
    return not (info.st_mode & 0o077) and info.st_uid == os.geteuid()


@contextlib.contextmanager
def portable_tempdir(prefix="pengpai-", dir=None):
    """Per-user temporary directory that works on Windows.

    ``tempfile.mkdtemp`` uses mode 0o700 and inherits the CPython/Windows
    inaccessible-directory problem, so Windows uses an unpredictable name in
    the per-user temp directory with the default mode instead.
    """
    if not IS_WINDOWS:
        with tempfile.TemporaryDirectory(prefix=prefix, dir=dir) as folder:
            yield folder
        return
    base = Path(dir) if dir is not None else Path(tempfile.gettempdir())
    candidate = None
    for _ in range(64):
        choice = base / (prefix + secrets.token_hex(8))
        try:
            choice.mkdir(mode=0o777)
        except FileExistsError:
            continue
        candidate = choice
        break
    if candidate is None:
        raise OSError("Unable to create a temporary directory")
    try:
        yield str(candidate)
    finally:
        shutil.rmtree(candidate, ignore_errors=True)


# ---------------------------------------------------------------------------
# Process inspection
# ---------------------------------------------------------------------------

if IS_WINDOWS:
    import ctypes
    from ctypes import wintypes

    _kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
    _kernel32.OpenProcess.argtypes = [wintypes.DWORD, wintypes.BOOL, wintypes.DWORD]
    _kernel32.OpenProcess.restype = wintypes.HANDLE
    _kernel32.CloseHandle.argtypes = [wintypes.HANDLE]
    _kernel32.CloseHandle.restype = wintypes.BOOL
    _kernel32.GetExitCodeProcess.argtypes = [wintypes.HANDLE, ctypes.POINTER(wintypes.DWORD)]
    _kernel32.GetExitCodeProcess.restype = wintypes.BOOL
    _kernel32.GetProcessTimes.argtypes = [wintypes.HANDLE, ctypes.POINTER(wintypes.FILETIME),
                                          ctypes.POINTER(wintypes.FILETIME),
                                          ctypes.POINTER(wintypes.FILETIME),
                                          ctypes.POINTER(wintypes.FILETIME)]
    _kernel32.GetProcessTimes.restype = wintypes.BOOL

    _PROCESS_QUERY_LIMITED_INFORMATION = 0x1000
    _STILL_ACTIVE = 259
    _ERROR_ACCESS_DENIED = 5


def is_pid_alive(pid):
    """Return True when ``pid`` names a live process (never signal it)."""
    if type(pid) is not int or pid <= 0:
        return False
    if IS_WINDOWS:
        handle = _kernel32.OpenProcess(_PROCESS_QUERY_LIMITED_INFORMATION, False, pid)
        if not handle:
            return ctypes.get_last_error() == _ERROR_ACCESS_DENIED
        try:
            code = wintypes.DWORD()
            if not _kernel32.GetExitCodeProcess(handle, ctypes.byref(code)):
                return False
            return code.value == _STILL_ACTIVE
        finally:
            _kernel32.CloseHandle(handle)
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        return True
    return True


def process_started_at(pid=None):
    """Return a Windows process creation timestamp (FILETIME ticks), else None."""
    if not IS_WINDOWS:
        return None
    pid = os.getpid() if pid is None else pid
    handle = _kernel32.OpenProcess(_PROCESS_QUERY_LIMITED_INFORMATION, False, pid)
    if not handle:
        return None
    try:
        creation = wintypes.FILETIME()
        exit_time = wintypes.FILETIME()
        kernel = wintypes.FILETIME()
        user = wintypes.FILETIME()
        if not _kernel32.GetProcessTimes(handle, ctypes.byref(creation), ctypes.byref(exit_time),
                                         ctypes.byref(kernel), ctypes.byref(user)):
            return None
        return (creation.dwHighDateTime << 32) | creation.dwLowDateTime
    finally:
        _kernel32.CloseHandle(handle)


def process_started_same(pid, started):
    if not is_pid_alive(pid):
        return False
    if not IS_WINDOWS or started is None:
        return True
    current = process_started_at(pid)
    return current is None or current == started


def listener_running(identity, runtime):
    """Whether ``runtime-ready.json`` describes a live listener for this identity.

    POSIX keeps the original ``/proc/<pid>/cmdline`` evidence.  Windows uses
    fields written by ``DfsRuntime._readiness`` (role, resolved identity path
    and process creation time) plus a real process liveness check, because
    ``os.kill(pid, 0)`` terminates a process on Windows and ``/proc`` is absent.
    """
    if not isinstance(runtime, dict):
        return False
    pid = runtime.get("pid")
    if type(pid) is not int or pid <= 0:
        return False
    identity = Path(identity)
    if IS_WINDOWS:
        resolved = str(identity.resolve())
        if runtime.get("role") != "native_udp_server":
            return False
        # Compare case-insensitively: Windows paths are case-insensitive.
        recorded = runtime.get("identity")
        if not isinstance(recorded, str) or os.path.normcase(recorded) != os.path.normcase(resolved):
            return False
        return process_started_same(pid, runtime.get("processStartedAt"))
    process = Path("/proc") / str(pid) / "cmdline"
    try:
        command = process.read_bytes().split(b"\0")
    except OSError:
        return False
    listener = Path(__file__).resolve().with_name("native_udp_server.py")
    # Keep the original mdns_advertiser POSIX evidence semantics: exact paths
    # as passed to the child, not symlink-resolved.
    return (str(listener).encode() in command and str(identity).encode() in command)


# ---------------------------------------------------------------------------
# Locks and atomic files
# ---------------------------------------------------------------------------

@contextlib.contextmanager
def interprocess_lock(path):
    """Cross-process exclusive lock for the discovery version counter.

    POSIX uses ``fcntl.flock`` exactly as before.  Windows uses
    ``msvcrt.locking`` on the first byte of a small lock file (created if
    missing) with a short retry loop.
    """
    path = Path(path)
    if path.is_symlink():
        raise ValueError("Unexpected lock symlink")
    fd = os.open(path, os.O_RDWR | os.O_CREAT | O_NOFOLLOW, 0o600)
    try:
        if IS_WINDOWS:
            import msvcrt
            if os.fstat(fd).st_size == 0:
                os.write(fd, b"\0")
            os.lseek(fd, 0, os.SEEK_SET)
            while True:
                try:
                    msvcrt.locking(fd, msvcrt.LK_NBLCK, 1)
                    break
                except OSError:
                    time.sleep(0.02)
            try:
                yield
            finally:
                os.lseek(fd, 0, os.SEEK_SET)
                try:
                    msvcrt.locking(fd, msvcrt.LK_UNLCK, 1)
                except OSError:
                    pass
        else:
            import fcntl
            fcntl.flock(fd, fcntl.LOCK_EX)
            try:
                yield
            finally:
                fcntl.flock(fd, fcntl.LOCK_UN)
    finally:
        os.close(fd)


def replace_retry(source, target, attempts=40, delay=0.025):
    """``os.replace`` with a short retry for Windows scanners/open readers."""
    source, target = str(source), str(target)
    for attempt in range(attempts):
        try:
            os.replace(source, target)
            return
        except PermissionError:
            if not IS_WINDOWS or attempt == attempts - 1:
                raise
            time.sleep(delay)


def link_exclusive(source, target):
    """Publish ``source`` as ``target`` only if the target does not exist.

    Uses a hard link (POSIX semantics) and falls back to ``O_EXCL`` on Windows
    volumes where hard links are unavailable.  Raises ``FileExistsError`` when
    another writer won.
    """
    try:
        os.link(source, target)
        return
    except FileExistsError:
        raise
    except OSError:
        if not IS_WINDOWS:
            raise
    flags = os.O_WRONLY | os.O_CREAT | os.O_EXCL | getattr(os, "O_BINARY", 0)
    fd = os.open(target, flags, 0o600)
    try:
        with open(source, "rb") as input_file, os.fdopen(fd, "wb") as output:
            shutil.copyfileobj(input_file, output)
            output.flush()
            os.fsync(output.fileno())
    except BaseException:
        try:
            os.unlink(target)
        except OSError:
            pass
        raise


# ---------------------------------------------------------------------------
# Disk usage and smbclient
# ---------------------------------------------------------------------------

def disk_usage(path):
    """Return ``(total_bytes, available_bytes)`` for the filesystem at path."""
    if hasattr(os, "statvfs"):
        state = os.statvfs(path)
        return state.f_blocks * state.f_frsize, state.f_bavail * state.f_frsize
    usage = shutil.disk_usage(path)
    return usage.total, usage.free


def smbclient_executable():
    """Locate smbclient; ``PENGPAI_SMBCLIENT`` may point at a Windows build."""
    configured = os.environ.get("PENGPAI_SMBCLIENT")
    if configured:
        candidate = Path(configured)
        if not candidate.is_file():
            raise OSError("PENGPAI_SMBCLIENT does not name an executable file")
        return str(candidate)
    found = shutil.which("smbclient")
    if found:
        return found
    raise OSError(
        "smbclient is not installed or not on PATH; set PENGPAI_SMBCLIENT to a "
        "Samba client executable to enable the SMB-backed file service"
    )


# ---------------------------------------------------------------------------
# Signals
# ---------------------------------------------------------------------------

def install_termination_handler(callback):
    """Install graceful-stop handlers where the platform supports them.

    Windows delivers ``CTRL_BREAK_EVENT`` as SIGBREAK when a console process
    group is signalled; ``TerminateProcess`` (Popen.terminate) is abrupt and
    cannot run handlers.  The bridge therefore also uses cooperative stop
    files for its children on Windows.
    """
    import signal
    for name in ("SIGTERM", "SIGINT", "SIGBREAK"):
        number = getattr(signal, name, None)
        if number is None:
            continue
        try:
            signal.signal(number, lambda *_: callback())
        except (ValueError, OSError):
            pass


def install_exit_handler():
    """Original child behaviour: turn a termination request into SystemExit(0)."""
    def terminate_cleanly(*_):
        raise SystemExit(0)
    install_termination_handler(terminate_cleanly)


# ---------------------------------------------------------------------------
# Pinned public trust anchor
# ---------------------------------------------------------------------------

def public_root_file_candidates():
    here = Path(__file__).resolve().parent
    candidates = []
    explicit = os.environ.get("PENGPAI_PUBLIC_ROOT_FILE")
    if explicit:
        candidates.append(Path(explicit))
    candidates.extend([
        here / "public-root.json",
        here.parent / "public-root.json",
        here / "public-root-0efa59bd9691.json",
    ])
    return candidates


def ensure_public_root_env():
    """Populate ``PENGPAI_PUBLIC_ROOT`` from a bundled JSON file when absent.

    Returns the JSON text, or None if no usable anchor was found.  The JSON is
    the Go-verified anchor (publicKey, subject, notBefore, notAfter,
    maxPathLen); the old root certificate itself is never x509-parsed in Python.
    """
    current = os.environ.get("PENGPAI_PUBLIC_ROOT")
    if current and current.strip():
        return current
    for candidate in public_root_file_candidates():
        try:
            if candidate.is_symlink() or not candidate.is_file():
                continue
            text = candidate.read_text(encoding="utf-8").strip()
            if not text.startswith("{"):
                continue
            data = json.loads(text)
            if not isinstance(data, dict) or not all(
                    key in data for key in ("publicKey", "subject", "notBefore", "notAfter", "maxPathLen")):
                continue
        except (OSError, ValueError):
            continue
        os.environ["PENGPAI_PUBLIC_ROOT"] = text
        return text
    return None


def read_public_root_text():
    """Return anchor JSON text from env (JSON or path) or bundled files."""
    raw = os.environ.get("PENGPAI_PUBLIC_ROOT")
    if raw:
        stripped = raw.strip()
        if stripped.startswith("{"):
            return stripped
        # Convenience for launchers that pass a path in the env variable.
        candidate = Path(stripped)
        if candidate.is_file() and not candidate.is_symlink():
            return candidate.read_text(encoding="utf-8").strip()
        return raw
    return ensure_public_root_env()


def anchor_digest(text):
    return hashlib.sha256(text.encode("utf-8")).hexdigest()[:16]
