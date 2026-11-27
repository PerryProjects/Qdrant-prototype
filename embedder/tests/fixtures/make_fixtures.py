#!/usr/bin/env python3
"""Generates tiny synthetic dual-encoder ONNX models + tokenizer for the sidecar's tests.

They are NOT real embeddings; they only mimic the interface of the Hugging Face ONNX
exports (input/output names, ranks, dtypes) so the pipeline can be tested without
downloading SigLIP weights.

    pip install onnx numpy tokenizers
    python make_fixtures.py
"""
import numpy as np
import onnx
from onnx import TensorProto as T, helper as h, numpy_helper as nh
from tokenizers import Tokenizer, models, pre_tokenizers, processors

DIM = 8
rng = np.random.default_rng(42)


def save(graph, name):
    model = h.make_model(graph, opset_imports=[h.make_opsetid("", 17)])
    model.ir_version = 8
    onnx.checker.check_model(model)
    onnx.save(model, name)


def vision():
    w = nh.from_array(rng.normal(size=(3, DIM)).astype(np.float32), "w")
    axes = nh.from_array(np.array([1], dtype=np.int64), "axes1")
    nodes = [
        h.make_node("ReduceMean", ["pixel_values"], ["mean_hw"], axes=[2, 3], keepdims=0),
        h.make_node("MatMul", ["mean_hw", "w"], ["pooler_output"]),
        # Rank-3 decoy listed FIRST: output auto-selection must skip it.
        h.make_node("Unsqueeze", ["mean_hw", "axes1"], ["last_hidden_state"]),
    ]
    g = h.make_graph(
        nodes, "vision",
        [h.make_tensor_value_info("pixel_values", T.FLOAT, ["batch", 3, "h", "w"])],
        [h.make_tensor_value_info("last_hidden_state", T.FLOAT, ["batch", 1, 3]),
         h.make_tensor_value_info("pooler_output", T.FLOAT, ["batch", DIM])],
        [w, axes],
    )
    save(g, "vision_model.onnx")


def text(with_mask, fixed_batch=False):
    vocab = 16
    table = nh.from_array(rng.normal(size=(vocab, DIM)).astype(np.float32), "table")
    nodes = [h.make_node("Gather", ["table", "input_ids"], ["emb"], axis=0)]  # [b, s, DIM]
    # fixed_batch mimics exports with a static batch dimension of 1 (no dynamic batching possible).
    inputs = [h.make_tensor_value_info("input_ids", T.INT64, [1 if fixed_batch else "batch", "seq"])]
    inits = [table]
    if with_mask:
        inputs.append(h.make_tensor_value_info("attention_mask", T.INT64, ["batch", "seq"]))
        ax = nh.from_array(np.array([2], dtype=np.int64), "ax2")
        nodes += [
            h.make_node("Cast", ["attention_mask"], ["maskf"], to=T.FLOAT),
            h.make_node("Unsqueeze", ["maskf", "ax2"], ["mask3"]),
            h.make_node("Mul", ["emb", "mask3"], ["masked"]),
            h.make_node("ReduceSum", ["masked", "ax1"], ["summed"], keepdims=0),
            h.make_node("ReduceSum", ["mask3", "ax1"], ["count"], keepdims=0),
            h.make_node("Div", ["summed", "count"], ["pooler_output"]),
        ]
        inits += [ax, nh.from_array(np.array([1], dtype=np.int64), "ax1")]
    else:
        nodes.append(h.make_node("ReduceMean", ["emb"], ["pooler_output"], axes=[1], keepdims=0))
    g = h.make_graph(
        nodes, "text", inputs,
        [h.make_tensor_value_info("pooler_output", T.FLOAT, [1 if fixed_batch else "batch", DIM])], inits,
    )
    save(g, "text_model_mask.onnx" if with_mask else ("text_model_fixed.onnx" if fixed_batch else "text_model.onnx"))


def tokenizer():
    words = ["<pad>", "<unk>", "<eos>", "ein", "hund", "katze", "dog", "cat", "a", "red", "car", "am", "strand", "auto"]
    t = Tokenizer(models.WordLevel({w: i for i, w in enumerate(words)}, unk_token="<unk>"))
    t.pre_tokenizer = pre_tokenizers.Whitespace()
    t.post_processor = processors.TemplateProcessing(single="$A <eos>", special_tokens=[("<eos>", 2)])
    t.save("tokenizer.json")


vision()
text(False)
text(True)
text(False, fixed_batch=True)
tokenizer()
print("fixtures written")
