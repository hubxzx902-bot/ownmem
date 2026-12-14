"""Pair by question ID. Never grade negative questions as fact-retrieval positives."""

import argparse
import json
from collections import Counter
from pathlib import Path

from local import LAB, write

# isort: split
import timl
from metrics import groups, score, summary


def rows_at(directory):
    return list(map(json.loads, (directory / "rows.jsonl").read_text().splitlines()))


def checked(rows, reference):
    if len(rows) != len(reference) or len({r["id"] for r in rows}) != len(reference):
        raise ValueError("Incomplete run")
    normalized = []
    for old, new in zip(reference, rows, strict=True):
        for k in ("id", "group", "gold", "split"):
            if old[k] != new[k]:
                raise ValueError(f"Mismatch at {old['id']} {k}")
        ranked = new["ranked"]
        gold = new["gold"]
        if old["group"] == "unanswerable":
            m = {"nonempty": int(bool(ranked))}
        else:
            m = score(ranked, gold)
            m["all5_with_recent"] = int(set(gold) <= set(ranked + new["recent"]))
        normalized.append({**new, "metrics": m})
    return normalized


def compare(baseline, challenger):
    aliases = timl.equivalent_ids(timl.histories(timl.DATA))
    report = {}
    pairs = []
    for ss, bai in zip(baseline, challenger, strict=True):
        if ss["group"] == "unanswerable":
            continue
        gold = ss["gold"]
        sr = [p[0] for p in ss["ranked"]]
        br = bai["ranked"]
        a = score(sr, gold)
        b = score(br, gold)
        assert all(abs(ss["metrics"][k] - v) < 1e-5 for k, v in a.items())
        pair = {"id": ss["id"], "split": ss["split"], "group": ss["group"], "gold": gold, "ss": sr, "bai": br}
        pair["ss_ms"] = ss["ms"]
        pair["bai_ms"] = bai["ms"]
        pair["ss_hit"] = a["hit1"]
        pair["bai_hit"] = b["hit1"]
        pair["ss_all"] = a["all5"]
        pair["bai_all"] = b["all5"]
        pair["ss_eq"] = int({aliases[k] for k in gold} <= {aliases[k] for k in sr})
        pair["bai_eq"] = int({aliases[k] for k in gold} <= {aliases[k] for k in br})
        pair["oracle"] = int(set(gold) <= set(sr + br))
        pairs.append(pair)
    for split in ["all", "train", "dev", "holdout"]:
        selected = [r for r in pairs if split == "all" or r["split"] == split]
        counts = {
            key: sum(r[key] for r in selected)
            for key in ("ss_all", "bai_all", "ss_hit", "bai_hit", "ss_eq", "bai_eq", "oracle")
        }
        hist = Counter((r["ss_all"], r["bai_all"]) for r in selected)
        report[split] = dict(
            n=len(selected),
            **counts,
            ss_only=hist[1, 0],
            bai_only=hist[0, 1],
            both=hist[1, 1],
            neither=hist[0, 0],
        )
    return report, pairs


def evaluate(out):
    reference = json.loads((LAB / "ss-pooled/pooled.json").read_text())
    config = json.loads((LAB / "ss-pooled/run.json").read_text())
    contract = json.loads((out / "protocol.json").read_text())
    if config["dataset"] != contract["dataset"] or config["embedding"] not in contract["models"].values():
        raise ValueError("Dataset or model mismatch")
    data = checked(rows_at(out), reference)
    assert len(data) == 979
    scores = groups(data)
    assert scores["positive"]["n"] == 849 and scores["unanswerable"]["n"] == 130
    for split in ("train", "dev", "holdout"):
        scores[split] = groups([r for r in data if r["split"] == split])["positive"]
    scores["usage"] = json.loads((out / "summary.json").read_text())["usage"]
    write(out / "summary.json", scores)
    write(out / "graded.json", data)
    result, pairs = compare(reference, data)
    write(out / "pairs.json", pairs)
    if (out / "native.json").exists():
        native = json.loads((out / "native.json").read_text())
        check = [(n["query"], n["ids"]) for n in native]
        assert check == [(r["id"], r["ranked"]) for r in data[: len(check)]]
        result["native"] = summary([{"ms": r["ms"], "metrics": {}} for r in native])
    write(out / "comparison.json", result)
    print(json.dumps(result, indent=2))


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("result", type=Path)
    evaluate(parser.parse_args().result)
