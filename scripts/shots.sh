#!/usr/bin/env bash
# Desktop screenshots of the dashboard and the analytics page, light and dark,
# saved to .shots/ (light.png, dark.png, analytics-light.png, analytics-dark.png).
#
#   scripts/shots.sh        start a sandbox with sample data and history, shoot it, remove it
#   scripts/shots.sh URL    shoot a server you already started
#
# Set CHROME if Chrome is not in /Applications. Without it, a Playwright
# Chromium under /opt/pw-browsers is used if there is one.
set -euo pipefail
cd "$(dirname "$0")/.."

chrome="${CHROME:-/Applications/Google Chrome.app/Contents/MacOS/Google Chrome}"
flags=()
if [ -z "${CHROME:-}" ] && [ ! -x "$chrome" ]; then
  for c in /opt/pw-browsers/chromium-*/chrome-linux*/chrome; do
    [ -x "$c" ] && { chrome="$c"; flags=(--no-sandbox); }
  done
fi
[ -x "$chrome" ] || { echo "Chrome not found; set CHROME" >&2; exit 1; }

url="${1:-}"
sandbox=""
profile=$(mktemp -d)
trap 'rm -rf "$profile"; [ -z "$sandbox" ] || scripts/sandbox.sh down "$sandbox" >/dev/null' EXIT

if [ -z "$url" ]; then
  out=$(scripts/sandbox.sh up --seed --history)
  sandbox=$(sed -n 's/^name=//p' <<<"$out")
  url=$(sed -n 's/^url=//p' <<<"$out")
fi

mkdir -p .shots
# page:file prefix:window height
for page in /::1000 /analytics:analytics-:2100; do
  path=${page%%:*} rest=${page#*:}
  prefix=${rest%%:*} height=${rest#*:}
  # preferredColorScheme: 0 is dark, 1 is light.
  for theme in light:1 dark:0; do
    file=".shots/${prefix}${theme%%:*}.png"
    "$chrome" --headless=new --disable-gpu --hide-scrollbars ${flags[@]+"${flags[@]}"} \
      --user-data-dir="$profile/${prefix}${theme%%:*}" \
      --blink-settings=preferredColorScheme="${theme#*:}" \
      --window-size=1440,"$height" --force-device-scale-factor=2 \
      --virtual-time-budget=4000 --screenshot="$file" "${url%/}$path" >/dev/null 2>&1
    echo "$file"
  done
done
