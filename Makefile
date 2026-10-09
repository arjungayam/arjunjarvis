.PHONY: build test race run text vet hammerspoon whisper-model integration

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
	./scripts/download-model.sh base.en

integration:
	WHISPER_MODEL=$${WHISPER_MODEL:-$$HOME/models/whisper/ggml-base.en.bin} go test -count=1 -tags integration -v ./internal/stt/
