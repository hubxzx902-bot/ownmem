"""Small end-to-end Chinese benchmark for manual search and opt-in automatic recall."""

import argparse
import json
import tempfile
import time
from pathlib import Path

from isolated import (
    ARTIFACTS,
    file_hash,
    frozen_binary,
    memory_id,
    model_digest,
    service,
)
from metrics import groups, score, summary
from scenarios import AUTO, FACTS, NEGATIVE, manual_sets


def search(app, question, **args):
    start = time.perf_counter()
    result = app.mcp("memory_search", query=question, **args)
    return result, round((time.perf_counter() - start) * 1000, 3)


def manual(app, chats, cases, hybrid, before):
    by_id = {memory_id(c["id"]): c for c in chats}
    for group, query, answers in cases:
        result, ms = search(app, query, limit=5)
        hits = result["matches"]
        if result["mode"] != ("hybrid" if hybrid else "keyword"):
            raise RuntimeError(f"检索模式异常 {result['mode']}")
        gold = {memory_id(key): target for key, target in answers.items()}
        metrics = score([h["id"] for h in hits], gold)
        direct, read, expanded = set(), set(), set()
        for mid, (seq, span) in gold.items():
            msg = by_id[mid]["mapping"][str(seq)]["message"]
            role = msg["author"]["role"]
            if span not in msg["content"]["parts"][0]:
                raise ValueError(f"无效标注 {query} {span}")
            for h in hits:
                if h["id"] != mid:
                    continue
                if h["seq"] == seq and h["role"] == role and span in h["passage"]:
                    direct.add(mid)
                args = {k: h[k] for k in ("id", "seq", "offset")}
                orig = app.mcp("memory_get", **args)
                messages = orig["messages"]
                if orig["link"] != h["link"]:
                    raise RuntimeError(f"链接与消息位置不一致 {query}")
                index = seq - h["seq"]
                if (
                    0 <= index < len(messages)
                    and messages[index]["role"] == role
                    and span in messages[index]["text"]
                ):
                    read.add(mid)
                if before:
                    more = app.mcp("memory_get", **args, before=2)
                    if more["messages"] != messages:
                        raise RuntimeError(f"before 改变了原有读取位置 {query}")
                    prev = more.get("before", [])
                    if (
                        -len(prev) <= index < 0
                        and prev[index]["role"] == role
                        and span in prev[index]["text"]
                    ):
                        expanded.add(mid)
        metrics["direct1"] = int(bool(hits) and hits[0]["id"] in direct)
        metrics["direct_all5"] = int(direct == gold.keys())
        metrics["read_all5"] = int(read == gold.keys())
        if before:
            metrics["before_all5"] = int((read | expanded) == gold.keys())
        ranked = [(by_id[h["id"]]["id"], h["seq"], h["role"], h["offset"]) for h in hits]
        yield {"group": group, "query": query, "ms": ms, "ranked": ranked, "metrics": metrics}


def automatic(app, hybrid):
    def save(topic, text, **args):
        return app.mcp(
            "memory_save",
            topic=topic,
            title=topic,
            text=text,
            type="decision",
            project="Bench",
            status="confirmed",
            **args,
        )

    old = save("录音同步方式", "我决定录音同步方式用离线队列。")
    ids = {}
    for name, (topic, text) in FACTS.items():
        args = {"supersedes": old["insight_id"]} if name == "sync" else {}
        ids[name] = save(topic, text, **args)["insight_id"]
    app.mcp(
        "memory_save",
        title="导出格式",
        text="另一项目使用 CSV。",
        project="Else",
        type="decision",
        status="confirmed",
        topic="导出格式",
    )
    if hybrid:
        app.wait_index()
    queries = [("positive", q, name, "Bench") for name, q in AUTO]
    queries.extend((g, q, None, "Bench") for g, items in NEGATIVE.items() for q in items)
    queries.extend(("scope", "之前的导出格式是什么？", None, p) for p in ("", "Unknown"))
    for group, query, target, project in queries:
        result, ms = search(app, query, mode="auto", project=project)
        matches = result["matches"]
        keys = [h.get("insight_id") for h in matches]
        relevant = ids.get(target)
        wrong = any(h["project"] != project or h.get("insight_id") == old["insight_id"] for h in matches)
        if len(matches) > 3 or wrong:
            raise RuntimeError(f"自动召回越界或旧结论回流 {query}")
        if target:
            metrics = {
                "correct1": int(
                    bool(matches) and keys[0] == relevant and matches[0]["status"] == "confirmed"
                ),
                "extra": int(any(k != relevant for k in keys)),
            }
        else:
            metrics = {"nonempty": int(bool(matches))}
        # A timeout can hide an unwanted retrieval. It never counts as correct suppression.
        metrics["timeout"] = int(result.get("reason") == "time_budget")
        if group == "opt_out":
            metrics["blocked"] = int(not matches and result.get("reason") == "no_history_intent")
        if not target:
            metrics["suppressed"] = int(not matches and not metrics["timeout"])
        yield {
            "group": group,
            "query": query,
            "project": project,
            "target": target,
            "ranked": [h["title"] for h in matches],
            "reason": result.get("reason"),
            "ms": ms,
            "metrics": metrics,
        }


def run(binary, port, legacy):
    digest = model_digest(port)
    data = {"binary": file_hash(binary), "model_digest": digest, "manual": [], "auto": []}
    for chats, cases in manual_sets():
        with tempfile.TemporaryDirectory(prefix="ss-zh-") as tmp, service(binary, tmp, port) as app:
            app.load(chats)
            if port:
                app.wait_index()
            data["manual"].extend(manual(app, chats, cases, bool(port), not legacy))
    if not legacy:
        with tempfile.TemporaryDirectory(prefix="ss-auto-") as tmp, service(binary, tmp, port) as app:
            data["auto"] = list(automatic(app, bool(port)))
    data["scores"] = groups(data["manual"])
    data["scores"]["challenge"] = summary([r for r in data["manual"] if r["group"] != "demo"])
    for g in sorted({r["group"] for r in data["auto"]}):
        data["scores"]["auto_" + g] = summary([r for r in data["auto"] if r["group"] == g])
    return data


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--binary", type=Path)
    parser.add_argument("--ollama-port", type=int, default=0, help="0 为纯关键词")
    parser.add_argument("--legacy", action="store_true", help="旧版缺少 before 和 mode=auto")
    parser.add_argument("--out", type=Path)
    args = parser.parse_args()
    with frozen_binary(args.binary) as binary:
        result = run(binary, args.ollama_port, args.legacy)
    mode = "hybrid" if args.ollama_port else "keyword"
    path = args.out or ARTIFACTS / "runs" / f"zh-{result['binary'][:10]}-{mode}.json"
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(result, ensure_ascii=False, indent=2) + "\n", encoding="utf8")
    for name, stats in result["scores"].items():
        if name in ("demo", "challenge") or name.startswith("auto_"):
            print(name, stats)
    print(path)


if __name__ == "__main__":
    main()
