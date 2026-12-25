#!/usr/bin/env python3
"""Generate the original Pengpai Backup app icon set.

Design: a deep-teal -> emerald squircle with soft "surging" ripples, a bold
white cloud (local + cloud backup) and a coral upload arrow (phone -> PC /
cloud sync).  The artwork is drawn from scratch with Pillow + NumPy; no
third-party artwork, fonts or trademarks are embedded in the icon itself.

Outputs (relative to this file):
    ../pengpai.ico                  multi-size Windows icon
    pengpai-{16..256}.png           preview / tray PNGs
    pengpai-tray*.png               tray variants (16/20/24/32)
    pengpai-preview.png             brand sheet (documentation)
    pengpai-pixel-check.png         8x pixel inspection sheet on light/dark

Usage:
    python native-win/assets/generate_icons.py

Requires Pillow and NumPy (both bundled with the workspace runtime).
"""
from __future__ import annotations

import argparse
import io
import math
import struct
from pathlib import Path

import numpy as np
from PIL import Image, ImageChops, ImageDraw, ImageFilter, ImageFont

ASSETS_DIR = Path(__file__).resolve().parent
NATIVE_WIN_DIR = ASSETS_DIR.parent
ICO_PATH = NATIVE_WIN_DIR / "pengpai.ico"

# ---------------------------------------------------------------------------
# Design tokens
# ---------------------------------------------------------------------------
DESIGN = 1024.0          # design space (px)
MASTER = 2048            # supersampled render size (2x design space)
S = MASTER / DESIGN

INK = (11, 31, 28)       # #0B1F1C
TEAL = (15, 118, 110)    # #0F766E
EMERALD = (16, 185, 129) # #10B981
CREAM = (246, 243, 234)  # #F6F3EA
CORAL = (249, 115, 91)   # #F9735B

ICO_SIZES = (16, 20, 24, 32, 40, 48, 64, 128, 256)
TINY_SIZES = (16, 20, 24)  # get a simplified, slightly bolder master

TILE = (44.0, 38.0, 980.0, 968.0)  # x0, y0, x1, y1
TILE_RADIUS = 220.0

CLOUD_BASE = (182.0, 524.0, 832.0, 756.0)  # rounded capsule
CLOUD_RADIUS = 116.0
CLOUD_CIRCLES = (
    (330.0, 554.0, 142.0),  # left shoulder
    (490.0, 444.0, 192.0),  # crown
    (692.0, 562.0, 150.0),  # right shoulder
)
CLOUD_TOP, CLOUD_BOTTOM = 252.0, 756.0

# Upward backup arrow (clockwise from the tip), plus a rounding radius for
# every vertex.  Drawn as polygon + discs -> rounded joins without extra deps.
ARROW_POINTS = (
    (512.0, 398.0),  # tip
    (660.0, 562.0),  # right head corner
    (566.0, 562.0),  # right inner corner
    (566.0, 716.0),  # shaft bottom right
    (458.0, 716.0),  # shaft bottom left
    (458.0, 562.0),  # left inner corner
    (364.0, 562.0),  # left head corner
)
ARROW_RADII = (34.0, 30.0, 16.0, 28.0, 28.0, 16.0, 30.0)
ARROW_CENTER_Y = 557.0
ARROW_TOP, ARROW_BOTTOM = 364.0, 744.0


# ---------------------------------------------------------------------------
# Small drawing helpers
# ---------------------------------------------------------------------------
def _box(x0: float, y0: float, x1: float, y1: float) -> list[float]:
    return [x0 * S, y0 * S, x1 * S, y1 * S]


def _shift(mask: Image.Image, dx: int, dy: int) -> Image.Image:
    """Translate an L mask without wrap-around."""
    out = Image.new("L", mask.size, 0)
    out.paste(mask, (dx, dy))
    return out


def _tint(alpha: Image.Image, rgb: tuple[int, int, int], opacity: float = 1.0) -> Image.Image:
    """Turn an L coverage mask into a solid-colour RGBA layer."""
    layer = Image.new("RGBA", alpha.size, rgb + (0,))
    layer.putalpha(alpha.point(lambda p: min(255, int(round(p * opacity)))))
    return layer


def _tile_mask() -> Image.Image:
    mask = Image.new("L", (MASTER, MASTER), 0)
    ImageDraw.Draw(mask).rounded_rectangle(_box(*TILE), radius=TILE_RADIUS * S, fill=255)
    return mask


