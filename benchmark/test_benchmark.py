"""Test the scorer independently of the retrieval code and of public data downloads."""

import json
import tempfile
import unittest
from pathlib import Path

import timl
from compare import paired
from isolated import ToolError, memory_id
from metrics import groups, score
from public import read_coverage, run_one
from scenarios import manual_sets


class MetricTests(unittest.TestCase):
    def test_duplicates_and_cutoff(self):
        partial = score(["x", "b", "b", "x", "x", "a"], ["a", "b", "b"])
        self.assertEqual(partial, {"hit1": 0, "hit5": 1, "recall5": 0.5, "all5": 0, "mrr5": 0.5})
        self.assertEqual(score(["b", "a"], ["a", "b"])["all5"], 1)
        self.assertEqual(score([], ["a"])["mrr5"], 0)
        with self.assertRaises(ValueError):
            score([], [])

    def test_separate_denominators(self):
        result = groups(
            [
                {"group": "single", "metrics": score(["a"], ["a"])},
                {"group": "multi", "metrics": score(["c"], ["a", "b", "c"])},
                {"group": "negative", "metrics": {"nonempty": 1}},
            ]
        )
        self.assertEqual(result["positive"]["n"], 2)
        self.assertEqual(result["positive"]["recall5"], 0.66667)
        self.assertNotIn("nonempty", result["positive"])

    def test_read_window(self):
        class App:
            def mcp(self, tool, **kw):
                return {"messages": [{"text": "chosen"}], "before": [{"text": "choices"}], "link": "source"}

        hits = [{"id": "h", "seq": 4, "offset": 0, "link": "source"}]
        value = read_coverage(App(), hits, {"h": "s"}, {("s", 3), ("s", 4)})
        self.assertEqual(
            value,
            {
                "forward_all5": 0,
                "before_all5": 1,
                "before4_all5": 1,
                "start_all5": 0,
                "adaptive_all5": 1,
                "adaptive_chars": 13,
                "chars": 13,
                "chars4": 13,
                "start_chars": 6,
            },
        )
        self.assertEqual(read_coverage(App(), hits, {"h": "s"}, {("s", 2)})["before_all5"], 0)

    def test_no_silent_fallback(self):
        q = {"question": "abc", "question_id": "ex", "question_type": "multi", "answer_session_ids": ["x"]}

        class Offline:
            def mcp(self, name, **kwargs):
                return {"mode": "keyword", "matches": []}

        with self.assertRaises(RuntimeError):
            run_one(Offline(), q, {}, {("x", 0)}, True)

        class Broken:
            def mcp(self, name, **kwargs):
                raise ToolError("request failed")

        with self.assertRaises(ToolError):
            run_one(Broken(), q, {}, {("x", 0)}, False)

    def test_rerank_ceiling_and_fallback(self):
        q = {"question": "q", "question_id": "example", "question_type": "multi",
             "answer_session_ids": ["0", "6"], "negative": False}
        sessions = {str(i): str(i) for i in range(15)}

        class App:
            state = "applied"

            def mcp(self, tool, **params):
                return {"mode": "hybrid", "rerank": self.state,
                        "matches": [{"id": str(i), "seq": 0} for i in range(params["limit"])]}

        app = App()
        turns = {("0", 0), ("6", 0)}
        row = run_one(app, q, sessions, turns, True, top15=True, rerank=True)
        self.assertEqual(len(row["ranked"]), 5)
        self.assertEqual(row["metrics"]["all5"], 0)
        self.assertEqual(row["metrics"]["turn_all5"], 0)
        self.assertEqual(row["metrics"]["all15"], 1)
        self.assertEqual(row["metrics"]["reranked"], 1)
        with self.assertRaises(RuntimeError):
            run_one(app, q, sessions, turns, True)
        app.state = "busy"
        with self.assertRaises(RuntimeError):
            run_one(app, q, sessions, turns, True, rerank=True)
        app.state = ""
        row = run_one(app, q, sessions, turns, True, rerank=True)
        self.assertEqual(row["metrics"]["reranked"], 0)

    def test_identity_of_local_labels(self):
        for chats, cases in manual_sets():
            by_key = {c["id"]: c for c in chats}
            self.assertEqual(len(by_key), len(chats))
            for _, _, targets in cases:
                for key, (seq, span) in targets.items():
                    text = by_key[key]["mapping"][str(seq)]["message"]["content"]["parts"][0]
                    self.assertIn(span, text)


