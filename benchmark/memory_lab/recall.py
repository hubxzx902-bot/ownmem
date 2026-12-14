"""Exercise the upstream MemoryOS MCP handlers. All source IDs stay on the scoring side."""

import argparse
import datetime as dt
import json
import sys
import time
from collections import Counter

from local import COMMIT, LAB, Models, write

# isort: split
import timl
import validation
from metrics import groups, score, summary


def key(page):
    return page["user_input"], page["agent_response"], page["timestamp"]


def pack(s):
    # MemoryOS accepts exactly two non-empty strings. Preserve each role, speaker,
    # turn order (explicit ordinals) and all text, one indexed unit per conversation.
    by_role = {"user": [], "contact": []}
    for i, t in enumerate(s["turns"], 1):
        by_role[t["speaker_role"]].append(f"{i} {t['speaker_id']}: {t['text']}")
    assert all(by_role.values())
    stamp = dt.datetime.fromtimestamp(timl.timestamp(s["started_at"]), dt.timezone(dt.timedelta(hours=8)))
    return ("\n".join(by_role["user"]), "\n".join(by_role["contact"]), stamp.strftime("%Y-%m-%d %H:%M:%S"))


def timed(f, *args, **kwargs):
    start = time.perf_counter()
    item = f(*args, **kwargs)
    elapsed = round(1000 * (time.perf_counter() - start), 3)
    if item.get("status") != "success":
        raise RuntimeError(item)
    return item, elapsed


def fixtures(kind):
    if kind == "topics":
        records = [
            (topic, (text, "收到。", f"2026-01-{i:02} 12:00:00"))
            for i, (topic, text, *_) in enumerate(validation.TOPICS, 1)
        ]
        questions = [
            {
                "question_id": f"{g}-{i}",
                "question_type": g,
                "question": q,
                "split": "synthetic",
                "answer_session_ids": [t] if t else [],
            }
            for i, (g, t, q) in enumerate(validation.cases())
            if g != "opt_out"
        ]
        return records, questions
    worlds = timl.histories(timl.DATA)
    records = [(s["session_id"], pack(s)) for w in worlds for s in w["sessions"]]
    questions = [q for w in worlds for q, turns in timl.fixture(w)[2]]
    return records, questions


