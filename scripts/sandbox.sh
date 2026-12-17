#!/usr/bin/env bash
# Throwaway prq servers, built from the working tree. Never touches ~/.prq.
#
# Two modes, chosen by PRQ_SANDBOX or, if unset, by where this runs:
#   docker  a container with an in-memory database. The default on a person's
#           own machine, where a real prq may be running with real data.
#   local   a plain process on a random port with its database in a temp dir.
#           The default in a Claude Code cloud session (CLAUDE_CODE_REMOTE=true),
#           which is already a throwaway machine with no live queue to protect.
#
#   scripts/sandbox.sh up [--seed [--history]] [--github URL]
#                                     start one; prints name= and url=
#                                     (--history adds ~90 days of closed reviews;
#                                     --github syncs with a fake GitHub at URL,
#                                     local mode only, see scripts/browser.sh)
#   scripts/sandbox.sh sql NAME 'SQL'  read-only query against its database
#   scripts/sandbox.sh down [NAME]     remove one, or all of them
#   scripts/sandbox.sh mode            print docker or local
set -euo pipefail
cd "$(dirname "$0")/.."

IMAGE=prq-sandbox
LABEL=prq.sandbox

mode="${PRQ_SANDBOX:-}"
if [ -z "$mode" ]; then
  if [ "${CLAUDE_CODE_REMOTE:-}" = "true" ]; then mode=local; else mode=docker; fi
fi

if [ "${1:-}" = mode ]; then echo "$mode"; exit 0; fi

# The token a sandbox gives the fake GitHub (internal/fakegithub). Not a real token.
FAKE_GITHUB_TOKEN=prq-sandbox-fake-token

# Flags for up.
seed="" history="" github=""
if [ "${1:-}" = up ]; then
  shift
  while [ $# -gt 0 ]; do
    case "$1" in
      --seed) seed=1 ;;
      --history) history=1 ;;
      --github)
        github=${2:-}
        case "$github" in http://127.0.0.1:*|http://localhost:*) ;; *) echo "--github needs a local fake GitHub URL (http://127.0.0.1:PORT)" >&2; exit 2 ;; esac
        shift ;;
      *) echo "unknown flag for up: $1" >&2; exit 2 ;;
    esac
    shift
  done
  if [ -n "$history" ] && [ -z "$seed" ]; then echo "--history needs --seed" >&2; exit 2; fi
  if [ -n "$github" ] && [ "$mode" != local ]; then echo "--github needs local mode: PRQ_SANDBOX=local" >&2; exit 2; fi
  set -- up
fi

