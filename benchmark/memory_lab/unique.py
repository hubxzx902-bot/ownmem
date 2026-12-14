"""Use the same upstream five segments, giving duplicated pages only one result slot."""

import json
import sys
from collections import Counter
from pathlib import Path
from tempfile import TemporaryDirectory

from local import LAB, Models, write
from recall import fixtures, key

# isort: split
from metrics import score


def run():
    src = LAB / "native"
    records, qs = fixtures("pooled")
    labels = {}
    for sid, body in records:
        labels.setdefault(body, sid)
    models = Models()
    assert load(src / "protocol.json")["models"] == models.digests
    with TemporaryDirectory(prefix="ss-rerank-") as tmp:
        api = models.memoryos(Path(tmp), retrieval_queue_capacity=15)
        mid = api.memoryos_instance.mid_term_memory
        mid.file_path = str(src / "store/users/bench/mid_term.json")
        mid.load()
        # A read-only replay. No writes to the snapshot and no long-term generation.
        mid.file_path = str(Path(tmp) / "private.json")
        mid.save = lambda: None
        pages = [page for group in mid.sessions.values() for page in group["details"]]
        freq = Counter(page["page_id"] for page in pages)
        origin = load(src / "graded.json")
        out = []
        for q, ref in zip(qs, origin, strict=True):
            assert q["question_id"] == ref["id"]
            result = api.retrieve_memory(query=q["question"], max_results=15)
            if result["status"] != "success":
                raise RuntimeError(result)
            ranked = [labels[key(p)] for p in result["retrieved_pages"]]
            unique = list(dict.fromkeys(ranked))[:5]
            report = {
                "id": ref["id"],
                "split": ref["split"],
                "raw": ranked[:5],
                "unique": unique,
                "same": ranked[:5] == ref["ranked"],
            }
            if not q["negative"]:
                for name in ("raw", "unique"):
                    report[name + "_complete"] = score(report[name], ref["gold"])["all5"]
            out.append(report)
            if len(out) % 200 == 0:
                print(len(out), file=sys.stderr, flush=True)
        summary = {
            "entries": len(pages),
            "pages": len(freq),
            "repeat_counts": dict(Counter(freq.values())),
            "same_raw": sum(r["same"] for r in out),
            "usage": models.usage(),
        }
        for split in ("all", "holdout"):
            part = [r for r in out if "raw_complete" in r and (split == "all" or r["split"] == split)]
            summary[split] = {
                "n": len(part),
                "raw": sum(r["raw_complete"] for r in part),
                "unique": sum(r["unique_complete"] for r in part),
                "won": sum(r["unique_complete"] > r["raw_complete"] for r in part),
                "lost": sum(r["unique_complete"] < r["raw_complete"] for r in part),
            }
        write(src / "unique.json", summary)
        write(src / "unique-rows.json", out)
        print(summary, file=sys.stderr, flush=True)


def load(path):
    return json.loads(path.read_text())


if __name__ == "__main__":
    run()
