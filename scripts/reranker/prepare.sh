#!/bin/sh
# Only this explicit preparation step uses the network. No library path is needed.
set -eu
umask 077
cd "$(dirname "$0")/../.."
root=.local/reranker
mkdir -p "$root/model"
export UV_CACHE_DIR="$root/cache"
if [ ! -x "$root/venv/bin/python" ]; then
    uv venv --python 3.12 "$root/venv"
fi
uv pip install --python "$root/venv/bin/python" --only-binary :all: -r scripts/reranker/requirements.txt
revision=e61197ed45024b0ed8a2d74b80b4d909f1255473
fetch() {
    file="$root/model/$1"
    if [ -f "$file" ] && printf '%s  %s\n' "$2" "$file" | shasum -a 256 -c - >/dev/null; then
        return
    fi
    curl -fSL --proto '=https' --retry 3 --connect-timeout 20 \
        "https://huggingface.co/Qwen/Qwen3-Reranker-0.6B/resolve/$revision/$1" -o "$file.part"
    printf '%s  %s\n' "$2" "$file.part" | shasum -a 256 -c -
    mv "$file.part" "$file"
}
fetch config.json d479c427a9ca5295218063d4f9aca4f297ab4ac27487cca7af42c84643d51ef0
fetch chat_template.jinja 6f682162495ec5b39fd9005c01b6aa2a74669379fe967039f1e2cbbe8752369d
fetch tokenizer.json aeb13307a71acd8fe81861d94ad54ab689df773318809eed3cbe794b4492dae4
fetch model.safetensors 27cd75a405b9c1b46b59abfd88aaa209e6fed2a1972cde9b70e7659537c5e65b
