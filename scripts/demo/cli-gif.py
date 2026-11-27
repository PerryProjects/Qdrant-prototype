#!/usr/bin/env python3
"""Renders an animated terminal GIF of the CLI. The commands really run (their output is captured);
only the typing is simulated.

    IMGSEARCH=bin/imgsearch python3 scripts/demo/cli-gif.py out.gif

Needs the stack's environment (POSTGRES_URL, RABBITMQ_URL, S3_*, AUTH_JWT_SECRET) and a few image objects
under the S3 prefix photos/. Pillow is required.
"""
import os
import re
import subprocess
import sys
import textwrap

from PIL import Image, ImageDraw, ImageFont

BIN = os.environ.get("IMGSEARCH", "bin/imgsearch")
COMMANDS = [
    "imgsearch user create --email demo@example.com --role user",
    "imgsearch import --prefix photos/",
]
COLS, ROWS = 100, 9
FONT = ImageFont.truetype("/usr/share/fonts/truetype/dejavu/DejaVuSansMono.ttf", 14)
CW, CH = 9, 19  # cell size, a bit wider than the 14 px font so nothing is clipped
PAD = 14
BG, FG, PROMPT, DIM = (24, 26, 31), (220, 223, 228), (120, 200, 140), (150, 155, 165)
ANSI = re.compile(r"\x1b\[[0-9;]*m")


def run(cmd):
    env = dict(os.environ, LOG_FORMAT="console")
    out = subprocess.run([BIN] + cmd.split()[1:], env=env, capture_output=True, text=True, timeout=60)
    text = ANSI.sub("", out.stdout + out.stderr).replace("\t", "  ")
    lines = []
    for line in text.splitlines():
        lines += textwrap.wrap(line, COLS, subsequent_indent="  ", break_long_words=False) or [""]
    return lines


def frame(lines, cursor):
    img = Image.new("RGB", (COLS * CW + 2 * PAD, ROWS * CH + 2 * PAD), BG)
    d = ImageDraw.Draw(img)
    for i, (kind, text) in enumerate(lines[-ROWS:]):
        y = PAD + i * CH
        if kind == "cmd":
            d.text((PAD, y), "$ ", font=FONT, fill=PROMPT)
            d.text((PAD + 2 * CW, y), text, font=FONT, fill=FG)
        else:
            d.text((PAD, y), text, font=FONT, fill=DIM if kind == "dim" else FG)
    if cursor is not None:
        row = min(len(lines), ROWS) - 1
        x = PAD + (2 + cursor) * CW
        d.rectangle((x, PAD + row * CH + 2, x + CW - 1, PAD + row * CH + CH - 3), fill=FG)
    return img


def main(out):
    frames, durations = [], []
    lines = []

    def add(delay, cursor=None):
        frames.append(frame(lines, cursor))
        durations.append(delay)

    for cmd in COMMANDS:
        lines.append(("cmd", ""))
        add(500, 0)
        for i in range(1, len(cmd) + 1):
            lines[-1] = ("cmd", cmd[:i])
            add(35, i)
        add(400)
        result = run(cmd)
        for text in result:
            lines.append(("out", text))
            add(120)
        add(1400)
    add(2500)
    frames[0].save(
        out, save_all=True, append_images=frames[1:], duration=durations, loop=0, optimize=True, disposal=1,
    )


if __name__ == "__main__":
    main(sys.argv[1])
