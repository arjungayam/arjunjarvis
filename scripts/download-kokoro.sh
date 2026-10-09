#!/usr/bin/env bash
# Downloads the Kokoro v1.0 neural TTS model (sherpa-onnx export, ~350 MB)
# to ~/models/kokoro. The full-precision model is used on purpose: on Apple
# Silicon the int8 build measured ~3x slower.
set -euo pipefail
dir="$HOME/models/kokoro"
name="kokoro-multi-lang-v1_0"
if [ -s "$dir/$name/model.onnx" ]; then echo "already have $dir/$name"; exit 0; fi
mkdir -p "$dir"
curl -fL --progress-bar -o "$dir/$name.tar.bz2" \
  "https://github.com/k2-fsa/sherpa-onnx/releases/download/tts-models/$name.tar.bz2"
tar xjf "$dir/$name.tar.bz2" -C "$dir"
rm "$dir/$name.tar.bz2"
echo "saved $dir/$name"