def _cloud_mask() -> Image.Image:
    mask = Image.new("L", (MASTER, MASTER), 0)
    draw = ImageDraw.Draw(mask)
    draw.rounded_rectangle(_box(*CLOUD_BASE), radius=CLOUD_RADIUS * S, fill=255)
    for cx, cy, r in CLOUD_CIRCLES:
        draw.ellipse(_box(cx - r, cy - r, cx + r, cy + r), fill=255)
    return mask


def _arrow_mask(scale: float = 1.0) -> Image.Image:
    pts = [
        (512.0 + (x - 512.0) * scale, ARROW_CENTER_Y + (y - ARROW_CENTER_Y) * scale)
        for x, y in ARROW_POINTS
    ]
    radii = [r * scale for r in ARROW_RADII]
    mask = Image.new("L", (MASTER, MASTER), 0)
    draw = ImageDraw.Draw(mask)
    draw.polygon([(x * S, y * S) for x, y in _rounded_polygon(pts, radii)], fill=255)
    return mask


def _rounded_polygon(
    pts: list[tuple[float, float]], radii: list[float] | tuple[float, ...], steps: int = 28
) -> list[tuple[float, float]]:
    """Closed polygon whose corners are quadratic-Bezier rounded (convex and reflex).

    Rounding cuts inside the corner instead of bulging outside, so an arrow
    stays an arrow (adding discs at its vertices would turn it into a figure).
    """
    out: list[tuple[float, float]] = []
    n = len(pts)
    for i, (cx, cy) in enumerate(pts):
        px, py = pts[i - 1]
        nx, ny = pts[(i + 1) % n]
        ax, ay = px - cx, py - cy
        bx, by = nx - cx, ny - cy
        la, lb = math.hypot(ax, ay), math.hypot(bx, by)
        d = min(radii[i], 0.45 * la, 0.45 * lb)
        ax0, ay0 = cx + ax / la * d, cy + ay / la * d  # point on incoming edge
        bx0, by0 = cx + bx / lb * d, cy + by / lb * d  # point on outgoing edge
        for k in range(steps + 1):
            t = k / steps
            out.append(
                (
                    (1 - t) ** 2 * ax0 + 2 * (1 - t) * t * cx + t * t * bx0,
                    (1 - t) ** 2 * ay0 + 2 * (1 - t) * t * cy + t * t * by0,
                )
            )
    return out


# ---------------------------------------------------------------------------
# Master artwork
# ---------------------------------------------------------------------------
def _tile_gradient() -> Image.Image:
    """Diagonal ink-teal -> teal -> emerald gradient with a soft top glow."""
    yy, xx = np.mgrid[0:MASTER, 0:MASTER].astype(np.float32)
    u = xx / (MASTER - 1)
    v = yy / (MASTER - 1)
    t = (u + v) * 0.5

    stops_t = np.array([0.0, 0.5, 1.0], dtype=np.float32)
    stops_c = np.array(
        [[11, 53, 49], [15, 118, 110], [16, 185, 129]], dtype=np.float32
    )  # #0B3531 -> #0F766E -> #10B981
    rgb = np.stack([np.interp(t, stops_t, stops_c[:, c]) for c in range(3)], axis=-1)

    # Soft teal light behind the cloud's upper-left shoulder.
    r = np.sqrt((u - 0.30) ** 2 + (v - 0.12) ** 2)
    g = np.clip(1.0 - r / 0.62, 0.0, 1.0)
    g = g * g * (3.0 - 2.0 * g)
    glow = np.array([64, 224, 196], dtype=np.float32)
    rgb = rgb + (glow - rgb) * (0.24 * g)[..., None]

    return Image.fromarray(np.uint8(np.clip(rgb + 0.5, 0, 255)), "RGB").convert("RGBA")


def _vertical_gradient_layer(
    mask: Image.Image,
    top_y: float,
    bottom_y: float,
    top_rgb: tuple[int, int, int],
    bottom_rgb: tuple[int, int, int],
) -> Image.Image:
    ys = np.arange(MASTER, dtype=np.float32)[:, None] / S
    f = np.clip((ys - top_y) / (bottom_y - top_y), 0.0, 1.0)
    top = np.array(top_rgb, dtype=np.float32)
    bottom = np.array(bottom_rgb, dtype=np.float32)
    col = top[None, :] + (bottom - top)[None, :] * f  # (MASTER, 3)
    rgb = np.repeat(col[:, None, :], MASTER, axis=1)
    layer = Image.fromarray(np.uint8(rgb + 0.5), "RGB").convert("RGBA")
    layer.putalpha(mask)
    return layer


