#!/usr/bin/env bash
# Downloads a SigLIP 2 ONNX export, the German -> English query translation model and the multilingual text model of
# the e-mail templates into ./models (or $MODEL_DIR).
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

# Downloads are pinned to a commit, so a changed upstream repository cannot change the models silently. Another
# repository needs REVISION=<commit sha> (the "History" tab of the repository on Hugging Face).
pinned() {
  case "$1" in
    onnx-community/siglip2-base-patch16-224-ONNX) echo ba1f3b0843f24bc5417d38e19c37b287d719b2f4 ;;
    onnx-community/siglip2-so400m-patch14-384-ONNX) echo 8ecf3f2bbb135bec33f4bb721c11479bf6a8a254 ;;
    Xenova/opus-mt-de-en) echo 399dfd68706739fffd503f876093e455ae268a06 ;;
    BAAI/bge-m3) echo 5617a9f61b028005a4858fdac845db406aefb181 ;;
    *) echo "No pinned revision for $1: set REVISION=<commit sha>" >&2; return 1 ;;
  esac
}
BASE="https://huggingface.co/${REPO}/resolve/${REVISION:-$(pinned "$REPO")}"
mkdir -p "$DEST"

fetch() { # remote path -> local path (relative to $DEST)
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

# Translation model for TRANSLATE_MODEL_DIR=opus-mt-de-en (TRANSLATOR=0 skips it). The fp32 files: they gave the
# same translations as CTranslate2 in float32 and were faster on the CPU than the *_quantized / *_int8 exports.
# tokenizer.json is not used: it does not segment like source.spm.
if [ "${TRANSLATOR:-1}" != 0 ]; then
  BASE="https://huggingface.co/Xenova/opus-mt-de-en/resolve/$(pinned Xenova/opus-mt-de-en)"
  mkdir -p "$DEST/opus-mt-de-en"
  for f in onnx/encoder_model.onnx onnx/decoder_model_merged.onnx source.spm vocab.json config.json; do
    fetch "$f" "opus-mt-de-en/$(basename "$f")"
  done
fi

# Multilingual text model for the e-mail templates, DOC_MODEL_DIR=bge-m3 (DOC_MODEL=0 skips it; about 2.3 GB). The
# official fp32 ONNX export; Constant_7_attr__value and model.onnx_data are external data of model.onnx.
if [ "${DOC_MODEL:-1}" != 0 ]; then
  BASE="https://huggingface.co/BAAI/bge-m3/resolve/$(pinned BAAI/bge-m3)"
  mkdir -p "$DEST/bge-m3"
  for f in onnx/model.onnx onnx/model.onnx_data onnx/Constant_7_attr__value onnx/tokenizer.json; do
    fetch "$f" "bge-m3/$(basename "$f")"
  done
fi

echo "Done. Files in $DEST:"; ls -lhR "$DEST"
echo "Check preprocessor_config.json: image size, mean/std must match IMAGE_SIZE / IMAGE_MEAN / IMAGE_STD."
