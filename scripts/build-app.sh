#!/usr/bin/env bash
# Builds build/Jarvis.app, a self-contained menu bar app (Apple Silicon):
#
#   Contents/MacOS/Jarvis           the Go binary
#   Contents/MacOS/whisper-server   brew's whisper.cpp server, plus the ggml
#                                   backends (*.so) it loads from its own dir
#   Contents/Frameworks/            every non-system dylib, referenced via @rpath
#   Contents/Resources/             jarvis.lua (the Hammerspoon bridge), icon
#
# Models are not bundled (~850 MB); the app downloads them on first run.
# The bundle is ad-hoc signed: it runs on any Mac, but Gatekeeper asks the
# user to right-click > Open the first time (no Developer ID yet).
#
#   ./scripts/build-app.sh          (needs: go, brew install whisper-cpp)
set -euo pipefail

repo="$(cd "$(dirname "$0")/.." && pwd)"
cd "$repo"
out="build/Jarvis.app"
contents="$out/Contents"
version="$(git describe --tags --always --dirty 2>/dev/null || echo dev)"
short="$(echo "$version" | sed -E 's/^v//; s/-.*//')"
[[ "$short" =~ ^[0-9]+(\.[0-9]+)*$ ]] || short="0.1.0"

if [ "$(uname -m)" != "arm64" ]; then
  echo "build-app.sh builds for Apple Silicon only" >&2
  exit 1
fi
whisper="$(command -v whisper-server || true)"
if [ -z "$whisper" ]; then
  echo "whisper-server not found: brew install whisper-cpp" >&2
  exit 1
fi
ggml_backends="$(brew --prefix ggml)/libexec"

echo "==> building $out ($version)"
rm -rf "$out"
mkdir -p "$contents/MacOS" "$contents/Frameworks" "$contents/Resources/hammerspoon"

go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$contents/MacOS/Jarvis" ./cmd/jarvis

cp hammerspoon/jarvis.lua "$contents/Resources/hammerspoon/jarvis.lua"

echo "==> bundling libraries"
backend_args=()
for so in "$ggml_backends"/libggml-*.so; do
  backend_args+=("$so=$contents/MacOS")
done
python3 scripts/bundle_dylibs.py "$contents" \
  "$contents/MacOS/Jarvis" \
  "$whisper=$contents/MacOS" \
  "${backend_args[@]}"

echo "==> icon"
iconwork="$(mktemp -d)"
trap 'rm -rf "$iconwork"' EXIT
swift scripts/make_icon.swift "$iconwork/icon.png"
set_dir="$iconwork/Jarvis.iconset"
mkdir -p "$set_dir"
for s in 16 32 128 256 512; do
  sips -z $s $s "$iconwork/icon.png" --out "$set_dir/icon_${s}x${s}.png" >/dev/null
  sips -z $((s * 2)) $((s * 2)) "$iconwork/icon.png" --out "$set_dir/icon_${s}x${s}@2x.png" >/dev/null
done
iconutil -c icns "$set_dir" -o "$contents/Resources/Jarvis.icns"

cat > "$contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleName</key>
	<string>Jarvis</string>
	<key>CFBundleDisplayName</key>
	<string>Jarvis</string>
	<key>CFBundleIdentifier</key>
	<string>ai.rebelinc.jarvis</string>
	<key>CFBundleExecutable</key>
	<string>Jarvis</string>
	<key>CFBundleIconFile</key>
	<string>Jarvis</string>
	<key>CFBundlePackageType</key>
	<string>APPL</string>
	<key>CFBundleShortVersionString</key>
	<string>$short</string>
	<key>CFBundleVersion</key>
	<string>$version</string>
	<key>LSMinimumSystemVersion</key>
	<string>14.0</string>
	<key>LSUIElement</key>
	<true/>
	<key>NSHighResolutionCapable</key>
	<true/>
	<key>NSMicrophoneUsageDescription</key>
	<string>Jarvis listens for your voice commands. Speech is transcribed on this Mac.</string>
</dict>
</plist>
PLIST
plutil -lint "$contents/Info.plist" >/dev/null

echo "==> checking for external library references"
bad=0
while IFS= read -r f; do
  if otool -L "$f" 2>/dev/null | tail -n +2 | grep -E '/opt/homebrew|/usr/local|/Users/' ; then
    echo "  in $f" >&2
    bad=1
  fi
done < <(find "$contents/MacOS" "$contents/Frameworks" -type f)
[ "$bad" = 0 ] || { echo "external references remain" >&2; exit 1; }

echo "==> ad-hoc signing"
# Inner code first, then the bundle (codesign --deep is deprecated and
# doesn't order nested code reliably).
find "$contents/Frameworks" "$contents/MacOS" -type f ! -name Jarvis -print0 |
  xargs -0 codesign --force --sign - --timestamp=none
codesign --force --sign - --timestamp=none "$out"
codesign --verify --strict --verbose=1 "$out"

du -sh "$out"
echo "built $out"
