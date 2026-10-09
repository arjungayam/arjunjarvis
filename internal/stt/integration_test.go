//go:build integration

package stt

// Runs the real whisper-server against speech synthesized by `say`:
//
//	WHISPER_MODEL=~/models/whisper/ggml-base.en.bin go test -tags integration ./internal/stt/

import (
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arjunrebel/arjunjarvis/internal/wake"
)

func TestWhisperServerRoundTrip(t *testing.T) {
	model := os.Getenv("WHISPER_MODEL")
	if model == "" {
		t.Skip("WHISPER_MODEL not set")
	}
	if strings.HasPrefix(model, "~/") {
		home, _ := os.UserHomeDir()
		model = filepath.Join(home, model[2:])
	}
	wav := filepath.Join(t.TempDir(), "cmd.wav")
	if out, err := exec.Command("say", "-v", "Daniel", "-o", wav, "--data-format=LEI16@16000",
		"Hey, open Chrome on the left monitor.").CombinedOutput(); err != nil {
		t.Fatalf("say: %v %s", err, out)
	}
	audio, err := os.ReadFile(wav)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv, err := Start(ctx, ServerConfig{Bin: "whisper-server", Model: model, Port: 18178}, log)
	if err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	text, err := NewClient(srv.URL).Transcribe(ctx, audio)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("transcript %q in %s", text, time.Since(start).Round(time.Millisecond))
	cmd, found := wake.NewMatcher("hey").Extract(wake.Clean(text))
	if !found || !strings.Contains(strings.ToLower(cmd), "chrome") {
		t.Errorf("wake extraction from %q gave (%q, %v)", text, cmd, found)
	}

	srv.Stop()
	select {
	case <-srv.Exited():
	default:
		t.Error("server still running after Stop")
	}
	if err := exec.Command("pgrep", "-f", "whisper-server.*18178").Run(); err == nil {
		t.Error("whisper-server process survived Stop")
	}
}