if [ "$mode" = local ]; then
  root="${TMPDIR:-/tmp}/prq-sandbox-$(id -u)"
  mkdir -p "$root"

  # Names are always prq-sandbox-<digits>-<digits>; refuse anything else so a
  # name can never glob or use .. to reach outside $root.
  check_name() {
    case "${1:-}" in
      prq-sandbox-*[!0-9-]*|prq-sandbox-|"") echo "bad sandbox name: ${1:-}" >&2; exit 2 ;;
      prq-sandbox-*) ;;
      *) echo "bad sandbox name: $1" >&2; exit 2 ;;
    esac
  }

  # Read-only SQL against a sandbox database; stands in for sqlite3 in the container.
  dbsql() { # dbsql <db> <sql>
    python3 -I - "$1" "$2" <<'PY'
import sqlite3, sys
con = sqlite3.connect("file:%s?mode=ro" % sys.argv[1], uri=True)
cur = con.execute(sys.argv[2])
if cur.description:
    cols = [d[0] for d in cur.description]
    rows = [["" if v is None else str(v) for v in r] for r in cur.fetchall()]
    w = [max(len(c), *(len(r[i]) for r in rows)) if rows else len(c) for i, c in enumerate(cols)]
    print("  ".join(c.ljust(w[i]) for i, c in enumerate(cols)))
    print("  ".join("-" * x for x in w))
    for r in rows:
        print("  ".join(v.ljust(w[i]) for i, v in enumerate(r)))
PY
  }

  case "${1:-}" in
    up)
      name="prq-sandbox-$(date +%s)-$$"
      dir="$root/$name"
      mkdir -p "$dir"
      # A failed up must not leave a server or directory behind.
      cleanup() { [ ! -f "$dir/pid" ] || kill "$(cat "$dir/pid")" 2>/dev/null || true; rm -rf "$dir"; }
      trap cleanup ERR
      CGO_ENABLED=0 go build -o "$dir/prq" .
      port=$(python3 -I -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])')
      url="http://127.0.0.1:$port"
      launch=(nohup)
      command -v setsid >/dev/null && launch=(setsid nohup)
      syncargs=() syncenv=()
      if [ -n "$github" ]; then
        # Sync is off until turned on (PUT /api/config), as for a real user.
        # The token comes from a command, as with gh auth token, so error
        # fixes show gh commands. An hour between syncs: tests run them.
        syncargs=(-github-token-cmd "echo $FAKE_GITHUB_TOKEN" -sync-interval 1h)
        syncenv=(PRQ_GITHUB_URL="$github")
      fi
      # Sandboxes never ask the real GitHub for a newer release.
      env PRQ_UPDATE_CHECK=off ${syncenv[@]+"${syncenv[@]}"} "${launch[@]}" "$dir/prq" -addr "127.0.0.1:$port" -db "$dir/prq.db" ${syncargs[@]+"${syncargs[@]}"} >"$dir/log" 2>&1 &
      echo $! >"$dir/pid"
      ok=""
      for _ in $(seq 1 50); do curl -sf "$url/api/health" >/dev/null && { ok=1; break; }; sleep 0.1; done
      if [ -z "$ok" ]; then echo "sandbox did not start:" >&2; tail -5 "$dir/log" >&2; cleanup; exit 1; fi
      if [ -n "$seed" ]; then
        ./scripts/seed.sh "$url" >/dev/null
        sqlfiles=(scripts/backdate.sql)
        [ -z "$history" ] || sqlfiles+=(scripts/seed-history.sql)
        python3 -I - "$dir/prq.db" "${sqlfiles[@]}" <<'PY'
import sqlite3, sys
con = sqlite3.connect(sys.argv[1])
for f in sys.argv[2:]:
    con.executescript(open(f).read())
con.commit()
PY
      fi
      trap - ERR
      echo "name=$name"
      echo "url=$url"
      ;;
    sql)
      check_name "$2"
      dbsql "$root/$2/prq.db" "$3"
      ;;
    down)
      # Only directories under $root that hold a pid file are sandboxes; a process
      # that is not recorded there is never signalled.
      if [ $# -ge 2 ]; then check_name "$2"; fi
      for dir in "$root"/${2:-prq-sandbox-*}; do
        [ -f "$dir/pid" ] || continue
        pid=$(cat "$dir/pid")
        # Only signal the pid if it still belongs to this sandbox's binary.
        if [ "$(ps -p "$pid" -o args= 2>/dev/null | cut -d' ' -f1)" = "$dir/prq" ]; then
          kill "$pid" 2>/dev/null || true
          for _ in $(seq 1 30); do kill -0 "$pid" 2>/dev/null || break; sleep 0.1; done
        fi
        rm -rf "$dir"
      done
      ;;
    *)
      sed -n '11,18p' "$0" | sed 's/^# *//'
      exit 2
      ;;
  esac
  exit 0
fi

docker info >/dev/null 2>&1 || { echo "Docker is not running. Start Docker Desktop and try again." >&2; exit 1; }

case "${1:-}" in
  up)
    docker build -q -f scripts/sandbox.Dockerfile -t "$IMAGE" . >/dev/null
    name="prq-sandbox-$(date +%s)-$$"
    docker run -d --rm --name "$name" --label "$LABEL" --tmpfs /data -p 127.0.0.1::7777 "$IMAGE" >/dev/null
    url="http://127.0.0.1:$(docker port "$name" 7777/tcp | head -1 | sed 's/.*://')"
    for _ in $(seq 1 50); do curl -sf "$url/api/health" >/dev/null && break; sleep 0.1; done
    if [ -n "$seed" ]; then
      ./scripts/seed.sh "$url" >/dev/null
      docker exec -i "$name" sqlite3 /data/prq.db <scripts/backdate.sql
      [ -z "$history" ] || docker exec -i "$name" sqlite3 /data/prq.db <scripts/seed-history.sql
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
    sed -n '11,18p' "$0" | sed 's/^# *//'
    exit 2
    ;;
esac
