#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ENV_FILE="${VERBLORE_CLOUD_ENV:-${OWNMEM_CLOUD_ENV:-$ROOT_DIR/.local/cloud.env}}"

usage() {
  cat <<'EOF'
Usage: scripts/cloud_ops.sh <command> [args...]

Commands:
  status                         Check remote containers, disk/memory, and HTTPS endpoints
  logs [service] [tail]          Tail remote container logs (default: verblore 50)
  deploy [--from-head] [service] Sync app source, rebuild & restart remote service (default: verblore)
  restart [service]              Restart remote service (default: verblore)
  backup                         Create an on-demand plaintext SQLite snapshot on the remote host
  ssh [cmd...]                   Run a remote command or open an interactive SSH shell

Configuration:
  Read from .local/cloud.env (git-ignored). See deploy/cloud/cloud.env.example.
EOF
}

if [[ "${1:-}" == "" || "${1:-}" == "-h" || "${1:-}" == "--help" ]]; then
  usage
  exit 0
fi

if [[ ! -f "$ENV_FILE" ]]; then
  echo "Missing cloud config: $ENV_FILE" >&2
  echo "Copy deploy/cloud/cloud.env.example to .local/cloud.env (chmod 600) and fill in your server details." >&2
  exit 1
fi

# shellcheck disable=SC1090
source "$ENV_FILE"

# Backward-compatible fallback to legacy OWNMEM_CLOUD_* variables.
VERBLORE_CLOUD_HOST="${VERBLORE_CLOUD_HOST:-${OWNMEM_CLOUD_HOST:-}}"
VERBLORE_CLOUD_USER="${VERBLORE_CLOUD_USER:-${OWNMEM_CLOUD_USER:-}}"
VERBLORE_CLOUD_SSH_KEY="${VERBLORE_CLOUD_SSH_KEY:-${OWNMEM_CLOUD_SSH_KEY:-}}"
VERBLORE_CLOUD_PORT="${VERBLORE_CLOUD_PORT:-${OWNMEM_CLOUD_PORT:-22}}"
VERBLORE_CLOUD_APP_DIR="${VERBLORE_CLOUD_APP_DIR:-${OWNMEM_CLOUD_APP_DIR:-/home/$VERBLORE_CLOUD_USER/verblore}}"
VERBLORE_CLOUD_COMPOSE_DIR="${VERBLORE_CLOUD_COMPOSE_DIR:-${OWNMEM_CLOUD_COMPOSE_DIR:-deploy/cloud}}"
VERBLORE_CLOUD_COMPOSE_FILES="${VERBLORE_CLOUD_COMPOSE_FILES:-${OWNMEM_CLOUD_COMPOSE_FILES:-compose.yaml}}"
VERBLORE_CLOUD_URL="${VERBLORE_CLOUD_URL:-${OWNMEM_CLOUD_URL:-}}"

: "${VERBLORE_CLOUD_HOST:?VERBLORE_CLOUD_HOST is required in $ENV_FILE}"
: "${VERBLORE_CLOUD_USER:?VERBLORE_CLOUD_USER is required in $ENV_FILE}"
: "${VERBLORE_CLOUD_SSH_KEY:?VERBLORE_CLOUD_SSH_KEY is required in $ENV_FILE}"

# Expand leading ~ in SSH key path.
SSH_KEY="${VERBLORE_CLOUD_SSH_KEY/#\~/$HOME}"
if [[ ! -f "$SSH_KEY" ]]; then
  echo "SSH key not found: $SSH_KEY" >&2
  exit 1
fi

REMOTE="${VERBLORE_CLOUD_USER}@${VERBLORE_CLOUD_HOST}"
SSH_OPTS=(-i "$SSH_KEY" -p "$VERBLORE_CLOUD_PORT" -o BatchMode=yes -o ConnectTimeout=10)

