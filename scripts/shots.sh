#!/usr/bin/env bash
# Desktop screenshots of the dashboard, light and dark, saved to .shots/.
#
#   scripts/shots.sh        start a seeded sandbox, shoot it, remove it
#   scripts/shots.sh URL    shoot a server you already started
#
# Set CHROME if Chrome is not in /Applications.
set -euo pipefail
cd "$(dirname "$0")/.."

chrome="${CHROME:-/Applications/Google Chrome.app/Contents/MacOS/Google Chrome}"
url="${1:-}"
sandbox=""
profile=$(mktemp -d)
trap 'rm -rf "$profile"; [ -z "$sandbox" ] || scripts/sandbox.sh down "$sandbox" >/dev/null' EXIT

if [ -z "$url" ]; then
  out=$(scripts/sandbox.sh up --seed)
  sandbox=$(sed -n 's/^name=//p' <<<"$out")
  url=$(sed -n 's/^url=//p' <<<"$out")
fi

mkdir -p .shots
# preferredColorScheme: 0 is dark, 1 is light.
for theme in light:1 dark:0; do
  file=".shots/${theme%%:*}.png"
  "$chrome" --headless=new --disable-gpu --hide-scrollbars \
    --user-data-dir="$profile/${theme%%:*}" \
    --blink-settings=preferredColorScheme="${theme#*:}" \
    --window-size=1440,1000 --force-device-scale-factor=2 \
    --virtual-time-budget=4000 --screenshot="$file" "${url%/}/" >/dev/null 2>&1
  echo "$file"
done
