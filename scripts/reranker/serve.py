"""Optional Apple Silicon sidecar. Loads only files installed by prepare.sh."""

import argparse
import hashlib
import json
import os
import resource
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

MODEL = "Qwen/Qwen3-Reranker-0.6B"
ROOT = Path(__file__).resolve().parents[2] / ".local" / "reranker"
INSTRUCTION = "Retrieve past conversations that provide evidence to answer the question. Pay attention to dates and changes in decisions."
MAX_TOKENS = 512


def sha256(path):
    with path.open("rb") as f:
        return hashlib.file_digest(f, "sha256").hexdigest()


class Scorer:
    def __init__(self):
        os.environ.update(HF_HUB_OFFLINE="1", HF_HUB_DISABLE_TELEMETRY="1", HF_HOME=str(ROOT / "hf"))
        import mlx.core as mx
        from jinja2.sandbox import SandboxedEnvironment
        from mlx_lm.models.qwen3 import Model, ModelArgs
        from tokenizers import Tokenizer

        path = ROOT / "model"
        self.server_hash = sha256(Path(__file__))
        self.weights_hash = sha256(path / "model.safetensors")
        mx.set_cache_limit(128 << 20)
        self.mx = mx
        self.template = SandboxedEnvironment().from_string((path / "chat_template.jinja").read_text())
        self.tokenizer = Tokenizer.from_file(str(path / "tokenizer.json"))
        args = ModelArgs.from_dict(json.loads((path / "config.json").read_text()))
        if not args.tie_word_embeddings:
            raise ValueError("请运行 prepare.sh 安装指定版本的权重")
        model = Model(args)
        model.load_weights(str(path / "model.safetensors"))
        model.eval()
        self.transformer = model.model
        # This checkpoint ties the output projection to the input embeddings.
        # Project just two rows at the last real token, never the full vocabulary.
        ids = [self.tokenizer.token_to_id(label) for label in ("no", "yes")]
        self.head = self.transformer.embed_tokens(mx.array(ids)).astype(mx.float32)
        mx.eval(self.transformer.parameters(), self.head)

    def encode(self, query, document):
        messages = [
            {"role": role, "content": text.replace("<|", "< |")}
            for role, text in (("system", INSTRUCTION), ("query", query), ("document", document))
        ]
        prompt = self.template.render(messages=messages)
        body, end, suffix = prompt.rpartition("<|im_end|>")
        tail = self.tokenizer.encode(end + suffix, add_special_tokens=False).ids
        return self.tokenizer.encode(body, add_special_tokens=False).ids[: MAX_TOKENS - len(tail)] + tail

    def score(self, query, documents):
        mx = self.mx
        items = [self.encode(query, d) for d in documents]
        order = sorted(range(len(items)), key=lambda i: len(items[i]))
        scores = [None] * len(items)
        for start in range(0, len(items), 8):
            indices = order[start : start + 8]
            width = len(items[indices[-1]])
            # Right padding never precedes a real token under causal attention.
            batch = mx.array([items[i] + [0] * (width - len(items[i])) for i in indices])
            ends = mx.array([len(items[i]) - 1 for i in indices])
            hidden = self.transformer(batch)[mx.arange(len(indices)), ends]
            logits = hidden.astype(mx.float32) @ self.head.T
            for i, score in zip(indices, mx.softmax(logits, axis=1)[:, 1].tolist(), strict=True):
                scores[i] = score
        return scores

    def memory(self):
        return {
            "mlx_peak_bytes": self.mx.get_peak_memory(),
            "mlx_active_bytes": self.mx.get_active_memory(),
            "mlx_cache_bytes": self.mx.get_cache_memory(),
            "rss_peak_bytes": resource.getrusage(resource.RUSAGE_SELF).ru_maxrss,  # macOS
        }


class Handler(BaseHTTPRequestHandler):
    timeout = 3

    def log_message(self, *args):
        pass  # Never log a URL, request body, or model error.

    def reply(self, status, **payload):
        data = json.dumps(payload, allow_nan=False).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.send_header("Cache-Control", "no-store")
        self.end_headers()
        self.wfile.write(data)

    def local(self):
        return (
            self.headers.get("Host") == f"127.0.0.1:{self.server.server_port}"
            and "Origin" not in self.headers
            and "Sec-Fetch-Site" not in self.headers
        )

    def do_GET(self):
        if self.path != "/health" or not self.local():
            return self.reply(403)
        if self.server.busy.locked():
            return self.reply(503)
        scorer = self.server.scorer
        self.reply(200, model=MODEL, ready=True, server=scorer.server_hash, weights=scorer.weights_hash,
                   **scorer.memory())

    def do_POST(self):
        if self.path != "/rerank" or not self.local():
            return self.reply(403)
        if self.headers.get_content_type() != "application/json" or "Transfer-Encoding" in self.headers:
            return self.reply(400)
        try:
            size = int(self.headers.get("Content-Length", "0"))
            if not 0 < size <= 65536:
                return self.reply(413)
            body = json.loads(self.rfile.read(size))
            query, docs = body["query"], body["documents"]
            if not (
                isinstance(query, str) and 0 < len(query) <= 192
                and isinstance(docs, list) and 1 <= len(docs) <= 15
                and all(isinstance(d, str) and 0 < len(d) <= 512 for d in docs)
            ):
                return self.reply(400)
        except (ValueError, KeyError, TypeError, RecursionError):
            return self.reply(400)
        if not self.server.busy.acquire(blocking=False):
            return self.reply(503)
        try:
            self.reply(200, model=MODEL, scores=self.server.scorer.score(query, docs))
        except ConnectionError:
            pass
        except Exception:
            self.reply(500)
        finally:
            self.server.busy.release()


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--port", type=int, default=17838)
    args = parser.parse_args()
    with ThreadingHTTPServer(("127.0.0.1", args.port), Handler) as server:
        server.busy = threading.Lock()
        server.scorer = Scorer()
        a, b = server.scorer.score("中国的首都是哪里？", ["中国的首都是北京。", "苹果是一种水果。"])
        if not a > b:
            raise RuntimeError("重排自检失败")
        print(f"{MODEL} http://127.0.0.1:{server.server_port} 已就绪", flush=True)
        try:
            server.serve_forever()
        except KeyboardInterrupt:
            pass


if __name__ == "__main__":
    main()
