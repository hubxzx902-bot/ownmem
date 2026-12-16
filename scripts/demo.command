#!/bin/sh
# Launch the local experience without touching the default database or global configuration.
set -eu
cd "$(dirname "$0")/.."
port="${DEMO_PORT:-17836}"
dir="${DEMO_DATA:-.local/demo}"
if [ -z "${DEMO_DATA:-}" ] && [ -f .local/experience/memories.sqlite ]; then
  dir=.local/experience
  echo "已选择本机已有的个人体验库，包含私人对话。"
fi
url="http://127.0.0.1:$port"
ollama_url="${DEMO_OLLAMA:-http://127.0.0.1:11478}"
if curl --noproxy '*' -sS --max-time 2 "$url/api/status" >/dev/null 2>&1; then
  echo "端口 $port 上已有服务，不写入任何数据。$url"
  if [ "$(uname -s)" = Darwin ] && [ -z "${NO_OPEN:-}" ]; then open "$url"; fi
  exit 0
fi
if [ ! -x ./bin/verblore ]; then make build; fi
mkdir -p "$dir"
fresh=0
if [ ! -e "$dir/memories.sqlite" ] && [ "$dir" != .local/experience ]; then fresh=1; fi
service=''
model=''
cleanup() {
  if [ -n "$service" ]; then kill "$service" 2>/dev/null || true; fi
  if [ -n "$model" ]; then kill "$model" 2>/dev/null || true; fi
}
trap cleanup EXIT
trap 'exit 0' INT TERM
if command -v ollama >/dev/null && [ "$ollama_url" = "http://127.0.0.1:11478" ] &&
    ! curl --noproxy '*' -fsS --max-time 2 "$ollama_url/api/tags" >/dev/null 2>&1; then
  OLLAMA_NO_CLOUD=1 OLLAMA_HOST=127.0.0.1:11478 ollama serve >"$dir/ollama.log" 2>&1 &
  model=$!
fi
./bin/verblore -port "$port" -data "$dir" -ollama "$ollama_url" &
service=$!
i=0
until curl --noproxy '*' -fsS --max-time 2 "$url/api/auth/status" >/dev/null 2>&1; do
  kill -0 "$service"
  i=$((i+1))
  if [ "$i" -gt 80 ]; then echo "服务启动超时"; exit 1; fi
  sleep .1
done
kill -0 "$service"
if [ "$fresh" -eq 1 ]; then
  python3 - "$dir/auth/settings.json" <<'PY' | curl --noproxy '*' -fsS -X POST "$url/api/import?project=Demo" -H @- -H 'Content-Type: application/octet-stream' --data-binary @examples/conversations.json
import json,sys
with open(sys.argv[1]) as f:
    print("Authorization: Bearer " + json.load(f)["access_token"])
PY
fi
echo "首次注册时选择密钥文件 $dir/auth/settings.json"
echo "演示数据保存在 ${dir}。打开 $url ，按 Ctrl+C 停止。"
if [ "$(uname -s)" = Darwin ] && [ -z "${NO_OPEN:-}" ]; then open "$url"; fi
wait "$service"
