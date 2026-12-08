#!/usr/bin/env bash
# Browser tests of the dashboard's GitHub sync icon and popover, with
# Playwright and Chromium, against a sandbox that syncs with a fake GitHub
# (internal/fakegithub). Nothing talks to the real GitHub.
#
#   scripts/browser.sh
#
# Needs node with the playwright package and its Chromium (preinstalled in
# Claude Code cloud sessions). Where they are missing it prints SKIP and
# exits 0, unless PRQ_BROWSER=required. No npm install is ever run: set
# NODE_PATH to a directory holding playwright to use your own.
#
# Always runs the sandbox as a local process (PRQ_SANDBOX=local) on a random
# port with a temp database, so it never touches ~/.prq or port 7777, with
# or without Docker.
set -euo pipefail
cd "$(dirname "$0")/.."

skip() {
  if [ "${PRQ_BROWSER:-}" = required ]; then echo "browser tests required but $*" >&2; exit 1; fi
  echo "SKIP browser tests: $*"
  exit 0
}
command -v node >/dev/null || skip "node not found"
node -e "require('playwright')" >/dev/null 2>&1 || skip "the playwright package is not installed for node (set NODE_PATH)"
node -e "
  require('playwright').chromium.launch().then(b => b.close()).catch(() => process.exit(1))
" >/dev/null 2>&1 || skip "Playwright's Chromium is not installed"

export PRQ_SANDBOX=local
work=$(mktemp -d)
sandbox="" fake_pid=""
cleanup() {
  [ -z "$sandbox" ] || scripts/sandbox.sh down "$sandbox" >/dev/null 2>&1 || true
  [ -z "$fake_pid" ] || kill "$fake_pid" 2>/dev/null || true
  rm -rf "$work"
}
trap cleanup EXIT

CGO_ENABLED=0 go build -o "$work/fakegithub" ./internal/fakegithub/cmd/fakegithub
"$work/fakegithub" -token prq-sandbox-fake-token >"$work/fake.out" 2>&1 &
fake_pid=$!
gh_url=""
for _ in $(seq 1 50); do
  gh_url=$(sed -n 's/^url=//p' "$work/fake.out")
  [ -n "$gh_url" ] && break
  sleep 0.1
done
[ -n "$gh_url" ] || { echo "fake GitHub did not start:" >&2; cat "$work/fake.out" >&2; exit 1; }

out=$(scripts/sandbox.sh up --seed --github "$gh_url")
sandbox=$(sed -n 's/^name=//p' <<<"$out")
url=$(sed -n 's/^url=//p' <<<"$out")

node scripts/browser.js "$url" "$gh_url"
