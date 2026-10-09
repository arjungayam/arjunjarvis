package audio

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"sync"

	"github.com/gen2brain/malgo"
)

// Play outputs mono float32 samples through the default output device and
// blocks until they have been heard or ctx is cancelled. If meter is non-nil
// it is updated with the playback level for barge-in detection.
//
// Like capture, the device callback runs on CoreAudio's real-time thread. It
// copies the next chunk of samples into the output buffer and never blocks.
// When it finds the samples exhausted it signals done, one callback after
// the final chunk was handed over, so that chunk has actually been played
// rather than just queued.
func Play(ctx context.Context, samples []float32, sampleRate int, meter *Meter) error {
	if len(samples) == 0 {
		return nil
	}
	defer meter.Reset()
	mctx, err := malgo.InitContext(nil, malgo.ContextConfig{}, nil)
	if err != nil {
		return fmt.Errorf("audio context: %w", err)
	}
	defer func() {
		_ = mctx.Uninit()
		mctx.Free()
	}()

	cfg := malgo.DefaultDeviceConfig(malgo.Playback)
	cfg.Playback.Format = malgo.FormatF32
	cfg.Playback.Channels = 1
	cfg.SampleRate = uint32(sampleRate)

	done := make(chan struct{})
	var once sync.Once
	pos := 0 // only touched by the audio thread
	onData := func(out, _ []byte, frames uint32) {
		n := int(frames)
		if pos >= len(samples) {
			clear(out)
			once.Do(func() { close(done) })
			return
		}
		var sum float64
		for i := 0; i < n; i++ {
			var v float32
			if pos < len(samples) {
				v = samples[pos]
				pos++
			}
			sum += float64(v) * float64(v)
			binary.LittleEndian.PutUint32(out[4*i:], math.Float32bits(v))
		}
		meter.observe(math.Sqrt(sum/float64(n)) * 32768) // int16 scale, like mic RMS
	}

	dev, err := malgo.InitDevice(mctx.Context, cfg, malgo.DeviceCallbacks{Data: onData})
	if err != nil {
		return fmt.Errorf("open speaker: %w", err)
	}
	defer dev.Uninit()
	if err := dev.Start(); err != nil {
		return fmt.Errorf("start speaker: %w", err)
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
