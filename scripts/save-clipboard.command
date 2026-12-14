#!/bin/sh
# Reads exactly once when you launch it. No clipboard monitor.
set -eu
pbpaste | python3 "$(dirname "$0")/save_text.py" --source "${MEMORY_SOURCE:-手动保存}"
