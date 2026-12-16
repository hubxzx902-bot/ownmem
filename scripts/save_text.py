"""Save explicit stdin to the local Verblore library without any cloud API."""

import argparse
import json
import os
import sys
import urllib.request as http
from pathlib import Path

opts = argparse.ArgumentParser()
opts.add_argument("--source", default="手动保存")
opts.add_argument("--title", default="")
opts.add_argument("--project", default="")
opts.add_argument("--kind", choices=["开发", "研究", "日常"], default="研究")
opts.add_argument("--port", type=int, default=17836)
args = vars(opts.parse_args())
port = args.pop("port")
args["text"] = sys.stdin.read(1048577)
if not args["text"].strip() or len(args["text"].encode()) > 1048576:
    sys.exit("请先选择要保存的文字，单次最多 1 MB。")


class LocalOnly(http.HTTPRedirectHandler):
    def redirect_request(self, *_args):
        return None


opener = http.build_opener(http.ProxyHandler({}), LocalOnly())
url = f"http://127.0.0.1:{port}"
default = Path(__file__).resolve().parents[1] / ".local" / "verblore-client" / str(port) / "settings.json"
try:
    path = Path(os.environ.get("VERBLORE_ACCESS_FILE", default))
    if not path.is_file() or path.stat().st_mode & 0o077:
        raise ValueError()
    token = json.loads(path.read_text())["access_token"]
    if not isinstance(token, str) or not token.isascii() or not token.isprintable() or not 32 <= len(token) <= 256:
        raise ValueError()
except (OSError, ValueError, KeyError, TypeError):
    sys.exit("请用 VERBLORE_ACCESS_FILE 指定权限为 0600 的访问密钥文件。")
request = http.Request(
    url + "/api/memories",
    data=json.dumps(args, ensure_ascii=False).encode(),
    headers={"Content-Type": "application/json", "Authorization": "Bearer " + token},
)
try:
    saved = json.load(opener.open(request, timeout=10))
except (OSError, ValueError):
    sys.exit("保存失败，请先打开本机记忆库并检查来源参数。")
print("已有相同片段" if saved["skipped"] else "已保存", url + "/#" + saved["id"])
