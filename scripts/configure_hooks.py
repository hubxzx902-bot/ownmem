"""Generate only this workspace's hook entries; never edit global settings or trust."""

import argparse
import json
import os
import shlex
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]


def definition(client, port):
    cmd = shlex.join(
        [str(ROOT / "bin/supersleep"), "-hook", client, "-workspace", str(ROOT), "-port", str(port)]
    )
    keys = [
        "SessionStart",
        "Stop",
        "PreInvocation" if client == "antigravity" else "UserPromptSubmit",
    ]
    handlers = {}
    for event in keys:
        spec = {"type": "command", "command": cmd, "timeout": 2}
        handlers[event] = [spec] if client == "antigravity" else [{"hooks": [spec]}]
    return handlers


def merge(client, port):
    folder = ".codex" if client == "codex" else ".agents"
    dst = ROOT / folder / "hooks.json"
    if dst.is_symlink() or dst.parent.is_symlink():
        raise RuntimeError("Refusing to follow a hook configuration symlink")
    data = json.loads(dst.read_text()) if dst.exists() else {}
    handlers = definition(client, port)
    if client == "codex":
        events = data.setdefault("hooks", {})
        for event, values in handlers.items():
            group = events.setdefault(event, [])
            if values[0] not in group:
                if any("supersleep -hook" in json.dumps(entry) for entry in group):
                    raise RuntimeError(
                        f"Existing SuperSleep hook differs in {dst}. Check before changing ports."
                    )
                group.extend(values)
    elif "supersleep" in data and data["supersleep"] != handlers:
        raise RuntimeError(
            f"Existing SuperSleep hook differs in {dst}. Check before changing ports."
        )
    else:
        data["supersleep"] = handlers
    if dst.exists() and data == json.loads(dst.read_text()):
        print("Unchanged", dst)
        return
    dst.parent.mkdir(mode=0o700, exist_ok=True)
    with tempfile.NamedTemporaryFile(dir=dst.parent, mode="w", delete=False) as tmp:
        json.dump(data, tmp, indent=2, ensure_ascii=False)
        tmp.write("\n")
    os.replace(tmp.name, dst)
    print("Configured", dst)


if __name__ == "__main__":
    cli = argparse.ArgumentParser()
    cli.add_argument("--port", type=int, default=17836)
    args = cli.parse_args()
    if not 1 <= args.port <= 65535 or not (ROOT / "bin/supersleep").is_file():
        cli.error("Build bin/supersleep and select a valid port first.")
    for client in ["codex", "antigravity"]:
        merge(client, args.port)
