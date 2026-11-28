#!/usr/bin/env bash
# Downloads a SigLIP 2 ONNX export into ./models (or $MODEL_DIR).
# If Hugging Face is not reachable, scripts/convert-siglip.py builds a (SigLIP v1) model from Google's checkpoints.
#
# The repository and file names below were checked against onnx-community/siglip2-base-patch16-224-ONNX
# (onnx/vision_model.onnx, onnx/text_model.onnx, tokenizer.json, preprocessor_config.json). If a download
# fails later, browse the repository's "Files" tab and adjust REPO/FILES.
# Use the FULL-precision files first (not *_quantized / *_fp16) to rule out quantization effects.
set -euo pipefail

REPO="${REPO:-onnx-community/siglip2-base-patch16-224-ONNX}"
# ONNX_SUFFIX=_fp16 fetches vision_model_fp16.onnx / text_model_fp16.onnx: half the size, about half the time on the
# GPU, vectors equal to a cosine of 0.9999 (not faster on the CPU). Example for the GPU model of the README:
#   REPO=onnx-community/siglip2-so400m-patch14-384-ONNX ONNX_SUFFIX=_fp16 MODEL_DIR=models/so400m-patch14-384 scripts/download-model.sh
SUF="${ONNX_SUFFIX:-}"
DEST="${MODEL_DIR:-$(cd "$(dirname "$0")/.." && pwd)/models}"
BASE="https://huggingface.co/${REPO}/resolve/main"
mkdir -p "$DEST"

fetch() { # remote path -> local name
  echo "-> $1"
  curl -fL --retry 3 -o "$DEST/$2" "$BASE/$1"
}

fetch "onnx/vision_model${SUF}.onnx" "vision_model${SUF}.onnx"
fetch "onnx/text_model${SUF}.onnx"   "text_model${SUF}.onnx"
fetch tokenizer.json         tokenizer.json
# Optional, for reference when checking preprocessing parameters (image size, mean/std):
fetch preprocessor_config.json preprocessor_config.json || true

# Some exports keep weights in a separate "<name>.onnx_data" file; it must sit next to the .onnx.
for f in "vision_model${SUF}" "text_model${SUF}"; do
  curl -fsIL "$BASE/onnx/${f}.onnx_data" >/dev/null 2>&1 && fetch "onnx/${f}.onnx_data" "${f}.onnx_data" || true
done

echo "Done. Files in $DEST:"; ls -lh "$DEST"
echo "Check preprocessor_config.json: image size, mean/std must match IMAGE_SIZE / IMAGE_MEAN / IMAGE_STD."
