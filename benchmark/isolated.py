"""Black-box integration helpers. Only launch the test binary on an ephemeral loopback port."""

import hashlib
import json
import os
import shutil
import socket
import subprocess
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request
from contextlib import contextmanager
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
ARTIFACTS = ROOT / ".local" / "recall-bench"
MODEL = "qwen3-embedding:0.6b-q8_0"
HTTP = urllib.request.build_opener(urllib.request.ProxyHandler({}))


def file_hash(path):
    sha = hashlib.sha256()
    with open(path, "rb") as f:
        for block in iter(lambda: f.read(1 << 20), b""):
            sha.update(block)
    return sha.hexdigest()


@contextmanager
def frozen_binary(path=None):
    # A concurrent developer may replace the working binary during a long run.
    with tempfile.TemporaryDirectory(prefix="ss-zh-bin-") as directory:
        target = Path(directory) / "verblore"
        if path is None:
            subprocess.run(["go", "build", "-trimpath", "-o", target, "./cmd/verblore"], check=True, cwd=ROOT)
        else:
            shutil.copy(path, target)
        yield target


def model_digest(port, model=MODEL):
    if not port:
        return None
    url = f"http://127.0.0.1:{port}/api/tags"
    with HTTP.open(url, timeout=5) as response:
        for m in json.load(response)["models"]:
            if m["name"] == model:
                return m["digest"]
    raise RuntimeError(f"本机 {port} 缺少 {model}，未下载模型")


def chat(key, title, turns, timestamp=1700000000):
    """Produce only the fields understood by Verblore's ChatGPT importer."""
    mapping = {}
    for i, (role, text) in enumerate(turns):
        mapping[str(i)] = {
            "parent": str(i - 1) if i else "",
            "message": {
                "author": {"role": role},
                "create_time": timestamp,
                "content": {"content_type": "text", "parts": [text]},
            },
        }
    return {
        "title": title,
        "id": key,
        "create_time": timestamp,
        "current_node": str(len(mapping) - 1),
        "mapping": mapping,
    }


def memory_id(key):
    return "g_" + hashlib.sha256(("chatgpt:" + key).encode()).hexdigest()[:32]


class ToolError(RuntimeError):
    pass


class Client:
    def __init__(self, port, key_file=None):
        self.base = f"http://127.0.0.1:{port}"
        self.key_file = key_file

    def api(self, path, data=None, mime="application/json", method=None):
        body = data if isinstance(data, bytes) or data is None else json.dumps(data).encode()
        req = urllib.request.Request(
            self.base + path,
            data=body,
            method=method,
            headers={"Content-Type": mime, "Accept": "application/json, text/event-stream"},
        )
        if self.key_file and self.key_file.is_file():
            req.add_header("Authorization", "Bearer " + json.loads(self.key_file.read_text())["access_token"])
        try:
            with HTTP.open(req, timeout=60) as response:
                return json.load(response)
        except urllib.error.HTTPError as exc:
            raise RuntimeError(f"{path}: {exc.code} {exc.read(512).decode()}") from exc

    def mcp(self, name, **args):
        reply = self.api(
            "/mcp",
            {"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {"name": name, "arguments": args}},
        )
        if "error" in reply or reply["result"].get("isError"):
            raise ToolError(str(reply)[:800])
        return reply["result"]["structuredContent"]

    def load(self, chats, project="Bench"):
        path = "/api/import?" + urllib.parse.urlencode({"project": project, "kind": "研究"})
        changes = self.api(path, chats, "application/octet-stream")
        if changes["added"] != len(chats):
            raise RuntimeError(f"导入会话数不一致 {len(chats)}: {changes}")
        if changes["id"] != memory_id(chats[0]["id"]):
            raise RuntimeError("会话 ID 规则发生变化，请更新评测映射")

    def wait_index(self, timeout=240):
        deadline = time.monotonic() + timeout
        delay = 0.05
        while True:
            status = self.api("/api/status")
            if status["parts"] and status["ready"] == status["parts"]:
                return status["ready"]
            if time.monotonic() >= deadline:
                raise TimeoutError(f"向量未就绪 {status['ready']}/{status['parts']}")
            time.sleep(delay)
            delay = min(1, delay * 1.6)


@contextmanager
def service(binary, directory, ollama_port=0, model=MODEL):
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        port = sock.getsockname()[1]
    url = f"http://127.0.0.1:{ollama_port}" if ollama_port else ""
    env = {"PATH": os.environ["PATH"], "HOME": str(directory)}
    process = subprocess.Popen(
        [
            str(Path(binary).resolve()),
            "-data",
            str(directory),
            "-port",
            str(port),
            "-ollama",
            url,
            "-model",
            model,
        ],
        cwd=directory,
        env=env,
        stderr=subprocess.PIPE,
    )
    try:
        client = Client(port, Path(directory) / "auth" / "settings.json")
        for _ in range(250):
            if process.poll() is not None:
                raise RuntimeError(process.stderr.read().decode())
            try:
                client.api("/api/status")
                break
            except urllib.error.URLError:
                time.sleep(0.02)
        else:
            raise TimeoutError("测试服务未启动")
        if process.poll() is not None or not (Path(directory) / "memories.sqlite").exists():
            raise RuntimeError("未能核实临时数据库")
        yield client
    finally:
        if process.poll() is None:
            process.terminate()
            try:
                process.wait(12)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait()
        process.stderr.close()
