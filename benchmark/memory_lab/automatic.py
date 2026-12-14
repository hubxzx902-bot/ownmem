"""Offline comparison only. A retrieval candidate is not permission to auto-inject."""

import json
from collections import Counter

from local import LAB, Models, write

# isort: split
from validation import TOPICS, cases


def assess(rows, field):
    result = {}
    for r in rows:
        stats = result.setdefault(r["group"], Counter(n=0, accepted=0, correct=0, false=0))
        stats["n"] += 1
        predicted = r[field]
        stats["accepted"] += int(bool(predicted))
        stats["correct"] += int(predicted == r["expected"])
        stats["false"] += int(bool(predicted) and predicted != r["expected"])
    return result


def run():
    ss = json.loads((LAB / "ss-topics.json").read_text())
    prev = {r["query"]: r["ranked"] for r in ss["rows"] if r["group"].startswith("auto_")}
    manual = {r["query"]: r["ranked"] for r in ss["rows"] if r["group"].startswith("manual_")}
    assert len(prev) == 68 and len(manual) == 60
    models = Models()
    assert models.digests["qwen3-embedding:0.6b-q8_0"] == ss["model_digest"]
    pool = [(t, answer) for t, answer, *_ in TOPICS]
    vec = [models.embed([name + "\n" + value])[0] for name, value in pool]
    rows = []
    for g, t, q in cases():
        row = {
            "group": g,
            "query": q,
            "expected": t,
            "auto": next(iter(prev[q]), None),
            "manual": next(iter(manual.get(q, [])), None),
        }
        if g == "opt_out":
            assert row["auto"] is None
            continue
        v = models.embed([q])[0]
        scores = sorted([(sum(a * b for a, b in zip(v, x)), i) for i, x in enumerate(vec)], reverse=True)
        s, j = scores[0]
        row.update(candidate=pool[j][0], score=s, second=scores[1][0])
        for percent in (50, 60, 70, 80, 90):
            row[f"cut_{percent}"] = row["auto"] or (pool[j][0] if s >= percent / 100 else None)
        rows.append(row)
    result = {
        key: assess(rows, key)
        for key in ["manual", "auto", "candidate", "cut_50", "cut_60", "cut_70", "cut_80", "cut_90"]
    }
    positive = [r["score"] for r in rows if r["group"] == "paraphrase" and r["candidate"] == r["expected"]]
    near = [r["score"] for r in rows if r["group"] == "near"]
    result["diagnostic"] = {
        "near_max": max(near),
        "positive_min": min(positive),
        "covered_without_near_false": sum(x > max(near) for x in positive),
    }
    write(LAB / "gate.json", {"rows": rows, "report": result})
    print(json.dumps(result["diagnostic"]), flush=True)


if __name__ == "__main__":
    run()
