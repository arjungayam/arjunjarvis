#!/usr/bin/env bash
# Downloads a whisper.cpp ggml model to ~/models/whisper.
#   ./scripts/download-model.sh small.en    # 466 MB, the default: best accuracy per ms
#   ./scripts/download-model.sh base.en     # 142 MB, faster but mishears names
set -euo pipefail
name="${1:-small.en}"
dir="$HOME/models/whisper"
file="$dir/ggml-$name.bin"
mkdir -p "$dir"
if [ -s "$file" ]; then echo "already have $file"; exit 0; fi
curl -fL --progress-bar -o "$file.part" "https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-$name.bin"
mv "$file.part" "$file"
echo "saved $file"
echo "set WHISPER_MODEL=$file in .env"
