package audio

import (
	"math"
	"time"
)

// VADConfig tunes the voice activity detector. Durations are converted to a
// whole number of frames.
type VADConfig struct {
	SampleRate   int
	FrameSize    int           // samples per frame (480 = 30ms at 16kHz)
	Calibration  time.Duration // measure room noise for this long at startup
	Preroll      time.Duration // audio kept from before speech starts, so "Jarvis" isn't clipped
	Hangover     time.Duration // this much silence ends an utterance
	MinSpeech    time.Duration // shorter bursts (clicks, coughs) are discarded
	MaxUtterance time.Duration // force an end so a noisy room can't record forever
	StartFrames  int           // consecutive loud frames needed to start
	Factor       float64       // threshold = noise floor × Factor
	MinThreshold float64       // absolute RMS floor for very quiet rooms
}

// DefaultVADConfig returns settings that work for a laptop mic in a normal room.
func DefaultVADConfig() VADConfig {
	return VADConfig{
		SampleRate:   16000,
		FrameSize:    480,
		Calibration:  time.Second,
		Preroll:      300 * time.Millisecond,
		Hangover:     800 * time.Millisecond,
		MinSpeech:    250 * time.Millisecond,
		MaxUtterance: 15 * time.Second,
		StartFrames:  2,
		Factor:       3.0,
		MinThreshold: 200,
	}
}

// EventKind is what a frame caused.
type EventKind int

const (
	None        EventKind = iota
	Calibrated            // noise floor measured; Threshold is set
	SpeechStart           // an utterance began (preroll included)
	SpeechEnd             // utterance complete; Utterance is set
	Discarded             // a too-short burst was dropped
)

// Event is returned by Process.
type Event struct {
	Kind      EventKind
	Utterance []int16
	Threshold float64
	Noise     float64 // measured noise floor (Calibrated only); exactly 0 means the mic delivers silence
}

// VAD is an energy-based voice activity detector. It is a pure state machine
// (frames in, events out, no goroutines or I/O), which makes it trivially
// testable with synthetic audio. It is not safe for concurrent use; exactly
// one goroutine (the segmenter) owns it.
type VAD struct {
	cfg VADConfig

	calibFrames, calibLeft int
	calibSum               float64
	noise, threshold       float64

	preroll    [][]int16 // ring of the most recent idle frames
	prerollMax int

	speaking                   bool
	loudRun                    int
	utt                        []int16
	silentFrames, voicedFrames int
	hangFrames, minFrames      int
	maxSamples                 int
}

// NewVAD creates a detector that calibrates on its first frames.
func NewVAD(cfg VADConfig) *VAD {
	frames := func(d time.Duration) int {
		n := int(d.Seconds() * float64(cfg.SampleRate) / float64(cfg.FrameSize))
		return max(n, 1)
	}
	v := &VAD{
		cfg:         cfg,
		calibFrames: frames(cfg.Calibration),
		prerollMax:  frames(cfg.Preroll) + cfg.StartFrames,
		hangFrames:  frames(cfg.Hangover),
		minFrames:   frames(cfg.MinSpeech),
		maxSamples:  int(cfg.MaxUtterance.Seconds() * float64(cfg.SampleRate)),
	}
	v.calibLeft = v.calibFrames
	return v
}

// Threshold is the current RMS threshold (0 until calibrated).
func (v *VAD) Threshold() float64 { return v.threshold }

// Active reports whether an utterance is in progress.
func (v *VAD) Active() bool { return v.speaking }

// Reset abandons any in-progress utterance but keeps the calibration. Called
// when the mic is gated off (thinking, speaking, paused).
func (v *VAD) Reset() {
	v.speaking = false
	v.loudRun = 0
	v.utt = nil
	v.preroll = v.preroll[:0]
	v.silentFrames, v.voicedFrames = 0, 0
}

// StartWith begins an utterance immediately with the given frames, used when
// the user barges in while the assistant is speaking.
func (v *VAD) StartWith(frames [][]int16) {
	v.Reset()
	v.speaking = true
	for _, f := range frames {
		v.utt = append(v.utt, f...)
	}
	v.voicedFrames = len(frames)
}

// Process consumes one frame.
func (v *VAD) Process(frame []int16) Event {
	e := RMS(frame)

	if v.calibLeft > 0 {
		v.calibSum += e
		v.calibLeft--
		if v.calibLeft == 0 {
			v.noise = v.calibSum / float64(v.calibFrames)
			v.updateThreshold()
			return Event{Kind: Calibrated, Threshold: v.threshold, Noise: v.noise}
		}
		return Event{}
	}

	if !v.speaking {
		v.pushPreroll(frame)
		if e < v.threshold {
			v.loudRun = 0
			// Track slow changes in room noise (AC turning on) during silence.
			v.noise = 0.995*v.noise + 0.005*e
			v.updateThreshold()
			return Event{}
		}
		v.loudRun++
		if v.loudRun < v.cfg.StartFrames {
			return Event{}
		}
		v.speaking = true
		v.silentFrames, v.voicedFrames = 0, v.loudRun
		v.utt = v.utt[:0]
		for _, f := range v.preroll {
			v.utt = append(v.utt, f...)
		}
		v.preroll = v.preroll[:0]
		return Event{Kind: SpeechStart}
	}

	v.utt = append(v.utt, frame...)
	// Hysteresis: once speaking, a lower bar counts as voice, so quiet word
	// endings and short pauses between words don't cut the utterance.
	if e >= v.threshold*0.7 {
		v.voicedFrames++
		v.silentFrames = 0
	} else {
		v.silentFrames++
	}

	if v.silentFrames < v.hangFrames && len(v.utt) < v.maxSamples {
		return Event{}
	}
	utt, voiced := v.utt, v.voicedFrames
	v.utt = nil
	v.Reset()
	if voiced < v.minFrames {
		return Event{Kind: Discarded}
	}
	return Event{Kind: SpeechEnd, Utterance: utt}
}

func (v *VAD) updateThreshold() {
	v.threshold = math.Max(v.noise*v.cfg.Factor, v.cfg.MinThreshold)
}

func (v *VAD) pushPreroll(frame []int16) {
	if len(v.preroll) == v.prerollMax {
		copy(v.preroll, v.preroll[1:])
		v.preroll = v.preroll[:len(v.preroll)-1]
	}
	v.preroll = append(v.preroll, frame)
}

// RMS is the root-mean-square amplitude of a frame.
func RMS(frame []int16) float64 {
	if len(frame) == 0 {
		return 0
	}
	var sum float64
	for _, s := range frame {
		f := float64(s)
		sum += f * f
	}
	return math.Sqrt(sum / float64(len(frame)))
}
