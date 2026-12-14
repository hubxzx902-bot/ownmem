"""Attribute ranking changes to duplicate mapping and paired data; use scenarios as clusters."""

import json
import random
from collections import defaultdict

from local import LAB, write

# isort: split
import timl
from fusion import fused
from metrics import score
from recall import fixtures


def matched_stats(pairs, worlds, split, seed=20261214):
    changes = defaultdict(list)
    regressions = []
    improved = []
    for row in pairs:
        if split != "all" and row["split"] != split:
            continue
        delta = row["mixed_all5"] - row["ss_all5"]
        if delta:
            (regressions if delta < 0 else improved).append(row["id"])
        changes[worlds[row["id"]]].append(delta)
    rng = random.Random(seed)
    items = [(sum(x), len(x)) for x in changes.values()]
    dist = []
    for _ in range(5000):
        draw = rng.choices(items, k=len(items))
        dist.append(100 * sum(item[0] for item in draw) / sum(item[1] for item in draw))
    dist.sort()
    return {
        "questions": sum(n for d, n in items),
        "worlds": len(items),
        "up": len(improved),
        "down": len(regressions),
        "world_wins": sum(d > 0 for d, n in items),
        "world_losses": sum(d < 0 for d, n in items),
        "delta_pp": round(100 * (len(improved) - len(regressions)) / sum(n for d, n in items), 2),
        "descriptive_95pct_pp": [round(dist[125], 2), round(dist[4874], 2)],
        "regressed": regressions,
        "improved": improved,
    }


def supplemental(rows, dense, split, method):
    """Preserve every old hit; report both the result budget and extra negative context."""
    stats = defaultdict(int)
    for r, v in zip(rows, dense, strict=True):
        if split != "all" and r["split"] != split:
            continue
        primary = [p[0] for p in r["ranked"]]
        extra = [p for p in v["ranked"] if p not in primary]
        if method == "fill":
            output = (primary + extra)[:5] if primary else []
        elif method == "expand":
            output = primary + extra[:1] if primary else []
        else:
            raise ValueError(method)
        assert output[: len(primary)] == primary
        added = len(output) - len(primary)
        if r["group"] == "unanswerable":
            stats["negative"] += 1
            stats["extra_negative"] += added
            continue
        gold = set(r["gold"])
        stats["positive"] += 1
        stats["extra"] += added
        stats["max_results"] = max(stats["max_results"], len(output))
        stats["complete"] += int(gold.issubset(output))
        stats["won"] += int(gold.issubset(output) and not gold.issubset(primary))
        stats["lost"] += int(not gold.issubset(output) and gold.issubset(primary))
    return dict(stats)


def audit():
    data = timl.histories(timl.DATA)
    worlds = {q["question_id"]: x["sample_id"] for x in data for q in x["qa"]}
    records, _ = fixtures("pooled")
    raw = dict(records)
    aliases = timl.equivalent_ids(data)
    pre = json.loads((LAB / "segmented/graded.json").read_text())
    simple = json.loads((LAB / "dense/rows.json").read_text())
    ss = json.loads((LAB / "ss-pooled/pooled.json").read_text())
    counts = defaultdict(int)
    pairs = []
    for s, b, d in zip(ss, pre, simple, strict=True):
        assert b["id"] == s["id"] == d["id"]
        br, dr = b["ranked"], d["ranked"]
        if br != dr:
            counts["different_ids"] += 1
        if [aliases[i] for i in br] != [aliases[i] for i in dr]:
            counts["different_with_time"] += 1
        if [raw[i][:2] for i in br] != [raw[i][:2] for i in dr]:
            counts["different_body"] += 1
        if s["group"] == "unanswerable":
            counts["negative"] += 1
            counts["negative_matches"] += bool(dr)
            continue
        gold = s["gold"]
        base = [x[0] for x in s["ranked"]]
        mixed = fused(base, dr, "4+1")
        assert mixed == d["combined"]
        values = {
            "id": b["id"],
            "group": b["group"],
            "split": b["split"],
            "ss": base,
            "extra": dr,
            "mixed": mixed,
            "gold": gold,
        }
        for name, rank in (("ss", base), ("extra", dr), ("mixed", mixed)):
            values[name + "_all5"] = score(rank, gold)["all5"]
            values[name + "_eq"] = score([aliases[i] for i in rank], {aliases[i] for i in gold})["all5"]
        pairs.append(values)
    counts["total"] = len(ss)
    counts["exact_bodies"] = counts["total"] - counts["different_body"]
    counts["base_eq"] = sum(x["ss_eq"] for x in pairs)
    counts["mixed_eq"] = sum(x["mixed_eq"] for x in pairs)
    report = {s: matched_stats(pairs, worlds, s) for s in ("all", "train", "dev", "holdout")}
    report["identity"] = dict(counts)
    report["supplemental"] = {
        split: {method: supplemental(ss, simple, split, method) for method in ("fill", "expand")}
        for split in ("all", "holdout")
    }
    write(LAB / "dense/audit.json", report)
    write(LAB / "dense/pairs.json", pairs)
    print(
        json.dumps(
            {
                s: {k: v for k, v in g.items() if k not in ("regressed", "improved")}
                for s, g in report.items()
            },
            indent=2,
        )
    )


if __name__ == "__main__":
    audit()
