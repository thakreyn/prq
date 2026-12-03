#!/usr/bin/env bash
# Fills a running prq server with sample PRs across three projects and moves
# some of them through every state, so each dashboard lane has data.
# Usage: scripts/seed.sh [base-url]   (default http://127.0.0.1:7777)
set -euo pipefail

BASE="${1:-http://127.0.0.1:7777}"

curl -sSf "$BASE/api/health" >/dev/null || { echo "prq is not running at $BASE" >&2; exit 1; }

# add <json> prints the new PR id.
add() {
  curl -sSf -X POST "$BASE/api/prs" -H 'Content-Type: application/json' -d "$1" \
    | sed -E 's/^\{"id":([0-9]+),.*/\1/'
}

# mv <id> <action> [note]
mv() {
  local body='{}'
  [ -n "${3:-}" ] && body="{\"note\": \"$3\"}"
  curl -sSf -X POST "$BASE/api/prs/$1/$2" -H 'Content-Type: application/json' -d "$body" >/dev/null
  echo "  PR $1: $2"
}

echo "Adding PRs"
p1=$(add '{"link":"https://github.com/acme/api/pull/481","title":"Add rate limiter to ingest","requester":"priya","project":"storefront","project_type":"client","tags":["backend","hotfix"],"priority":0,"note":"asked on Slack"}')
p2=$(add '{"link":"https://github.com/acme/api/pull/486","title":"Paginate order export","requester":"marco","project":"storefront","tags":["backend"],"priority":1}')
p3=$(add '{"link":"https://github.com/acme/web/pull/1203","title":"Search: group results by tag","requester":"lena","project":"storefront","tags":["frontend"],"priority":2}')
p4=$(add '{"link":"https://gitlab.com/acme/platform/billing/-/merge_requests/57","title":"Move cron jobs to Temporal","requester":"dev","project":"platform","project_type":"internal","tags":["infra"],"priority":1}')
p5=$(add '{"link":"https://gitlab.com/acme/platform/billing/-/merge_requests/61","title":"Bump Postgres driver","requester":"renovate","project":"platform","tags":["deps"],"priority":3}')
p6=$(add '{"link":"https://github.com/acme/infra/pull/88","title":"Terraform: split staging VPC","requester":"sam","project":"platform","tags":["infra"],"priority":2}')
p7=$(add '{"link":"https://bitbucket.org/acme/mobile/pull-requests/34","title":"Offline mode for wishlists","requester":"ana","project":"Storefront","tags":["mobile","Frontend"],"priority":2}')
p8=$(add '{"link":"https://github.com/me/dotfiles/pull/12","title":"Switch prompt to starship","requester":"me","project":"side","project_type":"personal","tags":["tooling"],"priority":3}')
p9=$(add '{"link":"https://github.com/me/prq/pull/3","title":"Add weekly digest","requester":"me","project":"side","tags":["backend"],"priority":2}')
p10=$(add '{"link":"https://github.com/acme/api/pull/470","title":"Legacy auth cleanup","requester":"omar","project":"storefront","tags":["backend","cleanup"],"priority":2}')
p11=$(add '{"link":"https://github.com/acme/web/pull/1190","title":"Dark mode tokens","requester":"lena","project":"storefront","tags":["frontend"],"priority":2}')

echo "Moving PRs"
mv "$p1" pick                                   # reviewing
mv "$p4" pick
mv "$p4" comment "2 blocking comments on retries" # waiting_on_author
mv "$p6" pick
mv "$p6" comment "needs a plan output"
mv "$p6" resume                                 # reviewing again
mv "$p10" pick
mv "$p10" done "LGTM"                           # done
mv "$p11" pick
mv "$p11" comment "contrast too low"
mv "$p11" resume
mv "$p11" done                                  # done after one round
mv "$p8" drop "not worth it"                    # dropped
mv "$p9" pick
mv "$p9" done
mv "$p9" reopen "regression found"              # back in the queue

curl -sSf -X PATCH "$BASE/api/prs/$p3" -H 'Content-Type: application/json' -d '{"priority":1,"note":"demo on Friday"}' >/dev/null
echo "  PR $p3: priority 2 -> 1"

echo "Summary"
curl -sSf "$BASE/api/summary"
