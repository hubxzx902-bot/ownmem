"""Offline ablation over actual MCP candidates. Deliberately excludes holdout data."""

import argparse
import json
import math
import sys
import time
from datetime import datetime
from pathlib import Path

import timl
from isolated import ARTIFACTS, ROOT, file_hash, frozen_binary, model_digest
from metrics import score, summary
from public import indexed

sys.path.insert(0, str(ROOT / "scripts/reranker"))
from serve import Scorer  # noqa: E402


def candidates(binary, port, split):
    groups = [g for g in timl.histories(timl.DATA) if g["qa"][0]["split"] in {"train", split}]
    pool = [s for g in groups for s in g["sessions"]]
    questions = [q for g in groups for q in g["qa"] if q["split"] == split]
    chats, sessions, cases = timl.fixture({"sessions": pool, "qa": questions})
    texts = {s["session_id"]: [t["speaker_id"] + ": " + t["text"] for t in s["turns"]] for s in pool}
    print(f"{split} · {len(pool)} sessions · {file_hash(binary)}", flush=True)
    rows = []
    with indexed(binary, chats, port, model_digest(port)) as app:
        for q, _ in cases:
            if q["negative"]:
                continue
            result = app.mcp("memory_search", query=q["question"], limit=15)
            if result["mode"] != "hybrid" or result.get("rerank"):
                raise RuntimeError("开发集需要未重排的混合检索候选")
            hits = result["matches"]
            ids = [sessions[h["id"]] for h in hits]
            rows.append((q, hits, ids))
    return rows, texts


def inputs(kind, hits, ids, texts):
    passages = []
    for h, sid in zip(hits, ids, strict=True):
        doc = h["passage"]
        full = "\n".join(texts[sid])
        if kind != "passage" and h["count"] <= 12 and not h["offset"] and len(full) <= 420:
            doc = full
        elif kind == "nearby" and not h["offset"]:
            for n in (4, 2, 1, 0):
                chunk = "\n".join(texts[sid][max(0, h["seq"] - n):h["seq"] + n + 1])
                if len(chunk) <= 420:
                    doc = chunk
                    break
        if kind in ("dated", "nearby") and h.get("at"):
            doc = datetime.fromisoformat(h["at"]).astimezone().date().isoformat() + "\n" + doc
        passages.append(doc)
    return passages


def orders(scores):
    positions = list(range(len(scores)))
    yield "base", positions
    yield "model", sorted(positions, key=lambda i: -scores[i])
    yield "linear", sorted(positions, key=lambda i: -(scores[i] + 0.5 / (1 + i)))
    for weight in (0.5, 1, 1.5, 2, 3):
        def value(i):
            p = scores[i]
            return math.log(max(p, 1e-6) / max(1 - p, 1e-6)) - weight * math.log(1 + i)
        yield f"odds-{weight}", sorted(positions, key=value, reverse=True)


def compare(rows):
    results = {}
    for row in rows:
        gold, ids = row["gold"], row["ids"]
        for name, order in orders(row["scores"]):
            metrics = score([ids[i] for i in order], gold)
            results.setdefault(name, []).append(metrics)
    for name, values in results.items():
        report = {}
        for key in ("hit1", "all5", "hit5"):
            changes = [v[key] - base[key] for v, base in zip(values, results["base"], strict=True)]
            report[key] = (sum(v[key] for v in values), changes.count(1), changes.count(-1))
        print(name, report)
    print("model only", summary([{"metrics": {}, "ms": row["ms"]} for row in rows if row["ms"] is not None]))


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--binary", type=Path)
    parser.add_argument("--ollama-port", type=int, default=11478)
    parser.add_argument("--split", choices=["dev", "train"], default="dev")
    parser.add_argument("--variants", nargs="+", choices=["passage", "context", "dated", "nearby"], default=["dated"])
    parser.add_argument("--out", type=Path, default=ARTIFACTS / "runs" / "rerank-dev")
    args = parser.parse_args()
    args.out.mkdir(parents=True, exist_ok=True)
    with frozen_binary(args.binary) as binary:
        data, texts = candidates(binary, args.ollama_port, args.split)
    model = Scorer()
    for kind in args.variants:
        out = []
        for q, hits, ids in data:
            query = q["question"]
            scores, ms = [0] * len(hits), None
            # These public Chinese prompts are questions. Protect quoted / literal hits.
            if len(ids) >= 2 and not any(c in query for c in '"“”「」‘’') and all(h["field"] == "related" for h in hits):
                docs = inputs(kind, hits, ids, texts)
                started = time.perf_counter()
                scores = model.score(query, docs)
                ms = round((time.perf_counter() - started) * 1000, 2)
            out.append({"id": q["question_id"], "ids": ids, "gold": q["answer_session_ids"], "scores": scores, "ms": ms})
            if len(out) % 50 == 0:
                print(kind, len(out), flush=True)
        (args.out / f"{args.split}-{kind}.json").write_text(json.dumps(out) + "\n")
        print(kind, model.memory(), flush=True)
        compare(out)


if __name__ == "__main__":
    main()
