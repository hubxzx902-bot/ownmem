"""Ephemeral Ollama instance for OpenWiki's larger context; no changes to the shared daemon."""

import json
import os
import socket
import subprocess
import sys
import tempfile
import time
from contextlib import contextmanager
from pathlib import Path

import openwiki as ow
from local import LAB, write

# isort: split
from isolated import HTTP


def verify(home, records, phase):
    pages = {str(f.relative_to(home / "wiki")): f.read_text() for f in (home / "wiki").rglob("*.md")}
    text = "\n".join(pages.values())
    result = {
        "count": len(records),
        "pages": list(pages),
        "chars": len(text),
        "exact_links": sum(("](" + r["link"] + ")") in text for r in records),
        "exact_statements": sum(r["statement"] in text for r in records),
    }
    write(home / (phase + "-check.json"), result)
    write(home / (phase + "-pages.json"), pages)
    print(phase, result, flush=True)


def run(name, source):
    if not name.isidentifier():
        raise ValueError("expected a distinct label")
    home = LAB / name
    home.mkdir(mode=0o700, exist_ok=False)
    records = json.loads(source.read_text())
    with daemon_for(home, 24576) as port:
        ow.PORT = port
        for count in (6, len(records)):
            phase = f"n{count}"
            raw, received = ow.snapshot(home, records[:count])
            report = ow.run_cli(home, raw, phase)
            verify(home, received, phase)
            if report["exit"] and not report["requests"]:
                raise RuntimeError("model route not reachable")


@contextmanager
def daemon_for(home, context):
    with tempfile.TemporaryDirectory(prefix="ss-ollama-") as root, (home / "ollama.log").open("w") as log:
        with socket.socket() as s:
            s.bind(("127.0.0.1", 0))
            port = s.getsockname()[1]
        env = {
            "HOME": root,
            "PATH": os.environ["PATH"],
            "OLLAMA_HOST": f"127.0.0.1:{port}",
            "OLLAMA_MODELS": str(Path.home() / ".ollama/models"),
            "OLLAMA_NO_CLOUD": "1",
            "OLLAMA_CONTEXT_LENGTH": str(context),
            "OLLAMA_NUM_PARALLEL": "1",
            "OLLAMA_MAX_LOADED_MODELS": "1",
            "OLLAMA_FLASH_ATTENTION": "true",
            "OLLAMA_KV_CACHE_TYPE": "q8_0",
        }
        daemon = subprocess.Popen(["ollama", "serve"], env=env, cwd=root, stdout=log, stderr=log)
        try:
            for _ in range(80):
                if daemon.poll() is not None:
                    raise RuntimeError("test Ollama failed to start")
                try:
                    with HTTP.open(f"http://127.0.0.1:{port}/api/tags", timeout=2) as res:
                        models = json.load(res)["models"]
                    break
                except OSError:
                    time.sleep(0.15)
            else:
                raise TimeoutError("Ollama not ready")
            assert any(m["name"] == ow.CHAT for m in models)
            yield port
        finally:
            daemon.terminate()
            try:
                daemon.wait(15)
            except subprocess.TimeoutExpired:
                daemon.kill()
                daemon.wait()


if __name__ == "__main__":
    run(sys.argv[1], Path(sys.argv[2]))
