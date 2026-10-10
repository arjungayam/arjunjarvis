package audio

import "math"

// downsampler converts a 24 kHz stream to 16 kHz (any ratio, really) with
// windowed-sinc interpolation: each output sample is the low-passed input
// evaluated at a fractional position. Streaming, so it keeps a little input
// history between calls. Used by Duplex, whose voice-processing unit runs at
// the voice's 24 kHz while whisper wants 16 kHz.
type downsampler struct {
	step   float64 // input samples per output sample (1.5 for 24k -> 16k)
	cutoff float64 // low-pass cutoff as a fraction of the input rate
	buf    []float64
	pos    float64 // next output position, in buf coordinates
}

const sincHalfWidth = 12 // taps on each side

func newDownsampler(from, to int) *downsampler {
	// Cut a little below the output Nyquist so aliasing stays out of the
	// speech band.
	return &downsampler{
		step:   float64(from) / float64(to),
		cutoff: 0.45 * float64(to) / float64(from),
		pos:    sincHalfWidth,
	}
}

func (d *downsampler) process(in []int16, out []int16) []int16 {
	for _, s := range in {
		d.buf = append(d.buf, float64(s))
	}
	for d.pos+sincHalfWidth < float64(len(d.buf)) {
		c := int(d.pos)
		var acc float64
		for k := c - sincHalfWidth + 1; k <= c+sincHalfWidth; k++ {
			t := d.pos - float64(k)
			acc += d.buf[k] * lowpass(t, d.cutoff)
		}
		out = append(out, int16(math.Max(-32768, math.Min(32767, math.Round(acc)))))
		d.pos += d.step
	}
	if drop := int(d.pos) - sincHalfWidth; drop > 0 {
		d.buf = append(d.buf[:0], d.buf[drop:]...)
		d.pos -= float64(drop)
	}
	return out
}

// lowpass is a Hann-windowed sinc with cutoff fc (cycles per input sample).
func lowpass(t, fc float64) float64 {
	w := 0.5 + 0.5*math.Cos(math.Pi*t/sincHalfWidth)
	if t == 0 {
		return 2 * fc * w
	}
	x := 2 * math.Pi * fc * t
	return 2 * fc * math.Sin(x) / x * w
}
