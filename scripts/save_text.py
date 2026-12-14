"""Save explicit stdin to the local SuperSleep library without any cloud API."""

import argparse
import json
import sys
import urllib.request as http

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
request = http.Request(
    url + "/api/memories",
    data=json.dumps(args, ensure_ascii=False).encode(),
    headers={"Content-Type": "application/json"},
)
try:
    saved = json.load(opener.open(request, timeout=10))
except (OSError, ValueError):
    sys.exit("保存失败，请先打开本机记忆库并检查来源参数。")
print("已有相同片段" if saved["skipped"] else "已保存", url + "/#" + saved["id"])
