#!/usr/bin/env bash
# Throwaway prq servers in Docker. Each one builds from the working tree, has
# its own database in memory (tmpfs) and listens on a random port on
# 127.0.0.1. Removing the container deletes the data. Never touches ~/.prq.
#
#   scripts/sandbox.sh up [--seed]     start one; prints name= and url=
#   scripts/sandbox.sh sql NAME 'SQL'  read-only query against its database
#   scripts/sandbox.sh list            running sandboxes
#   scripts/sandbox.sh down [NAME]     remove one, or all of them
set -euo pipefail
cd "$(dirname "$0")/.."

IMAGE=prq-sandbox
LABEL=prq.sandbox

need_docker() {
  docker info >/dev/null 2>&1 || { echo "Docker is not running. Start Docker Desktop and try again." >&2; exit 1; }
}

# Only containers with our label, so down can never remove anything else.
ids() {
  local filters=(--filter "label=$LABEL")
  [ -n "${1:-}" ] && filters+=(--filter "name=$1")
  docker ps -aq "${filters[@]}"
}

cmd="${1:-}"
[ $# -gt 0 ] && shift

case "$cmd" in
  up)
    need_docker
    seed=0
    [ "${1:-}" = "--seed" ] && seed=1
    docker build -q -f scripts/sandbox.Dockerfile -t "$IMAGE" . >/dev/null
    name="prq-sandbox-$(date +%s)-$$"
    docker run -d --rm --name "$name" --label "$LABEL=1" --tmpfs /data \
      -p 127.0.0.1::7777 "$IMAGE" >/dev/null
    port=$(docker port "$name" 7777/tcp | head -1 | sed 's/.*://')
    url="http://127.0.0.1:$port"
    for _ in $(seq 1 50); do
      curl -sf "$url/api/health" >/dev/null && break
      sleep 0.1
    done
    if ! curl -sf "$url/api/health" >/dev/null; then
      docker logs "$name" >&2 || true
      docker rm -f "$name" >/dev/null 2>&1 || true
      echo "sandbox did not start" >&2
      exit 1
    fi
    if [ "$seed" = 1 ]; then
      ./scripts/seed.sh "$url" >/dev/null
      docker exec -i "$name" sqlite3 /data/prq.db < scripts/backdate.sql
    fi
    echo "name=$name"
    echo "url=$url"
    ;;
  sql)
    need_docker
    [ $# -eq 2 ] || { echo "usage: $0 sql NAME 'SQL'" >&2; exit 2; }
    docker exec "$1" sqlite3 -readonly -header -column /data/prq.db "$2"
    ;;
  list)
    need_docker
    docker ps --filter "label=$LABEL" --format '{{.Names}}  {{.Ports}}  up {{.RunningFor}}'
    ;;
  down)
    need_docker
    found=$(ids "${1:-}")
    if [ -n "$found" ]; then
      # shellcheck disable=SC2086
      docker rm -f $found >/dev/null
    fi
    echo "removed $(printf '%s' "$found" | grep -c . || true) sandbox(es)"
    ;;
  *)
    sed -n '2,10p' "$0" | sed 's/^# \{0,1\}//'
    exit 2
    ;;
esac
