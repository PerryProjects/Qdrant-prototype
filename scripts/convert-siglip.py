#!/usr/bin/env python3
"""Converts Google's official SigLIP checkpoints (big_vision, JAX .npz) into the files the sidecar loads:
vision_model.onnx, text_model.onnx and tokenizer.json. Use it when Hugging Face is not reachable.

    pip install numpy onnx tokenizers sentencepiece protobuf
    scripts/convert-siglip.py CHECKPOINT.npz SENTENCEPIECE.model OUT_DIR

Checkpoints (public GCS bucket), multilingual base model at 256 px, 250k-token vocabulary:
    https://storage.googleapis.com/big_vision/siglip/webli_i18n_b16_256_66117334.npz
    https://storage.googleapis.com/t5-data/vocabs/mc4.250000.100extra/sentencepiece.model
(English-only: webli_en_b16_224_63724782.npz with t5-data/vocabs/cc_en.32000/sentencepiece.model; pass --size 224
--width 768 and the matching vocabulary; the layer names are identical.)

The graphs are built by hand from the weights (no PyTorch/JAX needed):
  vision  pixel_values [B,3,S,S] in [-1,1]  ->  pooler_output [B,768]   (ViT-B/16 + attention-pooling head)
  text    input_ids [B,64] (padded with </s>=1) -> pooler_output [B,768] (last token + linear head)
Sidecar settings for the result:
  MODEL_NAME=siglip-base-patch16-256-i18n IMAGE_SIZE=256 IMAGE_MEAN=0.5,0.5,0.5 IMAGE_STD=0.5,0.5,0.5
  TEXT_MAX_LEN=64 PAD_TOKEN_ID=1 TEXT_LOWERCASE=true
Scores are sigmoid(exp(t) * cosine + b); t and b are printed at the end (not needed for ranking).
"""
import argparse
import json
import re
import sys
from pathlib import Path

import numpy as np
import onnx
from onnx import TensorProto as T
from onnx import helper as h
from onnx import numpy_helper as nh

HEADS = 12
LN_EPS = 1e-6


class Graph:
    """Tiny ONNX graph builder: named initializers plus a node list."""

    def __init__(self):
        self.nodes, self.inits, self.n = [], [], 0

    def const(self, array, dtype=np.float32):
        self.n += 1
        name = f"c{self.n}"
        self.inits.append(nh.from_array(np.asarray(array, dtype=dtype), name))
        return name

    def op(self, op_type, inputs, **attrs):
        self.n += 1
        out = f"t{self.n}"
        self.nodes.append(h.make_node(op_type, inputs, [out], name=f"n{self.n}", **attrs))
        return out

    # --- building blocks -------------------------------------------------------------------------
    def layer_norm(self, x, p):
        return self.op("LayerNormalization", [x, self.const(p["scale"]), self.const(p["bias"])], axis=-1, epsilon=LN_EPS)

    def dense(self, x, kernel, bias):
        return self.op("Add", [self.op("MatMul", [x, self.const(kernel)]), self.const(bias)])

    def split_heads(self, x, transpose_k=False):
        x = self.op("Reshape", [x, self.const([0, 0, HEADS, -1], np.int64)])  # [B,L,H,D]
        return self.op("Transpose", [x], perm=[0, 2, 3, 1] if transpose_k else [0, 2, 1, 3])

    def attention(self, q_in, kv_in, p):
        """Multi-head dot-product attention with Flax parameter layout (kernels [in,H,D] / [H,D,out])."""
        width = p["query/kernel"].shape[0]
        flat = lambda k: p[k].reshape(width, -1)
        q = self.dense(q_in, flat("query/kernel"), p["query/bias"].reshape(-1))
        k = self.dense(kv_in, flat("key/kernel"), p["key/bias"].reshape(-1))
        v = self.dense(kv_in, flat("value/kernel"), p["value/bias"].reshape(-1))
        depth = p["query/kernel"].shape[2]
        q = self.op("Mul", [self.split_heads(q), self.const(1.0 / np.sqrt(depth))])
        scores = self.op("MatMul", [q, self.split_heads(k, transpose_k=True)])  # [B,H,Lq,Lk]
        ctx = self.op("MatMul", [self.op("Softmax", [scores], axis=-1), self.split_heads(v)])  # [B,H,Lq,D]
        ctx = self.op("Reshape", [self.op("Transpose", [ctx], perm=[0, 2, 1, 3]), self.const([0, 0, -1], np.int64)])
        return self.dense(ctx, p["out/kernel"].reshape(-1, width), p["out/bias"])

    def mlp(self, x, p):
        y = self.dense(x, p["Dense_0/kernel"], p["Dense_0/bias"])
        y = self.op("Gelu", [y], approximate="tanh")
        return self.dense(y, p["Dense_1/kernel"], p["Dense_1/bias"])

    def encoder(self, x, params, prefix, layers):
        for i in range(layers):
            blk = sub(params, f"{prefix}/encoderblock_{i}/")
            y = self.layer_norm(x, sub(blk, "LayerNorm_0/"))
            x = self.op("Add", [x, self.attention(y, y, sub(blk, "MultiHeadDotProductAttention_0/"))])
            y = self.layer_norm(x, sub(blk, "LayerNorm_1/"))
            x = self.op("Add", [x, self.mlp(y, sub(blk, "MlpBlock_0/"))])
        return self.layer_norm(x, sub(params, f"{prefix}/encoder_norm/"))

    def model(self, name, inputs, output, opset=20):
        g = h.make_graph(self.nodes, name, inputs, [output], self.inits)
        m = h.make_model(g, opset_imports=[h.make_opsetid("", opset)])
        m.ir_version = 10
        return m


