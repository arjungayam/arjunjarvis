package audio

import (
	"math"
	"testing"
)

func sine(freq float64, rate, n int, amp float64) []int16 {
	out := make([]int16, n)
	for i := range out {
		out[i] = int16(amp * math.Sin(2*math.Pi*freq*float64(i)/float64(rate)))
	}
	return out
}

// downsampleChunks feeds the input in uneven chunks, like audio callbacks.
func downsampleChunks(in []int16) []int16 {
	d := newDownsampler(24000, 16000)
	var out []int16
	for i := 0; i < len(in); {
		n := min(137+i%300, len(in)-i)
		out = d.process(in[i:i+n], out)
		i += n
	}
	return out
}

func TestDownsampleKeepsSpeechBand(t *testing.T) {
	in := sine(1000, 24000, 24000, 10000)
	out := downsampleChunks(in)
	if len(out) < 15950 || len(out) > 16000 {
		t.Fatalf("got %d samples for 1s, want ~16000", len(out))
	}
	// Steady-state amplitude and frequency (zero crossings) are preserved.
	mid := out[1000:15000]
	rms := RMS(mid)
	if math.Abs(rms-10000/math.Sqrt2) > 150 {
		t.Fatalf("1 kHz rms %.0f, want ~%.0f", rms, 10000/math.Sqrt2)
	}
	cross := 0
	for i := 1; i < len(mid); i++ {
		if (mid[i-1] < 0) != (mid[i] < 0) {
			cross++
		}
	}
	if f := float64(cross) / 2 / (float64(len(mid)) / 16000); math.Abs(f-1000) > 5 {
		t.Fatalf("frequency %.1f Hz after resampling, want 1000", f)
	}
}

func TestDownsampleRejectsAboveNyquist(t *testing.T) {
	// 10 kHz can't exist at 16 kHz; it must not alias down into speech.
	out := downsampleChunks(sine(10000, 24000, 24000, 10000))
	if rms := RMS(out[1000:15000]); rms > 300 {
		t.Fatalf("10 kHz leaked through at rms %.0f", rms)
	}
}
