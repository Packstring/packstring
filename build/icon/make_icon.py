"""Packstring icon: a blue tile with three GPU lanes packed with models.

Each lane is a faint track with solid white segments (models). Geometry is
defined on a 16-unit grid and snapped to whole target pixels, so the 16-32 px
tray sizes stay crisp; larger sizes get more detail (rounded segments, gaps).
"""
import sys
from PIL import Image, ImageDraw

SS = 8  # supersampling factor

TOP = (0x6B, 0xA1, 0xFF)    # light accent
BOTTOM = (0x24, 0x5B, 0xD1)  # deep accent
AMBER = (0xFF, 0xB5, 0x47, 255)


def gradient(size):
    n = 256
    g = Image.new("RGB", (n, n))
    px = g.load()
    for y in range(n):
        for x in range(n):
            t = (x * 0.35 + y) / (n * 1.35)
            px[x, y] = tuple(round(TOP[i] + (BOTTOM[i] - TOP[i]) * t) for i in range(3))
    return g.resize((size, size), Image.BILINEAR)


def draw(target):
    S = target * SS
    unit = S / 16.0

    def snap(v):  # snap a 16-grid coordinate to a whole target pixel
        return round(v * target / 16.0) * SS

    big = target >= 48
    img = Image.new("RGBA", (S, S), (0, 0, 0, 0))

    # Tile
    mask = Image.new("L", (S, S), 0)
    radius = round(S * (0.22 if big else 0.19))
    inset = 0 if target <= 32 else round(S * 0.03)
    ImageDraw.Draw(mask).rounded_rectangle([inset, inset, S - 1 - inset, S - 1 - inset], radius=radius, fill=255)
    img.paste(gradient(S).convert("RGBA"), (0, 0), mask)

    layer = Image.new("RGBA", (S, S), (0, 0, 0, 0))
    d = ImageDraw.Draw(layer)
    # Lanes: (y0, y1) on the 16 grid, segments as fractions of lane width.
    lanes = [
        (3, 5, [(0.00, 0.52), (0.58, 0.84)]),
        (7, 9, [(0.00, 0.30), (0.36, 0.94)]),
        (11, 13, [(0.00, 0.70)]),
    ]
    x0, x1 = 3, 13
    seg_r = round(unit * 0.55) if big else 0
    gap = 0.06
    for y0, y1, segs in lanes:
        ty0, ty1 = snap(y0), snap(y1) - 1
        tx0, tx1 = snap(x0), snap(x1) - 1
        # faint track
        d.rounded_rectangle([tx0, ty0, tx1, ty1], radius=seg_r, fill=(255, 255, 255, 70))
        for a, b in segs:
            if not big:
                # small sizes: no inner gaps narrower than a pixel
                b = min(b, 1.0)
            sa = snap(x0 + (x1 - x0) * a)
            sb = snap(x0 + (x1 - x0) * b) - 1
            if sb <= sa:
                continue
            d.rounded_rectangle([sa, ty0, sb, ty1], radius=seg_r, fill=(255, 255, 255, 255))
    # The string: an amber cord threaded through the lanes, over the top
    # and bottom lanes and under the middle one, tied with a bow on top.
    string = Image.new("RGBA", (S, S), (0, 0, 0, 0))
    ds = ImageDraw.Draw(string)
    if big:
        w = round(unit * 0.9)
        cx = round(unit * 9.6)
        sx0, sx1 = cx - w // 2, cx + w // 2
        ds.rounded_rectangle([sx0, round(unit * 2.0), sx1, round(unit * 14.2)], radius=w // 2, fill=AMBER)
        # bow: two loops and a knot
        lw = max(SS, round(unit * 0.5))
        ry, rx = round(unit * 0.75), round(unit * 1.15)
        cy = round(unit * 1.75)
        ds.ellipse([cx - 2 * rx, cy - ry, cx, cy + ry], outline=AMBER, width=lw)
        ds.ellipse([cx, cy - ry, cx + 2 * rx, cy + ry], outline=AMBER, width=lw)
        k = round(unit * 0.6)
        ds.ellipse([cx - k, cy - k, cx + k, cy + k], fill=AMBER)
    else:
        sx0, sx1 = snap(9), snap(10) - 1
        ds.rectangle([sx0, snap(1), sx1, snap(15) - 1], fill=AMBER)
    # under the middle lane: redraw that lane's white segments on top
    over = Image.alpha_composite(Image.alpha_composite(img, layer), string)
    mid = Image.alpha_composite(img, layer)
    y0m, y1m = snap(7), snap(9)
    box = (0, y0m, S, y1m)
    # only where a white model segment is (the track lets the cord show)
    seg = mid.crop(box)
    over_c = over.crop(box)
    m = seg.split()[0].point(lambda v: 255 if v > 250 else 0)
    over_c.paste(seg, (0, 0), m)
    over.paste(over_c, (0, y0m))
    img = over
    out = img.resize((target, target), Image.LANCZOS if big else Image.BOX)
    return out


def main(outdir):
    sizes = [16, 20, 24, 32, 40, 48, 64, 128, 256]
    imgs = {s: draw(s) for s in sizes}
    full = draw(1024)  # 8192 px supersampled: draw once
    full.save(f"{outdir}/appicon.png")
    for s in (16, 32, 256):
        imgs[s].save(f"{outdir}/preview-{s}.png")
    # Multi-size ICO, each size drawn on its own grid (not downscaled).
    imgs[256].save(f"{outdir}/icon.ico", format="ICO",
                   sizes=[(s, s) for s in sizes], append_images=[imgs[s] for s in sizes if s != 256])
    tray = [16, 20, 24, 32, 40, 48, 64]
    imgs[64].save(f"{outdir}/tray.ico", format="ICO",
                  sizes=[(s, s) for s in tray], append_images=[imgs[s] for s in tray if s != 64])
    # Preview sheet: light and dark backgrounds.
    sheet = Image.new("RGB", (760, 300), (246, 247, 249))
    ImageDraw.Draw(sheet).rectangle([0, 150, 760, 300], fill=(16, 17, 22))
    x = 10
    for s in [16, 20, 24, 32, 48, 64, 128]:
        im = imgs[s] if s in imgs else draw(s)
        for yb in (10, 160):
            sheet.paste(im, (x, yb + (128 - s) // 2), im)
        x += s + 30
    sheet.save(f"{outdir}/sheet.png")
    big = Image.new("RGB", (1024, 1024), (246, 247, 249))
    a = full
    big.paste(a, (0, 0), a)
    big.save(f"{outdir}/preview-1024.png")


if __name__ == "__main__":
    if len(sys.argv) != 2:
        sys.exit("usage: python make_icon.py <outdir>")
    main(sys.argv[1])
