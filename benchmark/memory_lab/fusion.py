"""Fixed top-5 budget. Score frozen rankings without changing the running system."""

import json
import sys
from collections import defaultdict
from pathlib import Path

from local import write


def fused(first, second, method):
    if method == "ss":
        return first[:5]
    if method == "memoryos":
        return second[:5]
    if method == "4+1":
        return list(dict.fromkeys(first[:4] + second + first[4:]))[:5]
    if method != "rrf":
        raise ValueError(method)
    votes = defaultdict(float)
    for results in (first, second):
        for rank, sid in enumerate(dict.fromkeys(results), 1):
            votes[sid] += 1 / (60 + rank)
    # Insertion order breaks ties in favor of SuperSleep.
    return sorted(votes, key=votes.get, reverse=True)[:5]


def grade(pairs, method, split):
    rows = [r for r in pairs if split == "all" or r["split"] == split]
    change = []
    hit = complete = 0
    for r in rows:
        ranked = fused(r["ss"], r["bai"], method)
        gold = set(r["gold"])
        hit += bool(ranked and ranked[0] in gold)
        good = gold <= set(ranked)
        complete += good
        change.append(int(good) - r["ss_all"])
    up = change.count(1)
    down = change.count(-1)
    # Paired descriptive comparison, no independence assumptions for related questions.
    return {"n": len(rows), "hit1": hit, "all5": complete, "won": up, "lost": down, "net": up - down}


def evaluate(path):
    pairs = json.loads((path / "pairs.json").read_text())
    result = {
        s: {m: grade(pairs, m, s) for m in ("ss", "memoryos", "rrf", "4+1")}
        for s in ("all", "dev", "holdout")
    }
    for method in ("rrf", "4+1"):
        for r in pairs:
            r[method] = fused(r["ss"], r["bai"], method)
    write(path / "fusion.json", result)
    print(result["all"], result["holdout"])
    return result


if __name__ == "__main__":
    evaluate(Path(sys.argv[1]))
