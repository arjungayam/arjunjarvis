// Package speech speaks text with the macOS `say` command.
package speech

import (
	"context"
	"os/exec"
	"strconv"
)

// Say speaks with a fixed voice. Each call blocks until speech finishes, which
// is what lets the assistant keep the mic closed while talking.
type Say struct {
	Voice string // e.g. "Daniel" (en_GB); `say -v '?'` lists voices
	Rate  int    // words per minute; 0 = system default
}

// Say speaks text. Cancelling ctx kills `say` mid-sentence (Ctrl+C, Quit).
func (s Say) Say(ctx context.Context, text string) error {
	args := []string{}
	if s.Voice != "" {
		args = append(args, "-v", s.Voice)
	}
	if s.Rate > 0 {
		args = append(args, "-r", strconv.Itoa(s.Rate))
	}
	args = append(args, "--", text)
	return exec.CommandContext(ctx, "say", args...).Run()
}

// Chime plays a short system sound to acknowledge a bare wake word, which
// feels faster and less intrusive than speaking "Yes?".
func Chime(ctx context.Context) {
	_ = exec.CommandContext(ctx, "afplay", "/System/Library/Sounds/Pop.aiff").Run()
}
