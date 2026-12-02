#!/usr/bin/env bash
# Starts a seeded sandbox and checks the built binary end to end: the
# dashboard files, the API docs, the seeded counts, a duplicate add, a write
# through the SQL endpoint, and pick-next. Removes the sandbox when done.
set -euo pipefail
cd "$(dirname "$0")/.."

out=$(scripts/sandbox.sh up --seed)
name=$(printf '%s\n' "$out" | sed -n 's/^name=//p')
url=$(printf '%s\n' "$out" | sed -n 's/^url=//p')
trap 'scripts/sandbox.sh down "$name" >/dev/null' EXIT

fails=0
check() { # check <what> <expected> <actual>
  if [ "$2" = "$3" ]; then
    echo "  ok    $1"
  else
    echo "  FAIL  $1: expected $2, got $3"
    fails=$((fails + 1))
  fi
}
code() { curl -s -o /dev/null -w '%{http_code}' "$@"; }

check "GET / status" 200 "$(code "$url/")"
check "dashboard has #greeting" 1 "$(curl -s "$url/" | grep -c 'id="greeting"')"
check "GET /app.js status" 200 "$(code "$url/app.js")"
check "GET /app.css status" 200 "$(code "$url/app.css")"
check "API docs are markdown" "text/markdown; charset=utf-8" \
  "$(curl -s -o /dev/null -w '%{content_type}' "$url/api/docs")"

summary=$(curl -s "$url/api/summary")
check "seeded queued" 5 "$(jq .queued <<<"$summary")"
check "seeded reviewing" 2 "$(jq .reviewing <<<"$summary")"
check "seeded waiting_on_author" 1 "$(jq .waiting_on_author <<<"$summary")"
check "seeded done this week" 2 "$(jq .done_this_week <<<"$summary")"

check "duplicate link is 409" 409 "$(code -X POST "$url/api/prs" -H 'Content-Type: application/json' \
  -d '{"link":"https://github.com/acme/api/pull/486"}')"
check "SQL endpoint rejects writes" 400 "$(code -X POST "$url/api/query" -H 'Content-Type: application/json' \
  -d '{"sql":"DELETE FROM prs"}')"
check "rows still there after the write attempt" 11 \
  "$(curl -s -X POST "$url/api/query" -H 'Content-Type: application/json' \
     -d '{"sql":"SELECT count(*) AS n FROM prs"}' | jq '.rows[0][0]')"

check "pick-next status" 200 "$(code -X POST "$url/api/prs/pick-next")"
check "reviewing after pick-next" 3 "$(curl -s "$url/api/summary" | jq .reviewing)"

# down must only remove labelled sandboxes. A container named like one but
# without the label has to survive. (Not "down" with no name: that would
# also remove sandboxes other agents are using.)
decoy="prq-sandbox-decoy-$$"
docker run -d --rm --name "$decoy" --entrypoint sleep prq-sandbox 60 >/dev/null
scripts/sandbox.sh down "$decoy" >/dev/null
scripts/sandbox.sh down "$name" >/dev/null
check "down leaves unlabelled containers alone" 1 "$(docker ps -q --filter "name=$decoy" | grep -c .)"
docker rm -f "$decoy" >/dev/null

[ "$fails" = 0 ] || { echo "$fails smoke check(s) failed"; exit 1; }
