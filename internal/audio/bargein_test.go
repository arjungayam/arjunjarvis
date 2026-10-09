package audio

import (
	"math/rand"
	"testing"
)

// playbackLevels simulates a reply: syllables of varying loudness.
func playbackLevels(n int, rng *rand.Rand) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = 2000 + rng.Float64()*6000
	}
	return out
}

func TestBargeInIgnoresOwnEcho(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	b := NewBargeIn(200)
	for i, p := range playbackLevels(200, rng) {
		mic := 0.4*p*(0.8+0.4*rng.Float64()) + 20 // echo with jitter + room noise
		if b.Process(mic, p) {
			t.Fatalf("interrupted itself at frame %d (mic %.0f, playback %.0f)", i, mic, p)
		}
	}
}

func TestBargeInDetectsUser(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	b := NewBargeIn(200)
	levels := playbackLevels(100, rng)
	for _, p := range levels[:30] { // learn the echo
		b.Process(0.4*p, p)
	}
	fired := -1
	for i, p := range levels[30:] {
		mic := 0.4*p + 9000 // the user speaking loudly near the mic
		if b.Process(mic, p) {
			fired = i
			break
		}
	}
	if fired != 4 {
		t.Fatalf("fired after %d frames, want 4 (5 consecutive loud frames)", fired)
	}
}

func TestBargeInDuringSilentPlayback(t *testing.T) {
	// Before audio starts (synthesis) nothing is playing: plain speech above
	// twice the threshold must still interrupt.
	b := NewBargeIn(200)
	var fired bool
	for i := 0; i < 5; i++ {
		fired = b.Process(1500, 0)
	}
	if !fired {
		t.Fatal("user speech during synthesis should interrupt")
	}
}

func TestBargeInBriefNoiseIgnored(t *testing.T) {
	b := NewBargeIn(200)
	for i := 0; i < 20; i++ {
		mic := 30.0
		if i%6 == 0 {
			mic = 5000 // a click every 6 frames, never 5 in a row
		}
		if b.Process(mic, 0) {
			t.Fatalf("clicks triggered barge-in at frame %d", i)
		}
	}
}
