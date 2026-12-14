"""Reproducible, loopback-only model adapter for the isolated comparison."""

import json
import os
import subprocess
import sys
import time
from pathlib import Path

BENCH = Path(__file__).resolve().parents[1]
sys.path.insert(1, str(BENCH))
from urllib.request import Request

from isolated import HTTP, MODEL, ROOT, model_digest

LAB = ROOT / ".local/memory-lab"
BAI = LAB / "MemoryOS"
COMMIT = "587ed7755c7aed179965792830ff1b5ad9a6fa92"
CHAT = "qwen3:4b"
PORT = int(os.getenv("LAB_OLLAMA_PORT", "11478"))
os.environ.update(
    HF_HUB_OFFLINE="1",
    TRANSFORMERS_OFFLINE="1",
    OMP_NUM_THREADS="1",
    NO_PROXY="127.0.0.1,localhost",
    TOKENIZERS_PARALLELISM="false",
)


def write(path, obj):
    path.parent.mkdir(parents=True, exist_ok=True)
    tmp = path.with_suffix(".tmp")
    tmp.write_text(json.dumps(obj, ensure_ascii=False, indent=2) + "\n")
    tmp.replace(path)


def post(path, payload):
    req = Request(
        f"http://127.0.0.1:{PORT}/api/{path}",
        data=json.dumps(payload).encode(),
        headers={"Content-Type": "application/json"},
    )
    with HTTP.open(req, timeout=360) as resp:
        return json.load(resp)


class Models:
    def __init__(self):
        self.calls = []
        self.digests = {m: model_digest(PORT, m) for m in (MODEL, CHAT)}

    def embed(self, texts):
        started = time.perf_counter()
        data = post(
            "embed", {"model": MODEL, "input": texts, "keep_alive": "3m", "options": {"num_ctx": 2048}}
        )
        vecs = data["embeddings"]
        assert len(vecs) == len(texts) and all(len(v) == 1024 for v in vecs)
        self.calls.append(
            {
                "op": "embed",
                "n": len(texts),
                "prompt": data.get("prompt_eval_count"),
                "ms": round(1000 * (time.perf_counter() - started), 2),
            }
        )
        return vecs

    def chat(self, messages, max_tokens=2000, op="chat", fmt=None, context=8192):
        request = {
            "model": CHAT,
            "messages": messages,
            "stream": False,
            "think": False,
            "options": {"seed": 42, "temperature": 0, "num_ctx": context, "num_predict": max_tokens},
        }
        if fmt:
            request["format"] = fmt
        started = time.perf_counter()
        data = post("chat", request)
        self.calls.append(
            {
                "op": op,
                "n": 1,
                "prompt": data["prompt_eval_count"],
                "output": data["eval_count"],
                "reason": data.get("done_reason"),
                "ms": round(1000 * (time.perf_counter() - started), 2),
            }
        )
        return data["message"]["content"].strip()

    def usage(self, start=0):
        calls = self.calls[start:]
        embeds = [c for c in calls if c["op"] == "embed"]
        chats = [c for c in calls if c["op"] != "embed"]
        return {
            "embeds": sum(c["n"] for c in embeds),
            "embed_requests": len(embeds),
            "chat": len(chats),
            "input": sum(c["prompt"] for c in chats),
            "output": sum(c["output"] for c in chats),
            "hit_limit": sum(c["reason"] == "length" for c in chats),
        }

    def memoryos(self, path, structured=False, **kwargs):
        # Import the official MCP implementation exactly as its server entry point does.
        if subprocess.check_output(["git", "-C", BAI, "rev-parse", "HEAD"], text=True).strip() != COMMIT:
            raise ValueError("Unexpected MemoryOS revision")
        sys.path.insert(0, str(BAI / "memoryos-mcp"))
        import numpy as np
        import server_new as mcp
        import utils

        service = self

        class Encoder:
            def encode(self, texts):
                return np.asarray(service.embed(texts), dtype=np.float32)

        # Provider seam only. Keep upstream prompts, paging, scoring, heat and JSON storage.
        utils._model_cache[json.dumps({"model_name": MODEL}, sort_keys=True)] = Encoder()
        utils.clear_embedding_cache()
        engine = mcp.Memoryos(
            user_id="bench",
            openai_api_key="local-only",
            openai_base_url=f"http://127.0.0.1:{PORT}/v1",
            data_storage_path=str(path),
            embedding_model_name=MODEL,
            llm_model=CHAT,
            **kwargs,
        )

        def completion(model, messages, temperature=0.7, max_tokens=2000):
            if model != CHAT:
                raise ValueError("unexpected model")
            prompt = messages[0]["content"]
            op = next(
                (
                    k.removesuffix("_SYSTEM_PROMPT").lower()
                    for k, v in vars(utils.prompts).items()
                    if k.endswith("_SYSTEM_PROMPT") and v == prompt
                ),
                "other",
            )
            if not structured:
                return service.chat(messages, max_tokens, op)
            # Same upstream tasks with Ollama's constrained decoding for local Qwen.
            # The original, unconstrained path is reported separately.
            messages = [*messages[:-1], dict(messages[-1], content=messages[-1]["content"] + "\n/no_think")]
            if op == "continuity_check":
                return service.chat(messages, max_tokens, op, {"type": "boolean"})
            if op == "multi_summary":
                props = {
                    "theme": {"type": "string"},
                    "content": {"type": "string"},
                    "keywords": {"type": "array", "items": {"type": "string"}, "maxItems": 5},
                }
                schema = {
                    "type": "array",
                    "minItems": 1,
                    "maxItems": 2,
                    "items": {
                        "type": "object",
                        "properties": props,
                        "required": list(props),
                        "additionalProperties": False,
                    },
                }
                return service.chat(messages, 320, op, schema)
            if op in ("meta_info", "personality_analysis", "knowledge_extraction"):
                # Decode a string-valued result then restore the original text interface.
                schema = {
                    "type": "object",
                    "properties": {"text": {"type": "string"}},
                    "required": ["text"],
                    "additionalProperties": False,
                }
                messages[-1]["content"] += (
                    "\nPut only the requested answer, in the original format, in the JSON text field."
                )
                raw = service.chat(messages, min(max_tokens + 20, 850), op, schema)
                try:
                    return json.loads(raw)["text"]
                except (ValueError, KeyError):
                    service.calls[-1]["invalid"] = True
                    return "None"
            return service.chat(messages, max_tokens, op)

        engine.client.chat_completion = completion
        mcp.memoryos_instance = engine
        return mcp
