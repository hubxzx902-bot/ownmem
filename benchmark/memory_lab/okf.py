"""Compile source-backed pages with OpenWiki 0.9.0's installed writer, index and link validator."""

import json
import subprocess
import sys
from pathlib import Path
from tempfile import TemporaryDirectory

from local import LAB, write
from openwiki import DIST, HERE, setting, snapshot

CATEGORIES = ("产品边界", "浏览与检索", "采集与更新", "纠错与删除", "模型选择")


def compile_pages(home, records):
    visible = [r for r in records if r.get("status") == "confirmed" and r.get("valid", True)]
    if any(r["category"] not in CATEGORIES for r in visible):
        raise ValueError("Unknown topic")
    with TemporaryDirectory(prefix="ss-raw-") as raw:
        _, evidence = snapshot(Path(raw), visible)
    if not (home / "lab.flag").is_file():
        (home / "lab.flag").write_text("supersleep-okf-test")
    result = subprocess.run(
        ["node", HERE / "okf.mjs", DIST],
        cwd=home,
        env=setting(home),
        text=True,
        input=json.dumps(evidence, ensure_ascii=False),
        stdout=subprocess.PIPE,
        check=True,
        timeout=120,
    )
    stats = json.loads(result.stdout.strip().splitlines()[-1])
    files = list((home / "wiki").glob("*.md"))
    body = "\n".join(f.read_text() for f in files)
    index = (home / "wiki/index.md").read_text()
    assert len(files) == 1 + len({r["category"] for r in visible})
    assert all("](" + f.name + ")" in index for f in files if f.name != "index.md")
    assert all(body.count("](" + r["link"] + ")") == 1 and r["statement"] in body for r in visible)
    return {**stats, "anchors": len(visible), "pages": len(files) - 1}


def run(home, records):
    home.mkdir(mode=0o700, exist_ok=False)
    stats = []
    for batch in (records[:6], records, records):
        stats.append(compile_pages(home, batch))
    assert len(stats[2]["actions"]["retained"]) == stats[2]["pages"]
    with TemporaryDirectory(prefix="ss-delete-") as temp:
        p = Path(temp).resolve()
        r = dict(records[0], statement="BLUETEST137", category=CATEGORIES[0])
        r.pop("quote", None)
        revised = dict(r, statement="GREENTEST188")
        compile_pages(p, [r])
        compile_pages(p, [revised])
        assert not any(b"BLUETEST137" in f.read_bytes() for f in p.rglob("*") if f.is_file())
        last = compile_pages(p, [dict(revised, status="rejected")])
        assert len(last["actions"]["removed"]) == 1
        assert not any(b"GREENTEST188" in f.read_bytes() for f in p.rglob("*") if f.is_file())
    write(home / "stats.json", {"phases": stats, "delete": last})
    print(stats, last)


if __name__ == "__main__":
    if not sys.argv[1].isidentifier():
        raise ValueError("Expected new lab name")
    run(LAB / sys.argv[1], json.loads(Path(sys.argv[2]).read_text()))
