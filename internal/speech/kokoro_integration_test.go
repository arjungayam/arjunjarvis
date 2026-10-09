//go:build integration

package speech

// KOKORO_DIR=~/models/kokoro/kokoro-int8-multi-lang-v1_0 go test -tags integration -v ./internal/speech/

import (
	"os"
	"testing"
	"time"
)

func TestKokoroSynthesisSpeed(t *testing.T) {
	dir := os.Getenv("KOKORO_DIR")
	if dir == "" {
		t.Skip("KOKORO_DIR not set")
	}
	start := time.Now()
	k, err := NewKokoro(dir, "af_heart", 1.0)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	t.Logf("load + warm-up: %s", time.Since(start).Round(time.Millisecond))

	start = time.Now()
	gen := k.synthesize("Chrome is on the left monitor.")
	took := time.Since(start)
	secs := float64(len(gen.Samples)) / float64(gen.SampleRate)
	t.Logf("synthesized %.2fs of audio at %d Hz in %s", secs, gen.SampleRate, took.Round(time.Millisecond))
	if secs < 1 || secs > 5 {
		t.Errorf("unexpected audio length %.2fs", secs)
	}
	if took > 2*time.Second {
		t.Errorf("synthesis too slow: %s", took)
	}
}
