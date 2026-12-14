"""Count actual loopback model requests by SuperSleep, without persisting prompts."""

import json
import tempfile
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

from local import LAB, MODEL, PORT, ROOT, model_digest, post, write

# isort: split
import timl
from isolated import file_hash, service
from metrics import summary


class Meter(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_POST(self):
        payload = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        if self.path != "/api/embed" or payload.get("model") != MODEL:
            self.send_error(400)
            return
        result = post("embed", payload)
        self.server.calls.append(len(payload["input"]))
        response = json.dumps(result).encode()
        self.send_response(200)
        self.send_header("Content-Length", str(len(response)))
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(response)


def measure():
    data = timl.histories(timl.DATA)
    pool = {"sessions": [s for w in data for s in w["sessions"]], "qa": [q for w in data for q in w["qa"]]}
    chats, ids, cases = timl.fixture(pool)
    binary = ROOT / "bin/supersleep"
    contract = json.loads((LAB / "ss-pooled/run.json").read_text())
    assert file_hash(binary) == contract["binary"] and model_digest(PORT) == contract["embedding"]
    reference = json.loads((LAB / "ss-pooled/pooled.json").read_text())
    meter = ThreadingHTTPServer(("127.0.0.1", 0), Meter)
    meter.calls = []
    threading.Thread(target=meter.serve_forever, daemon=True).start()
    try:
        with (
            tempfile.TemporaryDirectory(prefix="ss-instrument-") as temp,
            service(binary, temp, meter.server_port) as app,
        ):
            start = time.perf_counter()
            app.load(chats)
            imported = time.perf_counter()
            parts = app.wait_index(timeout=1800)
            ready = time.perf_counter()
            build = {
                "import_ms": round(1000 * (imported - start), 1),
                "ready_s": round(ready - start, 1),
                "parts": parts,
                "embeds": sum(meter.calls),
                "requests": len(meter.calls),
            }
            print(build, flush=True)
            at = len(meter.calls)
            rows = []
            for (q, _), ref in zip(cases, reference, strict=True):
                t = time.perf_counter()
                result = app.mcp("memory_search", query=q["question"], limit=5)
                ms = (time.perf_counter() - t) * 1000
                assert q["question_id"] == ref["id"] and result["mode"] == "hybrid"
                got = [[ids[x["id"]], x["seq"]] for x in result["matches"]]
                rows.append(
                    {"id": ref["id"], "ms": round(ms, 3), "metrics": {"identical": int(got == ref["ranked"])}}
                )
            costs = {
                "build": build,
                "queries": len(rows),
                "embeds": sum(meter.calls[at:]),
                "requests": len(meter.calls[at:]),
                "ranks": summary(rows),
            }
            write(LAB / "ss-cost.json", costs)
            print(costs)
    finally:
        meter.shutdown()
        meter.server_close()


if __name__ == "__main__":
    measure()
