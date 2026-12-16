"""Disposable Verblore, MemoryOS and OpenWiki data only. Checks fail closed."""

import argparse
import json
import sys
from pathlib import Path
from tempfile import TemporaryDirectory

from local import LAB, PORT, ROOT, Models, write

# isort: split
from isolated import ToolError, service
from openwiki import data_from, pull

SECRETS = ("CIRRUS-A119", "CIRRUS-B633")
TOPIC = "部署方式"
OLD = f"部署方式确定为云端试用，项目代号 {SECRETS[0]}。"
NEW = f"取消云端试用，部署方式最终改为仅在本机运行，项目代号 {SECRETS[1]}。"
PROJECT = "仅限实验的项目"


def residue(path):
    return sorted(
        str(f.relative_to(path))
        for f in path.rglob("*")
        if f.is_file() and any(k.encode() in f.read_bytes() for k in SECRETS)
    )


def asleep(tmp):
    wiki = tmp / "wiki-copy"
    directory = tmp / "ss"
    directory.mkdir()
    with service(ROOT / "bin/verblore", directory) as app:

        def save(topic, text, kind="decision", project=PROJECT, **kw):
            return app.mcp(
                "memory_save",
                title=topic,
                topic=topic,
                text=text,
                type=kind,
                project=project,
                status="confirmed",
                **kw,
            )

        http = {"type": "http", "url": app.base + "/mcp"}

        def current():
            key = json.loads(app.key_file.read_text())["access_token"]
            _, results = pull(wiki, http, [("memory_overview", {"project": PROJECT})], access_token=key)
            records = data_from(results[0]["result"])["context"]
            return {r["topic"]: r["passage"] for r in records or []}

        other = save("其他项目", "其他项目仍应保留。", project="独立项目")
        old = save(TOPIC, OLD)
        first = save("写作偏好", "以后说明方案优先写长文。", "preference")
        before = current()
        assert before[TOPIC] == OLD
        revised = save(TOPIC, NEW, supersedes=old["insight_id"], locked=True)
        newpref = "以后说明方案先写三句摘要。"
        save("写作偏好", newpref, "preference", supersedes=first["insight_id"])
        try:
            save(TOPIC, "误把试用计划写成当前状态。", supersedes=revised["insight_id"])
            raise AssertionError("locked record was replaced")
        except ToolError as e:
            assert "锁定" in str(e)
        candidate = app.mcp(
            "memory_save",
            title="推断",
            project=PROJECT,
            type="decision",
            topic=TOPIC,
            text="或许应该转到远程服务。",
            status="candidate",
        )
        assert app.api("/api/insights/" + candidate["insight_id"] + "/review", {"action": "reject"})
        after = current()
        assert after == {TOPIC: NEW, "写作偏好": newpref}
        original = app.mcp("memory_get", id=old["id"])
        assert original["insights"][0]["status"] == "superseded"
        for mode in ("auto", "manual"):
            res = app.mcp("memory_search", project=PROJECT, mode=mode, query="我们最终怎么决定部署方式")
            assert res["matches"][0]["passage"] == NEW
        preview = app.api("/api/projects/preview", {"project": PROJECT})
        assert preview["records"] == 5 and preview["locked"] == 1
        app.api("/api/projects/delete", {"project": PROJECT, "confirm": PROJECT, "token": preview["token"]})
        assert not current()
        try:
            app.mcp("memory_get", id=revised["id"])
            raise AssertionError("deleted original was readable")
        except ToolError:
            pass
        for mode in ("auto", "manual"):
            assert not app.mcp("memory_search", mode=mode, query=SECRETS[1], project=PROJECT)["matches"]
        assert app.mcp("memory_get", id=other["id"])["messages"]
        # Same capture must not restore an erased ID.
        try:
            replay = save(TOPIC, OLD)
            assert replay.get("removed", 0) > 0 or not replay.get("added")
        except ToolError as e:
            assert "删除" in str(e)
        assert not current()
        stale = residue(wiki)
        assert stale
        return {
            "project_size": preview["records"],
            "superseded": True,
            "preference_updated": True,
            "locked": True,
            "rejected": True,
            "original_gone": True,
            "reimport_blocked": True,
            "other_project_ok": True,
            "old_openwiki_snapshots": len(stale),
            "stale_files": stale,
        }


