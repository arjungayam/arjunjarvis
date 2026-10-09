#!/usr/bin/env bash
# Smoke-tests the Hammerspoon bridge with curl.
#   ./hammerspoon/test.sh            read-only checks + auth checks
#   ./hammerspoon/test.sh --all      also opens/moves/hides apps and plays with volume
set -uo pipefail

url="http://127.0.0.1:8765/"
token="$(cat "$HOME/.jarvis_token")"

call() {
  local action="$1" args="${2:-}"
  [ -z "$args" ] && args="{}"
  printf '\n\033[1m%s\033[0m %s\n' "$action" "$args"
  curl -sS -m 20 -X POST "$url" -H "X-Jarvis-Token: $token" -H 'Content-Type: application/json' \
    -d "{\"action\":\"$action\",\"args\":$args}"
  echo
}

printf '\033[1mauth: wrong token (expect 401)\033[0m\n'
curl -sS -o /dev/null -w '%{http_code}\n' -X POST "$url" -H 'X-Jarvis-Token: nope' -d '{"action":"list_screens"}'

call list_screens
call list_windows
call nope

if [ "${1:-}" = "--all" ]; then
  call open_app '{"name":"TextEdit","screen":"left","position":"left"}'
  sleep 2
  call move_window '{"app":"TextEdit","position":"right_two_thirds"}'
  sleep 1
  call move_window '{"app":"TextEdit","screen":"right","position":"center"}'
  sleep 1
  call open_url '{"url":"example.com"}'
  call focus_app '{"name":"Finder"}'
  call hide_app '{"name":"TextEdit"}'
  call set_volume '{"delta":-5}'
  call set_volume '{"delta":5}'
  call quit_app '{"name":"TextEdit"}'
fi