build_compose_flags() {
  local IFS=','
  local flags=""
  local f
  for f in $VERBLORE_CLOUD_COMPOSE_FILES; do
    f="${f#"${f%%[![:space:]]*}"}"
    f="${f%"${f##*[![:space:]]}"}"
    [[ -n "$f" ]] && flags+=" -f $(printf '%q' "$f")"
  done
  printf '%s' "$flags"
}

COMPOSE_FLAGS="$(build_compose_flags)"
REMOTE_COMPOSE_DIR="${VERBLORE_CLOUD_APP_DIR%/}/${VERBLORE_CLOUD_COMPOSE_DIR#/}"

remote_compose() {
  ssh "${SSH_OPTS[@]}" "$REMOTE" "cd $(printf '%q' "$REMOTE_COMPOSE_DIR") && docker compose${COMPOSE_FLAGS} $*"
}

check_endpoints() {
  if [[ -z "$VERBLORE_CLOUD_URL" ]]; then
    return 0
  fi
  local url="${VERBLORE_CLOUD_URL%/}"
  echo "=== HTTPS checks ($url) ==="
  printf "auth/status: "
  curl -fsS --max-time 10 "${url}/api/auth/status"
  echo ""
  local tmp
  tmp="$(mktemp)"
  trap 'rm -f "$tmp"' RETURN
  curl -fsS --max-time 10 "${url}/install.sh" -o "$tmp"
  sh -n "$tmp"
  echo "install.sh: HTTP 200 + POSIX sh syntax OK"
}

cmd="$1"
shift

case "$cmd" in
  status)
    echo "=== Containers ($REMOTE) ==="
    remote_compose 'ps --format "table {{.Name}}\t{{.Service}}\t{{.Status}}"'
    echo "=== Host resources ==="
    ssh "${SSH_OPTS[@]}" "$REMOTE" 'free -h | awk "NR<=2{print}"; df -h / /srv/verblore /srv/ownmem 2>/dev/null | awk "NR==1 || !seen[\$1]++"'
    check_endpoints
    ;;

  logs)
    service="${1:-verblore}"
    lines="${2:-50}"
    remote_compose "logs --tail=$(printf '%q' "$lines") $(printf '%q' "$service")"
    ;;

  restart)
    service="${1:-verblore}"
    remote_compose "restart $(printf '%q' "$service")"
    remote_compose 'ps --format "table {{.Name}}\t{{.Service}}\t{{.Status}}"'
    ;;

  backup)
    stamp="$(date -u +%Y%m%d-%H%M%S)"
    target="/data/backups/verblore-manual-${stamp}.sqlite"
    remote_compose "exec -T verblore /verblore -data /data -backup $(printf '%q' "$target")"
    remote_compose "exec -T verblore ls -lh /data/backups | tail -n 10"
    ;;

  deploy)
    from_head=0
    service="verblore"
    while [[ "$#" -gt 0 ]]; do
      case "$1" in
        --from-head) from_head=1; shift ;;
        *) service="$1"; shift ;;
      esac
    done

    src_dir="$ROOT_DIR"
    tmp_wt=""
    cleanup_wt() {
      if [[ -n "$tmp_wt" && -d "$tmp_wt" ]]; then
        git -C "$ROOT_DIR" worktree remove --force "$tmp_wt" >/dev/null 2>&1 || rm -rf "$tmp_wt"
      fi
    }
    trap cleanup_wt EXIT

    if [[ "$from_head" -eq 1 ]]; then
      tmp_wt="$(mktemp -d "${TMPDIR:-/tmp}/verblore-deploy-XXXXXX")"
      rm -rf "$tmp_wt"
      git -C "$ROOT_DIR" worktree add --detach "$tmp_wt" HEAD >/dev/null
      src_dir="$tmp_wt"
      echo "Deploying clean HEAD ($(git -C "$ROOT_DIR" rev-parse --short HEAD)) -> $REMOTE:$VERBLORE_CLOUD_APP_DIR"
    else
      echo "Deploying workspace source -> $REMOTE:$VERBLORE_CLOUD_APP_DIR"
    fi

    # Sync only application build inputs; never touch remote deploy/cloud/.env, overrides, or /srv/verblore/data.
    rsync -az --delete \
      -e "ssh -i $(printf '%q' "$SSH_KEY") -p ${VERBLORE_CLOUD_PORT} -o BatchMode=yes -o ConnectTimeout=10" \
      "$src_dir/cmd" \
      "$src_dir/internal" \
      "$src_dir/web" \
      "$src_dir/go.mod" \
      "$src_dir/go.sum" \
      "$src_dir/Dockerfile" \
      "${REMOTE}:${VERBLORE_CLOUD_APP_DIR%/}/"

    remote_compose "up -d --build $(printf '%q' "$service")"
    if [[ "$service" == "verblore" ]]; then
      if remote_compose "config --services" | grep -qx 'ollama'; then
        echo "Reattaching ollama to updated verblore network namespace..."
        remote_compose "up -d --force-recreate ollama"
      fi
    fi

    echo "Waiting for $service container health..."
    for _ in $(seq 1 30); do
      st="$(remote_compose "ps --format '{{.Status}}' $(printf '%q' "$service")" | head -n 1 || true)"
      echo "  status: ${st:-unknown}"
      if [[ "$st" == *"(healthy)"* ]]; then
        break
      fi
      sleep 2
    done
    check_endpoints
    ;;

  ssh)
    if [[ "$#" -eq 0 ]]; then
      exec ssh -i "$SSH_KEY" -p "$VERBLORE_CLOUD_PORT" "$REMOTE"
    else
      exec ssh "${SSH_OPTS[@]}" "$REMOTE" "$@"
    fi
    ;;

  *)
    echo "Unknown command: $cmd" >&2
    usage
    exit 1
    ;;
esac