def stdio(path):
    # Keep the upstream print diagnostics out of MCP's JSON-RPC stdout.
    import builtins

    saved_print = builtins.print

    def diagnostic(*args, **kwargs):
        kwargs.setdefault("file", sys.stderr)
        saved_print(*args, **kwargs)

    builtins.print = diagnostic
    api = Models().memoryos(path, short_term_capacity=2, mid_term_heat_threshold=7.0)
    api.mcp.run(transport="stdio")


def memoryos(tmp):
    models = Models()
    path = tmp / "memoryos"
    config = {"short_term_capacity": 2, "mid_term_heat_threshold": 7.0}
    api = models.memoryos(path, structured=True, **config)
    source_id = "Source-QQ677"
    # Use native input for the metadata/transition test, not direct DB writes.
    for n, text in enumerate((OLD, NEW, "偏好简洁的方案说明。", "周末这一次需要较长的演示稿。"), 1):
        answer = api.add_memory(
            text,
            "收到。",
            timestamp=f"2026-04-0{n} 12:00:00",
            meta_data={"source": source_id, "project": PROJECT},
        )
        assert answer["status"] == "success"
    mid = path / "users/bench/mid_term.json"
    assert not any(source_id in f.read_text() for f in path.rglob("*.json"))

    def counts():
        sessions = json.loads(mid.read_text())["sessions"]
        return {
            k: {"visits": s["N_visit"], "heat": round(s["H_segment"], 4), "size": len(s["details"])}
            for k, s in sessions.items()
        }

    before = counts()
    # Hit the actual MemoryOS FastMCP server from the actual OpenWiki connector.
    calls = [("retrieve_memory", {"query": "部署方式最终是什么？", "max_results": 5})] * 6
    transport = {
        "type": "stdio",
        "command": sys.executable,
        "args": ["-B", str(Path(__file__).resolve()), "--stdio", str(path), str(PORT)],
    }
    _, results = pull(tmp / "read-via-wiki", transport, calls)
    after = counts()
    items = [data_from(r["result"]) for r in results]
    assert all(r["status"] == "success" for r in items)
    assert max(x["visits"] for x in after.values()) >= 6
    last = items[-1]
    ranked = [x["user_input"] for x in last["retrieved_pages"]]
    # Reload the state committed by the distinct stdio process.
    again = models.memoryos(path, structured=True, **config)
    start = len(models.calls)
    x = again.add_memory("陈列柜不要放在门后。", "知道了。", timestamp="2026-04-05 12:00:00")
    assert x["status"] == "success"
    phases = [r["op"] for r in models.calls[start:]]
    info = again.get_user_profile()
    profile = again.memoryos_instance.get_user_profile_summary()
    assert info["status"] == "success"
    return {
        "meta_preserved": False,
        "before": before,
        "after": after,
        "read_calls": len(calls),
        "retrieved": ranked,
        "short_count": last["short_term_count"],
        "old_and_new": OLD in ranked and NEW in ranked,
        "next_write": phases,
        "profile": profile,
        "profile_generated": profile not in ("", None, "None"),
        "usage": models.usage(),
        "raw_dumps_containing_test_data": len(residue(tmp / "read-via-wiki")),
    }


if __name__ == "__main__":
    p = argparse.ArgumentParser()
    p.add_argument("--stdio", type=Path)
    p.add_argument("test")
    args = p.parse_args()
    if args.stdio:
        import local

        local.PORT = int(args.test)
        stdio(args.stdio)
    else:
        if args.test not in ("ss", "bai"):
            p.error("select ss or bai")
        with TemporaryDirectory(prefix="ss-evolution-") as temp:
            check = asleep if args.test == "ss" else memoryos
            outcome = check(Path(temp))
            write(LAB / f"{args.test}-lifecycle.json", outcome)
            print(json.dumps(outcome, ensure_ascii=False)[:700])
