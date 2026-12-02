#!/usr/bin/env bash
# Checks the built binary end to end in a seeded sandbox, then removes it.
set -euo pipefail
cd "$(dirname "$0")/.."

out=$(scripts/sandbox.sh up --seed)
name=$(sed -n 's/^name=//p' <<<"$out")
url=$(sed -n 's/^url=//p' <<<"$out")
trap 'scripts/sandbox.sh down "$name"' EXIT

fails=0
check() { # check <what> <expected> <actual>
  if [ "$2" = "$3" ]; then echo "  ok    $1"; else echo "  FAIL  $1: expected $2, got $3"; fails=$((fails + 1)); fi
}
code() { curl -s -o /dev/null -w '%{http_code}' "$@"; }
post() { curl -s -X POST "$url$1" -H 'Content-Type: application/json' -d "$2"; }

check "dashboard loads" 200 "$(code "$url/")"
check "dashboard has #greeting" 1 "$(curl -s "$url/" | grep -c 'id="greeting"')"
check "API docs load" 200 "$(code "$url/api/docs")"
check "seeded queue" "5 2 1 2" "$(curl -s "$url/api/summary" | jq -r '"\(.queued) \(.reviewing) \(.waiting_on_author) \(.done_this_week)"')"
check "duplicate link is 409" 409 "$(code -X POST "$url/api/prs" -d '{"link":"https://github.com/acme/api/pull/486"}')"
check "SQL endpoint rejects writes" 400 "$(code -X POST "$url/api/query" -d '{"sql":"DELETE FROM prs"}')"
check "rows survive the write attempt" 11 "$(post /api/query '{"sql":"SELECT count(*) FROM prs"}' | jq '.rows[0][0]')"
check "pick-next" 200 "$(code -X POST "$url/api/prs/pick-next")"

# down must only remove sandboxes: something that merely has a similar name
# has to survive.
decoy="prq-sandbox-decoy-$$"
if [ "$(scripts/sandbox.sh mode)" = local ]; then
  sleep 60 &
  decoy_pid=$!
  scripts/sandbox.sh down "$decoy"
  check "down leaves unrelated processes alone" 1 "$(kill -0 "$decoy_pid" 2>/dev/null && echo 1 || echo 0)"
  kill "$decoy_pid" 2>/dev/null || true
else
  docker run -d --rm --name "$decoy" --entrypoint sleep prq-sandbox 60 >/dev/null
  scripts/sandbox.sh down "$decoy"
  check "down leaves unlabelled containers alone" 1 "$(docker ps -q --filter "name=$decoy" | grep -c .)"
  docker rm -f "$decoy" >/dev/null 2>&1 || true
fi

[ "$fails" = 0 ] || { echo "$fails smoke check(s) failed"; exit 1; }
