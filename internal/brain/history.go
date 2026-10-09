package brain

import (
	"sync"
	"time"
)

// Action is one tool call made while handling a command.
type Action struct {
	Tool   string
	Input  string // JSON
	Result string // JSON result or error text, truncated
	Failed bool
}

// Turn is one handled command, kept so follow-ups like "put it back" or
// "do the same for Slack" have context.
type Turn struct {
	At      time.Time
	Command string
	Actions []Action
	Reply   string
}

// History is a bounded, concurrency-safe log of recent turns. The brain is
// normally driven by a single goroutine, but the mutex makes it safe to read
// from elsewhere (a debug UI, tests) without reasoning about who owns it.
type History struct {
	mu    sync.Mutex
	max   int
	turns []Turn
}

// NewHistory keeps at most max turns.
func NewHistory(max int) *History { return &History{max: max} }

// Add appends a turn, evicting the oldest when full.
func (h *History) Add(t Turn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.turns = append(h.turns, t)
	if len(h.turns) > h.max {
		h.turns = h.turns[len(h.turns)-h.max:]
	}
}

// Recent returns a copy, oldest first.
func (h *History) Recent() []Turn {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]Turn(nil), h.turns...)
}