class AdapterTests(unittest.TestCase):
    def test_labels_not_sent_to_retriever(self):
        item = {
            "sessions": [
                {
                    "session_id": "answer_secret",
                    "started_at": "2026-01-09T03:21:00+08:00",
                    "turns": [
                        {
                            "speaker_role": "contact",
                            "speaker_id": "A",
                            "text": "一段合成对话",
                            "timestamp": "2026-01-09T03:22:00+08:00",
                            "turn_id": "turn_secret",
                        }
                    ],
                }
            ],
            "qa": [
                {
                    "prompt": "private-prompt",
                    "question_type": "knowledge_update",
                    "unanswerable": False,
                    "split": "dev",
                    "question_id": "test",
                    "expected_answer": "private-target",
                    "evidence_session_ids": ["answer_secret"],
                    "evidence_turn_ids": ["turn_secret"],
                }
            ],
        }
        chats, sessions, cases = timl.fixture(item)
        self.assertEqual(cases[0][1], {("answer_secret", 0)})
        self.assertEqual(sessions[memory_id("session-0")], "answer_secret")
        for key in ("answer_secret", "turn_secret", "private-target", "private-prompt", "knowledge_update"):
            self.assertNotIn(key, json.dumps(chats))
        item["qa"][0]["evidence_session_ids"] = ["wrong"]
        with self.assertRaises(ValueError):
            timl.fixture(item)

    def test_equivalence_preserves_identity_and_time(self):
        def session(name, speaker="甲", time="2026-01-01T00:00:00Z"):
            return {
                "session_id": name,
                "started_at": time,
                "turns": [
                    {"text": "同一句话", "speaker_role": "user", "speaker_id": speaker, "timestamp": time}
                ],
            }

        groups = [
            session("a"),
            session("b", time="2026-01-01T08:00:00+08:00"),
            session("c", speaker="乙"),
            session("d", time="2026-01-02T00:00:00Z"),
        ]
        aliases = timl.equivalent_ids([{"sessions": groups}])
        self.assertEqual(aliases, {"a": "a", "b": "a", "c": "c", "d": "d"})
        row = {"gold": ["a"], "ranked": [["a", 0]], "group": "g", "turns": [["a", 0]], "metrics": {"all5": 1}}
        new = {**row, "ranked": [["b", 0]], "metrics": {"all5": 0}}
        diff = paired({"q": row}, {"q": new}, aliases)
        self.assertEqual(diff["all5"]["lost"], ["q"])
        self.assertEqual(diff["same_all5"]["lost"], [])

    def test_timl_dates(self):
        val = timl.timestamp("2025-11-26T23:41:00+08:00 -> 2025-11-27T00:07:00+08:00")
        self.assertEqual(val, timl.timestamp("2025-11-26T23:41:00"))
        self.assertEqual(val, timl.timestamp("2025-11-26T15:41:00Z"))

    def test_wrong_hash_fails_before_loading(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp)
            for name in ("sessions.jsonl", "questions.jsonl", "splits.json"):
                (path / name).write_text("[]")
            with self.assertRaises(ValueError):
                timl.histories(path)

    def test_pairing_requires_same_questions_and_labels(self):
        row = {"gold": ["s"], "turns": [["s", 0]], "ranked": [["s", 0]], "group": "g", "metrics": {"hit1": 1}}
        new = {**row, "ranked": [["x", 0], ["s", 0]], "metrics": {"hit1": 0}}
        self.assertEqual(paired({"a": row}, {"a": new})["hit1"]["lost"], ["a"])
        self.assertEqual(paired({"a": row}, {"a": new})["all_common"]["lost"], ["a"])
        self.assertEqual(paired({"a": row}, {"a": new})["all3"]["lost"], [])
        with self.assertRaises(ValueError):
            paired({"a": row}, {"b": row})
        with self.assertRaises(ValueError):
            paired({"a": row}, {"a": {**row, "gold": ["other"]}})


if __name__ == "__main__":
    unittest.main()
