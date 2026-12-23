#!/usr/bin/env python3
"""Generate the NanPlayer logo: a white N with an accent play
triangle on a deep-navy (#0b1530) ground, drawn with PIL at 4x and
downscaled. Writes resources/icon.png (1024) and prints the 192px
base64 that ui_logo.go embeds. Run from the repo root:

    python3 scripts/make-logo.py
"""
import base64
import io
import math

from PIL import Image, ImageDraw, ImageFilter

SS = 4  # supersampling factor
SIZE = 1024
NAVY = (11, 21, 48)        # #0b1530, the splash / theme ground
NAVY_HI = (27, 44, 92)     # gradient lift toward the top-left
WHITE = (245, 247, 255)
ACCENT = (255, 90, 64)     # #FF5A40, the app accent
ACCENT_HI = (255, 138, 92)


def lerp(a, b, t):
    return tuple(round(a[i] + (b[i] - a[i]) * t) for i in range(3))


def rounded_polygon(draw, points, radius, fill):
    """Polygon with rounded corners, approximated by drawing the
    polygon plus a thick jointed outline of the same color."""
    draw.polygon(points, fill=fill)
    draw.line(points + [points[0]], fill=fill, width=radius * 2, joint="curve")
    for x, y in points:
        draw.ellipse([x - radius, y - radius, x + radius, y + radius], fill=fill)


def render(size):
    n = size * SS
    img = Image.new("RGB", (n, n), NAVY)
    px = img.load()
    # Diagonal gradient: lifted top-left, deep bottom-right.
    for y in range(n):
        for x in range(0, n, SS):
            t = 1.0 - (x + y) / (2 * n)
            c = lerp(NAVY, NAVY_HI, t * t)
            for dx in range(SS):
                px[x + dx, y] = c

    # Soft accent glow behind the mark.
    glow = Image.new("L", (n, n), 0)
    gd = ImageDraw.Draw(glow)
    r = int(n * 0.34)
    gd.ellipse([n // 2 - r, n // 2 - r, n // 2 + r, n // 2 + r], fill=64)
    glow = glow.filter(ImageFilter.GaussianBlur(n * 0.09))
    img = Image.composite(Image.new("RGB", (n, n), ACCENT), img, glow)

    d = ImageDraw.Draw(img, "RGBA")
    u = n / 1024.0  # design units

    # The N: two stems and a diagonal, kept inside the adaptive-icon
    # safe zone (center ~66%). Stem width 108, mark 296..728 x 258..766.
    x0, x1, y0, y1, w = 296 * u, 728 * u, 258 * u, 766 * u, 108 * u
    rad = int(30 * u)
    # Diagonal first (accent), stems over its ends.
    diag = [(x0 + w * 0.15, y0), (x0 + w * 1.15, y0), (x1 - w * 0.15, y1), (x1 - w * 1.15, y1)]
    # Vertical accent gradient on the diagonal via a masked overlay.
    mask = Image.new("L", (n, n), 0)
    md = ImageDraw.Draw(mask)
    rounded_polygon(md, diag, int(18 * u), 255)
    # Clip the diagonal to the mark's box so its rounded ends do not
    # peek above/below the stems.
    clip = Image.new("L", (n, n), 0)
    ImageDraw.Draw(clip).rectangle([x0, y0, x1, y1], fill=255)
    mask = Image.composite(mask, Image.new("L", (n, n), 0), clip)
    grad = Image.new("RGB", (n, n))
    gp = grad.load()
    for y in range(n):
        c = lerp(ACCENT_HI, ACCENT, y / n)
        for x in range(0, n, SS):
            for dx in range(SS):
                gp[x + dx, y] = c
    img.paste(grad, (0, 0), mask)
    d = ImageDraw.Draw(img, "RGBA")
    d.rounded_rectangle([x0, y0, x0 + w, y1], radius=rad, fill=WHITE)
    d.rounded_rectangle([x1 - w, y0, x1, y1], radius=rad, fill=WHITE)

    # Play triangle centered on the diagonal, navy-keylined so it
    # separates from both the diagonal and the stems.
    cx, cy = n / 2, n / 2
    tw, th = 196 * u, 228 * u
    tri = [(cx - tw * 0.38, cy - th / 2), (cx - tw * 0.38, cy + th / 2), (cx + tw * 0.62, cy)]
    rounded_polygon(d, tri, int(34 * u), NAVY + (255,))
    tri_in = [(cx - tw * 0.30, cy - th * 0.40), (cx - tw * 0.30, cy + th * 0.40), (cx + tw * 0.50, cy)]
    rounded_polygon(d, tri_in, int(24 * u), WHITE + (255,))

    return img.resize((size, size), Image.LANCZOS)


def main():
    icon = render(SIZE)
    icon.save("resources/icon.png")
    print("wrote resources/icon.png", icon.size)
    small = render(192)
    buf = io.BytesIO()
    small.save(buf, "PNG", optimize=True)
    b64 = base64.b64encode(buf.getvalue()).decode()
    print("192px base64 for ui_logo.go (%d bytes png):" % len(buf.getvalue()))
    for i in range(0, len(b64), 100):
        print(b64[i:i + 100])


if __name__ == "__main__":
    main()
