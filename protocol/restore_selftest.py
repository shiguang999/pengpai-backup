"""Standalone protocol-side checks for the Windows cross-device restore view.

Run from this directory with the protocol dependencies available:

    set PENGPAI_SMB_PROBE=off
    python restore_selftest.py

Everything happens under a temporary directory. No SMB server, no installed
backup files and no real active restore pointer are touched.
"""

from __future__ import annotations

import hashlib
import json
import os
from pathlib import Path
import shutil
import sys
import uuid

os.environ.setdefault('PENGPAI_SMB_PROBE', 'off')
sys.path.insert(0, str(Path(__file__).resolve().parent))

import managed_storage  # noqa: E402
from managed_storage import ManagedStorage  # noqa: E402


TARGET_DEVICE = 'a1b2c3d4e5f6'
SOURCE_DEVICE = 'deadbeefcafe'
TASK_ID = '0123456789abcdef01234567'

checks = 0


def check(condition, message):
    global checks
    checks += 1
    if not condition:
        raise AssertionError(message)


def expect_value_error(call, message):
    try:
        call()
    except ValueError:
        return
    raise AssertionError(message)


def write(path, data):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_bytes(data if isinstance(data, bytes) else data.encode('utf-8'))
    return path


def tree_digest(root):
    out = {}
    for path in sorted(root.rglob('*')):
        if path.is_file() and not path.is_symlink():
            rel = path.relative_to(root).as_posix()
            out[rel] = (path.stat().st_size, hashlib.sha256(path.read_bytes()).hexdigest())
    return out


