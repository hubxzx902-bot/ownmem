"""Test both hook formats with synthetic sessions in a private temporary home."""

import json
import os
import socket
import subprocess
import tempfile
import time
import urllib.request as http
from pathlib import Path

binfile = Path(__file__).resolve().parents[1] / "bin" / "verblore"


def main(temp):
    tmp = Path(temp).resolve()
    repo = tmp / "project"
    repo.mkdir()
    key_file = tmp / "db" / "auth" / "settings.json"
    env = {"PATH": os.environ["PATH"], "HOME": str(tmp), "VERBLORE_ACCESS_FILE": str(key_file)}
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        port = listener.getsockname()[1]
    base = f"http://127.0.0.1:{port}"
    args = [str(binfile), "-port", str(port), "-data", str(tmp / "db"), "-ollama", ""]

    def run(client, payload, global_stop=False):
        scope = ["-auto-capture", str(tmp / "db")] if global_stop else ["-workspace", str(repo)]
        proc = subprocess.run(
            [str(binfile), *scope, "-hook", client, "-port", str(port)],
            env=env,
            cwd=repo,
            input=json.dumps(payload),
            text=True,
            capture_output=True,
            check=True,
            timeout=3,
        )
        return json.loads(proc.stdout)

    subprocess.run(
        [*args, "-workspace", str(repo), "-bind-project", "Sample", "-aliases", "演示"],
        env=env,
        check=True,
    )
    app = subprocess.Popen(args, env=env, stderr=subprocess.PIPE)
    opener = http.build_opener(http.ProxyHandler({}))

    def request(path, payload=None, method=None):
        r = http.Request(
            base + path,
            data=json.dumps(payload).encode() if payload is not None else None,
            headers={
                "Content-Type": "application/json",
                "Accept": "application/json, text/event-stream",
                "Authorization": "Bearer " + json.loads(key_file.read_text())["access_token"],
            },
            method=method,
        )
        return json.load(opener.open(r, timeout=6))

    def tool(name, **inputs):
        data = request(
            "/mcp",
            {
                "jsonrpc": "2.0",
                "id": 1,
                "method": "tools/call",
                "params": {"name": name, "arguments": inputs},
            },
        )
        return data["result"]["structuredContent"]

    try:
        assert b"Verblore" in app.stderr.readline()
        w = request("/api/automation")["bindings"][0]
        w["extract"] = False
        request("/api/automation", w, "PUT")
        title = "项目数据策略"
        clip = tool(
            "memory_save",
            project="Sample",
            title=title,
            text="选择在本机存储资料。",
            type="decision",
            status="confirmed",
        )
        overview = tool("memory_overview", workspace=str(repo))
        assert overview["resolved_project"] == "Sample"
        assert overview["context"][0]["id"] == clip["id"]
        results = tool(
            "memory_search", project="演示", query="当时决定的项目数据策略是什么", mode="auto"
        )
        assert results["matches"][0]["insight_id"] == clip["insight_id"]
        assert not tool("memory_search", project="unbound", query=title, mode="auto")["matches"]
        assert not tool("memory_search", project="sample", query="美化按钮", mode="auto")["matches"]
        for name in ["codex", "antigravity"]:
            sid = "test-abc-" + name
            if name == "codex":
                fixture = tmp / ".codex" / "sessions" / ("rollout-local-" + sid + ".jsonl")
                events = [
                    {"type": "session_meta", "payload": {"id": sid, "cwd": str(repo)}},
                    {
                        "type": "response_item",
                        "timestamp": "2026-01-01T10:01:01Z",
                        "payload": {
                            "role": "user",
                            "type": "message",
                            "content": [{"text": "把标题换成绿色", "type": "input_text"}],
                        },
                    },
                    {
                        "type": "response_item",
                        "timestamp": "2026-01-01T10:01:02Z",
                        "payload": {
                            "role": "assistant",
                            "type": "message",
                            "phase": "commentary",
                            "content": [{"text": "PRIVATE", "type": "output_text"}],
                        },
                    },
                    {
                        "type": "response_item",
                        "timestamp": "2026-01-01T10:01:03Z",
                        "payload": {
                            "role": "assistant",
                            "type": "message",
                            "phase": "final_answer",
                            "content": [{"text": "方案已完成", "type": "output_text"}],
                        },
                    },
                ]
                hook = {
                    "hook_event_name": "SessionStart",
                    "cwd": str(repo),
                    "transcript_path": str(fixture),
                    "session_id": sid,
                }
                event = "hook_event_name"
            else:
                fixture = (
                    tmp
                    / ".gemini"
                    / "antigravity"
                    / "brain"
                    / sid
                    / ".system_generated"
                    / "logs"
                    / "transcript.jsonl"
                )
                events = [
                    {
                        "type": "USER_INPUT",
                        "content": "我决定接入设备同步。",
                        "created_at": "2026-01-01T10:00:00Z",
                    },
                    {
                        "type": "PLANNER_RESPONSE",
                        "content": "实施计划：本地同步",
                        "created_at": "2026-01-01T10:01:00Z",
                    },
                    {"type": "GENERIC", "content": "PRIVATE"},
                ]
                hook = {
                    "hookEventName": "SessionStart",
                    "cwd": str(repo),
                    "conversationId": sid,
                    "transcriptPath": str(fixture),
                    "workspacePaths": [str(repo)],
                }
                event = "hookEventName"
            fixture.parent.mkdir(parents=True)
            fixture.write_text("".join(json.dumps(x) + "\n" for x in events))
            response = run(name, hook)
            if name == "codex":
                assert "本机存储资料" in response["hookSpecificOutput"]["additionalContext"]
            else:
                assert (
                    "本机存储资料" in response["injectSteps"][0]["systemMessage"]["systemMessage"]
                )
            assert run(name, hook) == {}
            hook[event] = "Stop"
            assert run(name, hook) == {}
            assert run(name, hook) == {}
        deadline = time.monotonic() + 12
        while time.monotonic() < deadline:
            data = request("/api/memories")
            if data["total"] == 3:
                break
            time.sleep(0.25)
        assert data["total"] == 3
        assert not tool("memory_search", query="PRIVATE")["matches"]
        result = tool("memory_search", query="设备同步", project="sample")["matches"][0]
        res = tool("memory_get", id=result["id"], seq=1, before=1)
        assert res["before"][0]["role"] == "user" and res["messages"][0]["role"] == "assistant"
        print(
            "Verified workspace gate, Codex & Antigravity hook JSON, queue deduplication and evidence roles"
        )
        # Global Stop must work without pre-registering a workspace or changing its files.
        child = tmp / "fresh" / "src"
        child.mkdir(parents=True)
        (child.parent / ".git").mkdir()
        def auto(client, sid, directory):
            if client == "codex":
                path = tmp / ".codex" / "sessions" / f"rollout-local-{sid}.jsonl"
                rows = [{"type": "session_meta", "payload": {"id": sid, "cwd": directory}},
                        {"type": "event_msg", "payload": {"type": "user_message", "message": sid}}]
                payload = dict(session_id=sid, cwd=directory, transcript_path=str(path), hook_event_name="Stop")
            else:
                fname = "transcript_full.jsonl" if directory else "transcript.jsonl"
                path = tmp / ".gemini" / "antigravity" / "brain" / sid / ".system_generated/logs" / fname
                text = f"<USER_REQUEST>\n{sid}\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\nnow\n</ADDITIONAL_METADATA>" if directory else sid
                rows = [{"type": "USER_INPUT", "content": text}]
                payload = dict(conversationId=sid, workspacePaths=[directory] if directory else [],
                               transcriptPath=str(path), hookEventName="Stop")
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text("".join(json.dumps(x) + "\n" for x in rows))
            assert run(client, payload, True) == {}
            assert run(client, payload, True) == {}

        auto("codex", "global-codex", str(child))
        auto("antigravity", "global-antigravity", "")
        auto("antigravity", "global-bound", str(repo))
        def drain():
            deadline = time.monotonic() + 12
            while list((tmp / "db/pending-stops").glob("*.json")):
                assert time.monotonic() < deadline, "global queue timeout"
                time.sleep(.2)
        drain()
        import sqlite3
        with sqlite3.connect(f"file:{tmp}/db/memories.sqlite?mode=ro", uri=True) as db:
            def saved():
                return dict(db.execute("SELECT title,project FROM memories WHERE title LIKE 'global-%'"))
            assert saved() == {"global-codex":"fresh","global-antigravity":"未分类","global-bound":"Sample"}, saved()
            assert not (child / ".local").exists()
            fresh = next(x for x in request("/api/automation")["bindings"] if x["project"] == "fresh")
            assert fresh["capture"] and fresh["extract"] and fresh["recall"]
            assert tool("memory_overview", workspace=str(child))["resolved_project"] == "fresh"
            fresh["capture"] = False
            request("/api/automation", fresh, "PUT")
            auto("codex", "global-disabled", str(child))
            drain()
            assert "global-disabled" not in saved()
            tool("memory_save", title="inferred", text="inferred", workspace=str(child))
            assert db.execute("SELECT project FROM memories WHERE title='inferred'").fetchone() == ("fresh",)
        print("Verified global Stop, Git subdirectory, fallback, existing binding, opt-out and MCP workspace")
    finally:
        app.terminate()
        app.wait(timeout=10)
    assert (
        run(
            "codex",
            {"hook_event_name": "SessionStart", "session_id": "no-service", "cwd": str(repo)},
        )
        == {}
    )
    print("Verified fail-open when the local service is offline")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory(prefix="verblore-automation-") as d:
        main(d)
