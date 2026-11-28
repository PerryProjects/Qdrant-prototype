#!/usr/bin/env python3
"""Downloads demo photos from the Wikimedia Commons API and writes a CREDITS.adoc next to them.

    [WIDTH=1920] python3 scripts/demo/fetch-images.py OUTPUT_DIR [TOPICS.json]

TOPICS.json is a list of [file prefix, search text, count] and replaces the built-in demo topics.
WIDTH is the width of the downloaded picture (default 800; Wikimedia serves thumbnails only in fixed steps such as
960, 1280, 1920 or 3840, so use one of those); pictures whose original is narrower are skipped. Pictures that are
already listed in OUTPUT_DIR/CREDITS.adoc are never fetched again, so new topics add new photos.

Only files under Public Domain, CC0 or CC BY (any version, no ShareAlike) are used. Every picture is
served by Wikimedia (960 px wide); shrink them before committing, e.g. `mogrify -resize "720x720>" -quality 82`. Because search order can change, review the result before committing it
(photos of identifiable people are not wanted) and use SKIP below to replace a picture.
"""
import html
import json
import os
import re
import sys
import time
import urllib.parse
import urllib.request
from pathlib import Path

API = "https://commons.wikimedia.org/w/api.php"
UA = "imgsearch-demo-fetch/1.0 (demo image downloader)"
# (file prefix, search text, how many). Search text is a plain Commons search for JPEG photos.
TOPICS = [
    ("dog-retriever", "golden retriever", 2),
    ("dog-beach", "dog running on the beach", 2),
    ("dog-shepherd", "german shepherd dog", 1),
    ("car-red", "red sports car", 2),
    ("car-vintage", "vintage car", 1),
    ("car-truck", "pickup truck", 1),
    ("tool-hammer", "hammer tool", 1),
    ("tool-screwdriver", "screwdriver", 1),
    ("tool-wrench", "spanner wrench tools", 1),
    ("tool-drill", "cordless drill", 1),
    ("beach", "beach sunset", 1),
    ("mountain-lake", "mountain lake", 1),
    ("food-pizza", "pizza", 1),
    ("bicycle", "bicycle", 1),
    ("sailboat", "sailboat", 1),
    ("cat", "cat", 1),
]
# file titles (as on Commons) to skip when a pick was reviewed and rejected
SKIP = {"File:Two women in the back of a pickup truck on a rural road.jpg"}  # shows identifiable people
WIDTH = int(os.environ.get("WIDTH", "800"))
ALLOWED = re.compile(r"^(CC0|Public domain|PD[ -]|CC BY(?! ?-?SA)[ -]?\d)", re.I)
# Public-domain hits are often artworks; the demo wants photographs.
ARTWORK = re.compile(r"painting|drawing|etching|engraving|illustration|lithograph|woodcut|poster|still life|chronophoto", re.I)


def get(url):
    req = urllib.request.Request(url, headers={"User-Agent": UA})
    for attempt in range(8):
        try:
            return urllib.request.urlopen(req, timeout=60).read()
        except urllib.error.HTTPError as e:
            if e.code in (429, 503):  # rate limited: back off
                time.sleep(15 * (attempt + 1))
                continue
            raise
    raise RuntimeError(f"giving up on {url}")


def search(text, cache, limit=40):
    """Commons search results; cached on disk so an interrupted run resumes without new API calls."""
    key = cache / (re.sub(r"\W+", "_", text) + ("" if WIDTH == 800 else f"-{WIDTH}") + ".json")
    if key.exists():
        data = json.loads(key.read_text())
    else:
        data = _search(text, limit)
        key.write_text(json.dumps(data))
    pages = sorted(data.get("query", {}).get("pages", {}).values(), key=lambda p: p.get("index", 0))
    return [p for p in pages if p.get("imageinfo")]


def _search(text, limit):
    params = {
        "action": "query", "format": "json", "generator": "search", "gsrnamespace": "6",
        "gsrsearch": f"{text} filetype:bitmap", "gsrlimit": str(limit),
        "prop": "imageinfo", "iiprop": "url|mime|size|extmetadata", "iiurlwidth": str(WIDTH),
    }
    return json.loads(get(API + "?" + urllib.parse.urlencode(params)))


def plain(s):
    return html.unescape(re.sub(r"<[^>]+>", "", s or "")).strip()


def read_credits(path):
    """The rows of an existing CREDITS.adoc as {file: [title cell, author cell, licence cell]}, so that fetching
    more pictures into the same directory keeps the credits of the earlier ones."""
    if not path.exists():
        return {}
    rows, cells = {}, []
    for line in path.read_text().splitlines():
        if line.startswith("| `"):
            cells = [line]
        elif cells and line.startswith("| "):
            cells.append(line)
        if len(cells) == 4:
            rows[cells[0][3:-1]] = [c[2:] for c in cells[1:]]
            cells = []
    return rows


def main(out, topics=None):
    out = Path(out)
    out.mkdir(parents=True, exist_ok=True)
    cache = out / ".cache"
    cache.mkdir(exist_ok=True)
    rows = read_credits(out / "CREDITS.adoc")
    used = {row[0].split("[")[0] for row in rows.values()}  # description URLs of pictures that are already there
    for prefix, text, count in topics or TOPICS:
        picked = 0
        for page in search(text, cache):
            info = page["imageinfo"][0]
            meta = info.get("extmetadata", {})
            lic = plain(meta.get("LicenseShortName", {}).get("value"))
            title = page["title"]
            categories = plain(meta.get("Categories", {}).get("value"))
            if (info.get("mime") != "image/jpeg" or info.get("width", 0) < max(1000, WIDTH) or title in SKIP
                    or info.get("descriptionurl", "") in used
                    or not ALLOWED.match(lic) or "thumburl" not in info or ARTWORK.search(categories + " " + title)):
                continue
            picked += 1
            used.add(info.get("descriptionurl", ""))
            name = f"{prefix}-{picked}.jpg"
            if not (out / name).exists():
                (out / name).write_bytes(get(info["thumburl"]))
                time.sleep(2)
            lic_url, src = meta.get("LicenseUrl", {}).get("value", ""), info.get("descriptionurl", "")
            shown = plain(meta.get("ObjectName", {}).get("value")) or title
            rows[name] = [f"{src}[{shown.replace(']', ')')}]", plain(meta.get("Artist", {}).get("value")).replace("|", "/"),
                          f"{lic_url}[{lic}]" if lic_url else lic]
            print(name, "|", lic, "|", title)
            if picked == count:
                break
        if picked < count:
            print(f"WARNING: only {picked}/{count} usable pictures for {text!r}", file=sys.stderr)
        time.sleep(2)
    lines = ["= Image credits", "",
             "The demo photos come from Wikimedia Commons (scaled down to at most 720 px, as served by Wikimedia and resized again). Each file is listed with its",
             "author and licence; follow the links for the original and the licence text.", "",
             "[cols=\"2,3,3,2\"]", "|===", "| File | Title and source | Author | Licence"]
    listed = sorted(n for n in rows if (out / n).exists())  # pictures deleted after review drop out
    for name in listed:
        lines += ["", f"| `{name}`", *(f"| {cell}" for cell in rows[name])]
    lines += ["|==="]
    (out / "CREDITS.adoc").write_text("\n".join(lines) + "\n")
    print("wrote", out / "CREDITS.adoc", f"({len(listed)} pictures)")


if __name__ == "__main__":
    main(sys.argv[1], json.loads(Path(sys.argv[2]).read_text()) if len(sys.argv) > 2 else None)
