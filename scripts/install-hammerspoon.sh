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
if ! grep -q 'require("jarvis")' "$hsdir/init.lua"; then
  printf '\n-- Jarvis voice assistant bridge (global keeps it alive)\njarvis = require("jarvis")\n' >> "$hsdir/init.lua"
  echo "added require to $hsdir/init.lua"
fi

if [ ! -s "$HOME/.jarvis_token" ]; then
  (umask 077; openssl rand -hex 32 > "$HOME/.jarvis_token")
  echo "created ~/.jarvis_token"
fi

if command -v hs >/dev/null 2>&1; then
  hs -c 'hs.reload()' >/dev/null 2>&1 || true
  echo "reloaded Hammerspoon"
else
  echo "reload Hammerspoon from its menu bar icon (Reload Config)"
fi
