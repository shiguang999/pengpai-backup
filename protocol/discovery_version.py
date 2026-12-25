"""Keep the advertised device version consistent across the two runtime processes."""
import json
import os
from pathlib import Path
import tempfile

from platform_compat import interprocess_lock, replace_retry


def advance_discovery_version(root):
    target = Path(root) / 'identity/discovery-version.json'
    lock_path = target.with_suffix('.lock')
    # POSIX uses fcntl.flock, Windows uses msvcrt.locking on the same file.
    with interprocess_lock(lock_path):
        if target.is_symlink():
            raise ValueError('Unexpected discovery version symlink')
        version = json.loads(target.read_text(encoding='utf-8'))['state_version']
        if type(version) is not int or not 1 <= version < 0xffffffff:
            raise ValueError('Invalid discovery version')
        fd, temporary = tempfile.mkstemp(dir=target.parent, prefix='.discovery-version-')
        try:
            with os.fdopen(fd, 'w', encoding='utf-8') as output:
                json.dump({'state_version': version + 1}, output)
            replace_retry(temporary, target)
        finally:
            Path(temporary).unlink(missing_ok=True)
        return version + 1
