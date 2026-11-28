#!/usr/bin/env python3
"""Measures retrieval quality and picks the result cut-offs (search.min_score / search.relative_score).

    python3 scripts/eval/fetch_hf.py gallery/                # labelled images: <group>__<sub>__<n>.jpg
    python3 -c "import sys,json; sys.path.insert(0,'scripts/eval'); import queries; json.dump(queries.texts(), open('texts.json','w'))"
    go run ./scripts/eval/embed gallery/ texts.json embeddings.json      # needs the sidecar running
    python3 scripts/eval/evaluate.py embeddings.json

Needs numpy. The groups and queries are in queries.py; add your own images (named like the others) and queries to
cover your domain. Scores are cosine similarities, so rerun this whenever the model changes.
"""
import json
import sys
from pathlib import Path

import numpy as np

sys.path.insert(0, str(Path(__file__).parent))
import queries as Q  # noqa: E402

emb = json.load(open(sys.argv[1]))
names = sorted(emb["images"])
X = np.array([emb["images"][n] for n in names], float)
X /= np.linalg.norm(X, axis=1, keepdims=True)
group = [n.split("__")[0] for n in names]
sub = [n.split("__")[1] for n in names]


def vec(text):
    v = np.array(emb["texts"][text], float)
    return v / np.linalg.norm(v)


def average_precision(scores, relevant):
    hits = relevant[np.argsort(-scores)]
    cum = np.cumsum(hits)
    return float((cum[hits] / (np.nonzero(hits)[0] + 1)).sum() / max(relevant.sum(), 1))


items = [(q, lang, np.array([g == name for g in group])) for name, lst in Q.POS.items() for q, lang, _ in lst]
items += [(q, lang, np.array([s == name for s in sub])) for name, lst in Q.SUB.items() for q, lang, _ in lst]

print(f"{len(names)} images, {len(items)} queries, {len(Q.NEG)} queries for things that are not in the set\n")
for lang in ("all", "en", "de"):
    aps = [average_precision(X @ vec(q), rel) for q, ln, rel in items if lang in ("all", ln)]
    print(f"mean average precision ({lang}): {np.mean(aps):.3f}")


def evaluate(min_cos, relative):
    tp = fp = fn = 0
    for q, _, rel in items:
        s = X @ vec(q)
        keep = (s >= min_cos) & (s >= relative * s.max())
        tp, fp, fn = tp + (keep & rel).sum(), fp + (keep & ~rel).sum(), fn + (~keep & rel).sum()
    nothing = np.mean([not ((X @ vec(t)) >= min_cos).any() or not ((X @ vec(t)) >= relative * (X @ vec(t)).max()).any()
                       for t in Q.NEG])
    precision, recall = tp / max(tp + fp, 1), tp / max(tp + fn, 1)
    return precision, recall, 2 * precision * recall / max(precision + recall, 1e-9), nothing


print("\nbest cut-offs by F1 (min cosine, relative to best hit):")
print("  min_cos  relative  precision  recall    F1   negatives answered with nothing")
grid = [(m, r, *evaluate(m, r)) for m in np.arange(0.0, 0.2, 0.01) for r in (0.0, 0.5, 0.6, 0.7, 0.8)]
for m, r, p, rc, f1, nothing in sorted(grid, key=lambda g: (-round(g[4], 2), -g[5]))[:8]:
    print(f"  {m:6.2f}   {r:7.1f}   {p:8.3f}  {rc:6.3f}  {f1:5.3f}  {nothing:6.2f}")
print("\nRows with the same F1 (to two digits) are ordered by how many negative queries return nothing.")
