#!/usr/bin/env bash
# Runs every check in order and stops at the first failure:
# gofmt, go vet, go test, build, then a smoke test against a Docker sandbox.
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
