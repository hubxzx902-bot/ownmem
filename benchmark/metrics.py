"""Rank metrics use distinct evidence IDs, one vote per question."""

import math
import statistics


def score(ranked, gold):
    gold = set(gold)
    if not gold:
        raise ValueError("无答案问题单独统计")
    ranked = ranked[:5]
    first = next((i for i, item in enumerate(ranked, 1) if item in gold), 0)
    n = len(gold.intersection(ranked))
    return {
        "hit1": int(first == 1),
        "hit5": int(n > 0),
        "recall5": n / len(gold),
        "all5": int(n == len(gold)),
        "mrr5": 1 / first if first else 0,
    }


def summary(rows):
    result = {"n": len(rows)}
    for name in sorted(set().union(*(row["metrics"] for row in rows))):
        values = [row["metrics"][name] for row in rows if name in row["metrics"]]
        result[name] = round(statistics.mean(values), 5)
    millis = sorted(r["ms"] for r in rows if r.get("ms") is not None)
    if millis:
        result["p50_ms"] = round(statistics.median(millis), 2)
        result["p95_ms"] = round(millis[math.ceil(len(millis) * 0.95) - 1], 2)
    return result


def groups(rows):
    positives = [r for r in rows if "hit1" in r["metrics"]]
    by_group = {g: summary([r for r in rows if r["group"] == g]) for g in sorted({r["group"] for r in rows})}
    return {"positive": summary(positives), **by_group}
