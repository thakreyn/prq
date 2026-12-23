#!/usr/bin/env bash
# Writes the launchd plist for prq to the given path, from launchd/com.prq.plist.
#
#   scripts/plist.sh ~/Library/LaunchAgents/com.prq.plist
#
# Reads HOME and, optionally, PRQ_NAME and PRQ_UPDATE_CHECK from the
# environment. PRQ_UPDATE_CHECK=off is recorded as an environment variable for
# launchd, so prq never checks for a new release. Not as the
# -update-check=false flag: versions before the update check would exit on
# a flag they don't know, which breaks rolling back by replacing the binary. Both are
# XML-escaped and never pass through sed or the shell, so any name is safe.
# Without PRQ_NAME the -name argument is left out. The file is written to a
# temp file first, so a failure never leaves a broken plist behind.
#
# launchd starts prq with no PATH, so `gh` would not be found for GitHub sync.
# The absolute path of gh found now is recorded as -github-token-cmd. Without
# gh the argument is left out, and prq sync check explains what to do.
# No token is ever written here: the plist is world-readable (0644).
set -euo pipefail

out=${1:?usage: scripts/plist.sh OUTPUT}
tmpl="$(dirname "$0")/../launchd/com.prq.plist"
name=${PRQ_NAME:-}

# Same rules as the server (store.CleanName), checked byte-wise so the result
# does not depend on the locale: valid UTF-8, at most 80 characters, no
# control characters (C0, DEL or C1).
die() { echo "PRQ_NAME: $*" >&2; exit 1; }
if [ -n "$name" ]; then
  printf '%s' "$name" | iconv -f UTF-8 -t UTF-8 >/dev/null 2>&1 || die "must be valid UTF-8"
  chars=$(printf '%s' "$name" | LC_ALL=C tr -d '\200-\277' | wc -c)
  [ "$chars" -le 80 ] || die "must be at most 80 characters (got $((chars)))"
  # grep reads lines, so newlines are checked on their own.
  if [[ $name == *$'\n'* ]] || printf '%s' "$name" | LC_ALL=C grep -Eq $'[\x01-\x1f\x7f]|\xc2[\x80-\x9f]'; then
    die "must not contain control characters or newlines"
  fi
fi

# The update check: on unless PRQ_UPDATE_CHECK says off.
update_off=""
case "$(printf '%s' "${PRQ_UPDATE_CHECK:-}" | tr '[:upper:]' '[:lower:]' | tr -d '[:space:]')" in
  ""|on|true|1|yes) ;;
  off|false|0|no) update_off=1 ;;
  *) echo "PRQ_UPDATE_CHECK: must be on or off (got ${PRQ_UPDATE_CHECK})" >&2; exit 1 ;;
esac

# The GitHub CLI, for sync's token. Paths with quotes are not recorded:
# prq splits -github-token-cmd on spaces, with quotes grouping words.
gh_cmd=""
gh=$(command -v gh 2>/dev/null || true)
case "$gh" in
  /*\'*|/*\"*) echo "note: not recording gh at $gh (quotes in the path); GitHub sync will look for gh on PATH" >&2 ;;
  /*\ *) gh_cmd="\"$gh\" auth token" ;;
  /*) gh_cmd="$gh auth token" ;;
  *) echo "note: gh (GitHub CLI) not found; for GitHub sync, install it (brew install gh) and run make install again" >&2 ;;
esac

tmp=$(mktemp "$out.XXXXXX")
trap 'rm -f "$tmp"' EXIT

PLIST_HOME=$HOME PLIST_NAME=$name PLIST_GH=$gh_cmd PLIST_UPDATE_OFF=$update_off awk '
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
  BEGIN { home = esc(ENVIRON["PLIST_HOME"]); name = esc(ENVIRON["PLIST_NAME"]); gh = esc(ENVIRON["PLIST_GH"]); updoff = ENVIRON["PLIST_UPDATE_OFF"] }
  name == "" && (/<string>-name<\/string>/ || /__NAME__/) { next }
  gh == "" && (/<string>-github-token-cmd<\/string>/ || /__GH_CMD__/) { next }
  updoff == "" && /<key>PRQ_UPDATE_CHECK<\/key>/ { next }
  { print put(put(put($0, "__HOME__", home), "__NAME__", name), "__GH_CMD__", gh) }
' "$tmpl" >"$tmp"

chmod 644 "$tmp" # mktemp creates 0600; match what launchd plists normally use
mv "$tmp" "$out"
trap - EXIT
