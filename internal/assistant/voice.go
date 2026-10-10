package assistant

import (
	"context"
	"fmt"
	"time"

	"github.com/arjunrebel/arjunjarvis/internal/audio"
	"github.com/arjunrebel/arjunjarvis/internal/state"
	"github.com/arjunrebel/arjunjarvis/internal/wake"
)

// The voice pipeline is three goroutines connected by channels:
//
//	 Mic.Run (CoreAudio thread)      Segment                   Run
//	 ─────────────────────────      ─────────────────────     ──────────────────────────
//	 PCM ──frames (chan, buf 64)──▶ VAD, gated by state ─utt─▶ whisper → wake gate →
//	 non-blocking send; drops        drains mic constantly;     Claude → say
//	 frames if consumer stalls       discards while busy        (one command at a time)
//
// Why split Segment and Run? Run blocks for seconds on network calls and
// `say`. If it also read the mic, frames would pile up and be dropped, and
// worse, it would hear its own voice afterwards. Segment keeps draining the
// mic the whole time and simply throws frames away while the state says
// we're thinking or speaking, so the mic channel never backs up and stale
// audio never reaches whisper.
//
// The utterance channel is unbuffered: an utterance is handed over only when
// Run is ready for it, and Segment has already moved state to Thinking, which
// closes the gate. So there is never more than one utterance in flight.
//
// State is shared via *state.Store (mutex + notification channels). Segment
// moves Listening→Hearing→Thinking with CompareAndSetMode so a stale VAD event
// can never overwrite a state set by Run; Run moves Thinking→Speaking→Listening.

// Segment turns mic frames into utterances. It owns vad exclusively. It
// closes out when frames is closed or ctx ends.
func (a *Assistant) Segment(ctx context.Context, frames <-chan []int16, vad *audio.VAD, out chan<- []int16) error {
	defer close(out)
	// While the assistant speaks, keep the last ~300ms of mic audio so a
	// barge-in utterance includes its first word, and run the echo-aware
	// barge-in detector instead of the VAD.
	var (
		barge    *audio.BargeIn
		recent   [][]int16
		speaking bool
	)
	for {
		var frame []int16
		select {
		case <-ctx.Done():
			return nil
		case f, ok := <-frames:
			if !ok {
				return nil
			}
			frame = f
		}

		snap := a.State.Get()
		if a.BargeIn && snap.Mode == state.Speaking && !snap.Paused && vad.Threshold() > 0 {
			if !speaking { // a new reply started
				speaking = true
				if barge == nil {
					barge = audio.NewBargeIn(vad.Threshold())
					if a.AEC {
						barge.Floor = 1
					}
				}
				barge.Threshold = vad.Threshold()
				barge.Reset()
				recent = recent[:0]
				vad.Reset()
			}
			recent = append(recent, frame)
			if len(recent) > 10 {
				recent = recent[1:]
			}
			// Claim Hearing BEFORE stopping the reply. The other order races:
			// the reply goroutine sees playback end, moves Speaking to
			// Listening first, and this utterance would then be dropped.
			if barge.Process(audio.RMS(frame), a.Meter.Level()) &&
				a.State.CompareAndSetMode(state.Speaking, state.Hearing) {
				a.Interrupt()
				a.Log.Info("barge-in: stopped talking to listen")
				vad.StartWith(recent)
				speaking = false
			}
			continue
		}
		speaking = false

		if !snap.AcceptingAudio() {
			if vad.Active() {
				vad.Reset()
				a.State.CompareAndSetMode(state.Hearing, state.Listening)
			}
			continue
		}

		ev := vad.Process(frame)
		switch ev.Kind {
		case audio.Calibrated:
			a.Log.Info("mic calibrated", "noise", fmt.Sprintf("%.1f", ev.Noise), "threshold", int(ev.Threshold))
			if ev.Noise == 0 {
				a.Log.Warn("the microphone is delivering pure silence; macOS is probably blocking it. " +
					"Enable your terminal in System Settings > Privacy & Security > Microphone, then restart")
			}
		case audio.SpeechStart:
			a.State.CompareAndSetMode(state.Listening, state.Hearing)
		case audio.Discarded:
			a.State.CompareAndSetMode(state.Hearing, state.Listening)
		case audio.SpeechEnd:
			if !a.State.CompareAndSetMode(state.Hearing, state.Thinking) {
				continue // paused or otherwise gated mid-utterance
			}
			select {
			case out <- ev.Utterance:
			case <-ctx.Done():
				return nil
			}
		}
	}
}

// Run consumes utterances one at a time until the channel closes or ctx ends.
func (a *Assistant) Run(ctx context.Context, utterances <-chan []int16) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case pcm, ok := <-utterances:
			if !ok {
				return nil
			}
			a.handleUtterance(ctx, pcm)
		}
	}
}

func (a *Assistant) handleUtterance(ctx context.Context, pcm []int16) {
	start := time.Now()
	text, err := a.STT.Transcribe(ctx, audio.EncodeWAV(pcm, a.SampleRate))
	if err != nil {
		if ctx.Err() == nil {
			a.Log.Error("transcribe failed", "err", err)
		}
		a.toListening()
		return
	}
	a.Log.Debug("heard", "text", text, "audio", time.Duration(len(pcm))*time.Second/time.Duration(a.SampleRate),
		"stt", time.Since(start).Round(time.Millisecond))
	a.HandleTranscript(ctx, text)
}

// toListening ends a non-command transcript. Compare-and-set: the state may
// already have moved on.
func (a *Assistant) toListening() {
	a.State.CompareAndSetMode(state.Thinking, state.Listening)
}

// HandleTranscript applies the hallucination filter and wake-word gate, then
// runs the command. It reports whether the transcript was acted on.
func (a *Assistant) HandleTranscript(ctx context.Context, transcript string) bool {
	text := wake.Clean(transcript)
	if wake.IsNoise(text) {
		a.Log.Debug("ignored noise", "text", transcript)
		a.toListening()
		return false
	}

	cmd, found := a.Wake.Extract(text)
	inFollowUp := a.now().Before(a.followUntil)
	switch {
	case found:
	case inFollowUp || !a.State.Get().WakeWord:
		cmd = text
	default:
		a.Log.Info("ignored (no wake word)", "text", text)
		a.toListening()
		return false
	}

	if cmd == "" {
		// Just the wake word: acknowledge and open the follow-up window.
		a.Log.Info("wake word only")
		if a.Ack != nil {
			a.State.SetMode(state.Speaking) // keep the mic closed during the chime
			a.Ack(ctx)
		} else {
			a.speak(ctx, "Yes?")
		}
		a.finish()
		a.followUntil = a.now().Add(a.FollowUp)
		return true
	}

	a.Command(ctx, cmd)
	// The window starts after the reply finishes, so it is a true ~6s to
	// say the next thing.
	a.followUntil = a.now().Add(a.FollowUp)
	return true
}

func (a *Assistant) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}
