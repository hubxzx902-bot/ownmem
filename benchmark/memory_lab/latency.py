"""Interleaved real MCP calls with durable writes enabled. No changes to live stores."""

import asyncio
import json
import os
import shutil
import sqlite3
import sys
import time
from contextlib import closing
from pathlib import Path
from tempfile import TemporaryDirectory

from local import LAB, MODEL, PORT, ROOT, model_digest, write

# isort: split
import timl
from isolated import ARTIFACTS, file_hash, service
from mcp import ClientSession, StdioServerParameters
from mcp.client.stdio import stdio_client
from metrics import summary


def prepare(binary, temp, chats, digest):
    with service(binary, temp) as app:
        app.load(chats)
    # Read the public cache without attaching the personal library.
    src = ARTIFACTS / "data" / f"vectors-{digest}.sqlite"
    if not src.is_file():
        return
    with closing(sqlite3.connect(temp / "memories.sqlite", uri=True)) as db, db:
        db.execute("ATTACH DATABASE ? AS cache", (src.as_uri() + "?mode=ro",))
        db.execute(
            """INSERT OR IGNORE INTO vectors(key,model,vec) SELECT p.vector_key,?,v.vec
                   FROM main.parts p JOIN cache.vec v ON v.key=p.vector_key""",
            (MODEL,),
        )


async def measure(name):
    out = LAB / name
    reference = json.loads((LAB / "ss-pooled/run.json").read_text())
    config = json.loads((out / "protocol.json").read_text())
    digest = model_digest(PORT)
    binary = ROOT / "bin/supersleep"
    assert digest == reference["embedding"] == config["models"][MODEL]
    assert file_hash(binary) == reference["binary"]
    data = timl.histories(timl.DATA)
    sessions = [s for w in data for s in w["sessions"]]
    questions = [q for w in data for q in w["qa"] if not q["unanswerable"]]
    # Evenly spaced original questions, selected without looking at either ranking.
    subset = [questions[i * len(questions) // 43] for i in range(43)]
    chats, _, cases = timl.fixture({"sessions": sessions, "qa": subset})
    with TemporaryDirectory(prefix="ss-paired-") as root:
        temp = Path(root)
        ss = temp / "ss"
        ss.mkdir()
        prepare(binary, ss, chats, digest)
        bai = temp / "bai"
        shutil.copytree(out / "store", bai)
        params = StdioServerParameters(
            command=sys.executable,
            args=[
                "-B",
                str(Path(__file__).with_name("lifecycle.py").resolve()),
                "--stdio",
                str(bai),
                str(PORT),
            ],
            env={"PATH": os.environ["PATH"], "HOME": root},
        )
        rows = []
        with service(binary, ss, PORT) as app, (out / "mcp.log").open("w") as log:
            app.wait_index(timeout=1800)
            async with stdio_client(params, errlog=log) as streams, ClientSession(*streams) as probe:
                await probe.initialize()
                names = [tool.name for tool in (await probe.list_tools()).tools]
                assert "retrieve_memory" in names
                for n, (q, _) in enumerate(cases):
                    row = {"id": q["question_id"]}
                    for system in ["ss", "bai"] if n % 2 else ["bai", "ss"]:
                        start = time.perf_counter()
                        if system == "ss":
                            result = app.mcp("memory_search", query=q["question"], limit=5)
                            assert result["mode"] == "hybrid"
                        else:
                            result = await probe.call_tool(
                                "retrieve_memory", {"query": q["question"], "max_results": 5}
                            )
                            assert (
                                not result.isError
                                and json.loads(result.content[0].text)["status"] == "success"
                            )
                        row[system] = round(1000 * (time.perf_counter() - start), 2)
                    rows.append(row)
        report = {s: summary([{"metrics": {}, "ms": r[s]} for r in rows[3:]]) for s in ("ss", "bai")}
        report["tools"] = names
        report["mid_bytes"] = (bai / "users/bench/mid_term.json").stat().st_size
        write(out / "latency.json", {"report": report, "warmup": 3, "rows": rows})
        print(report, flush=True)


if __name__ == "__main__":
    if sys.argv[1] not in ("native", "segmented"):
        raise SystemExit("use native or segmented")
    asyncio.run(measure(sys.argv[1]))
