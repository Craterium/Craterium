#!/usr/bin/env python3
"""Render the README banners for the panel and the agent.

usage:
    python3 docs/readme/banner.py                 panel banner into docs/readme/
    python3 docs/readme/banner.py agent DIR       agent banner into DIR

Needs Pillow and the icons submodule (make icons). Same look as the icons
banner: an icon wall dimmed in hard steps around the title, no gradients.
"""
import pathlib
import random
import sys

sys.dont_write_bytecode = True  # keep the icons submodule clean

from PIL import Image, ImageDraw, ImageFont

HERE = pathlib.Path(__file__).resolve().parent
ICONS = HERE.parent.parent / "web" / "icons"
sys.path.insert(0, str(ICONS / "tools"))
import banner as base  # noqa: E402
import craterium  # noqa: E402

FONTS = ICONS / "tools" / "fonts"

VARIANTS = {
    "panel": {
        "words": ("craterium", ""),
        "sub": "self-hosted minecraft server panel · one binary · your hardware",
        "cats": ("panel",),
        "seed": 7,
    },
    "agent": {
        "words": ("craterium", " agent"),
        "sub": "runs your servers on more machines · outbound only",
        "cats": ("panel", "dev"),
        "seed": 3,
    },
}


def render(variant, width, height, scale, out):
    v = VARIANTS[variant]
    icons = [i for i in craterium.load_icons() if i.category in v["cats"]]
    rng = random.Random(v["seed"])
    order = icons[:]
    rng.shuffle(order)

    img = Image.new("RGB", (width * scale, height * scale), base.BG)
    draw = ImageDraw.Draw(img)
    cell = 4 * scale
    pitch = 80 * scale
    cols = img.width // pitch
    rows = img.height // pitch
    off_x = (img.width - (cols * pitch - (pitch - 12 * cell))) // 2
    off_y = (img.height - (rows * pitch - (pitch - 12 * cell))) // 2

    title_font = ImageFont.truetype(str(FONTS / "SUSE-600.ttf"), 64 * scale)
    sub_font = ImageFont.truetype(str(FONTS / "FragmentMono-Regular.ttf"), 20 * scale)
    word_a, word_b = v["words"]
    sub = v["sub"]
    mark_cell = 6 * scale
    mark_w = 12 * mark_cell
    gap = 24 * scale
    wa = draw.textlength(word_a, font=title_font)
    wb = draw.textlength(word_b, font=title_font) if word_b else 0
    title_w = mark_w + gap + wa + wb
    sub_w = draw.textlength(sub, font=sub_font)
    block_w = max(title_w, sub_w)
    block_h = mark_w + 28 * scale + 20 * scale
    cx, cy = img.width / 2, img.height / 2
    half_w, half_h = block_w / 2 + 40 * scale, block_h / 2 + 40 * scale

    i = 0
    for r in range(rows):
        for c in range(cols):
            x = off_x + c * pitch
            y = off_y + r * pitch
            dx = max(0, abs(x + 6 * cell - cx) - half_w) / pitch
            dy = max(0, abs(y + 6 * cell - cy) - half_h) / pitch
            inside = abs(x + 6 * cell - cx) < half_w and abs(y + 6 * cell - cy) < half_h
            step = 0 if inside else min(len(base.STEPS) - 1, 1 + int(max(dx, dy) * 1.5))
            icon = order[i % len(order)]
            i += 1
            colors = base.STEPS[step]
            if colors is None:
                continue
            if step == len(base.STEPS) - 1 and rng.random() < 0.06:
                colors = base.HIGHLIGHT
            base.draw_grid(draw, icon.grid("duotone"), x, y, cell, *colors)

    top = cy - block_h / 2
    left = cx - title_w / 2
    base.draw_grid(draw, base.MARK, int(left), int(top), mark_cell, base.TEXT, base.ACCENT)
    ascent, descent = title_font.getmetrics()
    ty = top + mark_w / 2 - (ascent - descent) / 2 - descent * 0.35
    tx = left + mark_w + gap
    draw.text((tx, ty), word_a, font=title_font, fill=base.TEXT)
    if word_b:
        draw.text((tx + wa, ty), word_b, font=title_font, fill=base.ACCENT)
    draw.text((cx - sub_w / 2, top + mark_w + 28 * scale), sub, font=sub_font, fill=base.TEXT_2)
    img.save(out, optimize=True)
    print(f"wrote {out}")


def main():
    variant = sys.argv[1] if len(sys.argv) > 1 else "panel"
    out = pathlib.Path(sys.argv[2]) if len(sys.argv) > 2 else HERE
    out.mkdir(parents=True, exist_ok=True)
    render(variant, 1280, 320, 2, out / "banner.png")
    render(variant, 1280, 640, 1, out / "social-card.png")


if __name__ == "__main__":
    main()
