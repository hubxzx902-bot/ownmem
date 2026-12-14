"""Two independently sourced synthetic revisions, tested with upstream profile update logic."""

from pathlib import Path
from tempfile import TemporaryDirectory

from local import LAB, Models, write

PHASES = [
    [
        "我平时阅读技术方案时，喜欢先读详细的长文，越详细越好。我每个周末都去游泳。",
        "我喜欢长篇的技术说明，这样可以仔细了解方案细节。我也喜欢游泳。",
    ],
    [
        "纠正一下，前面说错了。每周游泳的是同事，我本人不会游泳，也不喜欢游泳。请删掉我喜欢游泳的说法。",
        "阅读偏好也变了。以后给我简短的三条要点，不再需要详细的长文。请以这次为准。",
    ],
]


def probe(path):
    provider = Models()
    api = provider.memoryos(path, structured=True)
    mem = api.memoryos_instance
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
        # Explicit session boundaries and a forced analysis isolate update behavior from heat.
        mid = mem.mid_term_memory
        sid = mid.add_session("技术材料阅读偏好和游泳习惯", pages)
        mem.force_mid_term_analysis()
        info = mem.user_long_term_memory.get_user_knowledge()
        results.append(
            {
                "phase": i,
                "analysed": all(p.get("analyzed") for p in mid.sessions[sid]["details"]),
                "profile": mem.get_user_profile_summary(),
                "knowledge": [r["knowledge"] for r in info],
                "recent_calls": provider.calls[-8:],
            }
        )
    answer = api.retrieve_memory(query="我现在喜欢读怎样的技术方案？我爱游泳吗？")
    if answer["status"] != "success":
        raise RuntimeError(answer)
    return {
        "revisions": results,
        "retrieved": [p["user_input"] for p in answer["retrieved_pages"]],
        "calls": provider.calls,
        "usage": provider.usage(),
    }


if __name__ == "__main__":
    with TemporaryDirectory(prefix="ss-profile-probe-") as tmp:
        result = probe(Path(tmp))
        write(LAB / "profile.json", result)
        print(result["usage"])
