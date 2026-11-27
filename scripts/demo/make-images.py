#!/usr/bin/env python3
"""Generates synthetic pattern images for the demo recordings (no photos, no network).

    python3 scripts/demo/make-images.py OUTPUT_DIR
"""
import math
import sys
from pathlib import Path

from PIL import Image, ImageDraw

W, H = 640, 420


def gradient(c1, c2):
    img = Image.new("RGB", (W, H))
    px = img.load()
    for y in range(H):
        for x in range(W):
            t = (x / W + y / H) / 2
            px[x, y] = tuple(int(a + (b - a) * t) for a, b in zip(c1, c2))
    return img


def circles(bg, fg):
    img = Image.new("RGB", (W, H), bg)
    d = ImageDraw.Draw(img)
    for i in range(7):
        r = 150 - i * 20
        d.ellipse((W / 2 - r, H / 2 - r, W / 2 + r, H / 2 + r), outline=fg, width=10)
    return img


def stripes(bg, fg):
    img = Image.new("RGB", (W, H), bg)
    d = ImageDraw.Draw(img)
    for x in range(-H, W, 70):
        d.polygon([(x, 0), (x + 35, 0), (x + 35 + H, H), (x + H, H)], fill=fg)
    return img


def squares(bg, fg):
    img = Image.new("RGB", (W, H), bg)
    d = ImageDraw.Draw(img)
    for gx in range(8):
        for gy in range(5):
            if (gx + gy) % 2 == 0:
                d.rectangle((gx * 80 + 10, gy * 84 + 10, gx * 80 + 70, gy * 84 + 74), fill=fg)
    return img


def waves(bg, fg):
    img = Image.new("RGB", (W, H), bg)
    d = ImageDraw.Draw(img)
    for row in range(6):
        pts = [(x, 60 + row * 60 + 22 * math.sin(x / 40 + row)) for x in range(0, W + 1, 8)]
        d.line(pts, fill=fg, width=9)
    return img


IMAGES = {
    "orange-gradient.jpg": lambda: gradient((255, 140, 0), (200, 40, 90)),
    "blue-circles.png": lambda: circles((10, 40, 90), (120, 190, 255)),
    "green-stripes.jpg": lambda: stripes((20, 90, 50), (150, 230, 120)),
    "red-squares.png": lambda: squares((60, 10, 10), (230, 50, 50)),
    "teal-waves.jpg": lambda: waves((10, 70, 80), (110, 230, 220)),
    "purple-gradient.png": lambda: gradient((70, 30, 130), (230, 130, 210)),
    "yellow-circles.jpg": lambda: circles((90, 70, 0), (255, 220, 40)),
    "gray-squares.png": lambda: squares((40, 40, 45), (170, 170, 180)),
}

if __name__ == "__main__":
    out = Path(sys.argv[1])
    out.mkdir(parents=True, exist_ok=True)
    for name, make in IMAGES.items():
        make().save(out / name, quality=88) if name.endswith(".jpg") else make().save(out / name)
        print(out / name)
