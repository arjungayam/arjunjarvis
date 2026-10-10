#!/usr/bin/env bash
# Packs build/Jarvis.app into build/Jarvis.dmg: the app, an Applications
# shortcut to drag it onto, and first-run instructions.
set -euo pipefail
cd "$(dirname "$0")/.."
[ -d build/Jarvis.app ] || ./scripts/build-app.sh

stage="$(mktemp -d)"
trap 'rm -rf "$stage"' EXIT
cp -R build/Jarvis.app "$stage/"
ln -s /Applications "$stage/Applications"
cat > "$stage/Read me first.txt" <<'TXT'
Jarvis: a voice assistant for your Mac

1. Drag Jarvis into Applications.

2. Open it the first time with RIGHT-CLICK > Open, then Open again.
   (Jarvis isn't notarized by Apple yet, so a normal double-click shows
   "can't be opened". After the first time, double-click works.)
   If macOS still refuses: System Settings > Privacy & Security, scroll
   down, click "Open Anyway".

3. The setup window walks you through:
   - your Anthropic API key (console.anthropic.com > API Keys)
   - downloading the speech models (~850 MB, once)
   - installing Hammerspoon, the free helper Jarvis uses to move windows,
     click and type
   - permissions: Microphone for Jarvis; Accessibility and Screen &
     System Audio Recording for Hammerspoon

4. Jarvis lives in the menu bar. Start a sentence with "hey":
   "Hey, put Chrome on the left monitor."

Needs a Mac with Apple Silicon (M1 or newer) and macOS 14 or later.
TXT

rm -f build/Jarvis.dmg
if ! hdiutil create -volname Jarvis -srcfolder "$stage" -fs HFS+ -format UDZO -ov build/Jarvis.dmg >/dev/null; then
  # `hdiutil create -srcfolder` sometimes fails with "Resource busy". Do it
  # by hand: empty read-write image, copy with ditto (keeps the signature
  # intact, unlike makehybrid), detach, compress.
  raw="$(mktemp -u).dmg"
  mb=$(( $(du -sm "$stage" | cut -f1) + 40 ))
  hdiutil create -size "${mb}m" -fs HFS+ -volname Jarvis -type UDIF -layout NONE "$raw" >/dev/null
  mnt="$(hdiutil attach -nobrowse -noverify "$raw" | grep -o '/Volumes/.*')"
  ditto "$stage" "$mnt"
  hdiutil detach "$mnt" -quiet
  hdiutil convert "$raw" -format UDZO -o build/Jarvis.dmg -ov >/dev/null
  rm -f "$raw"
fi
du -h build/Jarvis.dmg
