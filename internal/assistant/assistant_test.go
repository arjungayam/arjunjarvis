package assistant

import (
	"context"
	"io"
	"log/slog"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/arjunrebel/arjunjarvis/internal/audio"
	"github.com/arjunrebel/arjunjarvis/internal/state"
	"github.com/arjunrebel/arjunjarvis/internal/wake"
)

type fakeBrain struct {
	mu       sync.Mutex
	commands []string
}

func (f *fakeBrain) Handle(_ context.Context, cmd string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commands = append(f.commands, cmd)
	return "Done.", nil
}

func (f *fakeBrain) commandsSnapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.commands...)
}

type fakeSpeaker struct {
	mu     sync.Mutex
	said   []string
	states []state.Mode
	store  *state.Store
}

func (f *fakeSpeaker) Say(_ context.Context, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.said = append(f.said, text)
	f.states = append(f.states, f.store.Get().Mode)
	return nil
}

type fakeSTT struct{ text string }

func (f fakeSTT) Transcribe(context.Context, []byte) (string, error) { return f.text, nil }

func newTest(t *testing.T) (*Assistant, *fakeBrain, *fakeSpeaker, *time.Time) {
	store := state.New(state.Snapshot{WakeWord: true, VoiceReplies: true})
	clock := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	fb, fs := &fakeBrain{}, &fakeSpeaker{store: store}
	a := &Assistant{
		Brain: fb, Speaker: fs, State: store,
		Log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		Wake:       wake.NewMatcher("hey"),
		SampleRate: 16000,
		FollowUp:   6 * time.Second,
		Now:        func() time.Time { return clock },
	}
	return a, fb, fs, &clock
}

func TestWakeGateAndFollowUp(t *testing.T) {
	a, fb, fs, clock := newTest(t)
	ctx := context.Background()

	steps := []struct {
		advance time.Duration
		heard   string
		acted   bool
	}{
		{0, "Open Chrome.", false},                          // no wake word
		{0, "Hey, open Chrome on the left monitor.", true},  // wake word
		{3 * time.Second, "Now make it full screen.", true}, // within follow-up window
		{3 * time.Second, " Thank you.", false},             // hallucination, even in window
		{7 * time.Second, "Close Slack.", false},            // window expired
		{0, "I told him hey, close Slack.", false},          // "hey" only counts first
		{0, "Hey close Slack.", true},                       // wake word again
	}
	for i, s := range steps {
		*clock = clock.Add(s.advance)
		if got := a.HandleTranscript(ctx, s.heard); got != s.acted {
			t.Errorf("step %d %q: acted=%v want %v", i, s.heard, got, s.acted)
		}
	}
	want := []string{"open Chrome on the left monitor", "Now make it full screen.", "close Slack"}
	if len(fb.commands) != len(want) {
		t.Fatalf("commands = %q", fb.commands)
	}
	for i := range want {
		if fb.commands[i] != want[i] {
			t.Errorf("command %d = %q, want %q", i, fb.commands[i], want[i])
		}
	}
	for _, m := range fs.states {
		if m != state.Speaking {
			t.Errorf("Say called in mode %v, want speaking", m)
		}
	}
	if a.State.Get().Mode != state.Listening {
		t.Errorf("final mode = %v", a.State.Get().Mode)
	}
}

func TestWakeWordAloneOpensWindow(t *testing.T) {
	a, fb, fs, clock := newTest(t)
	ctx := context.Background()
	acked := 0
	a.Ack = func(context.Context) {
		acked++
		if a.State.Get().Mode != state.Speaking {
			t.Error("mic should be gated during the chime")
		}
	}
	a.HandleTranscript(ctx, "Hey.")
	if acked != 1 || len(fs.said) != 0 || len(fb.commands) != 0 {
		t.Fatalf("acked=%d said=%q commands=%q", acked, fs.said, fb.commands)
	}
	*clock = clock.Add(2 * time.Second)
	a.HandleTranscript(ctx, "Play some music.")
	if len(fb.commands) != 1 {
		t.Fatalf("follow-up not accepted: %q", fb.commands)
	}
}

func TestWakeWordToggleOff(t *testing.T) {
	a, fb, _, _ := newTest(t)
	a.State.Update(func(s *state.Snapshot) { s.WakeWord = false })
	a.HandleTranscript(context.Background(), "Mute.")
	if len(fb.commands) != 1 || fb.commands[0] != "Mute." {
		t.Fatalf("commands = %q", fb.commands)
	}
}

