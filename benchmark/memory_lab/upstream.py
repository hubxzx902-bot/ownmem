"""Control for local provider effects: retain upstream OpenAIClient and its output cleanup."""

import time

from isolated_wiki import daemon_for
from local import LAB, Models, write
from profile_probe import PHASES
from recall import fixtures, timed


def instrument(models, store, port):
    api = models.memoryos(store, short_term_capacity=2, mid_term_heat_threshold=7.0)
    engine = api.memoryos_instance
    # Retain the real client method and stock request parameters/parse behavior.
    import utils

    client = utils.OpenAIClient(api_key="local-only", base_url=f"http://127.0.0.1:{port}/v1")
    engine.client = client
    engine.updater.client = client
    engine.mid_term_memory.client = client
    completions = client.client.chat.completions
    real = completions.create

    def measured(**params):
        before = time.perf_counter()
        answer = real(**params)
        prompt = params["messages"][0]["content"]
        op = next(
            (
                k.removesuffix("_SYSTEM_PROMPT").lower()
                for k, v in vars(utils.prompts).items()
                if k.endswith("_SYSTEM_PROMPT") and v == prompt
            ),
            "other",
        )
        text = answer.choices[0].message.content or ""
        messages = {
            "op": op,
            "n": 1,
            "prompt": answer.usage.prompt_tokens,
            "output": answer.usage.completion_tokens,
            "reason": answer.choices[0].finish_reason,
            "nonempty": bool(utils.clean_reasoning_model_output(text).strip()),
            "ms": round((time.perf_counter() - before) * 1000, 2),
        }
        models.calls.append(messages)
        return answer

    completions.create = measured
    return api


def run():
    out = LAB / "sdk"
    out.mkdir(mode=0o700, exist_ok=False)
    models = Models()
    records, qs = fixtures("topics")
    with daemon_for(out, 8192) as port:
        api = instrument(models, out / "topics", port)
        writes = []
        for i, (name, triple) in enumerate(records):
            _, ms = timed(api.add_memory, *triple)
            writes.append(ms)
            write(out / "calls.json", models.calls)
            print("added", i + 1, ms, flush=True)
        usage = models.usage()
        by_text = {triple[0]: name for name, triple in records}
        rows = []
        for q in qs:
            reply, ms = timed(api.retrieve_memory, q["question"], max_results=5)
            ranked = [by_text[p["user_input"]] for p in reply["retrieved_pages"]]
            rows.append(
                {
                    "id": q["question_id"],
                    "group": q["question_type"],
                    "ms": ms,
                    "ranked": ranked,
                    "gold": q["answer_session_ids"],
                }
            )
        write(
            out / "topics.json",
            {
                "usage": usage,
                "rows": rows,
                "writes_ms": writes,
                "segments": len(api.memoryos_instance.mid_term_memory.sessions),
            },
        )
        start = len(models.calls)
        api = instrument(models, out / "evolution", port)
        engine = api.memoryos_instance
        results = []
        for i, texts in enumerate(PHASES, 1):
            pages = [
                {
                    "user_input": x,
                    "agent_response": "了解。",
                    "timestamp": f"2026-0{i}-0{k} 09:00:00",
                    "meta_info": None,
                }
                for k, x in enumerate(texts, 1)
            ]
            engine.mid_term_memory.add_session("技术材料阅读偏好和游泳习惯", pages)
            engine.force_mid_term_analysis()
            results.append(
                {
                    "profile": engine.get_user_profile_summary(),
                    "facts": [
                        item["knowledge"] for item in engine.user_long_term_memory.get_user_knowledge()
                    ],
                }
            )
        write(
            out / "evolution.json",
            {"revisions": results, "usage": models.usage(start), "calls": models.calls[start:]},
        )
        print(usage, models.usage(start), flush=True)


if __name__ == "__main__":
    run()
