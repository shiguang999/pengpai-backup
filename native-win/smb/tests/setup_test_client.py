#!/usr/bin/env python3
"""Install the independent SMB test client into a temp directory (never system-wide).

The server under test is self-contained; this client is only for tests. It is
not shipped. We fetch wheels straight from PyPI and extract them with zipfile
because pip's temporary extraction directory is not always writable in this
sandbox. No source distribution is used and nothing is installed system-wide.

Usage:
    python tests/setup_test_client.py [--target DIR]
"""
from __future__ import annotations

import argparse
import os
import sys
import zipfile
from pathlib import Path

import requests

# Exact versions measured with this suite. Python 3.12 x64 was used.
PINS = [
    "smbprotocol==1.18.0",
    "pyspnego==0.13.0",
    "sspilib==0.6.0",
    "cryptography==51.0.1",
    "cffi==2.1.1",
    "pycparser==3.12",
]


def _pick_wheel(version: str, files: list[dict]) -> dict | None:
    major, minor = sys.version_info[:2]
    cp = f"cp{major}{minor}"
    best = None
    for f in files:
        name = f["filename"]
        if not name.endswith(".whl"):
            continue
        if name.endswith("-none-any.whl"):
            rank = 3
        elif f"-{cp}-{cp}-win_amd64.whl" in name:
            rank = 0
        elif f"-{cp}-abi3-win_amd64.whl" in name:
            rank = 1
        elif "-abi3-win_amd64.whl" in name:
            rank = 2
        else:
            continue
        if best is None or rank < best[0]:
            best = (rank, f)
    return best[1] if best else None


def main() -> int:
    default_target = Path(os.environ.get("TEMP", os.environ.get("TMP", "/tmp"))) / "pengpai-tools" / "pydeps"
    ap = argparse.ArgumentParser()
    ap.add_argument("--target", default=str(default_target), help="extraction directory")
    args = ap.parse_args()
    target = Path(args.target)
    dl = target.parent / "dl"
    target.mkdir(parents=True, exist_ok=True)
    dl.mkdir(parents=True, exist_ok=True)

    for pin in PINS:
        name, version = pin.split("==")
        meta = requests.get(f"https://pypi.org/pypi/{name}/{version}/json", timeout=30).json()
        wheel = _pick_wheel(version, meta["urls"])
        if wheel is None:
            print(f"ERROR: no suitable wheel for {pin} on Python {sys.version_info[:2]} win_amd64", file=sys.stderr)
            return 1
        path = dl / wheel["filename"]
        if not path.exists() or path.stat().st_size != wheel["size"]:
            print(f"downloading {wheel['filename']} ({wheel['size']} bytes)")
            with requests.get(wheel["url"], timeout=120, stream=True) as r:
                r.raise_for_status()
                tmp = path.with_suffix(path.suffix + ".part")
                with open(tmp, "wb") as f:
                    for chunk in r.iter_content(1 << 20):
                        f.write(chunk)
                os.replace(tmp, path)
        with zipfile.ZipFile(path) as z:
            z.extractall(target)
        print(f"extracted {wheel['filename']}")
    print(f"test client dependencies are in {target}")
    print("run: python tests/test_smb.py")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
