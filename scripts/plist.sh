#!/usr/bin/env bash
# Writes the launchd plist for prq to the given path, from launchd/com.prq.plist.
#
#   scripts/plist.sh ~/Library/LaunchAgents/com.prq.plist
#
# Reads HOME and, optionally, PRQ_NAME from the environment. Both are
# XML-escaped and never pass through sed or the shell, so any name is safe.
# Without PRQ_NAME the -name argument is left out. The file is written to a
# temp file first, so a failure never leaves a broken plist behind.
set -euo pipefail

out=${1:?usage: scripts/plist.sh OUTPUT}
tmpl="$(dirname "$0")/../launchd/com.prq.plist"
name=${PRQ_NAME:-}

if [[ $name == *[[:cntrl:]]* ]]; then
  echo "PRQ_NAME must not contain control characters or newlines" >&2
  exit 1
fi

tmp=$(mktemp "$out.XXXXXX")
trap 'rm -f "$tmp"' EXIT

PLIST_HOME=$HOME PLIST_NAME=$name awk '
  function esc(s) {
    gsub(/&/, "\\&amp;", s); gsub(/</, "\\&lt;", s); gsub(/>/, "\\&gt;", s)
    return s
  }
  # Replace every key in line with val, without regex or "&" surprises.
  function put(line, key, val,   i, out) {
    out = ""
    while ((i = index(line, key)) > 0) {
      out = out substr(line, 1, i - 1) val
      line = substr(line, i + length(key))
    }
    return out line
  }
  BEGIN { home = esc(ENVIRON["PLIST_HOME"]); name = esc(ENVIRON["PLIST_NAME"]) }
  name == "" && (/<string>-name<\/string>/ || /__NAME__/) { next }
  { print put(put($0, "__HOME__", home), "__NAME__", name) }
' "$tmpl" >"$tmp"

mv "$tmp" "$out"
trap - EXIT
