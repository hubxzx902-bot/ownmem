"""Benchmark the complete manual MCP search endpoint on independent public histories."""

import argparse
import json
import sqlite3
import sys
import tempfile
import time
from contextlib import closing, contextmanager
from pathlib import Path

import timl
from isolated import ARTIFACTS, MODEL, Client, file_hash, frozen_binary, model_digest, service
from metrics import groups, score


def copy_vectors(directory, digest, *, save):
    """Cache only normalized vectors, never search results. The app is stopped during copies."""
    cache = ARTIFACTS / "data" / f"vectors-{digest}.sqlite"
    cache.parent.mkdir(parents=True, exist_ok=True)
    with closing(sqlite3.connect(Path(directory) / "memories.sqlite", timeout=30)) as db, db:
        db.execute("ATTACH DATABASE ? AS cache", (str(cache),))
        db.execute("CREATE TABLE IF NOT EXISTS cache.vec(key TEXT PRIMARY KEY, vec BLOB NOT NULL)")
        if save:
            db.execute(
                "INSERT OR IGNORE INTO cache.vec SELECT key,vec FROM main.vectors WHERE model=?", (MODEL,)
            )
        else:
            db.execute(
                """INSERT OR IGNORE INTO main.vectors(key,model,vec)
                          SELECT p.vector_key,?,v.vec FROM main.parts p
                          CROSS JOIN cache.vec v ON v.key=p.vector_key""",
                (MODEL,),
            )


@contextmanager
def indexed(binary, chats, port, digest, cache=True):
    # Different questions have separate histories and independent FTS document frequencies.
    with tempfile.TemporaryDirectory(prefix="ss-public-") as directory:
        if cache and port:
            with service(binary, directory) as app:
                app.load(chats)
            copy_vectors(directory, digest, save=False)
        with service(binary, directory, port) as app:
            if not (cache and port):
                app.load(chats)
            if port:
                app.wait_index(timeout=max(240, len(chats)))
            yield app
        if cache and port:
            copy_vectors(directory, digest, save=True)


def read_coverage(app, hits, sessions, turns):
    """Measure raw turn visibility, using the same retrieval budget for every hit."""
    forward, preceding, four, from_start, adaptive = set(), set(), set(), set(), set()
    chars = chars4 = start_chars = adaptive_chars = 0
    for hit in hits:
        pos = {k: hit[k] for k in ("id", "seq", "offset")}
        raw = app.mcp("memory_get", **pos, before=4)
        if raw["link"] != hit["link"]:
            raise RuntimeError("memory_get 返回的锚点与检索结果不一致")
        sid, seq = sessions[hit["id"]], hit["seq"]
        before = raw.get("before", [])
        for i, msg in enumerate(raw["messages"], seq):
            if msg["text"]:
                forward.add((sid, i))
            chars += len(msg["text"])
        for i, msg in enumerate(before, seq - len(before)):
            if msg["text"]:
                four.add((sid, i))
                if i >= seq - 2:
                    preceding.add((sid, i))
            if i >= seq - 2:
                chars += len(msg["text"])
            else:
                chars4 += len(msg["text"])
        start = raw if not seq and not hit["offset"] else app.mcp("memory_get", id=hit["id"])
        for i, msg in enumerate(start["messages"]):
            if msg["text"]:
                from_start.add((sid, i))
            start_chars += len(msg["text"])
        # Simulate one request per result, using only information available to the caller.
        # If the count is absent, preserve the original anchor and the four preceding turns.
        if 0 < hit.get("count", 0) <= 12 and not hit["offset"]:
            adaptive.update((sid, i) for i, m in enumerate(start["messages"]) if m["text"])
            adaptive_chars += sum(len(m["text"]) for m in start["messages"])
        else:
            adaptive.update(
                (sid, i) for i, m in enumerate(before + raw["messages"], seq - len(before)) if m["text"]
            )
            adaptive_chars += sum(len(m["text"]) for m in before + raw["messages"])
    return {
        "forward_all5": int(turns <= forward),
        "before_all5": int(turns <= (forward | preceding)),
        "before4_all5": int(turns <= (forward | four)),
        "start_all5": int(turns <= from_start),
        "adaptive_all5": int(turns <= adaptive),
        "adaptive_chars": adaptive_chars,
        "chars": chars,
        "chars4": chars + chars4,
        "start_chars": start_chars,
    }