def main():
    base = os.environ.get('PENGPAI_RESTORE_SELFTEST_TMP') or None
    if base:
        os.makedirs(base, exist_ok=True)
    else:
        base = os.environ.get('TEMP') or os.environ.get('TMP') or '.'
    tmp = (Path(base) / ('rsel-' + uuid.uuid4().hex[:8])).resolve()
    os.makedirs(tmp)
    root = tmp / 'Backup'
    root.mkdir()
    parent = root.parent  # this is what the Windows SMB helper serves

    # Normal target-device backup (the phone that would receive the restore).
    target_dir = root / '.guicang-devices' / ('Xiaomi 15 Ultra--' + TARGET_DEVICE)
    write(target_dir / '.AllBackup' / 'own1' / 'descript.xml', '<own/>')
    write(target_dir / '.AllBackup' / 'own1' / 'own.txt', 'target own backup')
    write(target_dir / '.AllBackup' / 'own1' / 'end', '')

    # Source-device verified backups on the NAS.
    source_dir = root / '.guicang-devices' / ('Xiaomi 15 Ultra--' + SOURCE_DEVICE)
    write(source_dir / '.AllBackup' / 'all1' / 'descript.xml', '<backup/>')
    write(source_dir / '.AllBackup' / 'all1' / 'notes.txt', 'source notes')
    write(source_dir / '.AllBackup' / 'all1' / '相册' / '照片 1.jpg', b'JPEGDATA')
    write(source_dir / '.AllBackup' / 'all1' / 'end', '')
    write(source_dir / '.AppBackup' / 'app1' / 'descript.xml', '<apps/>')
    write(source_dir / '.AppBackup' / 'app1' / 'app.dat', b'A' * 77)
    write(source_dir / '.AppBackup' / 'app1' / 'end', '')
    source_digest = tree_digest(source_dir)

    # What RestoreManager stages: a private copy of the source records at the
    # job root, plus the original active.json pointer contract.
    view_root = root / '.guicang-restore' / SOURCE_DEVICE / TASK_ID
    write(view_root / '.AllBackup' / 'all1' / 'descript.xml', '<backup/>')
    write(view_root / '.AllBackup' / 'all1' / 'notes.txt', 'source notes')
    write(view_root / '.AllBackup' / 'all1' / '相册' / '照片 1.jpg', b'JPEGDATA')
    write(view_root / '.AllBackup' / 'all1' / 'end', '')
    write(view_root / '.AppBackup' / 'app1' / 'descript.xml', '<apps/>')
    write(view_root / '.AppBackup' / 'app1' / 'app.dat', b'A' * 77)
    write(view_root / '.AppBackup' / 'app1' / 'end', '')
    pointer = root / '.guicang-restore' / 'active.json'

    config = tmp / 'storage.json'
    config.write_text(json.dumps({
        'accountKey': None,
        'user': 'pengpai',
        'password': 'selftest-not-a-real-password',
        'port': 1445,
        'share': 'XiaomiStorage',
        'directory': 'Backup',
        'localRoot': str(root),
        'enabled': True,
    }), encoding='utf-8')
    storage = ManagedStorage(config, None)
    dfs_root = storage.dfs_root
    check(dfs_root == '/XiaomiStorage/Backup', 'unexpected dfs_root: %r' % dfs_root)
    check(isinstance(storage, ManagedStorage), 'ManagedStorage did not initialise')

    # --- normal mode (no active share) is unchanged -----------------------
    check(storage.active_restore_root(SOURCE_DEVICE) is None, 'fixture unexpectedly active')
    normal_info = storage.path_info(None, device_id=TARGET_DEVICE, market_name='Xiaomi 15 Ultra')[0]
    check(normal_info.absolute_path == dfs_root + '/.guicang-devices/Xiaomi 15 Ultra--' + TARGET_DEVICE,
          'normal DFS root changed: %r' % normal_info.absolute_path)
    normal_phone_path = normal_info.absolute_path + '/.AllBackup/own1/own.txt'
    check(storage.local_path(normal_phone_path, device_id=TARGET_DEVICE) ==
          target_dir / '.AllBackup' / 'own1' / 'own.txt',
          'normal target path mapping changed')
    check(storage.exists(None, normal_phone_path, device_id=TARGET_DEVICE) is True,
          'normal target file not found')
    normal_source_info = storage.path_info(None, device_id=SOURCE_DEVICE)[0]
    check(normal_source_info.absolute_path.endswith('/.guicang-devices/Xiaomi 15 Ultra--' + SOURCE_DEVICE),
          'normal source DFS root changed: %r' % normal_source_info.absolute_path)

    # Doing a normal backup write to the target device must not affect source.
    target_new = storage.local_path(normal_info.absolute_path + '/.AllBackup/new1/new.txt',
                                    device_id=TARGET_DEVICE)
    write(target_new, 'written by target phone')
    check(tree_digest(source_dir) == source_digest, 'normal write changed source')
    target_new.unlink()

    # --- active restore: the source phone is served the shared view ------
    # RestoreManager writes this pointer only after staging is complete.
    write(pointer, json.dumps({'taskId': TASK_ID, 'sourceDeviceId': SOURCE_DEVICE}))
    active = storage.active_restore_root(SOURCE_DEVICE)
    check(active == view_root, 'active_restore_root=%r want %r' % (active, view_root))
    info = storage.path_info(None, device_id=SOURCE_DEVICE, market_name='Xiaomi 15 Ultra')[0]
    expected_root = dfs_root + '/.guicang-restore/' + SOURCE_DEVICE + '/' + TASK_ID
    check(info.absolute_path == expected_root, 'restore DFS root=%r want %r' % (info.absolute_path, expected_root))
    # Even the source phone's original device directory is no longer addressable.
    expect_value_error(lambda: storage.local_path(dfs_root + '/.guicang-devices/Xiaomi 15 Ultra--' + SOURCE_DEVICE
                                                  + '/.AllBackup/all1/notes.txt', device_id=SOURCE_DEVICE),
                       'original source path must be out of scope during restore')

    # The phone appends DFS-relative paths to the advertised root.
    phone_path = info.absolute_path + '/.AllBackup/all1/notes.txt'
    mapped = storage.local_path(phone_path, device_id=SOURCE_DEVICE)
    check(mapped == view_root / '.AllBackup' / 'all1' / 'notes.txt',
          'Windows restore mapping=%r' % mapped)
    check(mapped.is_file() and mapped.read_text(encoding='utf-8') == 'source notes', 'staged file missing')
    check(mapped.resolve() != (source_dir / '.AllBackup' / 'all1' / 'notes.txt').resolve(),
          'restore view is pointing at the source file')
    check(not os.path.samefile(mapped, source_dir / '.AllBackup' / 'all1' / 'notes.txt'),
          'restore view must be a copy, not the source file')
    check(mapped.resolve().is_relative_to(view_root), 'restore mapping escaped the view root')
    check(storage.exists(None, phone_path, device_id=SOURCE_DEVICE) is True, 'staged lookup returned false')

    unicode_path = info.absolute_path + '/.AllBackup/all1/相册/照片 1.jpg'
    check(storage.local_path(unicode_path, device_id=SOURCE_DEVICE).read_bytes() == b'JPEGDATA',
          'unicode staged path not readable')
    app_path = info.absolute_path + '/.AppBackup/app1/app.dat'
    check(storage.local_path(app_path, device_id=SOURCE_DEVICE).read_bytes() == b'A' * 77,
          'app backup staged file not readable')
    check(storage.local_path(info.absolute_path + '/.AllBackup/all1/end',
                             device_id=SOURCE_DEVICE).is_file(), 'end marker missing in view')

    # Simulate the real SMB helper (serve-root = parent of Backup): the phone
    # sends the path relative to the XiaomiStorage share, using backslashes.
    if managed_storage.IS_WINDOWS:
        smb_relative = phone_path[len('/XiaomiStorage/'):].replace('/', '\\')
        check(smb_relative.startswith('Backup\\.guicang-restore\\' + SOURCE_DEVICE + '\\' + TASK_ID + '\\'),
              'unexpected SMB relative path: %r' % smb_relative)
        helper_target = parent / smb_relative.replace('\\', '/')
        check(helper_target.resolve() == mapped.resolve(),
              'SMB helper would read %r but protocol maps %r' % (helper_target, mapped))

    # Original behaviour: while the share is active the view is advertised to
    # every authenticated phone on this account ("所有手机的还原入口都会显示
    # 这台手机的已校验备份"). The receiving phone therefore resolves the same
    # view root; its own normal backup directory is hidden during the share.
    other_info = storage.path_info(None, device_id=TARGET_DEVICE)[0]
    check(other_info.absolute_path == expected_root,
          'other phone was not advertised the shared view: %r' % other_info.absolute_path)
    check(storage.local_path(phone_path, device_id=TARGET_DEVICE) == mapped,
          'other phone does not resolve the shared view')
    check(storage.active_restore_root(TARGET_DEVICE) == view_root,
          'target device should see the shared view while active')

    # Writes to source metadata through the protocol are refused (only the
    # staging copy's transient 'restoring' marker may be unlinked).
    expect_value_error(lambda: storage.remove_backup_metadata(
        None, info.absolute_path + '/.AllBackup/all1/end', device_id=SOURCE_DEVICE),
        'removing end from restore view should be refused')
    expect_value_error(lambda: storage.remove_backup_metadata(
        None, info.absolute_path + '/.AllBackup/all1/descript.xml', device_id=SOURCE_DEVICE),
        'removing descript.xml from restore view should be refused')
    check((source_dir / '.AllBackup' / 'all1' / 'end').is_file(), 'source end marker removed')
    check((source_dir / '.AllBackup' / 'all1' / 'descript.xml').is_file(), 'source descriptor removed')
    # A transient "restoring" marker is allowed inside the copy (as in the
    # original FUSE view) and still never touches source.
    marker = storage.local_path(info.absolute_path + '/.AllBackup/all1/restoring', device_id=SOURCE_DEVICE)
    marker.write_bytes(b'')  # the marker is a zero-byte control file
    storage.remove_backup_metadata(None, info.absolute_path + '/.AllBackup/all1/restoring',
                                   device_id=SOURCE_DEVICE)
    check(not marker.exists(), 'restoring marker was not removed from the copy')
    check(tree_digest(source_dir) == source_digest, 'restore activity modified the source tree')

    # Path traversal / non-canonical paths are rejected.
    for bad in (info.absolute_path + '/../' + SOURCE_DEVICE + '/' + TASK_ID + '/active.json',
                info.absolute_path + '//.AllBackup',
                info.absolute_path + '/.AllBackup/../.AllBackup',
                'XiaomiStorage/Backup/.guicang-restore/' + SOURCE_DEVICE + '/' + TASK_ID,
                dfs_root + '/.guicang-restore/' + SOURCE_DEVICE + '/' + TASK_ID + '.',
                info.absolute_path + '/.AllBackup/all1/notes.txt\\..\\end'):
        expect_value_error(lambda bad=bad: storage.local_path(bad, device_id=SOURCE_DEVICE),
                           'traversal path accepted: %r' % bad)

    # --- Linux behaviour is preserved (monkeypatch the platform constant) -
    saved = managed_storage.IS_WINDOWS
    try:
        managed_storage.IS_WINDOWS = False
        linux_target = storage.local_path(phone_path, device_id=SOURCE_DEVICE)
        expected_linux = (view_root / 'Backup' / '.guicang-restore' / SOURCE_DEVICE / TASK_ID
                          / '.AllBackup' / 'all1' / 'notes.txt')
        check(linux_target == expected_linux, 'Linux restore mapping changed: %r' % linux_target)
        linux_info = storage.path_info(None, device_id=SOURCE_DEVICE)[0]
        check(linux_info.absolute_path == expected_root, 'Linux path_info changed: %r' % linux_info.absolute_path)
    finally:
        managed_storage.IS_WINDOWS = saved

    # --- pointer validity / fallback to normal mode -----------------------
    pointer.write_text(json.dumps({'taskId': 'not-a-job', 'sourceDeviceId': SOURCE_DEVICE}))
    check(storage.active_restore_root(SOURCE_DEVICE) is None, 'malformed pointer accepted')
    fallback = storage.path_info(None, device_id=SOURCE_DEVICE)[0]
    check(fallback.absolute_path == normal_source_info.absolute_path,
          'malformed pointer did not fall back to normal source root')
    pointer.unlink()
    check(storage.active_restore_root(SOURCE_DEVICE) is None, 'missing pointer still active')
    check(storage.path_info(None, device_id=TARGET_DEVICE)[0].absolute_path == normal_info.absolute_path,
          'target own backup root not restored after share ended')
    fallback_path = storage.local_path(normal_source_info.absolute_path + '/.AllBackup/all1/notes.txt',
                                       device_id=SOURCE_DEVICE)
    check(fallback_path == source_dir / '.AllBackup' / 'all1' / 'notes.txt',
          'normal source mapping after share ended is wrong: %r' % fallback_path)

    check(tree_digest(source_dir) == source_digest, 'source tree changed after all checks')
    shutil.rmtree(tmp, ignore_errors=True)
    print('restore protocol selftest: %d checks passed (IS_WINDOWS=%s)' % (checks, saved))


if __name__ == '__main__':
    main()
