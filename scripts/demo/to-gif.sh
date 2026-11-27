#!/usr/bin/env bash
# Converts a recorded .webm into a small GIF (10 fps, 800 px wide, 2-pass palette).
#   scripts/demo/to-gif.sh in.webm out.gif ["banner text burned into the bottom of the GIF"]
set -euo pipefail
in="$1" out="$2" banner="${3:-}"
font="${FONT:-/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf}"
vf="fps=10,scale=800:-1:flags=lanczos"
if [ -n "$banner" ]; then
  banner="${banner//:/\\:}" # ':' separates drawtext options
  # a bar below the picture, so the banner never hides part of the UI
  vf="$vf,pad=iw:ih+32:0:0:color=#202124,drawtext=fontfile=$font:text='$banner':fontcolor=white:fontsize=15:x=(w-text_w)/2:y=h-24"
fi
pal="$(mktemp --suffix=.png)"
trap 'rm -f "$pal"' EXIT
ffmpeg -v error -y -i "$in" -vf "$vf,palettegen=max_colors=96:stats_mode=diff" "$pal"
ffmpeg -v error -y -i "$in" -i "$pal" -lavfi "$vf [x]; [x][1:v] paletteuse=dither=bayer:bayer_scale=4:diff_mode=rectangle" "$out"
