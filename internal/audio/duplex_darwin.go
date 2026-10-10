package audio

/*
#cgo LDFLAGS: -framework AudioToolbox -framework CoreAudio -framework CoreFoundation
#include "duplex.h"
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"runtime/cgo"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"
)

// Duplex is echo-cancelled mic + speaker through one macOS Voice Processing
// I/O unit (duplex_darwin.c). Because the assistant's voice is played by the
// same unit that records the mic, macOS subtracts it from the mic signal, so
// the user can talk over a reply and be heard instead of the reply's echo.
//
// It replaces both Mic (Run) and the standalone Play. There is one VPIO unit
// per process; StartDuplex fails if one is already running.
type Duplex struct {
	SampleRate int // mic frames are delivered at this rate (16 kHz for whisper)
	FrameSize  int

	frames  chan<- []int16 // set by Run; the audio thread sends into it
	down    *downsampler   // audio-thread only: UnitRate -> SampleRate
	pending []int16        // audio-thread only
	dropped atomic.Uint64
	handle  cgo.Handle

	playMu sync.Mutex // one clip at a time
}

var duplexRunning atomic.Bool

// UnitRate is the rate the voice-processing unit runs at, for both mic and
// speaker: VPIO won't initialize with different rates on the two sides. It
// is Kokoro's native 24 kHz, so replies play untouched (resampling them to
// 16 kHz would cut everything above 8 kHz and dull the voice); the mic is
// downsampled to SampleRate instead.
const UnitRate = 24000

// StartDuplex opens the voice-processing unit. Mic frames are discarded until
// Run is called.
func StartDuplex(sampleRate, frameSize int) (*Duplex, error) {
	if !duplexRunning.CompareAndSwap(false, true) {
		return nil, errors.New("duplex audio already running")
	}
	d := &Duplex{SampleRate: sampleRate, FrameSize: frameSize, down: newDownsampler(UnitRate, sampleRate)}
	d.handle = cgo.NewHandle(d)
	var stage *C.char
	if st := C.duplex_start(C.double(UnitRate), C.uintptr_t(d.handle), &stage); st != 0 {
		d.handle.Delete()
		duplexRunning.Store(false)
		return nil, fmt.Errorf("voice processing audio unit: %s failed (OSStatus %d)", C.GoString(stage), int(st))
	}
	return d, nil
}

// Close stops the unit. Safe to call once, after Run has returned.
func (d *Duplex) Close() {
	C.duplex_stop() // waits for in-flight callbacks
	d.handle.Delete()
	duplexRunning.Store(false)
}

// Dropped is how many mic frames were discarded because the consumer fell behind.
func (d *Duplex) Dropped() uint64 { return d.dropped.Load() }

// Run streams mic frames into out until ctx is cancelled, then closes out.
// Same contract as Mic.Run: the audio thread does a non-blocking send of
// fixed-size frames and counts drops.
func (d *Duplex) Run(ctx context.Context, out chan<- []int16) error {
	setFrames(d, out)
	<-ctx.Done()
	// Detach under the lock first, so the audio thread can't send on a
	// closed channel.
	setFrames(d, nil)
	close(out)
	return nil
}

// framesMu guards d.frames between Run (any goroutine) and the audio thread.
// The audio thread only TryLocks it, so it never blocks.
var framesMu sync.Mutex

func setFrames(d *Duplex, ch chan<- []int16) {
	framesMu.Lock()
	d.frames = ch
	framesMu.Unlock()
}

//export goDuplexMic
func goDuplexMic(h C.uintptr_t, samples *C.int16_t, n C.int) {
	d := cgo.Handle(h).Value().(*Duplex)
	if !framesMu.TryLock() {
		return
	}
	defer framesMu.Unlock()
	if d.frames == nil {
		d.pending = d.pending[:0]
		return
	}
	in := unsafe.Slice((*int16)(unsafe.Pointer(samples)), int(n))
	d.pending = d.down.process(in, d.pending)
	for len(d.pending) >= d.FrameSize {
		frame := make([]int16, d.FrameSize)
		copy(frame, d.pending)
		d.pending = append(d.pending[:0], d.pending[d.FrameSize:]...)
		select {
		case d.frames <- frame:
		default:
			d.dropped.Add(1)
		}
	}
}

// Play outputs mono float32 samples and blocks until they have been heard or
// ctx is cancelled. Cancelling silences the speaker at once: that is what
// makes a barge-in actually stop the voice. meter, if non-nil, receives the
// playback level.
func (d *Duplex) Play(ctx context.Context, samples []float32, sampleRate int, meter *Meter) error {
	if len(samples) == 0 {
		return nil
	}
	if sampleRate != UnitRate {
		samples = Resample(samples, sampleRate, UnitRate)
	}
	d.playMu.Lock()
	defer d.playMu.Unlock()
	defer meter.Reset()

	C.duplex_play((*C.float)(unsafe.Pointer(&samples[0])), C.int(len(samples)))
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	var tail int // ticks since the last sample was handed to the hardware
	for {
		select {
		case <-ctx.Done():
			C.duplex_flush()
			return ctx.Err()
		case <-tick.C:
		}
		meter.observe(float64(C.duplex_take_level()) * 32768)
		if C.duplex_remaining() == 0 {
			// The last buffer is still in the output pipeline; give it time
			// to leave the speaker.
			if tail++; tail >= 4 {
				return nil
			}
		}
	}
}

// Resample converts mono audio between rates by linear interpolation, which
// is plenty for speech going to a speaker.
func Resample(in []float32, from, to int) []float32 {
	if from == to || len(in) == 0 {
		return in
	}
	n := int(int64(len(in)) * int64(to) / int64(from))
	out := make([]float32, n)
	step := float64(from) / float64(to)
	for i := range out {
		pos := float64(i) * step
		j := int(pos)
		if j >= len(in)-1 {
			out[i] = in[len(in)-1]
			continue
		}
		frac := float32(pos - float64(j))
		out[i] = in[j]*(1-frac) + in[j+1]*frac
	}
	return out
}
