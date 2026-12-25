#!/usr/bin/env python3
"""Regenerate the two Windows resource objects (.syso) for Pengpai.

The committed native-win/src/pengpai-win.syso and
native-win/desktop/pengpai-desktop.syso are produced by this script from:
  * native-win/pengpai.ico            (RT_GROUP_ICON + 9 x RT_ICON)
  * native-win/assets/pengpai.manifest (RT_MANIFEST #1)
  * native-win/assets/winres-*.json    (RT_VERSION + resource layout)

Tool: github.com/tc-hib/go-winres v0.3.3 (MIT, build-time only; not linked
into the app beyond the generated resource section).  Tested with Go 1.27.4.

Install (if sum.golang.org is unreachable, GOSUMDB=off is required):
    set GOBIN=%TEMP%\\pengpai-icon-tools\\bin
    set GOSUMDB=off
    go install github.com/tc-hib/go-winres@v0.3.3

Run:
    python native-win/assets/build_resources.py --go-winres <path\\to\\go-winres.exe>

The script only writes the two exact .syso targets below.
"""
from __future__ import annotations

import argparse
import hashlib
import os
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

ASSETS_DIR = Path(__file__).resolve().parent
NATIVE_WIN_DIR = ASSETS_DIR.parent
REPO_ROOT = NATIVE_WIN_DIR.parent

TARGETS = (
    ("winres-win.json", "pengpai-win", NATIVE_WIN_DIR / "src" / "pengpai-win.syso"),
    ("winres-desktop.json", "pengpai-desktop", NATIVE_WIN_DIR / "desktop" / "pengpai-desktop.syso"),
)


def main() -> None:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument(
        "--go-winres",
        default=os.environ.get("GO_WINRES") or shutil.which("go-winres"),
        help="path to go-winres.exe (or set GO_WINRES / put it on PATH)",
    )
    ap.add_argument(
        "--tmp-dir",
        default=None,
        help="base directory for intermediate .syso files (default: system temp). "
             "Use a pre-created writable directory if your temp ACLs are restricted.",
    )
    args = ap.parse_args()
    exe = args.go_winres
    if not exe or not Path(exe).is_file():
        sys.exit(
            "go-winres not found. Build it with `go install github.com/tc-hib/go-winres@v0.3.3` "
            "(GOSUMDB=off if sum.golang.org is blocked) and pass --go-winres <path>."
        )

    tmp_base = Path(args.tmp_dir) if args.tmp_dir else Path(tempfile.gettempdir())
    run_dir = tmp_base / f"pengpai-winres-{os.getpid()}"
    run_dir.mkdir(parents=True, exist_ok=True)
    for config_name, stem, target in TARGETS:
        target.parent.mkdir(parents=True, exist_ok=True)
        out = run_dir / f"{stem}.syso"
        cmd = [
            str(exe),
            "make",
            "--in", str(ASSETS_DIR / config_name),
            "--arch", "amd64",
            "--out", str(out),
            "--no-suffix",
        ]
        print("+", " ".join(cmd))
        subprocess.run(cmd, check=True)
        if not out.is_file():
            produced = sorted(p.name for p in run_dir.iterdir())
            sys.exit(f"go-winres did not produce {out.name}; found {produced}")
        data = out.read_bytes()
        target.write_bytes(data)
        print(
            f"wrote {target.relative_to(REPO_ROOT)}: {len(data):,} bytes "
            f"sha256={hashlib.sha256(data).hexdigest()}"
        )
    shutil.rmtree(run_dir, ignore_errors=True)

    print(
        "\nDone. Both objects are amd64 COFF (machine 0x8664) with .rsrc sections.\n"
        "Go links a .syso only when it sits in the main package directory: the backend\n"
        "main is native-win/src, so native-win/src/pengpai-win.syso is picked up\n"
        "automatically. If the desktop main package is not native-win/desktop itself,\n"
        "copy native-win/desktop/pengpai-desktop.syso beside that main.go as well."
    )


if __name__ == "__main__":
    main()
