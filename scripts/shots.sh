#!/usr/bin/env bash
# Screenshots of the dashboard at desktop (1440 px) and phone (390 px) width,
# in light and dark, saved to .shots/.
#
#   scripts/shots.sh                  start a seeded sandbox, shoot it, remove it
#   scripts/shots.sh --url URL        shoot a server you already started, for
#                                     example a sandbox you put into some state
#   scripts/shots.sh --page FRAGMENT  add a fragment to the page address, for
#                                     example --page '#project=costwise'
#
# Set CHROME to the browser binary if the script cannot find Chrome.
set -euo pipefail
cd "$(dirname "$0")/.."

find_chrome() {
  if [ -n "${CHROME:-}" ]; then echo "$CHROME"; return; fi
  for c in "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" \
           "/Applications/Chromium.app/Contents/MacOS/Chromium"; do
    [ -x "$c" ] && { echo "$c"; return; }
  done
  for c in google-chrome chromium chromium-browser; do
    command -v "$c" >/dev/null && { command -v "$c"; return; }
  done
  echo "Chrome not found. Set CHROME to the browser binary." >&2
  exit 1
}

url=""
page=""
while [ $# -gt 0 ]; do
  case "$1" in
    --url) url="${2%/}"; shift 2 ;;
    --page) page="$2"; shift 2 ;;
    *) sed -n '2,12p' "$0" | sed 's/^# \{0,1\}//'; exit 2 ;;
  esac
done

chrome=$(find_chrome)
name=""
profile=$(mktemp -d)
cleanup() {
  rm -rf "$profile"
  [ -n "$name" ] && scripts/sandbox.sh down "$name" >/dev/null
  return 0
}
trap cleanup EXIT

if [ -z "$url" ]; then
  out=$(scripts/sandbox.sh up --seed)
  name=$(printf '%s\n' "$out" | sed -n 's/^name=//p')
  url=$(printf '%s\n' "$out" | sed -n 's/^url=//p')
fi

status=$(curl -s -o /dev/null -w '%{http_code}' "$url/")
echo "GET $url/ -> $status"
[ "$status" = 200 ] || exit 1

mkdir -p .shots

# shoot <file> <width,height> <color scheme: 0 dark, 1 light> <address>
shoot() {
  "$chrome" --headless=new --disable-gpu --hide-scrollbars \
    --user-data-dir="$profile/$(basename "$1" .png)" \
    --blink-settings=preferredColorScheme="$3" \
    --window-size="$2" --force-device-scale-factor=2 \
    --virtual-time-budget=4000 --screenshot="$1" "$4" >/dev/null 2>&1
  [ -s "$1" ] || { echo "no screenshot written: $1" >&2; exit 1; }
  # A page that failed to load renders as one flat colour, which compresses
  # to a few KB. The real dashboard is well over 50 KB.
  if [ "$(wc -c <"$1")" -lt 50000 ]; then
    echo "$1 looks blank; the page probably did not load" >&2
    exit 1
  fi
}

# Headless Chrome will not make a window narrower than 500 px, so a 390 px
# window still lays the page out at 500 px. For phone shots, load the page
# in a 390 px iframe centred in a 500 px window, then crop to the iframe.
# The wrapper must be a file: Chrome blocks a data: page from loading a
# server on 127.0.0.1.
PHONE_W=390
PHONE_H=1800
phone_frame="$profile/phone.html"
printf '<style>html,body{margin:0;background:#808080}iframe{display:block;margin:0 auto;border:0}</style><iframe width=%s height=%s src="%s"></iframe>' \
  "$PHONE_W" "$PHONE_H" "$url/$page" >"$phone_frame"

for theme in light:1 dark:0; do
  scheme=${theme%%:*}
  shoot ".shots/desktop-$scheme.png" 1440,1000 "${theme#*:}" "$url/$page"
  echo ".shots/desktop-$scheme.png"

  file=".shots/phone-$scheme.png"
  shoot "$file" "500,$PHONE_H" "${theme#*:}" "file://$phone_frame"
  if command -v sips >/dev/null; then
    # sips crops around the centre, where the iframe is. Sizes are in pixels
    # at scale factor 2.
    sips -c $((PHONE_H * 2)) $((PHONE_W * 2)) "$file" >/dev/null
  else
    echo "  (no sips: $file is 500 px wide, with the 390 px page in the middle)"
  fi
  echo "$file"
done
