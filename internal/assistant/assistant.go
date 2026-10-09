// Package assistant is the orchestrator: it owns the command loop that turns
// an utterance (or typed line) into a reply and keeps the shared state in sync.
package assistant

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/arjunrebel/arjunjarvis/internal/state"
	"github.com/arjunrebel/arjunjarvis/internal/wake"
)

// Brain answers a command (implemented by *brain.Brain).
type Brain interface {
	Handle(ctx context.Context, command string) (string, error)
}

// Speaker speaks a reply and blocks until done (implemented by speech.Say).
type Speaker interface {
	Say(ctx context.Context, text string) error
}

// Transcriber turns WAV audio into text (implemented by *stt.Client).
type Transcriber interface {
	Transcribe(ctx context.Context, wav []byte) (string, error)
}

// Assistant is driven by exactly one goroutine at a time (the voice loop or
// the text REPL). That single consumer is the concurrency guarantee that
// commands never interleave: "open Chrome" finishes, including speaking,
// before the next utterance is even considered.
type Assistant struct {
	Brain   Brain
	Speaker Speaker
	STT     Transcriber
	State   *state.Store
	Log     *slog.Logger
	Wake    *wake.Matcher
	// Ack acknowledges a bare wake word ("Hey."), e.g. with a chime. If nil,
	// the assistant says "Yes?".
	Ack func(ctx context.Context)

	SampleRate int
	FollowUp   time.Duration    // after a reply, accept commands without the wake word
	EchoGuard  time.Duration    // keep the mic closed this long after speaking
	Now        func() time.Time // injectable clock for tests

	// followUntil is read and written only by the consumer goroutine
	// (Run / HandleTranscript), so it needs no lock.
	followUntil time.Time
}

// Command runs one already-gated command: thinking -> speaking -> listening.
// It returns the reply text (also printed in text mode).
func (a *Assistant) Command(ctx context.Context, cmd string) (string, error) {
	a.State.SetMode(state.Thinking)
	defer a.State.SetMode(state.Listening)

	a.Log.Info("command", "text", cmd)
	start := time.Now()
	reply, err := a.Brain.Handle(ctx, cmd)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return "", err
		}
		a.Log.Error("brain failed", "err", err)
		reply = "Sorry, something went wrong."
	}
	a.Log.Info("reply", "text", reply, "took", time.Since(start).Round(time.Millisecond))

	a.speak(ctx, reply)
	return reply, err
}

func (a *Assistant) speak(ctx context.Context, text string) {
	if text == "" || !a.State.Get().VoiceReplies {
		return
	}
	a.State.SetMode(state.Speaking)
	if err := a.Speaker.Say(ctx, text); err != nil && ctx.Err() == nil {
		a.Log.Warn("say failed", "err", err)
	}
	// Room echo of our own voice can trail `say` by a moment; wait it out
	// before the mic opens again.
	select {
	case <-ctx.Done():
	case <-time.After(a.EchoGuard):
	}
}