def run_one(app, q, sessions, turns, hybrid, context=False, *, rerank=False, top15=False):
    started = time.perf_counter()
    result = app.mcp("memory_search", query=q["question"], limit=15 if top15 else 5)
    ms = round((time.perf_counter() - started) * 1000, 3)
    if result["mode"] != ("hybrid" if hybrid else "keyword"):
        raise RuntimeError("检索降级或模式异常，请确认本机模型 " + str(result["mode"]))
    state = result.get("rerank", "")
    if state and (not rerank or state != "applied"):
        raise RuntimeError(f"重排状态与配置不符或发生回退 {state} · {q['question_id']}")
    hits = result["matches"][:5]
    ranked = [(sessions[h["id"]], h["seq"]) for h in hits]
    sid = [s for s, _ in ranked]
    gold = set(q["answer_session_ids"])
    group = q["question_type"]
    if q["negative"]:
        # An unanswered question may still have topically relevant history.
        metrics = {
            "nonempty": int(bool(hits)),
            "confirmed": int(any(h.get("status") == "confirmed" for h in hits)),
        }
    else:
        metrics = score(sid, gold)
        if top15:
            pool = {sessions[h["id"]] for h in result["matches"][:15]}
            metrics["all15"] = int(gold <= pool)
        metrics["turn_hit5"] = int(bool(turns.intersection(ranked)))
        metrics["turn_recall5"] = len(turns.intersection(ranked)) / len(turns)
        metrics["turn_all5"] = int(turns.issubset(ranked))
        if context:
            metrics.update(read_coverage(app, hits, sessions, turns))
    if rerank:
        metrics["reranked"] = int(state == "applied")
    return {
        "id": q["question_id"],
        "group": group,
        "ms": ms,
        "mode": result["mode"],
        "split": q.get("split"),
        "length": len(q["question"]),
        "gold": sorted(gold),
        "ranked": ranked,
        "turns": sorted(turns),
        "metrics": metrics,
    }


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--binary", type=Path, help="冻结版本，可选。默认在临时目录编译")
    parser.add_argument("--split", choices=["train", "dev", "holdout", "all"], default="all")
    parser.add_argument("--pooled", action="store_true", help="在同一库内混入其他场景，测试同主题干扰")
    parser.add_argument("--data", type=Path)
    parser.add_argument("--replay", type=Path, help="只查询 JSON 数组中的题号，保留原始检索范围")
    parser.add_argument("--ollama-port", type=int, default=0, help="0 为纯关键词")
    parser.add_argument("--reranker-port", type=int, help="仅在临时库开启本机 Qwen3 重排，回退即报错")
    parser.add_argument("--top15", action="store_true", help="额外统计前 15 条集齐上限，前五指标仍只用前五条")
    parser.add_argument("--limit", type=int, help="只跑前若干组中文对话")
    parser.add_argument("--context", action="store_true", help="比较从命中位置、携带前文和从会话开头取证")
    parser.add_argument("--no-cache", action="store_true", help="跳过本地公共语料向量复用")
    parser.add_argument("--out", type=Path, help="结果目录，同一配置可中断续跑")
    args = parser.parse_args()
    if args.reranker_port is not None and (not args.ollama_port or not 1024 <= args.reranker_port <= 65535):
        parser.error("重排评测需要本机向量端口和有效的重排服务端口")
    corpus = timl.histories(args.data or timl.DATA)
    items = corpus
    if args.split != "all":
        items = [item for item in items if item["qa"][0]["split"] == args.split]
    if args.replay:
        selected = json.loads(args.replay.read_text())
        if not isinstance(selected, list) or not selected or not all(isinstance(x, str) for x in selected):
            parser.error("--replay 需要非空的题号数组")
        wanted = set(selected)
        items = [{**item, "qa": [q for q in item["qa"] if q["question_id"] in wanted]} for item in items]
        items = [item for item in items if item["qa"]]
        if sum(len(item["qa"]) for item in items) != len(wanted):
            parser.error("部分回放题号不属于所选划分")
    if args.limit is not None and not 1 <= args.limit <= len(items):
        parser.error(f"--limit 需要在 1 至 {len(items)} 之间")
    items = items[: args.limit]
    if args.pooled:
        # When tuning, no held-out conversation may appear in the index.
        parts = {"train": {"train"}, "dev": {"train", "dev"}}.get(args.split, {"train", "dev", "holdout"})
        pool = [s for item in corpus if item["qa"][0]["split"] in parts for s in item["sessions"]]
        queries = [q for item in items for q in item["qa"]]
        print(f"混合库 {len(pool)} 段对话，{len(queries)} 道题", flush=True)
        items = [{"sample_id": "pooled", "sessions": pool, "qa": queries}]
    digest = model_digest(args.ollama_port)
    with frozen_binary(args.binary) as binary:
        sha = file_hash(binary)
        mode = "hybrid" if digest else "keyword"
        extra = "-context" if args.context else ""
        if args.pooled:
            extra += "-pooled"
        if args.top15:
            extra += "-top15"
        if args.reranker_port:
            extra += "-rerank"
        if args.limit is not None:
            extra += f"-n{args.limit}"
        if args.replay:
            extra += "-replay-" + file_hash(args.replay)[:10]
        out = args.out or ARTIFACTS / "runs" / f"timl-zh-v3-{args.split}-{sha[:10]}-{mode}{extra}"
        out.mkdir(parents=True, exist_ok=True)
        meta = {
            "binary": sha,
            "dataset": timl.SHA,
            "split": args.split,
            "embedding": digest,
            "mode": mode,
            "protocol": "ss-zh-v3" + extra,
            "cache": bool(digest and not args.no_cache),
        }
        config = out / "run.json"
        if args.reranker_port:
            ranker = Client(args.reranker_port)
            info = ranker.api("/health")
            if info["server"] != file_hash(Path(__file__).resolve().parents[1] / "scripts/reranker/serve.py"):
                raise RuntimeError("请重启当前版本的本机重排服务")
            meta["reranker"] = {key: info[key] for key in ("model", "weights", "server")}
            meta["reranker"]["port"] = args.reranker_port
        if config.exists() and json.loads(config.read_text()) != meta:
            raise ValueError("禁止混用不同版本或模型的结果。请指定新 --out 目录")
        config.write_text(json.dumps(meta, indent=2) + "\n")
        rows = []
        measured = False
        for i, item in enumerate(items, 1):
            key = item["sample_id"]
            path = out / (key + ".json")
            if path.exists():
                batch = json.loads(path.read_text())
                if [r["id"] for r in batch] != [q["question_id"] for q in item["qa"]]:
                    raise ValueError(f"题号不匹配 {path}")
            else:
                measured = True
                chats, sessions, cases = timl.fixture(item)
                if digest and model_digest(args.ollama_port) != digest:
                    raise RuntimeError("模型已更换")
                with indexed(binary, chats, args.ollama_port, digest, not args.no_cache) as app:
                    if args.reranker_port:
                        settings = app.api("/api/settings")["settings"]
                        settings["reranker"].update(enabled=True, port=args.reranker_port)
                        app.api("/api/settings", settings, method="PUT")
                        app.api("/api/settings/test", {"feature": "reranker"})
                    batch = [
                        run_one(
                            app, q, sessions, turns, bool(digest), args.context,
                            rerank=bool(args.reranker_port), top15=args.top15,
                        )
                        for q, turns in cases
                    ]
                tmp = path.with_suffix(".tmp")
                tmp.write_text(json.dumps(batch) + "\n")
                tmp.replace(path)
            rows.extend(batch)
            if i % 20 == 0:
                print(i, groups(rows)["positive"], flush=True)
        if args.reranker_port and not any(r["metrics"]["reranked"] for r in rows):
            raise RuntimeError("整批未触发重排，请检查候选和配置")
        scores = groups(rows)
        if measured and args.reranker_port:
            info = ranker.api("/health")
            if any(info[key] != meta["reranker"][key] for key in ("model", "weights", "server")):
                raise RuntimeError("评测中途重排服务发生变化")
            scores["reranker_memory"] = {k: v for k, v in info.items() if k.endswith("_bytes")}
        if measured and sys.platform == "darwin" and args.binary and args.pooled:
            # --binary avoids including the Go compiler in child peak RSS on macOS.
            import resource

            scores["app_peak_rss_bytes"] = resource.getrusage(resource.RUSAGE_CHILDREN).ru_maxrss
        if not measured and (out / "summary.json").exists():
            previous = json.loads((out / "summary.json").read_text())
            for key in ("reranker_memory", "app_peak_rss_bytes"):
                if key in previous:
                    scores[key] = previous[key]
        for split in ("train", "dev", "holdout"):
            subset = [r for r in rows if r["split"] == split]
            if subset:
                scores[split] = groups(subset)["positive"]
        report = json.dumps(scores, indent=2)
        (out / "summary.json").write_text(report + "\n")
        print(out)
        for name in ("positive", "dev", "holdout", "unanswerable"):
            if name in scores:
                print(name, scores[name])


if __name__ == "__main__":
    main()
