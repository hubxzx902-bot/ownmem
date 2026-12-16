"""Run a local-only smoke test against synthetic material in a temporary database."""

import argparse
import json
import os
import socket
import subprocess
import tempfile
import time
import urllib.request as http
from pathlib import Path

parser = argparse.ArgumentParser()
parser.add_argument("--ollama-port", type=int, default=11434)
args = parser.parse_args()
opener = http.build_opener(http.ProxyHandler({}))
ollama = f"http://127.0.0.1:{args.ollama_port}"
models = json.load(opener.open(ollama + "/api/tags"))["models"]
if not any(m["name"] == "qwen3:4b" for m in models):
    raise SystemExit("本机尚未安装 qwen3:4b。")
fixture = """# 多端离线记录

## 用户
我需要地铁断网时也可以编辑笔记。手机和电脑同时改了同一段，不能丢失任一侧的编辑。

## 助手
建议上线自动合并，冲突时默认使用较新的版本。

## 用户
不采纳这个建议。我决定保留两份冲突副本，交给用户选择。第一版不做自动合并。重试的最长时间还没定。
"""
with tempfile.TemporaryDirectory(prefix="verblore-summary-") as d:
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        port = sock.getsockname()[1]
    addr = f"http://127.0.0.1:{port}/api/"
    service = subprocess.Popen(
        [str(Path("bin/verblore").resolve()), "-data", d, "-port", str(port), "-ollama", ollama],
        env={"HOME": d, "PATH": os.environ["PATH"]},
        stderr=subprocess.PIPE,
    )

    def call(path, payload=None, mime="application/json"):
        key = json.loads(Path(d, "auth", "settings.json").read_text())["access_token"]
        req = http.Request(addr + path, data=payload, headers={"Content-Type": mime, "Authorization": "Bearer " + key})
        with opener.open(req, timeout=75) as resp:
            return json.load(resp)

    try:
        if service.stderr is None or b"Verblore" not in service.stderr.readline():
            raise RuntimeError("无法启动本机临时库")
        settings = call("settings")
        assert settings["settings"]["summary"]["mode"] == "local"
        assert settings["settings"]["embedding"]["mode"] == "local"
        boundary = "verblore-test-boundary-1224"
        body = (
            f'--{boundary}\r\nContent-Disposition: form-data; name="file"; filename="Codex-1.md"\r\nContent-Type: text/markdown\r\n\r\n{fixture}\r\n--{boundary}--\r\n'
        ).encode()
        added = call("transcripts", body, f"multipart/form-data; boundary={boundary}")
        path = "memories/" + added["id"]
        before = call(path)
        assert len(before["messages"]) == 3
        start = time.monotonic()
        result = call(path + "/summary", b"{}")
        elapsed = time.monotonic() - start
        after = call(path)
        assert after["messages"] == before["messages"]
        assert after["summary"] == result["summary"]
        assert call("settings")["spent"] == 0
        summary = result["summary"]
        decision = next((line for line in summary.splitlines() if "**明确决定**" in line), "")
        pending = next((line for line in summary.splitlines() if "**待确认事项**" in line), "")
        assert "副本" in decision and "合并" in decision and "不" in decision
        assert "重试" in pending and "重试" not in decision
        assert "<think>" not in summary
        print(f"qwen3:4b · {elapsed:.2f}s · 3 条原文未改动 · 外部费用 0")
        print(result["summary"])
        call(path + "/extract", b'{"local_model":true}')
        cutoff = time.monotonic() + 65
        while time.monotonic() < cutoff and call("automation")["jobs"]:
            time.sleep(0.5)
        assert not call("automation")["jobs"], "本地提炼未完成"
        current = call(path)
        assert current["messages"] == before["messages"]
        candidates = [x for x in current.get("insights", []) if x["origin"] == "model"]
        for item in candidates:
            assert item["status"] == "candidate"
            assert 0 <= item["start_seq"] <= item["end_seq"] < len(current["messages"])
            if item["type"] in {"decision", "goal", "preference"}:
                assert current["messages"][item["end_seq"]]["role"] == "user"
        assert call("settings")["spent"] == 0
        print(f"本地异步提炼完毕，{len(candidates)} 条模型候选均待确认，原文与费用未变")
    finally:
        service.terminate()
        service.wait(timeout=12)
