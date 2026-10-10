package audio

import (
	"math"
	"sort"
	"sync/atomic"
)

// Meter publishes the level of the audio currently playing, in the same
// units as mic RMS (int16 scale). The playback callback writes it on the
// audio thread; the segmenter goroutine reads it. A single atomic word is
// all the synchronization a float needs.
type Meter struct {
	bits atomic.Uint64
}

// Level is the recent playback level (a decaying peak, so it covers the
// speaker-to-mic delay).
func (m *Meter) Level() float64 {
	if m == nil {
		return 0
	}
	return math.Float64frombits(m.bits.Load())
}

func (m *Meter) observe(chunkRMS float64) {
	if m == nil {
		return
	}
	next := math.Max(chunkRMS, m.Level()*0.9) // ~100ms hold at 10ms callbacks
	m.bits.Store(math.Float64bits(next))
}

// Reset clears the level when playback stops.
func (m *Meter) Reset() {
	if m != nil {
		m.bits.Store(0)
	}
}

// BargeIn decides, frame by frame while the assistant is speaking, whether
// the user is talking over it. The mic may hear the assistant's own voice
// through the speakers, so plain energy detection could interrupt itself.
// Instead it learns the echo gain (mic level / playback level) during the
// first moments of each reply, and only fires when the mic is well above the
// echo it expects, for several frames in a row.
//
// With echo cancellation (Duplex) the learned gain is tiny and the detector
// reduces to "the mic is above the speech threshold"; without it, the gain
// does the work.
//
// Like VAD it is a pure state machine owned by one goroutine.
type BargeIn struct {
	Threshold  float64 // the VAD's speech threshold (int16 RMS)
	Floor      float64 // multiple of Threshold the mic must exceed (2 without AEC, 1 with)
	Margin     float64 // how far above the expected echo counts as the user (e.g. 2.5x)
	Frames     int     // consecutive loud frames required (4 x 30ms = 120ms)
	LearnFrame int     // audible playback frames used to learn the echo gain

	ratios []float64
	gain   float64
	loud   int
}

// NewBargeIn returns a detector with defaults tuned for laptop speakers
// without echo cancellation.
func NewBargeIn(threshold float64) *BargeIn {
	return &BargeIn{Threshold: threshold, Floor: 2, Margin: 2.5, Frames: 4, LearnFrame: 15}
}

// Reset starts a new reply: the echo gain is re-learned because volume and
// output device may have changed.
func (b *BargeIn) Reset() {
	b.ratios, b.gain, b.loud = b.ratios[:0], 0, 0
}

// Process takes the mic RMS of one frame and the current playback level and
// reports whether the user is talking over the assistant.
func (b *BargeIn) Process(mic, playback float64) bool {
	const audible = 50.0
	if playback > audible && len(b.ratios) < b.LearnFrame {
		// The gain is the 75th percentile of the observed ratios, not the
		// max: one loud moment during learning (the user already talking, a
		// door) must not make the rest of the reply uninterruptible, while
		// the percentile still leaves headroom over typical echo.
		b.ratios = append(b.ratios, mic/playback)
		sorted := append([]float64(nil), b.ratios...)
		sort.Float64s(sorted)
		b.gain = sorted[(len(sorted)-1)*3/4]
		return false
	}
	if mic > math.Max(b.Threshold*b.Floor, b.gain*playback*b.Margin) {
		b.loud++
	} else {
		b.loud = 0
	}
	return b.loud >= b.Frames
}
