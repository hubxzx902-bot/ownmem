"""Verify authenticated Codex -> MCP -> Verblore on an isolated fixture."""

import argparse
import json
import os
import queue
import subprocess
import tempfile
import threading
import time
from pathlib import Path


def read_messages(stream, inbox):
    for line in stream:
        inbox.put(json.loads(line))
    inbox.put(None)


def verify(proc, args, home):
    inbox = queue.Queue()
    threading.Thread(target=read_messages, args=(proc.stdout, inbox), daemon=True).start()
    seq = 0

    def emit(message):
        proc.stdin.write(json.dumps(message) + "\n")
        proc.stdin.flush()

    def call(method, params):
        nonlocal seq
        seq += 1
        emit({"jsonrpc": "2.0", "id": seq, "method": method, "params": params})
        end = time.monotonic() + 25
        while time.monotonic() < end:
            msg = inbox.get(timeout=max(0.1, end - time.monotonic()))
            if msg is None:
                raise RuntimeError("Codex stopped")
            if msg.get("id") != seq:
                continue
            if "error" in msg:
                raise RuntimeError(msg["error"])
            return msg["result"]
        raise TimeoutError(method)

    call(
        "initialize",
        {
            "clientInfo": {"name": "verblore_smoke", "version": "0.1.0"},
            "capabilities": {"experimentalApi": True},
        },
    )
    emit({"jsonrpc": "2.0", "method": "initialized"})
    t = call(
        "thread/start",
        {"ephemeral": True, "cwd": home, "approvalPolicy": "never", "sandbox": "read-only"},
    )
    tid = t["thread"]["id"]
    status = call("mcpServerStatus/list", {"threadId": tid})
    server = next((x for x in status["data"] if x["name"] == "verblore"), None)
    if not server or "memory_search" not in server["tools"]:
        raise RuntimeError("Verblore tools unavailable. Is the local service running?")
    print("Codex tools:", ", ".join(sorted(server["tools"])))

    def tool(name, payload):
        r = call(
            "mcpServer/tool/call",
            {"threadId": tid, "server": "verblore", "tool": name, "arguments": payload},
        )
        if r.get("isError"):
            raise RuntimeError(r["content"][0]["text"])
        return r.get("structuredContent") or json.loads(r["content"][0]["text"])

    if args.write_test:
        saved = tool(
            "memory_save",
            {"title": "接口验收", "text": "蓝莓花园测试约定编号 ZM-4817", "project": "demo"},
        )
        assert saved["added"] + saved["skipped"] == 1
        created = tool("memory_search", {"query": "ZM-4817", "source": args.client})["matches"][0]
        assert (
            created["id"] == saved["id"]
            and created["field"] == "text"
            and created["source"] == args.client
        )
        print("Verified idempotent explicit write and retrieval")
    hits = tool("memory_search", {"query": args.query})
    assert hits["matches"], "No match. Import examples/conversations.json into your test library."
    hit = hits["matches"][0]
    print("Search:", hits["mode"], hit["match"], hit["title"], hit["link"])
    original = tool(
        "memory_get", {"id": hit["id"], "seq": hit["seq"], "offset": hit.get("offset", 0)}
    )
    assert original["link"] == hit["link"]
    assert original["messages"]
    if args.expect:
        assert args.expect in original["messages"][0]["text"], "Unexpected original"
    print("Verified original at", original["link"])


if __name__ == "__main__":
    opts = argparse.ArgumentParser()
    opts.add_argument("--port", type=int, default=17836)
    opts.add_argument("--stdio", action="store_true", help="Test the loopback stdio adapter")
    opts.add_argument(
        "--client",
        choices=["Codex", "Gemini", "DeepSeek", "ChatGPT", "NotebookLM", "Antigravity"],
        default="Codex",
    )
    opts.add_argument(
        "--write-test",
        action="store_true",
        help="also write one synthetic entry to the test database",
    )
    opts.add_argument("--query", default="冲突副本")
    opts.add_argument("--expect", default="")
    args = opts.parse_args()
    with tempfile.TemporaryDirectory(prefix="verblore-codex-") as home:
        suffix = "" if args.client == "Codex" else "/" + args.client.lower()
        key_file = Path(os.environ.get("VERBLORE_ACCESS_FILE", f".local/verblore-client/{args.port}/settings.json")).resolve()
        if args.stdio:
            if suffix:
                opts.error("stdio is only available for Codex")
            command = json.dumps(str(Path("bin/verblore").resolve()))
            transport = f'command = {command}\nargs = ["-mcp-stdio", "-port", "{args.port}"]\nenv_vars = ["VERBLORE_ACCESS_FILE"]'
        else:
            transport = f'url = "http://127.0.0.1:{args.port}/mcp{suffix}"\nbearer_token_env_var = "VERBLORE_ACCESS_TOKEN"'
        Path(home, "config.toml").write_text("[mcp_servers.verblore]\n" + transport + "\n")
        env = {
            "HOME": home,
            "CODEX_HOME": home,
            "PATH": os.environ["PATH"],
            "RUST_LOG": "error",
            "NO_PROXY": "localhost,127.0.0.1",
        }
        if args.stdio:
            env["VERBLORE_ACCESS_FILE"] = str(key_file)
        else:
            env["VERBLORE_ACCESS_TOKEN"] = json.loads(key_file.read_text())["access_token"]
        proc = subprocess.Popen(
            ["codex", "app-server", "--stdio"],
            env=env,
            cwd=home,
            stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,
            text=True,
        )
        try:
            verify(proc, args, home)
        finally:
            proc.stdin.close()
            try:
                proc.wait(timeout=4)
            except subprocess.TimeoutExpired:
                proc.terminate()
                proc.wait(timeout=5)
