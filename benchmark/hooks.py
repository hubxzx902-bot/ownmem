"""Replay synthetic CLI events in a temporary workspace. No real hook is installed or enabled."""

import argparse
import json
import os
import subprocess
import tempfile
import time
from pathlib import Path

from isolated import ARTIFACTS, file_hash, frozen_binary, service
from metrics import summary
from validation import cases, corpus


def payload(client, root, session, query):
    if client == "codex":
        return {
            "hook_event_name": "UserPromptSubmit",
            "session_id": session,
            "cwd": str(root),
            "prompt": query,
        }
    return {
        "hookEventName": "PreInvocation",
        "conversationId": session,
        "rootConversationId": session,
        "lastUserInput": query,
        "workspacePaths": [str(root)],
        "invocationNum": 0,
    }


def replay(binary, folder):
    root = Path(folder).resolve() / "中文测试工作区"
    root.mkdir()
    env = {"HOME": folder, "PATH": os.environ["PATH"]}
    subprocess.run(
        [binary, "-workspace", root, "-bind-project", "Validation", "-data", folder],
        env=env,
        cwd=root,
        check=True,
    )
    with service(binary, folder) as app:
        env["VERBLORE_ACCESS_FILE"] = str(Path(folder) / "auth" / "settings.json")
        facts = corpus(app)
        port = app.base.split(":")[-1]
        for client in ("codex", "antigravity"):
            cmd = [binary, "-hook", client, "-workspace", root, "-port", port]
            for idx, (group, topic, query) in enumerate(cases()):
                request = json.dumps(payload(client, root, f"zh-probe-{idx}", query))
                start = time.perf_counter()
                result = subprocess.run(
                    cmd,
                    env=env,
                    cwd=root,
                    input=request,
                    text=True,
                    capture_output=True,
                    check=True,
                    timeout=5,
                )
                ms = round(1000 * (time.perf_counter() - start), 3)
                obj = json.loads(result.stdout)
                text = ""
                if obj:
                    if client == "codex":
                        text = obj["hookSpecificOutput"]["additionalContext"]
                    else:
                        text = obj["injectSteps"][0]["systemMessage"]["systemMessage"]
                    again = subprocess.run(
                        cmd,
                        env=env,
                        cwd=root,
                        input=request,
                        text=True,
                        capture_output=True,
                        check=True,
                        timeout=5,
                    )
                    if json.loads(again.stdout):
                        raise RuntimeError(f"{client} 重复注入同一会话 {query}")
                value = {"nonempty": int(bool(text))}
                if topic:
                    value["contains"] = int(facts[topic]["id"] in text)
                yield {"group": f"{client}_{group}", "query": query, "metrics": value, "ms": ms}


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--binary", type=Path)
    args = parser.parse_args()
    with frozen_binary(args.binary) as binary, tempfile.TemporaryDirectory(prefix="ss-hook-") as folder:
        sha = file_hash(binary)
        rows = list(replay(binary, folder))
    scores = {k: summary([r for r in rows if r["group"] == k]) for k in sorted({r["group"] for r in rows})}
    path = ARTIFACTS / "runs" / f"hooks-{sha[:10]}.json"
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(
        json.dumps({"binary": sha, "rows": rows, "scores": scores}, ensure_ascii=False, indent=2) + "\n"
    )
    for name, stats in scores.items():
        print(name, stats)
    print(path)


if __name__ == "__main__":
    main()