def render_master(tiny: bool = False) -> Image.Image:
    """Render the 2048x2048 RGBA master.  ``tiny`` simplifies for <=24 px."""
    tile_mask = _tile_mask()
    base = _tile_gradient()
    base.putalpha(tile_mask)

    # --- tile drop shadow ---------------------------------------------------
    if not tiny:
        shadow = _shift(tile_mask, 0, int(round(20 * S)))
        shadow = shadow.filter(ImageFilter.GaussianBlur(22 * S))
        base = Image.alpha_composite(base, _tint(shadow, (2, 18, 16), 0.40))

    # --- "surging" ripples in the lower-right corner + inner rim highlight --
    if not tiny:
        waves = Image.new("RGBA", (MASTER, MASTER), (0, 0, 0, 0))
        wd = ImageDraw.Draw(waves)
        for radius in (306.0, 404.0, 502.0, 600.0):
            cx, cy = 1010.0, 1010.0
            wd.ellipse(
                _box(cx - radius, cy - radius, cx + radius, cy + radius),
                outline=CREAM + (30,),
                width=int(round(9 * S)),
            )
        waves.putalpha(ImageChops.multiply(waves.getchannel("A"), tile_mask))
        base = Image.alpha_composite(base, waves)

        rim = Image.new("RGBA", (MASTER, MASTER), (0, 0, 0, 0))
        inset = 11.0
        ImageDraw.Draw(rim).rounded_rectangle(
            _box(TILE[0] + inset, TILE[1] + inset, TILE[2] - inset, TILE[3] - inset),
            radius=(TILE_RADIUS - inset) * S,
            outline=(255, 255, 255, 34),
            width=int(round(5 * S)),
        )
        base = Image.alpha_composite(base, rim)

    # --- cloud --------------------------------------------------------------
    cloud_mask = _cloud_mask()
    if tiny:
        csh = _shift(cloud_mask, 0, int(round(9 * S))).filter(
            ImageFilter.GaussianBlur(9 * S)
        )
        base = Image.alpha_composite(base, _tint(csh, (3, 30, 27), 0.30))
    else:
        csh = _shift(cloud_mask, 0, int(round(26 * S))).filter(
            ImageFilter.GaussianBlur(24 * S)
        )
        base = Image.alpha_composite(base, _tint(csh, (3, 30, 27), 0.38))
    base = Image.alpha_composite(
        base,
        _vertical_gradient_layer(
            cloud_mask, CLOUD_TOP, CLOUD_BOTTOM, (255, 255, 255), (230, 246, 239)
        ),
    )

    # --- coral upload arrow --------------------------------------------------
    arrow_scale = 1.06 if tiny else 1.0
    arrow_mask = _arrow_mask(arrow_scale)
    if tiny:
        ash = _shift(arrow_mask, 0, int(round(4 * S))).filter(
            ImageFilter.GaussianBlur(4 * S)
        )
        ash = ImageChops.multiply(ash, cloud_mask)
        base = Image.alpha_composite(base, _tint(ash, (122, 46, 24), 0.22))
    else:
        ash = _shift(arrow_mask, 0, int(round(9 * S))).filter(
            ImageFilter.GaussianBlur(9 * S)
        )
        ash = ImageChops.multiply(ash, cloud_mask)
        base = Image.alpha_composite(base, _tint(ash, (122, 46, 24), 0.32))
    base = Image.alpha_composite(
        base,
        _vertical_gradient_layer(
            arrow_mask, ARROW_TOP, ARROW_BOTTOM, (255, 142, 110), (241, 93, 71)
        ),
    )
    return base


def _downsample(master: Image.Image, n: int) -> Image.Image:
    """Premultiplied-alpha Lanczos downscale (no dark fringes on the edges)."""
    arr = np.asarray(master, dtype=np.float32)
    a = arr[..., 3:4] / 255.0
    pm = np.empty_like(arr)
    pm[..., :3] = arr[..., :3] * a
    pm[..., 3] = arr[..., 3]
    out = []
    for c in range(4):
        ch = Image.fromarray(np.ascontiguousarray(pm[..., c])).resize(
            (n, n), Image.Resampling.LANCZOS
        )
        out.append(np.asarray(ch, dtype=np.float32))
    alpha = np.clip(out[3], 0.0, 255.0)
    rgb = np.zeros((n, n, 3), dtype=np.float32)
    visible = alpha > 1e-3
    for c in range(3):
        rgb[..., c][visible] = out[c][visible] / (alpha[visible] / 255.0)
    res = np.zeros((n, n, 4), dtype=np.uint8)
    res[..., :3] = np.uint8(np.clip(rgb + 0.5, 0, 255))
    res[..., 3] = np.uint8(np.clip(alpha + 0.5, 0, 255))
    res[res[..., 3] == 0, :3] = 0
    return Image.fromarray(res, "RGBA")


