"""Generate only this workspace's hook entries; never edit global settings or trust."""

import argparse
import json
import os
import shlex
import subprocess
import tempfile
from pathlib import Path
from urllib.parse import urlparse

ROOT = Path(__file__).resolve().parents[1]
BIN_PATH = ROOT / ("bin/verblore.exe" if os.name == "nt" else "bin/verblore")


def target_args(port, server):
    if server:
        u = urlparse(server.strip())
        if u.scheme != "https" or not u.netloc or u.path not in ("", "/"):
            raise RuntimeError("Remote --server must be an https://<host> origin")
        return ["-server", f"{u.scheme}://{u.netloc}"]
    if not 1 <= port <= 65535:
        raise RuntimeError("Select a valid --port (1-65535)")
    return ["-port", str(port)]


def format_command(parts):
    if os.name == "nt":
        return subprocess.list2cmdline(parts)
    return shlex.join(parts)


def definition(client, target, include_stop=True, timeout=2):
    cmd = format_command(
        [str(BIN_PATH), "-hook", client, "-workspace", str(ROOT), *target]
    )
    keys = ["SessionStart"]
    if include_stop:
        keys.append("Stop")
    keys.append("PreInvocation" if client == "antigravity" else "UserPromptSubmit")
    handlers = {}
    for event in keys:
        spec = {"type": "command", "command": cmd, "timeout": timeout}
        handlers[event] = [spec] if client == "antigravity" else [{"hooks": [spec]}]
    return handlers


def merge(client, target, replace=False, include_stop=True, timeout=2):
    folder = ".codex" if client == "codex" else ".agents"
    dst = ROOT / folder / "hooks.json"
    if dst.is_symlink() or dst.parent.is_symlink():
        raise RuntimeError("Refusing to follow a hook configuration symlink")
    data = json.loads(dst.read_text()) if dst.exists() else {}
    handlers = definition(client, target, include_stop=include_stop, timeout=timeout)
    if client == "codex":
        events = data.setdefault("hooks", {})
        if replace:
            for event in list(events.keys()):
                filtered = [
                    entry
                    for entry in events[event]
                    if "verblore -hook" not in json.dumps(entry)
                ]
                if filtered:
                    events[event] = filtered
                else:
                    del events[event]
        for event, values in handlers.items():
            group = events.setdefault(event, [])
            if values[0] not in group:
                if any("verblore -hook" in json.dumps(entry) for entry in group):
                    raise RuntimeError(
                        f"Existing Verblore hook differs in {dst}. Pass --replace to switch targets."
                    )
                group.extend(values)
    elif "verblore" in data and data["verblore"] != handlers and not replace:
        raise RuntimeError(
            f"Existing Verblore hook differs in {dst}. Pass --replace to switch targets."
        )
    else:
        data["verblore"] = handlers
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
    cli.add_argument("--server", default="", help="Remote https:// Verblore origin")
    cli.add_argument("--replace", action="store_true", help="Replace existing Verblore hook target")
    cli.add_argument("--no-stop", action="store_true", help="Omit local Stop hook (recommended when using cloud -sync)")
    args = cli.parse_args()
    if not BIN_PATH.is_file():
        cli.error(f"Build {BIN_PATH} first.")
    try:
        targs = target_args(args.port, args.server)
    except RuntimeError as exc:
        cli.error(str(exc))
    timeout = 3 if args.server else 2
    for client in ["codex", "antigravity"]:
        merge(client, targs, replace=args.replace, include_stop=not args.no_stop, timeout=timeout)
