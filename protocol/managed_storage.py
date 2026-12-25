"""Private application SMB instance and a confined NAS-local metadata provider."""
from contextlib import contextmanager
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import shutil
import socket
import stat
import subprocess
import sys

from dfs_rpc_service import SambaUserInfo, PathInfo
from platform_compat import IS_WINDOWS, disk_usage, smbclient_executable

DEVICE_ROOTS = '.guicang-devices'
RESTORE_ROOTS = '.guicang-restore'
BACKUP_FOLDERS = ('.AllBackup', '.AppBackup')
DEVICE_ID = re.compile(r'[0-9a-f]{12}')
DEVICE_DIRECTORY_NAME = re.compile(r'(?:[A-Za-z0-9_ \u4e00-\u9fff-]{1,32}--)?([0-9a-f]{12})')


def _smb_probe_helper():
    """Locate the native Go SMB readiness helper on Windows, if available.

    ``PENGPAI_SMB_PROBE_EXE`` (backend contract) and ``PENGPAI_SMB_HELPER``
    (SMB helper naming) are both accepted.  An explicitly configured but
    missing path means "no helper" and keeps the TCP fallback; auto-discovery
    is only used when neither variable is set.
    """
    if not IS_WINDOWS:
        return None
    configured = [os.environ.get('PENGPAI_SMB_PROBE_EXE'), os.environ.get('PENGPAI_SMB_HELPER')]
    for value in configured:
        if value:
            candidate = Path(value)
            return candidate if candidate.is_file() else None
    here = Path(__file__).resolve().parent
    executable = Path(sys.executable).resolve()
    candidates = [
        executable.parent / 'pengpai-smbd.exe',
        executable.parent.parent / 'pengpai-smbd.exe',
        executable.parent / 'smb' / 'bin' / 'pengpai-smbd.exe',
        executable.parent.parent / 'smb' / 'bin' / 'pengpai-smbd.exe',
        here / 'pengpai-smbd.exe',
        here.parent / 'smb' / 'bin' / 'pengpai-smbd.exe',
        here.parent / 'smb' / 'pengpai-smbd.exe',
        here.parent / 'bin' / 'pengpai-smbd.exe',
        here.parent.parent / 'bin' / 'pengpai-smbd.exe',
        Path.cwd() / 'pengpai-smbd.exe',
        Path.cwd() / 'smb' / 'bin' / 'pengpai-smbd.exe',
    ]
    for candidate in candidates:
        try:
            if candidate.is_file():
                return candidate
        except OSError:
            continue
    found = shutil.which('pengpai-smbd.exe') or shutil.which('pengpai-smbd')
    return Path(found) if found else None


def backup_device_directory_name(market_name, device_id):
    if not isinstance(market_name, str):
        return device_id
    label = re.sub(r'[^A-Za-z0-9_\u4e00-\u9fff-]', ' ', market_name)
    label = ' '.join(label.split())[:32].strip(' -_')
    return label + '--' + device_id if label else device_id


def storage_account_key(uid):
    if not isinstance(uid, str) or not uid.isascii() or not uid.isdigit():
        raise ValueError('Invalid authorized Xiaomi account')
    return hashlib.sha256(b'guicang/storage-account/v1\0' + uid.encode('ascii')).hexdigest()


