"""Test both hook formats with synthetic sessions in a private temporary home."""

import json
import os
import socket
import subprocess
import tempfile
import time
import urllib.request as http
from pathlib import Path

binfile = Path(__file__).resolve().parents[1] / "bin" / "supersleep"


def main(temp):
    tmp = Path(temp).resolve()
    repo = tmp / "project"
    repo.mkdir()
    env = {"PATH": os.environ["PATH"], "HOME": str(tmp)}
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        port = listener.getsockname()[1]
    base = f"http://127.0.0.1:{port}"
    args = [str(binfile), "-port", str(port), "-data", str(tmp / "db"), "-ollama", ""]

    def run(client, payload):
        proc = subprocess.run(
            [str(binfile), "-workspace", str(repo), "-hook", client, "-port", str(port)],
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
        assert b"SuperSleep" in app.stderr.readline()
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
    with tempfile.TemporaryDirectory(prefix="supersleep-automation-") as d:
        main(d)
