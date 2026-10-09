#!/usr/bin/env bash
# Installs the Jarvis bridge into Hammerspoon:
#   - symlinks hammerspoon/jarvis.lua to ~/.hammerspoon/jarvis.lua
#   - adds `jarvis = require("jarvis")` to ~/.hammerspoon/init.lua (once)
#   - creates ~/.jarvis_token (mode 600) if it does not exist
#   - reloads Hammerspoon if its CLI is available
set -euo pipefail

repo="$(cd "$(dirname "$0")/.." && pwd)"
hsdir="$HOME/.hammerspoon"
mkdir -p "$hsdir"

ln -sf "$repo/hammerspoon/jarvis.lua" "$hsdir/jarvis.lua"
echo "linked $hsdir/jarvis.lua"

touch "$hsdir/init.lua"
if ! grep -q 'require("hs.ipc")' "$hsdir/init.lua"; then
  printf '\n-- lets the `hs` CLI talk to Hammerspoon (used to reload from scripts)\nrequire("hs.ipc")\n' >> "$hsdir/init.lua"
  echo "enabled hs.ipc in $hsdir/init.lua"
fi
if ! grep -q 'require("jarvis")' "$hsdir/init.lua"; then
  printf '\n-- Jarvis voice assistant bridge (global keeps it alive)\njarvis = require("jarvis")\n' >> "$hsdir/init.lua"
  echo "added require to $hsdir/init.lua"
fi

if [ ! -s "$HOME/.jarvis_token" ]; then
  (umask 077; openssl rand -hex 32 > "$HOME/.jarvis_token")
  echo "created ~/.jarvis_token"
fi

if pgrep -xq Hammerspoon; then
  if command -v hs >/dev/null 2>&1 && hs -c 'hs.timer.doAfter(0.2, hs.reload)' >/dev/null 2>&1; then
    echo "reloaded Hammerspoon"
  else
    killall Hammerspoon; sleep 1; open -g -a Hammerspoon
    echo "restarted Hammerspoon"
  fi
else
  open -g -a Hammerspoon
  echo "started Hammerspoon"
fi
