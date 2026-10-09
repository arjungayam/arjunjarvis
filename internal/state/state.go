// Package state is the single source of truth for what Jarvis is doing and
// which toggles are on. Several goroutines read it (the audio loop decides
// whether to record, the tray renders it) and several write it, so it is a
// small mutex-guarded value with change notification over channels.
package state

import "sync"

// Mode is what the pipeline is doing right now.
type Mode int

const (
	Listening Mode = iota // waiting for speech
	Hearing               // speech in progress, recording an utterance
	Thinking              // transcribing and/or waiting on Claude + tools
	Speaking              // `say` is talking
)

func (m Mode) String() string {
	switch m {
	case Listening:
		return "listening"
	case Hearing:
		return "hearing"
	case Thinking:
		return "thinking"
	case Speaking:
		return "speaking"
	}
	return "unknown"
}

// Snapshot is an immutable copy of the state, safe to pass between goroutines.
type Snapshot struct {
	Mode         Mode
	Paused       bool // user muted the mic from the menu bar
	WakeWord     bool // require "Jarvis" (outside the follow-up window)
	VoiceReplies bool // speak replies with `say`
}

// Label is the user-facing status, with pause taking precedence.
func (s Snapshot) Label() string {
	if s.Paused {
		return "paused"
	}
	return s.Mode.String()
}

// AcceptingAudio reports whether microphone input should be recorded. We
// never record while thinking or speaking, so Jarvis can't hear itself.
func (s Snapshot) AcceptingAudio() bool {
	return !s.Paused && (s.Mode == Listening || s.Mode == Hearing)
}

// Store holds the current Snapshot.
//
// Notification design: each subscriber gets a channel with a buffer of one.
// On every change we replace whatever is buffered with the newest snapshot
// ("latest wins"). A slow subscriber therefore never blocks a writer and
// never sees a backlog of stale states, only the most recent one.
type Store struct {
	mu   sync.Mutex
	cur  Snapshot
	subs []chan Snapshot
}

// New returns a Store with the given initial state.
func New(initial Snapshot) *Store { return &Store{cur: initial} }

// Get returns the current snapshot.
func (s *Store) Get() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cur
}

// Subscribe returns a channel that receives the current snapshot immediately
// and then every subsequent change (coalesced).
func (s *Store) Subscribe() <-chan Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	ch := make(chan Snapshot, 1)
	ch <- s.cur
	s.subs = append(s.subs, ch)
	return ch
}

// SetMode sets the pipeline mode.
func (s *Store) SetMode(m Mode) { s.Update(func(sn *Snapshot) { sn.Mode = m }) }

// CompareAndSetMode sets the mode only if it currently equals from. The audio
// loop uses it so a late VAD event can't clobber a state the assistant set.
func (s *Store) CompareAndSetMode(from, to Mode) bool {
	ok := false
	s.Update(func(sn *Snapshot) {
		if sn.Mode == from {
			sn.Mode, ok = to, true
		}
	})
	return ok
}

// Update applies fn atomically and notifies subscribers if anything changed.
func (s *Store) Update(fn func(*Snapshot)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.cur
	fn(&next)
	if next == s.cur {
		return
	}
	s.cur = next
	for _, ch := range s.subs {
		select { // drop the stale buffered value, if any
		case <-ch:
		default:
		}
		ch <- next // cannot block: buffer is 1, we just emptied it, and only writers send (under mu)
	}
}