class ManagedStorage:
    remote = False

    def __init__(self, configuration, account_key=None):
        path = Path(configuration)
        if path.is_symlink():
            raise ValueError('Invalid private storage configuration')
        info = path.stat()
        # POSIX enforces 0600-style privacy explicitly.  Windows has no POSIX
        # mode emulation that reflects the real ACL, so privacy is provided by
        # the per-user data directory and the console-managed config location.
        if not IS_WINDOWS and stat.S_IMODE(info.st_mode) & 0o077:
            raise ValueError('Storage configuration must be private')
        config = json.loads(path.read_text(encoding='utf-8'))
        if config.pop('accountKey', None) != account_key:
            raise ValueError('File service belongs to another account')
        self.remote = config.pop('remote', False)
        if type(self.remote) is not bool:
            raise ValueError('Invalid storage configuration fields')
        expected = {'user', 'password', 'port', 'share', 'directory', 'localRoot'}
        if set(config) - {'enabled'} != expected or config.get('enabled', True) is not True:
            raise ValueError('Invalid storage configuration fields')
        self.user = config['user']
        self.password = config['password']
        self.port = config['port']
        self.share = config['share']
        self.directory = config['directory']
        self.root = Path(config['localRoot'])
        if (not isinstance(self.user, str) or not re.fullmatch(r'[a-z0-9_.-]+', self.user) or
                not isinstance(self.password, str) or not self.password or any(c in self.password for c in '\r\n\0')):
            raise ValueError('Invalid dedicated storage account')
        if type(self.port) is not int or not 1024 <= self.port <= 65535:
            raise ValueError('Invalid dedicated SMB port')
        if self.share != 'XiaomiStorage' or self.directory != self.root.name or any(c in self.directory for c in '/\\\r\n\0'):
            raise ValueError('Invalid dedicated storage root')
        if not self.root.is_absolute() or not self.root.is_dir() or self.root.resolve() != self.root:
            raise ValueError('Invalid local storage directory')
        if self.remote:
            self.root_device = self.root.stat().st_dev
        self.dfs_root = '/' + self.share + '/' + self.directory
        # Read-only check against the same independent SMB endpoint advertised to
        # the phone. No administrator password or global SMB configuration is used.
        # The account container can be traversable without allowing a listing.
        # Probe exactly the directory advertised to the phone. -D takes a single
        # argument; never interpolate a directory into smbclient's command parser.
        if self.directory in ('', '.', '..'):
            raise ValueError('Invalid dedicated storage root')
        # POSIX keeps the strict smbclient probe.  Native Windows builds may not
        # ship smbclient; PENGPAI_SMB_PROBE=off skips the probe, otherwise the
        # Go SMB helper (real SMB2 negotiate + NTLMv2 login + tree-connect) is
        # preferred, falling back to a TCP connect to the loopback port or to
        # smbclient when one is available. Never print probe output.
        probe_mode = os.environ.get('PENGPAI_SMB_PROBE', 'auto').strip().lower()
        if probe_mode in {'off', '0', 'false', 'no', 'none', 'skip'}:
            return
        probe_exe = _smb_probe_helper() if probe_mode not in {'tcp', 'connect'} else None
        if probe_exe is not None:
            command = [str(probe_exe), '-config', str(path.resolve()), '-probe']
            probe_host = os.environ.get('PENGPAI_SMB_PROBE_HOST')
            if probe_host:
                command.extend(['-probe-host', probe_host])
            try:
                checked = subprocess.run(command, capture_output=True, timeout=12)
            except (OSError, subprocess.TimeoutExpired):
                raise ValueError('Dedicated SMB endpoint is unavailable') from None
            if checked.returncode != 0:
                raise ValueError('Dedicated SMB endpoint is unavailable')
            return
        smbclient = os.environ.get('PENGPAI_SMBCLIENT') or shutil.which('smbclient')
        if probe_mode in {'tcp', 'connect'} or (IS_WINDOWS and not smbclient):
            try:
                with socket.create_connection(('127.0.0.1', self.port), timeout=3):
                    pass
            except OSError:
                raise ValueError('Dedicated SMB endpoint is unavailable') from None
            return
        command = [smbclient or 'smbclient', '//127.0.0.1/' + self.share, '-p', str(self.port), '-m', 'SMB3',
                   '-U', self.user, '-D', self.directory, '-c', 'ls']
        probe = subprocess.run(command, input=(self.password + '\n').encode(), capture_output=True, timeout=3)
        # Never return raw SMB output (paths, names, authentication details).
        statuses = set(re.findall(rb'\bNT_STATUS_[A-Z0-9_]+\b', probe.stderr + b'\n' + probe.stdout))
        if probe.returncode or statuses:
            for status, reason in ((b'NT_STATUS_LOGON_FAILURE', 'Dedicated SMB login failed'),
                                   (b'NT_STATUS_ACCESS_DENIED', 'Dedicated SMB access denied'),
                                   (b'NT_STATUS_BAD_NETWORK_NAME', 'Dedicated SMB share missing'),
                                   (b'NT_STATUS_CONNECTION_REFUSED', 'Dedicated SMB connection failed')):
                if status in statuses:
                    raise ValueError(reason)
            raise ValueError('Dedicated SMB endpoint is unavailable')

    def device_root(self, device_id, market_name=None):
        if not isinstance(device_id, str) or not DEVICE_ID.fullmatch(device_id):
            raise ValueError('Invalid backup device ID')
        parent = self.root / DEVICE_ROOTS
        if parent.resolve() != parent:
            raise ValueError('Invalid backup device directory')
        try:
            matches = []
            for directory in parent.iterdir():
                match = DEVICE_DIRECTORY_NAME.fullmatch(directory.name)
                if match and match[1] == device_id:
                    matches.append(directory)
        except FileNotFoundError:
            matches = []
        if len(matches) > 1:
            raise ValueError('Multiple backup directories for the same device')
        if matches:
            directory = matches[0]
            if directory.is_symlink() or not directory.is_dir():
                raise ValueError('Invalid backup device directory')
            return directory
        return parent / backup_device_directory_name(market_name, device_id)

    def ensure_device_root(self, device_id, market_name=None):
        # Only the two application-owned levels may be created. Re-resolve
        # once if a device directory changed while it was being prepared.
        for attempt in range(2):
            if not self.root.is_dir() or self.root.resolve() != self.root:
                raise ValueError('Backup root is unavailable')
            if self.remote and self.root.stat().st_dev != self.root_device:
                raise ValueError('Backup root is unavailable')
            try:
                target = self.device_root(device_id, market_name)
                for directory, mode in ((target.parent, 0o750), (target, 0o770)):
                    directory.mkdir(mode=mode, exist_ok=True)
                    if directory.resolve() != directory or directory.is_symlink():
                        raise ValueError('Invalid backup device directory')
                    if not stat.S_ISDIR(directory.stat().st_mode):
                        raise ValueError('Invalid backup device directory')
                    if self.remote:
                        if directory.stat().st_dev != self.root_device or not os.access(directory, os.R_OK | os.W_OK | os.X_OK):
                            raise ValueError('Backup root is unavailable')
                    else:
                        directory.chmod(mode)
                return target
            except FileNotFoundError as error:
                if attempt:
                    raise ValueError('Backup device directory changed') from error

    def active_restore_root(self, device_id):
        if not isinstance(device_id, str) or not DEVICE_ID.fullmatch(device_id):
            raise ValueError('Invalid backup device ID')
        share = self.root / RESTORE_ROOTS
        pointer = share / 'active.json'
        try:
            info = pointer.lstat()
            if pointer.resolve() != pointer or not stat.S_ISREG(info.st_mode) or info.st_size > 1024:
                return None
            data = json.loads(pointer.read_text(encoding='utf-8'))
            if not isinstance(data, dict):
                return None
            job, source = data.get('taskId'), data.get('sourceDeviceId')
            if (isinstance(job, str) and re.fullmatch(r'[0-9a-f]{24}', job)
                    and isinstance(source, str) and re.fullmatch(r'[0-9a-f]{12}', source)):
                target = share / source / job
                if target.resolve() == target and target.is_dir():
                    return target
        except (OSError, ValueError, RuntimeError):
            pass
        return None

    def local_path(self, value, *, device_id=None):
        target, _, _ = self._storage_path(value, device_id)
        return target

    def _storage_path(self, value, device_id):
        if not isinstance(value, str) or '\0' in value or '\\' in value:
            raise ValueError('Invalid storage path')
        pure = PurePosixPath(value)
        if str(pure) != value or '..' in pure.parts or '.' in value.split('/'):
            raise ValueError('Noncanonical storage path')
        if value != self.dfs_root and not value.startswith(self.dfs_root + '/'):
            raise ValueError('Path outside application storage')
        suffix = value[len(self.dfs_root):].lstrip('/')
        target = self.root.joinpath(*PurePosixPath(suffix).parts)
        restore = self.active_restore_root(device_id) if device_id is not None else None
        scope = restore or (self.device_root(device_id) if device_id is not None else self.root)
        if not target.is_relative_to(scope):
            raise ValueError('Path outside phone backup directory')
        parts = target.relative_to(scope).parts
        if restore is not None:
            if IS_WINDOWS:
                # Native Windows has no FUSE: RestoreManager materialises the
                # read-only view as real private copies directly at
                # <root>/.guicang-restore/<source>/<job>.  The Go SMB helper is
                # started with -serve-root <parent of root>, so a phone path
                # "Backup/.guicang-restore/<source>/<job>/..." already lands
                # on that view root on disk.  Resolve it directly instead of
                # inserting the Linux Samba wrapper prefix.
                target = restore.joinpath(*parts)
            else:
                # Samba uses the FUSE mount as its share root, with the
                # original DFS path inside it.
                target = restore.joinpath(self.directory, restore.relative_to(self.root), *parts)
        resolved = target.resolve(strict=False)
        if not resolved.is_relative_to(self.root) or resolved != target:
            raise ValueError('Storage symlink escape')
        return target, parts, restore

    @staticmethod
    def _backup_view(folder):
        # A bounded metadata sample, never a recursive scan or a claim that
        # the phone fetched the descriptor over SMB.
        try:
            if folder.resolve() != folder:
                return 'unknown'
            phase = 'empty'
            with os.scandir(folder) as entries:
                for index, entry in enumerate(entries):
                    if index == 32:
                        return 'unknown'
                    if not entry.is_dir(follow_symlinks=False) or entry.name.startswith('.'):
                        continue
                    phase = 'incomplete'
                    descriptor = Path(entry.path) / 'descript.xml'
                    if not descriptor.is_symlink() and descriptor.is_file():
                        return 'descriptor'
            return phase
        except FileNotFoundError:
            return 'missing'
        except (OSError, RuntimeError):
            return 'unknown'

    def exists(self, peer, path, *, device_id=None, observe_backup=None, observe_blocked_backup=None, observe_view=None):
        target, parts, restore = self._storage_path(path, device_id)
        exists = target.exists()
        if observe_view and parts == ('.AllBackup',):
            observe_view(target, restore is not None)
        if len(parts) == 2 and parts[0] in BACKUP_FOLDERS:
            if restore is None and observe_backup:
                observe_backup(target, exists)
            elif (restore is not None and not exists and observe_blocked_backup and
                    re.fullmatch(r'[0-9]{8}_[0-9]{6}', parts[1])):
                observe_blocked_backup(restore.joinpath(*parts), restore.name)
        return exists

    @contextmanager
    def _parent_fd(self, target):
        # Walk from the authorized root again at open time. A directory may
        # have been replaced over SMB since the initial path validation.
        if os.open not in os.supports_dir_fd:
            yield None, target
            return
        flags = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW
        directory = os.open(self.root, flags)
        try:
            for component in target.parent.relative_to(self.root).parts:
                child = os.open(component, flags, dir_fd=directory)
                os.close(directory)
                directory = child
            yield directory, target.name
        finally:
            os.close(directory)

    def remove_backup_metadata(self, peer, path, *, device_id):
        target, parts, restore = self._storage_path(path, device_id)
        if len(parts) == 2 and parts[0] in BACKUP_FOLDERS:
            raise ValueError('Backup directory cleanup refused')
        if len(parts) != 3 or parts[0] not in BACKUP_FOLDERS or parts[1].startswith('.'):
            raise ValueError('Unexpected backup metadata path')
        descriptor = target.name in ('descript.xml', '.descript_tmp.xml')
        payload = target.suffix.lower() in ('.bak', '.zip', '.baksd_pak')
        if target.name == 'end':
            raise ValueError('Backup end marker cleanup refused')
        if target.name != 'restoring' and (restore is not None or not (descriptor or payload)):
            raise ValueError('Unexpected backup metadata path')
        # The phone calls removeDirectory even for a single failed upload.
        # An absent file is already clean. Never remove nonempty payloads:
        # the phone also uses the existing length to resume an interrupted file.
        try:
            with self._parent_fd(target) as (directory, name):
                info = os.stat(name, dir_fd=directory, follow_symlinks=False)
                if not stat.S_ISREG(info.st_mode):
                    raise ValueError('Invalid backup metadata')
                if payload and info.st_size:
                    if target.suffix.lower() == '.zip':
                        raise ValueError('Backup archive cleanup refused')
                    raise ValueError('Backup payload cleanup refused')
                if not descriptor and info.st_size:
                    raise ValueError('Invalid backup metadata')
                if descriptor or payload:
                    end = target.parent / 'end' if directory is None else 'end'
                    try:
                        os.stat(end, dir_fd=directory, follow_symlinks=False)
                    except FileNotFoundError:
                        pass
                    else:
                        raise ValueError('Cannot replace a finished backup descriptor')
                os.unlink(name, dir_fd=directory)
        except FileNotFoundError:
            # A missing/unmounted storage root is a service error, not success.
            self.root.stat()

    def file_md5(self, peer, path, cancelled, *, device_id):
        target, parts, _ = self._storage_path(path, device_id)
        if len(parts) < 3 or parts[0] not in BACKUP_FOLDERS or parts[1].startswith('.'):
            raise ValueError('Unexpected backup metadata path')
        flags = os.O_RDONLY | getattr(os, 'O_NOFOLLOW', 0) | getattr(os, 'O_NONBLOCK', 0) | getattr(os, 'O_BINARY', 0)
        with self._parent_fd(target) as (directory, name):
            with os.fdopen(os.open(name, flags, dir_fd=directory), 'rb') as source:
                before = os.fstat(source.fileno())
                if not stat.S_ISREG(before.st_mode) or before.st_nlink != 1:
                    raise ValueError('Invalid backup metadata')
                digest = hashlib.md5(usedforsecurity=False)
                remaining = before.st_size
                while remaining:
                    if cancelled.is_set():
                        raise ValueError('Checksum cancelled')
                    block = source.read(min(remaining, 1024 * 1024))
                    if not block:
                        raise ValueError('File changed during checksum')
                    digest.update(block)
                    remaining -= len(block)
                after = os.fstat(source.fileno())
                current = os.stat(name, dir_fd=directory, follow_symlinks=False)
                if (not os.path.samestat(after, current) or before.st_size != after.st_size or
                        before.st_mtime_ns != after.st_mtime_ns or before.st_ctime_ns != after.st_ctime_ns):
                    raise ValueError('File changed during checksum')
                return digest.hexdigest()

    def path_info(self, peer, *, device_id=None, market_name=None, observe_view=None):
        dfs_path = self.dfs_root
        if device_id is not None:
            restore = self.active_restore_root(device_id)
            target = restore or self.ensure_device_root(device_id, market_name)
            relative = target.relative_to(self.root)
            dfs_path += '/' + relative.as_posix()
            if observe_view:
                # Inspect the same view we just selected, without resolving the
                # active share a second time or making diagnostics gate the RPC.
                if IS_WINDOWS:
                    # Windows materialises the restore view directly at the
                    # restore job root (no Samba/FUSE wrapper prefix).
                    view = restore or target
                else:
                    view = restore / self.directory / relative if restore else target
                observe_view(view / '.AllBackup', restore is not None)
        total, available = disk_usage(self.root)
        return [PathInfo(0, self.share, dfs_path, total, available)]

    def samba_info(self):
        return SambaUserInfo(self.user, self.password, self.port, self.share, (self.share,))