# ---------------------------------------------------------------------------
# ICO writer: 32-bit BMP/DIB frames for 16..128, PNG for 256
# ---------------------------------------------------------------------------
def _png_bytes(img: Image.Image) -> bytes:
    buf = io.BytesIO()
    img.save(buf, format="PNG", optimize=True)
    return buf.getvalue()


def _dib_bytes(img: Image.Image) -> bytes:
    """BITMAPINFOHEADER + bottom-up BGRA XOR mask + 1-bpp AND mask."""
    n = img.width
    arr = np.asarray(img.convert("RGBA"), dtype=np.uint8)
    pixels = arr[::-1, :, [2, 1, 0, 3]].tobytes()
    stride = ((n + 31) // 32) * 4
    and_mask = bytearray(stride * n)
    transparent = arr[::-1, :, 3] < 128
    for y in range(n):
        row = transparent[y]
        for x in range(n):
            if row[x]:
                and_mask[y * stride + (x >> 3)] |= 0x80 >> (x & 7)
    header = struct.pack(
        "<IiiHHIIiiII",
        40,                 # biSize
        n,                  # biWidth
        n * 2,              # biHeight (XOR + AND)
        1,                  # biPlanes
        32,                 # biBitCount
        0,                  # biCompression = BI_RGB
        len(pixels) + len(and_mask),  # biSizeImage
        0, 0,               # pixels per meter
        0, 0,               # clrUsed, clrImportant
    )
    return header + pixels + bytes(and_mask)


def write_ico(frames: dict[int, Image.Image], path: Path) -> None:
    ordered = [(n, frames[n]) for n in sorted(frames)]
    blobs: list[tuple[int, bytes]] = []
    for n, img in ordered:
        assert img.size == (n, n), (n, img.size)
        blobs.append((n, _png_bytes(img) if n >= 256 else _dib_bytes(img)))
    header = struct.pack("<HHH", 0, 1, len(blobs))
    offset = 6 + 16 * len(blobs)
    entries = bytearray()
    payload = bytearray()
    for n, data in blobs:
        dim = 0 if n >= 256 else n
        entries += struct.pack(
            "<BBBBHHII", dim, dim, 0, 0, 1, 32, len(data), offset
        )
        payload += data
        offset += len(data)
    path.write_bytes(header + bytes(entries) + bytes(payload))


# ---------------------------------------------------------------------------
# Documentation previews
# ---------------------------------------------------------------------------
def _font(names: tuple[str, ...], size: int) -> ImageFont.FreeTypeFont | ImageFont.ImageFont:
    for name in names:
        p = Path("C:/Windows/Fonts") / name
        if p.exists():
            try:
                return ImageFont.truetype(str(p), size)
            except OSError:
                pass
    return ImageFont.load_default()


def build_brand_sheet(frames: dict[int, Image.Image]) -> Image.Image:
    W, H = 1600, 900
    img = Image.new("RGB", (W, H), CREAM)
    d = ImageDraw.Draw(img)
    f_title = _font(("msyhbd.ttc", "segoeuib.ttf"), 70)
    f_sub = _font(("segoeui.ttf",), 28)
    f_small = _font(("segoeui.ttf",), 20)
    f_label = _font(("segoeui.ttf",), 22)
    f_bar = _font(("msyhbd.ttc", "seguisb.ttf", "segoeui.ttf"), 26)

    d.text((88, 58), "澎湃备份", font=f_title, fill=INK)
    d.text((90, 156), "Pengpai Backup  ·  original app icon", font=f_sub, fill=TEAL)

    # palette chips
    chips = [("#0B1F1C", INK), ("#0F766E", TEAL), ("#10B981", EMERALD), ("#F6F3EA", CREAM), ("#F9735B", CORAL)]
    cx = 1008
    for hexcode, rgb in chips:
        d.rounded_rectangle([cx, 74, cx + 54, 128], radius=14, fill=rgb, outline=(11, 31, 28, 40) if rgb == CREAM else None, width=1)
        d.text((cx + 2, 138), hexcode, font=f_small, fill=(72, 92, 88))
        cx += 108

    # actual-size lineup, bottom aligned
    base_y = 636
    x = 88
    for n in (256, 128, 64, 48, 32, 24, 20, 16):
        icon = frames[n]
        img.paste(icon, (x, base_y - n), icon)
        d.text((x, base_y + 16), f"{n} px", font=f_label, fill=(40, 68, 63))
        x += n + 40

    # dark tray bar
    d.rounded_rectangle([88, 716, W - 88, 846], radius=28, fill=INK)
    d.text((120, 757), "Tray / 托盘", font=f_bar, fill=CREAM)
    tx = 330
    for n in (16, 20, 24, 32):
        icon = frames[n]
        img.paste(icon, (tx, 781 - n // 2), icon)
        tx += n + 18
    d.line([(520, 744), (520, 818)], fill=(50, 92, 86), width=2)
    tx = 560
    for n in (16, 20, 24, 32):
        z = 3 if n <= 20 else 2
        big = frames[n].resize((n * z, n * z), Image.Resampling.NEAREST)
        img.paste(big, (tx, 781 - big.height // 2), big)
        tx += big.width + 26
    d.text((W - 120, 760), "16 · 20 · 24 · 32 px", font=f_small, fill=(154, 206, 191), anchor="ra")
    d.text((W - 120, 788), "nearest-neighbour zooms", font=f_small, fill=(100, 158, 145), anchor="ra")
    return img


def build_pixel_check(frames: dict[int, Image.Image]) -> Image.Image:
    W, H = 1840, 560
    img = Image.new("RGB", (W, H), CREAM)
    d = ImageDraw.Draw(img)
    f_head = _font(("seguisb.ttf", "segoeui.ttf"), 28)
    f_label = _font(("segoeui.ttf",), 22)
    for col, (bg, fg, sub, title) in enumerate(
        (
            (CREAM, INK, (72, 92, 88), "Light surface"),
            (INK, CREAM, (154, 206, 191), "Dark surface"),
        )
    ):
        x0 = col * 920
        if col == 1:
            d.rectangle([x0, 0, W, H], fill=bg)
        d.text((x0 + 56, 42), title, font=f_head, fill=fg)
        d.text((x0 + 56, 84), "8× nearest-neighbour pixels", font=f_label, fill=sub)
        base_y = 152 + 32 * 8
        x = x0 + 56
        for n in (16, 20, 24, 32):
            big = frames[n].resize((n * 8, n * 8), Image.Resampling.NEAREST)
            img.paste(big, (x, base_y - big.height), big)
            d.text((x, base_y + 22), f"{n} px", font=f_label, fill=fg)
            x += big.width + 26
    return img


# ---------------------------------------------------------------------------
# Main
# ---------------------------------------------------------------------------
def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--no-tiny-tune",
        action="store_true",
        help="disable the simplified/bolder master for 16/20/24 px frames",
    )
    args = parser.parse_args()

    print("Rendering 2048 px master ...")
    master = render_master(tiny=False)
    tiny_master = None if args.no_tiny_tune else render_master(tiny=True)

    frames: dict[int, Image.Image] = {}
    for n in ICO_SIZES:
        src = tiny_master if (tiny_master is not None and n in TINY_SIZES) else master
        frames[n] = _downsample(src, n)
        print(f"  {n:>3} px frame ready")

    # ICO
    write_ico(frames, ICO_PATH)
    print(f"Wrote {ICO_PATH.relative_to(NATIVE_WIN_DIR.parent)} ({ICO_PATH.stat().st_size:,} bytes)")

    # PNG previews
    for n in ICO_SIZES:
        out = ASSETS_DIR / f"pengpai-{n}.png"
        frames[n].save(out, format="PNG", optimize=True)
    # tray set: the same pixel-tuned small frames under explicit names
    frames[32].save(ASSETS_DIR / "pengpai-tray.png", format="PNG", optimize=True)
    for n in (16, 20, 24, 32):
        frames[n].save(ASSETS_DIR / f"pengpai-tray-{n}.png", format="PNG", optimize=True)

    build_brand_sheet(frames).save(ASSETS_DIR / "pengpai-preview.png", format="PNG", optimize=True)
    build_pixel_check(frames).save(ASSETS_DIR / "pengpai-pixel-check.png", format="PNG", optimize=True)
    print("Wrote PNG previews, tray variants and documentation sheets.")


if __name__ == "__main__":
    main()
