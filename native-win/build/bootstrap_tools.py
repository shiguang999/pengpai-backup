#!/usr/bin/env python3
"""Fetch the pinned native Windows build inputs into a scratch cache.

This is a developer build helper only. It needs an existing Python 3.10+ on the
developer machine. The packaged application does not need this script, pip,
Go, or a system Python on the target machine.

Usage:
    python native-win/build/bootstrap_tools.py

The cache defaults to %TEMP%/pengpai-tools (Windows), or $TMPDIR/pengpai-tools.
build.ps1 reads go/, python-embed/, and pydeps/ from that directory.
"""
from __future__ import annotations

import hashlib
import json
import os
from pathlib import Path
import shutil
import sys
import tempfile
import urllib.request
import zipfile


CACHE = Path(os.environ.get("PENGPAI_TOOL_CACHE", Path(tempfile.gettempdir()) / "pengpai-tools"))

# Immutable primary artifacts. Mirrors are tried if the primary is unreachable.
ARCHIVES = [
    {
        "name": "go1.27.4.windows-amd64.zip",
        "size": 79077744,
        "sha256": "178ab98950ac69ab25069307dc6ade79f3816e414cce95b4da166a115cde1e7e",
        "urls": [
            "https://golang.google.cn/dl/go1.27.4.windows-amd64.zip",
            "https://dl.google.com/go/go1.27.4.windows-amd64.zip",
            "https://go.dev/dl/go1.27.4.windows-amd64.zip",
        ],
        "unpack_to": "go",
    },
    {
        "name": "python-3.12.10-embed-amd64.zip",
        "size": 11133606,
        "sha256": "4acbed6dd1c744b0376e3b1cf57ce906f9dc9e95e68824584c8099a63025a3c3",
        "urls": [
            "https://www.python.org/ftp/python/3.12.10/python-3.12.10-embed-amd64.zip",
        ],
        "unpack_to": "python-embed",
    },
]

# Exact Windows wheels verified for CPython 3.12 x64. A wheel is never chosen
# dynamically by tag, so a new upload cannot silently change the bundled bytes.
WHEELS = [
    ("cryptography", "51.0.1", "cryptography-51.0.1-cp311-abi3-win_amd64.whl",
     "4cff43c6fde29acf0466adca952a9be5832e08fc4486d2e2bc500578b15c4854"),
    ("cffi", "2.1.1", "cffi-2.1.1-cp312-cp312-win_amd64.whl",
     "f53e442b08449d42821fa4a4fba000095af9f62742a500f978a9f557ec44339a"),
    ("pycparser", "3.0", "pycparser-3.0-py3-none-any.whl",
     "b727414169a36b7d524c1c3e31839a521725078d7b2ff038656844266160a992"),
    ("requests", "2.34.2", "requests-2.34.2-py3-none-any.whl",
     "2a0d60c172f83ac6ab31e4554906c0f3b3588d37b5cb939b1c061f4907e278e0"),
    ("urllib3", "2.8.0", "urllib3-2.8.0-py3-none-any.whl",
     "0cf3cae568d36aa9576b28dfb35f11328f1cb974ca7647d9475ebb86c75ac6e3"),
    ("certifi", "2026.7.22", "certifi-2026.7.22-py3-none-any.whl",
     "62f22742b58a1a33014a2b6b706588a8d7e2a88ae7bd1a6ebe8c992928483775"),
    ("charset-normalizer", "3.5.2", "charset_normalizer-3.5.2-cp312-cp312-win_amd64.whl",
     "780fbe7cab297b81dad9fb8dc5eb003c0468ffb0d9e5f65068c53a34661a96bc"),
    ("idna", "3.20", "idna-3.20-py3-none-any.whl",
     "ab7ae7122974553370f0bdb919e1a960b2cd1bc1ef0276416d896db81c14582c"),
]


def sha256_file(path: Path) -> str:
    digest = hashlib.sha256()
    with path.open("rb") as handle:
        for chunk in iter(lambda: handle.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def download(urls: list[str], target: Path, size: int, digest: str) -> None:
    if target.is_file() and (size < 0 or target.stat().st_size == size) and sha256_file(target) == digest:
        print(f"[cached] {target.name}")
        return
    target.parent.mkdir(parents=True, exist_ok=True)
    partial = target.with_suffix(target.suffix + ".part")
    last_error: Exception | None = None
    for url in urls:
        print(f"[download] {url}")
        try:
            request = urllib.request.Request(url, headers={"User-Agent": "pengpai-win-build/1.0"})
            with urllib.request.urlopen(request, timeout=45) as response, partial.open("wb") as handle:
                while True:
                    chunk = response.read(1024 * 1024)
                    if not chunk:
                        break
                    handle.write(chunk)
            if size >= 0 and partial.stat().st_size != size:
                raise ValueError(f"size mismatch: got {partial.stat().st_size}, expected {size}")
            actual = sha256_file(partial)
            if actual != digest:
                raise ValueError(f"sha256 mismatch: got {actual}, expected {digest}")
            os.replace(partial, target)
            print(f"[ok] {target.name}")
            return
        except Exception as error:  # try the next mirror only after a verified failure
            last_error = error
            print(f"  failed: {type(error).__name__}: {error}", file=sys.stderr)
    raise RuntimeError(f"could not download {target.name}: {last_error}")


def pypi_wheel(package: str, version: str, filename: str) -> tuple[str, int]:
    metadata = CACHE / f"pypi-{package}-{version}.json"
    if not metadata.is_file():
        request = urllib.request.Request(
            f"https://pypi.org/pypi/{package}/{version}/json",
            headers={"User-Agent": "pengpai-win-build/1.0"},
        )
        with urllib.request.urlopen(request, timeout=30) as response:
            metadata.write_bytes(response.read())
    data = json.loads(metadata.read_text(encoding="utf-8"))
    for item in data["urls"]:
        if item["filename"] == filename:
            return item["url"], item["size"]
    raise RuntimeError(f"PyPI no longer offers pinned wheel {filename}")


def unpack_zip(path: Path, destination: Path, *, use_marker: bool = True) -> None:
    marker = destination / ".unpacked"
    if use_marker and marker.exists():
        return
    destination.mkdir(parents=True, exist_ok=True)
    with zipfile.ZipFile(path) as archive:
        for info in archive.infolist():
            name = info.filename
            if not name or name.endswith("/"):
                continue
            target = (destination / name).resolve()
            if destination.resolve() not in target.parents and target != destination.resolve():
                raise ValueError(f"archive member escapes target: {info.filename}")
            target.parent.mkdir(parents=True, exist_ok=True)
            with archive.open(info) as source, target.open("wb") as output:
                shutil.copyfileobj(source, output)
    if use_marker:
        marker.write_text("ok\n", encoding="ascii")


def main() -> int:
    CACHE.mkdir(parents=True, exist_ok=True)
    for archive in ARCHIVES:
        target = CACHE / archive["name"]
        download(archive["urls"], target, archive["size"], archive["sha256"])
        unpack_zip(target, CACHE / archive["unpack_to"])
    pydeps = CACHE / "pydeps"
    pydeps.mkdir(exist_ok=True)
    for package, version, filename, digest in WHEELS:
        try:
            url, size = pypi_wheel(package, version, filename)
        except Exception as error:
            print(f"error: could not resolve {filename} from PyPI metadata: {error}", file=sys.stderr)
            return 1
        target = CACHE / filename
        download([url], target, size, digest)
        unpack_zip(target, pydeps, use_marker=False)
    print(f"[done] build inputs are in {CACHE}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
