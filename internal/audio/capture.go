package audio

import (
	"context"
	"encoding/binary"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/gen2brain/malgo"
)

// Mic captures 16-bit mono PCM through miniaudio (via malgo), which talks to
// CoreAudio directly: no PortAudio or other system library to install.
type Mic struct {
	SampleRate int
	FrameSize  int
	OnSlowOpen func() // called if opening the device takes more than 3s

	dropped atomic.Uint64
}

// Dropped is how many frames were discarded because the consumer fell behind.
func (m *Mic) Dropped() uint64 { return m.dropped.Load() }

// Run streams fixed-size frames into out until ctx is cancelled, then closes
// out. It returns early only if the device can't be opened.
//
// Concurrency: miniaudio invokes the data callback on its own real-time audio
// thread. That thread must never block, so the callback re-chunks samples into
// frames and does a non-blocking send; if the channel is full the frame is
// dropped and counted rather than stalling CoreAudio. Each frame is a fresh
// slice because the consumer keeps frames around (VAD preroll).
func (m *Mic) Run(ctx context.Context, out chan<- []int16) error {
	mctx, err := malgo.InitContext(nil, malgo.ContextConfig{}, nil)
	if err != nil {
		return fmt.Errorf("audio context: %w", err)
	}

	cfg := malgo.DefaultDeviceConfig(malgo.Capture)
	cfg.Capture.Format = malgo.FormatS16
	cfg.Capture.Channels = 1
	cfg.SampleRate = uint32(m.SampleRate)

	// pending is touched only by the audio thread, so it needs no lock.
	pending := make([]int16, 0, m.FrameSize*2)
	onData := func(_, in []byte, _ uint32) {
		for i := 0; i+1 < len(in); i += 2 {
			pending = append(pending, int16(binary.LittleEndian.Uint16(in[i:])))
		}
		for len(pending) >= m.FrameSize {
			frame := make([]int16, m.FrameSize)
			copy(frame, pending)
			pending = append(pending[:0], pending[m.FrameSize:]...)
			select {
			case out <- frame:
			default:
				m.dropped.Add(1)
			}
		}
	}

	// Opening the device can block indefinitely inside CoreAudio while macOS
	// waits on the microphone permission prompt. Do it on its own goroutine
	// so Ctrl+C still shuts down promptly; if we give up, the blocked cgo
	// call is abandoned (the process is exiting anyway).
	type result struct {
		dev *malgo.Device
		err error
	}
	opened := make(chan result, 1)
	go func() {
		dev, err := malgo.InitDevice(mctx.Context, cfg, malgo.DeviceCallbacks{Data: onData})
		opened <- result{dev, err}
	}()

	var dev *malgo.Device
	slow := time.After(3 * time.Second)
wait:
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-slow:
			if m.OnSlowOpen != nil {
				m.OnSlowOpen()
			}
		case r := <-opened:
			if r.err != nil {
				return fmt.Errorf("open microphone: %w", r.err)
			}
			dev = r.dev
			break wait
		}
	}
	defer func() {
		_ = mctx.Uninit()
		mctx.Free()
	}()

	if err := dev.Start(); err != nil {
		dev.Uninit()
		return fmt.Errorf("start microphone: %w", err)
	}

	<-ctx.Done()
	// Uninit stops the device and waits for any in-flight callback, so after
	// it returns nothing can send on out and closing it is safe.
	dev.Uninit()
	close(out)
	return nil
}
