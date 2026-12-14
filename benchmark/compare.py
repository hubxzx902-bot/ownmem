"""Compare two completed public runs by question. Do not hide drops behind averages."""

import argparse
import json
import statistics
from pathlib import Path

import timl
from metrics import score


def load(path):
    meta = json.loads((path / "run.json").read_text())
    report = json.loads((path / "summary.json").read_text())
    rows = {}
    for item in sorted(path.glob("*.json")):
        if item.name in {"run.json", "summary.json"}:
            continue
        saved = json.loads(item.read_text())
        for row in saved if isinstance(saved, list) else [saved]:
            if "hit1" not in row["metrics"]:
                continue
            if row["id"] in rows:
                raise ValueError(f"重复的题号 {row['id']}")
            rows[row["id"]] = row
    if len(rows) != report["positive"]["n"] or not rows:
        raise ValueError(f"{path} 未完成，或目录内混有其他批次")
    return meta, rows


def per_query(row, common, aliases):
    # Re-score the existing ranking at a shared cutoff. Do not reissue the query.
    ids = [sid for sid, _ in row["ranked"]]
    gold = set(row["gold"])
    extra = {}
    if aliases:
        canonical = score([aliases[s] for s in ids], [aliases[s] for s in gold])
        extra = {"same_hit1": canonical["hit1"], "same_all5": canonical["all5"]}
    return {
        **extra,
        **row["metrics"],
        "all3": int(gold.issubset(ids[:3])),
        "all_common": int(gold.issubset(ids[:common])),
    }


def paired(old, new, aliases=None):
    if old.keys() != new.keys() or not old:
        raise ValueError("两次运行题号不一致")
    for qid in old:
        for key in ("gold", "turns", "group"):
            if old[qid][key] != new[qid][key]:
                raise ValueError(f"证据标签不一致 {qid} {key}")
    limits = {key: min(len(old[key]["ranked"]), len(new[key]["ranked"])) for key in old}
    metrics = [
        {key: per_query(row, limits[key], aliases) for key, row in data.items()} for data in (old, new)
    ]
    result = {}
    for metric in (
        "hit1",
        "hit5",
        "recall5",
        "all3",
        "all5",
        "all_common",
        "same_hit1",
        "same_all5",
        "mrr5",
        "turn_hit5",
        "turn_recall5",
        "turn_all5",
        "forward_all5",
        "before_all5",
        "before4_all5",
        "start_all5",
        "adaptive_all5",
    ):
        if not all(metric in vals for data in metrics for vals in data.values()):
            continue
        a, b = [{key: vals[metric] for key, vals in data.items()} for data in metrics]
        result[metric] = {
            "before": statistics.mean(a.values()),
            "after": statistics.mean(b.values()),
            "won": [key for key in a if a[key] < b[key]],
            "lost": [key for key in a if a[key] > b[key]],
        }
    return result


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("old", type=Path)
    parser.add_argument("new", type=Path)
    parser.add_argument("--out", type=Path, help="可选，按指标保存改进及退化的题号")
    parser.add_argument("--equivalent", action="store_true", help="额外按相同说话人、文本和时间重算")
    parser.add_argument("--data", type=Path, default=timl.DATA)
    args = parser.parse_args()
    base, old = load(args.old)
    candidate, new = load(args.new)
    if base["dataset"] != candidate["dataset"]:
        raise ValueError("数据集不同")
    aliases = timl.equivalent_ids(timl.histories(args.data)) if args.equivalent else None
    diff = paired(old, new, aliases)
    print(
        f"{len(old)} 题    {base['binary'][:10]} {base['mode']} → {candidate['binary'][:10]} {candidate['mode']}"
    )
    print("指标                基线      候选      变化     改进    退步")
    for key, d in diff.items():
        a, b = d["before"], d["after"]
        print(f"{key:<16} {a:8.2%} {b:8.2%} {(b - a) * 100:+7.2f}pp {len(d['won']):6} {len(d['lost']):6}")
    if args.out:
        args.out.parent.mkdir(parents=True, exist_ok=True)
        args.out.write_text(json.dumps(diff, indent=2) + "\n")


if __name__ == "__main__":
    main()