func TestVoiceRepliesOff(t *testing.T) {
	a, _, fs, _ := newTest(t)
	a.State.Update(func(s *state.Snapshot) { s.VoiceReplies = false })
	a.HandleTranscript(context.Background(), "Hey, mute.")
	if len(fs.said) != 0 {
		t.Fatalf("spoke with voice replies off: %q", fs.said)
	}
}

// TestPipeline drives Segment and Run together with synthetic audio and
// checks that one spoken burst becomes exactly one command, and that audio
// arriving while the assistant is busy is discarded.
func TestPipeline(t *testing.T) {
	a, fb, _, _ := newTest(t)
	a.STT = fakeSTT{"Hey, open Chrome."}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	frames := make(chan []int16, 512)
	utts := make(chan []int16)
	vad := audio.NewVAD(audio.DefaultVADConfig())

	frame := func(amp float64, i int) []int16 {
		f := make([]int16, 480)
		for j := range f {
			f[j] = int16(amp * math.Sin(float64(i*480+j)*0.09))
		}
		return f
	}
	i := 0
	push := func(n int, amp float64) {
		for k := 0; k < n; k++ {
			frames <- frame(amp, i)
			i++
		}
	}
	push(34, 0)    // calibrate (~1s)
	push(30, 6000) // ~0.9s of "speech"
	push(30, 0)    // ~0.9s silence ends it
	close(frames)

	done := make(chan struct{})
	go func() { a.Segment(ctx, frames, vad, utts); close(done) }()
	a.Run(ctx, utts) // returns when Segment closes utts
	<-done

	if len(fb.commands) != 1 || fb.commands[0] != "open Chrome" {
		t.Fatalf("commands = %q", fb.commands)
	}
}

// blockingSpeaker talks "forever" on its first reply (until cancelled) and
// returns immediately afterwards.
type blockingSpeaker struct {
	calls       int
	interrupted chan struct{}
}

func (s *blockingSpeaker) Say(ctx context.Context, _ string) error {
	s.calls++
	if s.calls > 1 {
		return nil
	}
	<-ctx.Done()
	close(s.interrupted)
	return ctx.Err()
}

type seqSTT struct {
	mu    sync.Mutex
	texts []string
}

func (s *seqSTT) Transcribe(context.Context, []byte) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.texts[0]
	s.texts = s.texts[1:]
	return t, nil
}

// TestBargeIn: while the first reply is playing, the user starts talking.
// The reply must stop, and what they said must become the next command
// (no wake word needed: it lands in the follow-up window).
func TestBargeIn(t *testing.T) {
	a, fb, _, _ := newTest(t)
	sp := &blockingSpeaker{interrupted: make(chan struct{})}
	a.Speaker = sp
	a.BargeIn = true
	a.Meter = &audio.Meter{}
	a.STT = &seqSTT{texts: []string{"Hey, open Chrome.", "Actually open Safari."}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	frames := make(chan []int16)
	utts := make(chan []int16)
	vad := audio.NewVAD(audio.DefaultVADConfig())
	i := 0
	frame := func(amp float64) []int16 {
		f := make([]int16, 480)
		for j := range f {
			f[j] = int16(amp * math.Sin(float64(i*480+j)*0.09))
		}
		i++
		return f
	}
	push := func(n int, amp float64) {
		for k := 0; k < n; k++ {
			frames <- frame(amp)
		}
	}

	done := make(chan struct{})
	go func() { a.Segment(ctx, frames, vad, utts); close(done) }()
	go a.Run(ctx, utts)

	push(34, 0)    // calibrate
	push(30, 6000) // "Hey, open Chrome."
	push(30, 0)    // end of utterance -> Run starts the first command

	// Wait until the reply is playing, then talk over it.
	deadline := time.Now().Add(2 * time.Second)
	for a.State.Get().Mode != state.Speaking {
		if time.Now().After(deadline) {
			t.Fatal("never started speaking")
		}
		push(1, 0)
	}
	push(30, 6000) // "Actually open Safari."
	select {
	case <-sp.interrupted:
	case <-time.After(2 * time.Second):
		t.Fatal("reply was not interrupted")
	}
	push(30, 0) // end of the barge-in utterance

	deadline = time.Now().Add(2 * time.Second)
	for len(fb.commandsSnapshot()) < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("commands = %q", fb.commandsSnapshot())
		}
		push(1, 0)
	}
	if got := fb.commandsSnapshot(); got[0] != "open Chrome" || got[1] != "Actually open Safari." {
		t.Errorf("commands = %q", got)
	}
	close(frames)
	<-done
}
