#!/usr/bin/env bash
# Converts a recorded .webm into a small GIF (10 fps, 800 px wide, 2-pass palette; override with FPS, WIDTH
# COLORS and DITHER, e.g. FPS=6 WIDTH=640 COLORS=64 for a busy video with many photos; CROP=w:h:x:y cuts the
# video first, e.g. CROP=960:420:0:0 for the top of the page).
#   scripts/demo/to-gif.sh in.webm out.gif ["banner text burned into the bottom of the GIF"]
set -euo pipefail
in="$1" out="$2" banner="${3:-}"
font="${FONT:-/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf}"
vf="${CROP:+crop=$CROP,}fps=${FPS:-10},scale=${WIDTH:-800}:-1:flags=lanczos"
if [ -n "$banner" ]; then
  banner="${banner//:/\\:}" # ':' separates drawtext options
  # a bar below the picture, so the banner never hides part of the UI
  vf="$vf,pad=iw:ih+32:0:0:color=#202124,drawtext=fontfile=$font:text='$banner':fontcolor=white:fontsize=15:x=(w-text_w)/2:y=h-24"
fi
pal="$(mktemp --suffix=.png)"
trap 'rm -f "$pal"' EXIT
ffmpeg -v error -y -i "$in" -vf "$vf,palettegen=max_colors=${COLORS:-96}:stats_mode=diff" "$pal"
ffmpeg -v error -y -i "$in" -i "$pal" -lavfi "$vf [x]; [x][1:v] paletteuse=dither=${DITHER:-bayer:bayer_scale=4}:diff_mode=rectangle" "$out"