def sub(params, prefix):
    """Parameters below `prefix`, with the prefix removed."""
    return {k[len(prefix):]: v for k, v in params.items() if k.startswith(prefix)}


def layers_of(params, prefix):
    return 1 + max(int(m.group(1)) for k in params if (m := re.match(rf"{re.escape(prefix)}/encoderblock_(\d+)/", k)))


def vision_model(params, size):
    img = sub(params, "params/img/")
    layers = layers_of(img, "Transformer")
    g = Graph()
    pixels = "pixel_values"
    # patch embedding: HWIO kernel -> OIHW conv with stride = patch size
    kernel = img["embedding/kernel"]
    patch = kernel.shape[0]
    x = g.op("Conv", [pixels, g.const(kernel.transpose(3, 2, 0, 1)), g.const(img["embedding/bias"])],
             kernel_shape=[patch, patch], strides=[patch, patch])
    x = g.op("Reshape", [x, g.const([0, kernel.shape[3], -1], np.int64)])
    x = g.op("Transpose", [x], perm=[0, 2, 1])
    assert img["pos_embedding"].shape[1] == (size // patch) ** 2, "image size does not match the checkpoint"
    x = g.op("Add", [x, g.const(img["pos_embedding"])])
    x = g.encoder(x, img, "Transformer", layers)
    # attention-pooling head: one learned probe attends over all patch tokens
    head = sub(img, "MAPHead_0/")
    probe = g.const(head["probe"])  # [1,1,W]; broadcasts over the batch in the attention matmul
    pooled = g.attention(probe, x, sub(head, "MultiHeadDotProductAttention_0/"))  # [B,1,W]
    pooled = g.op("Add", [pooled, g.mlp(g.layer_norm(pooled, sub(head, "LayerNorm_0/")), sub(head, "MlpBlock_0/"))])
    out = g.op("Gather", [pooled, g.const(0, np.int64)], axis=1)
    out = g.op("Identity", [out])
    g.nodes[-1].output[0] = "pooler_output"
    return g.model(
        "siglip_vision",
        [h.make_tensor_value_info(pixels, T.FLOAT, ["batch", 3, size, size])],
        h.make_tensor_value_info("pooler_output", T.FLOAT, ["batch", pooled_width(img)]),
    )


def pooled_width(img):
    return img["embedding/kernel"].shape[3]


def text_model(params, seq_len):
    txt = sub(params, "params/txt/")
    layers = layers_of(txt, "Encoder_0")
    g = Graph()
    x = g.op("Gather", [g.const(txt["Embed_0/embedding"]), "input_ids"], axis=0)
    assert txt["pos_embedding"].shape[1] == seq_len, "sequence length does not match the checkpoint"
    x = g.op("Add", [x, g.const(txt["pos_embedding"])])
    x = g.encoder(x, txt, "Encoder_0", layers)
    last = g.op("Gather", [x, g.const(-1, np.int64)], axis=1)  # the closing </s> position
    out = g.dense(last, txt["head/kernel"], txt["head/bias"])
    out = g.op("Identity", [out])
    g.nodes[-1].output[0] = "pooler_output"
    return g.model(
        "siglip_text",
        [h.make_tensor_value_info("input_ids", T.INT64, ["batch", seq_len])],
        h.make_tensor_value_info("pooler_output", T.FLOAT, ["batch", txt["head/bias"].shape[0]]),
    )


def tokenizer_json(spm_path, out_path):
    """tokenizer.json equivalent to SigLIP's SentencePiece pipeline: HF's canonicalize_text (ASCII punctuation
    removed, lowercase, collapsed whitespace), the model's own normalizer and Unigram vocabulary, and the
    closing `</s>`. (tokenizers' own from_spm helper needs a protobuf file that is not installed, so the
    SentencePiece model is read directly.)"""
    from sentencepiece import sentencepiece_model_pb2 as pb
    from tokenizers import Regex, Tokenizer, decoders, normalizers, pre_tokenizers
    from tokenizers.models import Unigram
    from tokenizers.processors import TemplateProcessing

    spm = pb.ModelProto()
    spm.ParseFromString(Path(spm_path).read_bytes())
    assert spm.trainer_spec.model_type == pb.TrainerSpec.UNIGRAM, "only Unigram SentencePiece models are supported"
    tok = Tokenizer(Unigram([(p.piece, p.score) for p in spm.pieces], spm.trainer_spec.unk_id,
                            spm.trainer_spec.byte_fallback))
    steps = [
        normalizers.Replace("_", " "),
        normalizers.Replace(Regex(r"[!-/:-@\[-`{-~]"), ""),  # string.punctuation
        normalizers.Lowercase(),
        normalizers.Replace(Regex(r"\s+"), " "),
        normalizers.Strip(),
    ]
    if spm.normalizer_spec.precompiled_charsmap:
        steps.append(normalizers.Precompiled(spm.normalizer_spec.precompiled_charsmap))
    steps.append(normalizers.Replace(Regex(" {2,}"), " "))
    tok.normalizer = normalizers.Sequence(steps)
    tok.pre_tokenizer = pre_tokenizers.Metaspace(replacement="\u2581", prepend_scheme="always")
    tok.decoder = decoders.Metaspace(replacement="\u2581", prepend_scheme="always")
    eos_id = spm.trainer_spec.eos_id
    eos = spm.pieces[eos_id].piece
    tok.post_processor = TemplateProcessing(single=f"$A {eos}", special_tokens=[(eos, eos_id)])
    tok.save(str(out_path))


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("checkpoint")
    ap.add_argument("spm")
    ap.add_argument("out")
    ap.add_argument("--size", type=int, default=256, help="image size of the checkpoint (default 256)")
    ap.add_argument("--seq-len", type=int, default=64)
    a = ap.parse_args()

    out = Path(a.out)
    out.mkdir(parents=True, exist_ok=True)
    z = np.load(a.checkpoint)
    params = {k: z[k] for k in z.files}
    print(f"{len(params)} arrays; t={params['params/t'][0]:.4f} b={params['params/b'][0]:.4f}")
    for name, build in (("vision_model", lambda: vision_model(params, a.size)),
                        ("text_model", lambda: text_model(params, a.seq_len))):
        model = build()
        onnx.checker.check_model(model, full_check=False)
        onnx.save(model, out / f"{name}.onnx")
        print("wrote", out / f"{name}.onnx", f"{(out / (name + '.onnx')).stat().st_size / 2**20:.0f} MiB")
    tokenizer_json(a.spm, out / "tokenizer.json")
    print("wrote", out / "tokenizer.json")
    json.dump({"logit_scale_t": float(params["params/t"][0]), "logit_bias_b": float(params["params/b"][0])},
              open(out / "logit.json", "w"))


if __name__ == "__main__":
    sys.exit(main())
