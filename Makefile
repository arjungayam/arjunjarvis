.PHONY: build test race run text vet hammerspoon whisper-model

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
