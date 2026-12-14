"""TimlMemBench-zh: retrieval diagnostics over raw sessions, preserving sample splits."""

import datetime as dt
import hashlib
import json

from isolated import ARTIFACTS, chat, memory_id

DATA = ARTIFACTS / "data" / "timl-zh"
SHA = "d026fdb56cda84afcb386bdf8fda119edd3af2b9b47643fbbc9e33ef21a53bd1"


def histories(path):
    raw = [
        (path / filename).read_bytes() for filename in ("sessions.jsonl", "questions.jsonl", "splits.json")
    ]
    if hashlib.sha256(b"".join(raw)).hexdigest() != SHA:
        raise ValueError("请检查 TimlMemBench 中文版的三个文件及 SHA-256")
    samples = {}
    splits = json.loads(raw[2])
    part = {qid: name for name in ("train", "dev", "holdout") for qid in splits[name]}
    for s in map(json.loads, raw[0].splitlines()):
        key = s["world_id"]
        samples.setdefault(key, {"sample_id": key, "sessions": [], "qa": []})["sessions"].append(s)
    for q in map(json.loads, raw[1].splitlines()):
        q["split"] = part[q["question_id"]]
        samples[q["world_id"]]["qa"].append(q)
    if any(len({q["split"] for q in item["qa"]}) != 1 for item in samples.values()):
        raise ValueError("同一场景同时出现在不同划分中")
    return list(samples.values())


def timestamp(value):
    # Some records give an interval for all turns; preserve its start as the sort key.
    instant = dt.datetime.fromisoformat(value.split(" -> ")[0])
    if instant.tzinfo is None:
        instant = instant.replace(tzinfo=dt.timezone(dt.timedelta(hours=8)))
    return instant.timestamp()


def fixture(item):
    chats, sessions, turn_map = [], {}, {}
    for n, s in enumerate(item["sessions"]):
        key = f"session-{n}"
        turns = []
        for i, t in enumerate(s["turns"]):
            role = "user" if t["speaker_role"] == "user" else "assistant"
            turns.append((role, t["speaker_id"] + ": " + t["text"]))
            turn_map[t["turn_id"]] = (s["session_id"], i)
        record = chat(key, "Chat", turns, timestamp(s["started_at"]))
        for i, t in enumerate(s["turns"]):
            record["mapping"][str(i)]["message"]["create_time"] = timestamp(t["timestamp"])
        chats.append(record)
        sessions[memory_id(key)] = s["session_id"]
    cases = []
    for q in item["qa"]:
        turns = {turn_map[k] for k in q["evidence_turn_ids"]}
        if {sid for sid, _ in turns} != set(q["evidence_session_ids"]):
            raise ValueError("会话与消息标签不一致 " + q["question_id"])
        cases.append(
            (
                {
                    "question_id": q["question_id"],
                    "question": q["prompt"],
                    "question_type": "unanswerable" if q["unanswerable"] else q["question_type"],
                    "negative": q["unanswerable"],
                    "split": q["split"],
                    "answer_session_ids": q["evidence_session_ids"],
                },
                turns,
            )
        )
    return chats, sessions, cases


def equivalent_ids(items):
    """Secondary diagnostic only. A changed speaker, body or normalized time prevents equivalence."""
    first = {}
    aliases = {}
    for item in items:
        for session in item["sessions"]:
            turns = tuple(
                (t["speaker_role"], t["speaker_id"], t["text"].strip(), timestamp(t["timestamp"]))
                for t in session["turns"]
            )
            key = (timestamp(session["started_at"]), turns)
            sid = session["session_id"]
            aliases[sid] = first.setdefault(key, sid)
    return aliases
