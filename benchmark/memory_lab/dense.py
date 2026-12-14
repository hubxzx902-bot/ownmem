"""Ablation: can a small in-process vector search reproduce the cold control?"""

import json
import time

from local import LAB, Models, write

# isort: split
import numpy as np
from fusion import fused
from metrics import score, summary
from recall import fixtures, key


def matrix_search(embeddings, q):
    x = np.asarray(q, dtype="float32")
    scores = embeddings @ (x / np.linalg.norm(x))
    selected = np.argsort(-scores, kind="stable")[:5]
    return [int(i) for i in selected if scores[i] >= 0.1]


def test():
    src = LAB / "segmented"
    out = LAB / "dense"
    out.mkdir(exist_ok=False)
    provider = Models()
    assert json.loads((src / "protocol.json").read_text())["models"] == provider.digests
    cold = json.loads((src / "graded.json").read_text())
    ss = json.loads((LAB / "ss-pooled/pooled.json").read_text())
    records, questions = fixtures("pooled")
    data = json.loads((src / "store/users/bench/mid_term.json").read_text())["sessions"]
    ids = []
    embeddings = []
    for i, s in enumerate(data.values()):
        (page,) = s["details"]
        assert key(page) == records[i][1]
        assert s["summary_embedding"] == page["page_embedding"]
        ids.append(records[i][0])
        embeddings.append(page["page_embedding"])
    vectors = np.array(embeddings, dtype=np.float32)
    assert vectors.shape == (860, 1024)
    del data, embeddings
    cache = {}
    rows = []
    for i, (q, ref, bai) in enumerate(zip(questions, ss, cold, strict=True)):
        assert q["question_id"] == bai["id"] == ref["id"]
        text = q["question"]
        if text not in cache:
            cache[text] = provider.embed([text])[0]
        t = time.perf_counter()
        ranked = [ids[x] for x in matrix_search(vectors, cache[text])]
        ms = (time.perf_counter() - t) * 1000
        original = [p[0] for p in ref["ranked"]]
        mixed = fused(original, ranked, "4+1")
        metrics = {}
        if not q["negative"]:
            metrics["ss_all5"] = score(original, ref["gold"])["all5"]
            metrics["all5"] = score(ranked, ref["gold"])["all5"]
            metrics["combined"] = score(mixed, ref["gold"])["all5"]
        else:
            metrics["nonempty"] = int(bool(ranked))
        rows.append(
            {
                "id": q["question_id"],
                "split": q["split"],
                "ms": round(ms, 4),
                "metrics": metrics,
                "ranked": ranked,
                "same": ranked == bai["ranked"],
                "combined": mixed,
            }
        )
        if (i + 1) % 200 == 0:
            print(i + 1, flush=True)
    write(out / "rows.json", rows)
    result = {
        "queries": len(rows),
        "distinct_queries": len(cache),
        "bytes": vectors.nbytes,
        "exact": sum(r["same"] for r in rows),
        "math": summary(rows),
        "usage": provider.usage(),
    }
    for k in ["all", "holdout"]:
        positives = [r for r in rows if "combined" in r["metrics"] and (k == "all" or r["split"] == k)]
        diff = [r["metrics"]["combined"] - r["metrics"]["ss_all5"] for r in positives]
        result[k] = dict(
            n=len(positives),
            won=diff.count(1),
            lost=diff.count(-1),
            **{m: sum(r["metrics"][m] for r in positives) for m in ("ss_all5", "all5", "combined")},
        )
    write(out / "report.json", result)
    print(result)


if __name__ == "__main__":
    test()
