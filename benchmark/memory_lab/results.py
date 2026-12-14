"""Assemble the small aggregate report from local outputs. No private passages or page bodies."""

import argparse
import json
from pathlib import Path

from local import COMMIT, LAB, write


def load(path):
    return json.loads((LAB / path).read_text())


def calls_summary(calls):
    return {
        op: {
            "calls": len(selected),
            "truncated": sum(r.get("reason") == "length" for r in selected),
            "invalid": sum(bool(r.get("invalid")) for r in selected),
        }
        for op in sorted({r["op"] for r in calls})
        if (selected := [r for r in calls if r["op"] == op])
    }


def bai(group):
    contract = load(f"{group}/protocol.json")
    costs = load(f"{group}/build.json")
    stats = load(f"{group}/summary.json")
    calls = load(f"{group}/build-calls.json")
    rows = [json.loads(r) for r in (LAB / group / "rows.jsonl").read_text().splitlines()]
    assert contract["commit"] == COMMIT and len(rows) == contract["questions"]
    assert contract["models"] == load("segmented/protocol.json")["models"]
    assert sum(c["op"] != "embed" for c in calls) == costs["usage"]["chat"]
    result = {
        "protocol": contract,
        "build": costs,
        "generation": calls_summary(calls),
        "queries": stats["usage"],
        "positive": stats["positive"],
    }
    result["parse_fallbacks"] = (LAB / (group + ".log")).read_text().count("Could not parse multi-summary")
    if group in ("native", "segmented"):
        result["paired"] = load(f"{group}/comparison.json")
        result["fusion"] = load(f"{group}/fusion.json")
        result["unanswerable"] = stats["unanswerable"]
        result["negative_hits"] = sum(bool(r["ranked"]) for r in rows if r["group"] == "unanswerable")
        result["distinct_ids"] = len({s for r in rows for s in r["ranked"]})
        result["duplicate_rows"] = sum(len(r["ranked"]) != len(set(r["ranked"])) for r in rows)
        result["durable_mcp"] = load(f"{group}/latency.json")["report"]
        assert result["paired"]["all"]["n"] == 849 and stats["unanswerable"]["n"] == 130
    else:
        result["groups"] = {k: stats[k] for k in ("direct", "paraphrase", "near", "unrelated")}
    return result


def wiki(group, count):
    key = group + "/n" + str(count)
    perf = load(key + "-usage.json") if (LAB / (key + "-usage.json")).exists() else []
    if (LAB / (key + "-result.json")).exists():
        status = load(key + "-result.json")["exit"]
    else:
        assert group == "owStream" and "TimeoutExpired" in (LAB / "stream-wiki.log").read_text()
        status = "timeout"
    return {
        "exit": status,
        "checks": load(key + "-check.json"),
        "in_tokens": sum(u["usage"]["prompt_tokens"] for u in perf if u.get("usage")),
        "out_tokens": sum(u["usage"]["completion_tokens"] for u in perf if u.get("usage")),
        "missing_usage": sum(not u.get("usage") for u in perf),
        "finishes": [u["reason"] for u in perf],
        "tools": [tool for u in perf for tool in u["tools"]],
    }


def collect():
    ref = load("ss-pooled/run.json")
    ss = load("ss-pooled/summary.json")
    cost = load("ss-cost.json")
    assert cost["ranks"]["identical"] == 1 and cost["ranks"]["n"] == 979
    report = {
        "ss": {
            "protocol": ref,
            "positive": ss["positive"],
            "negative": ss["unanswerable"],
            "cost": cost,
            "topics": load("ss-topics.json")["scores"],
        }
    }
    for name in ["topics", "typed", "segmented", "native"]:
        report[name] = bai(name)
    gate = load("gate.json")["report"]
    report["gate"] = {**gate, "local_check": load("judged.json")["report"]}
    report["lightweight"] = {**load("dense/report.json"), "audit": load("dense/audit.json")}
    report["openwiki"] = {
        group: {str(n): wiki(group, n) for n in (6, 12) if (LAB / group / f"n{n}-check.json").is_file()}
        for group in ("owLocal", "owLong", "owStream", "owOnce")
    }
    report["okf"] = load("reviewed/stats.json")
    report["deduplicated"] = load("native/unique.json")
    report["snapshot"] = {key: load(key + "/result.json") for key in ("projectWiki", "namedWiki")}
    life = load("bai-lifecycle.json")
    report["profile"] = calls_summary(load("profile.json")["calls"])
    report["lifecycle"] = {
        "ss": load("ss-lifecycle.json"),
        "bai": {k: v for k, v in life.items() if k not in ("profile", "retrieved")},
    }
    sdk = load("sdk/topics.json")
    sdk_report = {
        "build": sdk["usage"],
        "segments": sdk["segments"],
        "generation": calls_summary(load("sdk/calls.json")),
        "profile": load("sdk/evolution.json")["usage"],
    }
    for group in ["direct", "paraphrase", "near", "unrelated"]:
        selected = [r for r in sdk["rows"] if r["group"] == group]
        sdk_report[group] = {
            "n": len(selected),
            "nonempty": sum(bool(r["ranked"]) for r in selected),
            "hit1": sum(bool(r["ranked"]) and r["ranked"][0] in r["gold"] for r in selected),
        }
    report["sdk"] = sdk_report
    return report


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--out", type=Path, default=LAB / "results.json")
    write(parser.parse_args().out, collect())
