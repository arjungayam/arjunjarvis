package audio

import (
	"math"
	"math/rand"
	"testing"
	"time"
)

const frameSize = 480 // 30ms at 16kHz

// gen produces d worth of frames: a sine of the given amplitude plus noise.
func gen(d time.Duration, amp float64, rng *rand.Rand) [][]int16 {
	n := int(d / (30 * time.Millisecond))
	frames := make([][]int16, n)
	for i := range frames {
		f := make([]int16, frameSize)
		for j := range f {
			t := float64(i*frameSize+j) / 16000
			f[j] = int16(amp*math.Sin(2*math.Pi*220*t) + rng.NormFloat64()*60)
		}
		frames[i] = f
	}
	return frames
}

func feed(v *VAD, frames [][]int16) []Event {
	var out []Event
	for _, f := range frames {
		if e := v.Process(f); e.Kind != None {
			out = append(out, e)
		}
	}
	return out
}

func TestVADUtterance(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	v := NewVAD(DefaultVADConfig())

	ev := feed(v, gen(time.Second, 0, rng)) // calibration: noise only
	if len(ev) != 1 || ev[0].Kind != Calibrated {
		t.Fatalf("calibration events = %+v", ev)
	}
	if th := v.Threshold(); th < 200 || th > 400 {
		t.Fatalf("threshold = %.0f, expected near the 200 floor for quiet noise", th)
	}

	feed(v, gen(600*time.Millisecond, 0, rng)) // idle: fills preroll
	ev = feed(v, gen(900*time.Millisecond, 5000, rng))
	if len(ev) != 1 || ev[0].Kind != SpeechStart {
		t.Fatalf("speech events = %+v", ev)
	}
	ev = feed(v, gen(1200*time.Millisecond, 0, rng)) // silence > 0.8s hangover
	if len(ev) != 1 || ev[0].Kind != SpeechEnd {
		t.Fatalf("end events = %+v", ev)
	}

	utt := ev[0].Utterance
	secs := float64(len(utt)) / 16000
	// 300ms preroll + 900ms speech + ~810ms hangover ≈ 2.0s.
	if secs < 1.8 || secs > 2.2 {
		t.Errorf("utterance length = %.2fs", secs)
	}
	// The first preroll frame must be from before speech (quiet), proving
	// the start of "Jarvis" would not be clipped.
	if RMS(utt[:frameSize]) > 200 {
		t.Errorf("utterance doesn't start with preroll silence")
	}
	if v.Active() {
		t.Error("VAD should be idle after the utterance")
	}
}

func TestVADDiscardsClicks(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	v := NewVAD(DefaultVADConfig())
	feed(v, gen(time.Second, 0, rng))
	ev := feed(v, append(gen(90*time.Millisecond, 8000, rng), gen(time.Second, 0, rng)...))
	if len(ev) != 2 || ev[0].Kind != SpeechStart || ev[1].Kind != Discarded {
		t.Fatalf("events = %+v", ev)
	}
}

func TestVADSingleLoudFrameDoesNotStart(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	v := NewVAD(DefaultVADConfig())
	feed(v, gen(time.Second, 0, rng))
	ev := feed(v, append(gen(30*time.Millisecond, 8000, rng), gen(300*time.Millisecond, 0, rng)...))
	if len(ev) != 0 {
		t.Fatalf("events = %+v", ev)
	}
}

func TestVADMaxUtterance(t *testing.T) {
	rng := rand.New(rand.NewSource(4))
	cfg := DefaultVADConfig()
	cfg.MaxUtterance = 2 * time.Second
	v := NewVAD(cfg)
	feed(v, gen(time.Second, 0, rng))
	ev := feed(v, gen(5*time.Second, 5000, rng))
	if len(ev) < 2 || ev[1].Kind != SpeechEnd {
		t.Fatalf("events = %+v", ev)
	}
	if secs := float64(len(ev[1].Utterance)) / 16000; secs > 2.1 {
		t.Errorf("utterance %.2fs exceeds max", secs)
	}
}

func TestVADResetKeepsCalibration(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	v := NewVAD(DefaultVADConfig())
	feed(v, gen(time.Second, 0, rng))
	feed(v, gen(300*time.Millisecond, 5000, rng))
	if !v.Active() {
		t.Fatal("expected active")
	}
	th := v.Threshold()
	v.Reset()
	if v.Active() || v.Threshold() != th {
		t.Fatal("reset should end the utterance and keep the threshold")
	}
}
