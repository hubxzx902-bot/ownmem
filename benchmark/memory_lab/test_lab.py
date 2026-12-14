"""Offline invariants for score attribution, safety and evidence routing."""

import json
import unittest
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest.mock import patch

from compare import checked
from fusion import fused
from openwiki import data_from
from recall import pack
from wiki import compile_snapshot


class ScriptTests(unittest.TestCase):
    def test_negatives_have_reference_ids_but_no_answer(self):
        r = {"id": "q", "split": "dev", "group": "unanswerable", "gold": ["s"], "recent": [], "ranked": ["s"]}
        self.assertEqual(checked([r], [r])[0]["metrics"], {"nonempty": 1})
        with self.assertRaises(ValueError):
            checked([r], [dict(r, id="other")])
        with self.assertRaises(ValueError):
            checked([r, r], [r, r])

    def test_session_preserves_sequence(self):
        s = {
            "started_at": "2026-01-01T08:00:00+08:00",
            "turns": [
                {"speaker_role": r, "speaker_id": i, "text": v}
                for r, i, v in [("contact", "A", "一"), ("contact", "A", "二"), ("user", "B", "三")]
            ],
        }
        self.assertEqual(pack(s), ("3 B: 三", "1 A: 一\n2 A: 二", "2026-01-01 08:00:00"))

    def test_five_distinct_slots(self):
        v = list("abcde")
        self.assertEqual(fused(v, ["a", "x", "x"], "4+1"), list("abcdx"))
        self.assertEqual(fused(v, [], "4+1"), v)
        self.assertEqual(fused(v, ["c"] * 5, "4+1"), v)
        self.assertEqual(fused(v, ["c"] * 5, "rrf"), list("cabde"))

    def test_three_mcp_shapes(self):
        obj = {"example": 1}
        for result in (
            {"structuredContent": obj},
            {"structuredContent": {"result": obj}},
            {"content": [{"type": "text", "text": json.dumps(obj)}]},
        ):
            self.assertEqual(data_from(result), obj)

    @patch("wiki.snapshot", side_effect=lambda p, rows: (p / "raw.json", rows))
    def test_wiki_incremental_and_delete(self, reader):
        class Classifier:
            def chat(self, *args):
                return '{"1":1}'

        record = {
            "link": "http://127.0.0.1/#a/0",
            "topic": "主题",
            "statement": "原始决定",
            "seq": 0,
            "source": "示例",
            "date": "2026-01-01",
            "status": "confirmed",
        }
        with TemporaryDirectory() as tmp:
            output = Path(tmp)
            compile_snapshot([record], output, Classifier())
            self.assertFalse(compile_snapshot([record], output, None)["changed"])
            self.assertEqual(reader.call_count, 1)
            self.assertEqual(
                compile_snapshot([dict(record, statement="新决定")], output, Classifier())["refreshed"], 1
            )
            self.assertNotIn("原始决定", (output / "index.md").read_text())
            compile_snapshot([dict(record, valid=False), dict(record, status="candidate")], output, None)
            self.assertNotIn("决定\n\n新决定", (output / "index.md").read_text())
            self.assertNotIn("新决定", (output / "index.md").read_text())
            self.assertNotIn(record["link"], (output / "index.md").read_text())
            self.assertEqual(json.loads((output / "routes.json").read_text()), {})


if __name__ == "__main__":
    unittest.main()
