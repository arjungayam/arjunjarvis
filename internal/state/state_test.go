package state

import (
	"sync"
	"testing"
)

func TestSubscribeLatestWins(t *testing.T) {
	s := New(Snapshot{WakeWord: true})
	ch := s.Subscribe()
	if got := <-ch; !got.WakeWord || got.Mode != Listening {
		t.Fatalf("initial = %+v", got)
	}
	s.SetMode(Hearing)
	s.SetMode(Thinking)
	s.SetMode(Speaking) // subscriber hasn't read; only the newest should remain
	if got := <-ch; got.Mode != Speaking {
		t.Fatalf("got %v, want speaking", got.Mode)
	}
	select {
	case extra := <-ch:
		t.Fatalf("unexpected backlog: %+v", extra)
	default:
	}
}

func TestCompareAndSetMode(t *testing.T) {
	s := New(Snapshot{})
	if s.CompareAndSetMode(Hearing, Thinking) {
		t.Fatal("should not change from listening")
	}
	if !s.CompareAndSetMode(Listening, Hearing) || s.Get().Mode != Hearing {
		t.Fatal("should change to hearing")
	}
}

func TestAcceptingAudio(t *testing.T) {
	cases := []struct {
		s    Snapshot
		want bool
	}{
		{Snapshot{Mode: Listening}, true},
		{Snapshot{Mode: Hearing}, true},
		{Snapshot{Mode: Thinking}, false},
		{Snapshot{Mode: Speaking}, false},
		{Snapshot{Mode: Listening, Paused: true}, false},
	}
	for _, c := range cases {
		if got := c.s.AcceptingAudio(); got != c.want {
			t.Errorf("%+v: got %v", c.s, got)
		}
	}
}

// Run with -race: concurrent writers and a reader must not race or deadlock.
func TestConcurrentUpdates(t *testing.T) {
	s := New(Snapshot{})
	ch := s.Subscribe()
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-ch:
			case <-done:
				return
			}
		}
	}()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 1000; j++ {
				s.SetMode(Mode((i + j) % 4))
				s.Update(func(sn *Snapshot) { sn.Paused = !sn.Paused })
			}
		}(i)
	}
	wg.Wait()
	close(done)
}
