#!/usr/bin/env bash
# Runs every check in order and stops at the first failure:
# gofmt, go vet, go test (including the end-to-end tests in e2e/), build,
# a smoke test against a sandbox, then the browser tests where Chromium is
# available (scripts/browser.sh; skipped with a message where it is not).
set -euo pipefail
cd "$(dirname "$0")/.."

log=$(mktemp)
trap 'rm -f "$log"' EXIT

step() { # step <name> <command...>
  local name=$1 start=$SECONDS
  shift
  if "$@" >"$log" 2>&1; then
    echo "PASS  $name ($((SECONDS - start))s)"
  else
    echo "FAIL  $name ($((SECONDS - start))s)"
    cat "$log"
    exit 1
  fi
}

gofmt_clean() {
  local out
  out=$(gofmt -l .)
  [ -z "$out" ] || { echo "not gofmt'd:"; echo "$out"; return 1; }
}

step gofmt gofmt_clean
step vet go vet ./...
step test go test -count=1 ./...
step build env CGO_ENABLED=0 go build -o bin/prq .
step smoke scripts/smoke.sh

# The browser tests print SKIP and pass where node, Playwright or Chromium
# are missing; show that instead of PASS.
start=$SECONDS
if scripts/browser.sh >"$log" 2>&1; then
  if grep -q '^SKIP' "$log"; then echo "SKIP  browser ($(sed -n 's/^SKIP browser tests: //p' "$log"))"
  else echo "PASS  browser ($((SECONDS - start))s)"; fi
else
  echo "FAIL  browser ($((SECONDS - start))s)"
  cat "$log"
  exit 1
fi
