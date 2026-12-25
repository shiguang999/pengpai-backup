#!/usr/bin/env python3
"""Verify Pengpai's icon set and the resources embedded in built executables.

Checks (no network needed):
  * native-win/pengpai.ico structure: 9 frames, BMP/DIB 16..128, PNG 256,
    Pillow round-trip, RGBA alpha sanity, and pixel equality with PNG exports.
  * optional --exe: parses PE resources with pefile and checks
    RT_GROUP_ICON + RT_ICON (payloads byte-identical to the ICO frames),
    RT_VERSION strings / fixed version, and RT_MANIFEST flags.

Usage:
    python native-win/assets/verify_resources.py
    python native-win/assets/verify_resources.py --exe probe-win.exe --exe probe-desktop.exe
"""
from __future__ import annotations

import argparse
import hashlib
import struct
import sys
from pathlib import Path

from PIL import Image, ImageChops

ASSETS_DIR = Path(__file__).resolve().parent
NATIVE_WIN_DIR = ASSETS_DIR.parent
ICO_PATH = NATIVE_WIN_DIR / "pengpai.ico"
EXPECTED_SIZES = (16, 20, 24, 32, 40, 48, 64, 128, 256)


def _sha256(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def check_ico(path: Path) -> dict[int, bytes]:
    data = path.read_bytes()
    reserved, typ, count = struct.unpack_from("<HHH", data, 0)
    assert (reserved, typ) == (0, 1), "bad ICONDIR"
    assert count == len(EXPECTED_SIZES), f"expected {len(EXPECTED_SIZES)} frames, got {count}"
    entries: list[tuple[int, int, int, int, int, int, int, int]] = []
    blobs: dict[int, bytes] = {}
    for i in range(count):
        w, h, cc, res, planes, bpp, nbytes, off = struct.unpack_from("<BBBBHHII", data, 6 + 16 * i)
        assert w == h and res == 0 and cc == 0 and planes == 1 and bpp == 32, (w, h, cc, res, planes, bpp)
        assert off + nbytes <= len(data), "frame out of bounds"
        blob = data[off:off + nbytes]
        n = 256 if w == 0 else w
        entries.append((n, w, h, planes, bpp, nbytes, off, len(blob)))
        blobs[n] = blob
        if n == 256:
            assert blob[:8] == b"\x89PNG\r\n\x1a\n", "256px frame must be PNG-compressed"
        else:
            bi_size, bi_w, bi_h, bi_planes, bi_bpp, comp = struct.unpack_from("<IiiHHI", blob, 0)
            assert (bi_size, bi_w, bi_h, bi_planes, bi_bpp, comp) == (40, n, 2 * n, 1, 32, 0), (
                n, bi_size, bi_w, bi_h, bi_planes, bi_bpp, comp)
            expected = 40 + n * n * 4 + ((n + 31) // 32) * 4 * n
            assert len(blob) == expected, (n, len(blob), expected)
    assert sorted(blobs) == list(EXPECTED_SIZES), sorted(blobs)

    print(f"ICO  {path.name}  {len(data):,} bytes  sha256={_sha256(data)}")
    print(f"  ICONDIR: reserved=0 type=1 count={count}")
    print("  size   w  h  planes bpp   bytes    offset  storage")
    for n, w, h, planes, bpp, nbytes, off, _ in entries:
        storage = "PNG" if n == 256 else "BMP/DIB"
        print(f"  {n:>4}  {w:>2}  {h:>2}    {planes}    {bpp}  {nbytes:>7,}  {off:>7,}  {storage}")

    ico = Image.open(path)
    ico.load()
    sizes = sorted(w for w, h in ico.ico.sizes() if w == h)
    assert tuple(sizes) == EXPECTED_SIZES, sizes
    for n in sizes:
        frame = ico.ico.getimage((n, n)).convert("RGBA")
        assert frame.size == (n, n)
        alpha = frame.getchannel("A")
        lo, hi = alpha.getextrema()
        assert lo == 0 and hi == 255, (n, lo, hi)
        # rounded corners are transparent (the 16px frame may carry <=3/255 AA
        # coverage in its corner pixel), centre is opaque
        corner_alpha = frame.getpixel((0, 0))[3]
        assert corner_alpha <= 8, f"{n}px top-left corner not transparent enough: {corner_alpha}"
        if n >= 20:
            assert corner_alpha == 0, f"{n}px top-left corner alpha={corner_alpha}"
        assert frame.getpixel((n // 2, n // 2))[3] == 255, f"{n}px centre not opaque"
        # pixel-exact match with the exported PNG of the same size
        png = Image.open(ASSETS_DIR / f"pengpai-{n}.png").convert("RGBA")
        assert ImageChops.difference(frame, png).getbbox() is None, f"{n}px ICO frame != PNG export"
        print(f"  {n:>3} px: Pillow RGBA OK, alpha extrema=({lo},{hi}), equals pengpai-{n}.png")
    return blobs


def check_exe(exe: Path, ico_blobs: dict[int, bytes]) -> None:
    try:
        import pefile
    except ImportError:
        print("pefile is not installed; skipping PE resource inspection", file=sys.stderr)
        return
    pe = pefile.PE(str(exe), fast_load=False)
    data = exe.read_bytes()
    print(f"\nEXE  {exe.name}  {len(data):,} bytes  sha256={_sha256(data)}")
    assert pe.FILE_HEADER.Machine == 0x8664, hex(pe.FILE_HEADER.Machine)
    print(f"  PE32+ machine=0x8664 (AMD64), subsystem={pe.OPTIONAL_HEADER.Subsystem}")
    if not hasattr(pe, "DIRECTORY_ENTRY_RESOURCE"):
        raise AssertionError("no resource directory in executable")
    types: dict[int, object] = {}
    for entry in pe.DIRECTORY_ENTRY_RESOURCE.entries:
        if entry.id is not None:
            types[entry.id] = entry
    print("  resource types:", ", ".join(f"{k} (RT_{name})" for k, name in (
        (3, "ICON"), (14, "GROUP_ICON"), (16, "VERSION"), (24, "MANIFEST")) if k in types))
    for required in (3, 14, 16, 24):
        assert required in types, f"missing resource type {required}"

    def blobs_of(type_id: int) -> dict[int, bytes]:
        out: dict[int, bytes] = {}
        for name_entry in types[type_id].directory.entries:
            lang_entry = name_entry.directory.entries[0]
            d = lang_entry.data.struct
            out[name_entry.id] = pe.get_data(d.OffsetToData, d.Size)
        return out

    icons = blobs_of(3)
    assert len(icons) == 9, f"expected 9 RT_ICON resources, got {len(icons)}"
    assert sorted(icons.values()) == sorted(ico_blobs.values()), "RT_ICON payloads differ from ICO frames"
    print(f"  RT_ICON: {len(icons)} resources (ids {min(icons)}..{max(icons)}), payloads byte-identical to pengpai.ico frames")

    groups = blobs_of(14)
    assert len(groups) == 1, f"expected 1 RT_GROUP_ICON, got {len(groups)}"
    gid, gdata = next(iter(groups.items()))
    gr, gt, gc = struct.unpack_from("<HHH", gdata, 0)
    assert (gr, gt) == (0, 1) and gc == 9, (gr, gt, gc)
    seen_sizes = []
    for i in range(gc):
        w, h, cc, res, planes, bpp, nbytes, rid = struct.unpack_from("<BBBBHHIH", gdata, 6 + 14 * i)
        n = 256 if w == 0 else w
        assert rid in icons, f"group references missing icon id {rid}"
        assert icons[rid] == ico_blobs[n], f"icon id {rid} ({n}px) payload mismatch"
        assert bpp == 32 and planes == 1, (bpp, planes)
        seen_sizes.append(n)
    assert sorted(seen_sizes) == list(EXPECTED_SIZES), seen_sizes
    print(f"  RT_GROUP_ICON id={gid}: {gc} entries -> {sorted(seen_sizes)} (all resolve to matching RT_ICON payloads)")

    versions = blobs_of(16)
    assert len(versions) == 1, len(versions)
    vdata = next(iter(versions.values()))
    text = vdata.decode("utf-16le", errors="ignore")
    for needle in ("Pengpai Backup", "澎湃备份", "1.1.36.6", "Pengpai native port"):
        assert needle in text, f"RT_VERSION missing {needle!r}"
    assert "pengpai-win.exe" in text or "pengpai-desktop.exe" in text, "RT_VERSION missing OriginalFilename"
    fixed = pe.VS_FIXEDFILEINFO[0]
    fv = (fixed.FileVersionMS, fixed.FileVersionLS)
    pv = (fixed.ProductVersionMS, fixed.ProductVersionLS)
    print(f"  RT_VERSION: fixed file_version={fv[0] >> 16}.{fv[0] & 0xffff}.{fv[1] >> 16}.{fv[1] & 0xffff}, "
          f"product_version={pv[0] >> 16}.{pv[0] & 0xffff}.{pv[1] >> 16}.{pv[1] & 0xffff}; strings OK")
    assert fv == (0x00010001, 0x00240006), hex(fv[0]) + "," + hex(fv[1])

    manifests = blobs_of(24)
    assert len(manifests) == 1, len(manifests)
    mdata = next(iter(manifests.values()))
    mtext = mdata.decode("utf-8")
    for needle in ("asInvoker", "PerMonitorV2", "{8e0f7a12-bfb3-4fe8-b9a5-48fd50a15a9a}", "longPathAware"):
        assert needle in mtext, f"RT_MANIFEST missing {needle!r}"
    assert "requestedExecutionLevel" in mtext and 'uiAccess="false"' in mtext
    print(f"  RT_MANIFEST: {len(mdata)} bytes, asInvoker / PerMonitorV2 / Win10+11 supportedOS / longPathAware OK")
    pe.close()


def main() -> None:
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--ico", type=Path, default=ICO_PATH)
    ap.add_argument("--exe", type=Path, action="append", default=[])
    args = ap.parse_args()
    ico_blobs = check_ico(args.ico)
    for exe in args.exe:
        check_exe(exe, ico_blobs)
    print("\nALL CHECKS PASSED")


if __name__ == "__main__":
    main()
