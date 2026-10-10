.PHONY: build test race run text vet hammerspoon whisper-model integration kokoro-model voices app dmg

build:
	go build -o bin/jarvis ./cmd/jarvis

test:
	go test ./...

race:
	go test -race ./...

vet:
	go vet ./...

run: build
	./bin/jarvis

text: build
	./bin/jarvis -text

hammerspoon:
	./scripts/install-hammerspoon.sh

whisper-model:
	./scripts/download-model.sh small.en

integration:
	WHISPER_MODEL=$${WHISPER_MODEL:-$$HOME/models/whisper/ggml-base.en.bin} go test -count=1 -tags integration -v ./internal/stt/

kokoro-model:
	./scripts/download-kokoro.sh

voices: build
	for v in af_heart af_bella af_nova am_michael am_puck bf_emma bm_george bm_fable; do \
		echo $$v; ./bin/jarvis -say "Hi, I'm $${v#*_}. Chrome is on the left monitor." -voice $$v; done

# build/Jarvis.app: self-contained menu bar app (Apple Silicon, ad-hoc signed)
app:
	./scripts/build-app.sh

# build/Jarvis.dmg: the app, an Applications shortcut, and first-run notes
dmg: app
	./scripts/build-dmg.sh