def bench(kind, path, cold=False, structured=False, bulk=False):
    path.mkdir(parents=True, exist_ok=False)
    records, questions = fixtures(kind)
    lookup = {}
    for label, triple in records:
        lookup.setdefault(triple, label)
    provider = Models()
    config = {"short_term_capacity": 2, "mid_term_heat_threshold": 7.0}
    api = provider.memoryos(path / "store", structured=structured, **config)
    engine = api.memoryos_instance
    mid = engine.mid_term_memory
    write(
        path / "protocol.json",
        {
            "models": provider.digests,
            "commit": COMMIT,
            "config": config,
            "dataset": timl.SHA if kind == "pooled" else kind,
            "records": len(records),
            "unique": len(lookup),
            "mode": "presegmented" if cold else "official-add",
            "structured": structured,
            "bulk": bulk or cold,
            "questions": len(questions),
        },
    )
    # Bulk mode tests retrieval in isolation. Hot-path persistence is measured separately.
    save = mid.save
    if cold or bulk:
        mid.save = lambda: None
    writes = []
    start = time.perf_counter()
    with (path / "build.jsonl").open("w") as log:
        for i, (label, triple) in enumerate(records):
            at = len(provider.calls)
            if cold:
                user, other, stamp = triple
                page = {"user_input": user, "agent_response": other, "timestamp": stamp, "meta_info": None}
                t = time.perf_counter()
                mid.add_session(f"User: {user} Assistant: {other}", [page])
                ms = round(1000 * (time.perf_counter() - t), 3)
            else:
                _, ms = timed(api.add_memory, *triple)
            row = {"i": i + 1, "ms": ms, "segments": len(mid.sessions), "usage": provider.usage(at)}
            writes.append(row)
            print(json.dumps(row), file=log, flush=True)
            if (i + 1) % 25 == 0:
                if bulk:
                    save()
                    write(path / "build-calls.json", provider.calls)
                print("build", row, file=sys.stderr, flush=True)
    if cold or bulk:
        save()
    build_seconds = round(time.perf_counter() - start, 2)
    pages = [p for s in mid.sessions.values() for p in s["details"]]
    short = engine.short_term_memory.get_all()
    missing = Counter(triple for label, triple in records) - Counter(map(key, pages + short))
    if missing:
        raise ValueError(f"Missing {sum(missing.values())} conversations")
    build = {
        "seconds": build_seconds,
        "usage": provider.usage(),
        "segments": len(mid.sessions),
        "pages": len(pages),
        "short": len(short),
        "bytes": sum(f.stat().st_size for f in (path / "store").rglob("*.json")),
        "profile_chars": 0
        if engine.get_user_profile_summary() == "None"
        else len(engine.get_user_profile_summary() or ""),
        "writes": summary([{"ms": w["ms"], "metrics": {}} for w in writes]),
    }
    write(path / "build.json", build)
    write(path / "build-calls.json", provider.calls)
    print("built", build, file=sys.stderr, flush=True)
    records_read = []
    # Check the native JSON write cost & verify the order without repeated full-file writes.
    if cold or bulk:
        mid.save = save
        native = []
        for q in questions[:12]:
            item, ms = timed(api.retrieve_memory, q["question"], max_results=5)
            native.append(
                {
                    "ms": ms,
                    "query": q["question_id"],
                    "ids": [lookup[key(x)] for x in item["retrieved_pages"]],
                }
            )
        write(path / "native.json", native)
        mid.save = lambda: None
    import utils

    utils.clear_embedding_cache()
    qstart = len(provider.calls)
    with (path / "rows.jsonl").open("w") as log:
        for i, q in enumerate(questions):
            item, ms = timed(api.retrieve_memory, q["question"], max_results=5)
            ranked = [lookup[key(p)] for p in item["retrieved_pages"]]
            if (cold or bulk) and i < len(native) and native[i]["ids"] != ranked:
                raise ValueError("different ranking with persistence enabled")
            recent = [lookup[key(p)] for p in item["short_term_memory"]]
            gold = set(q["answer_session_ids"])
            # Negative questions can carry evidence of absence; these are not answer targets.
            positive = bool(gold) and not q.get("negative", False)
            m = score(ranked, gold) if positive else {"nonempty": int(bool(ranked))}
            if positive:
                m["all5_with_recent"] = int(gold <= set(ranked + recent))
            row = {
                "id": q["question_id"],
                "split": q["split"],
                "group": q["question_type"],
                "ms": ms,
                "gold": sorted(gold),
                "ranked": ranked,
                "recent": recent,
                "metrics": m,
            }
            records_read.append(row)
            print(json.dumps(row, ensure_ascii=False), file=log, flush=True)
            if (i + 1) % 100 == 0:
                print("search", i + 1, ms, file=sys.stderr, flush=True)
    if cold or bulk:
        save()
    report = groups(records_read)
    for split in ("train", "dev", "holdout"):
        subset = [r for r in records_read if r["split"] == split]
        if subset:
            report[split] = groups(subset)["positive"]
    report["usage"] = provider.usage(qstart)
    write(path / "summary.json", report)
    write(path / "search-calls.json", provider.calls[qstart:])
    print(report, file=sys.stderr, flush=True)


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("suite", choices=["topics", "pooled"])
    parser.add_argument("--cold", action="store_true", help="Pre-segmented raw-session retrieval diagnostic")
    parser.add_argument("--structured", action="store_true", help="Constrained decoding for Qwen")
    parser.add_argument(
        "--bulk", action="store_true", help="Batch middle-layer JSON writes for the full replay"
    )
    parser.add_argument("--name", required=True)
    args = parser.parse_args()
    if not args.name.isidentifier():
        parser.error("use a fresh directory name")
    bench(args.suite, LAB / args.name, args.cold, args.structured, args.bulk)
