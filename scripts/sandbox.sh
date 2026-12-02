#!/usr/bin/env bash
# Throwaway prq servers in Docker, built from the working tree. The database
# lives in memory inside the container, so down deletes it. Never touches ~/.prq.
#
#   scripts/sandbox.sh up [--seed]     start one; prints name= and url=
#   scripts/sandbox.sh sql NAME 'SQL'  read-only query against its database
#   scripts/sandbox.sh down [NAME]     remove one, or all of them
set -euo pipefail
cd "$(dirname "$0")/.."

IMAGE=prq-sandbox
LABEL=prq.sandbox

docker info >/dev/null 2>&1 || { echo "Docker is not running. Start Docker Desktop and try again." >&2; exit 1; }

case "${1:-}" in
  up)
    docker build -q -f scripts/sandbox.Dockerfile -t "$IMAGE" . >/dev/null
    name="prq-sandbox-$(date +%s)-$$"
    docker run -d --rm --name "$name" --label "$LABEL" --tmpfs /data -p 127.0.0.1::7777 "$IMAGE" >/dev/null
    url="http://127.0.0.1:$(docker port "$name" 7777/tcp | head -1 | sed 's/.*://')"
    for _ in $(seq 1 50); do curl -sf "$url/api/health" >/dev/null && break; sleep 0.1; done
    if [ "${2:-}" = "--seed" ]; then
      ./scripts/seed.sh "$url" >/dev/null
      docker exec -i "$name" sqlite3 /data/prq.db <scripts/backdate.sql
    fi
    echo "name=$name"
    echo "url=$url"
    ;;
  sql)
    docker exec "$2" sqlite3 -readonly -header -column /data/prq.db "$3"
    ;;
  down)
    # The label filter keeps down from removing containers that are not sandboxes.
    filters=(--filter "label=$LABEL")
    [ -n "${2:-}" ] && filters+=(--filter "name=$2")
    ids=$(docker ps -aq "${filters[@]}")
    # shellcheck disable=SC2086
    [ -z "$ids" ] || docker rm -f $ids >/dev/null
    ;;
  *)
    sed -n '5,7p' "$0" | sed 's/^# *//'
    exit 2
    ;;
esac
