// Package tray shows Jarvis's state in the macOS menu bar and exposes the
// pause / wake word / voice reply toggles.
package tray

import (
	"context"
	"fmt"
	"runtime"
	"strings"

	"fyne.io/systray"

	"github.com/arjunrebel/arjunjarvis/internal/state"
)

// Cocoa requires the UI event loop to run on the process's main thread. The
// main goroutine starts on it, and locking here (package init runs on the
// main goroutine before main) keeps the Go scheduler from moving it.
func init() { runtime.LockOSThread() }

var titles = map[string]string{
	"listening": "🎙",
	"hearing":   "👂",
	"thinking":  "💭",
	"speaking":  "🗣",
	"paused":    "⏸",
}

// Run shows the menu bar icon and runs work on a separate goroutine. It must
// be called from the main goroutine and blocks until work has returned.
//
// Shutdown is symmetric: "Quit" in the menu calls cancel, which makes work
// return; when work returns for any reason (Ctrl+C, error) we call
// systray.Quit, which makes systray.Run return here.
func Run(ctx context.Context, store *state.Store, wakeWord string, cancel context.CancelFunc, openSettings func(tab string), work func() error) error {
	done := make(chan error, 1)
	systray.Run(func() {
		m := newMenu(wakeWord)
		m.openSettings = openSettings
		go m.loop(ctx, store, cancel)
		go func() {
			done <- work()
			systray.Quit()
		}()
	}, cancel)
	cancel() // in case systray exited on its own
	return <-done
}

type menu struct {
	status, pause, wake, voice, quit *systray.MenuItem
	shortcuts, settings              *systray.MenuItem
	openSettings                     func(tab string)
}

func newMenu(wakeWord string) *menu {
	systray.SetTitle(titles["listening"])
	systray.SetTooltip("Assistant")
	m := &menu{}
	m.status = systray.AddMenuItem("Starting…", "")
	m.status.Disable()
	systray.AddSeparator()
	m.pause = systray.AddMenuItemCheckbox("Pause listening", "Stop using the microphone", false)
	m.wake = systray.AddMenuItemCheckbox(fmt.Sprintf("Require \"%s\"", wakeWord), "Only act on sentences that use the wake word", true)
	m.voice = systray.AddMenuItemCheckbox("Voice replies", "Speak replies out loud", true)
	systray.AddSeparator()
	m.shortcuts = systray.AddMenuItem("Shortcuts…", "Your own voice commands")
	m.settings = systray.AddMenuItem("Settings…", "Setup, voice, wake word")
	systray.AddSeparator()
	m.quit = systray.AddMenuItem("Quit", "")
	return m
}

// loop is the only goroutine that touches menu items. It renders every state
// change and turns clicks into state updates. It never writes the menu from
// a click directly: the click updates the Store, the Store notifies us, and
// we render. So the menu always shows the real state, whoever changed it.
func (m *menu) loop(ctx context.Context, store *state.Store, cancel context.CancelFunc) {
	updates := store.Subscribe()
	for {
		select {
		case <-ctx.Done():
			return
		case s := <-updates:
			m.render(s)
		case <-m.pause.ClickedCh:
			store.Update(func(s *state.Snapshot) { s.Paused = !s.Paused })
		case <-m.wake.ClickedCh:
			store.Update(func(s *state.Snapshot) { s.WakeWord = !s.WakeWord })
		case <-m.voice.ClickedCh:
			store.Update(func(s *state.Snapshot) { s.VoiceReplies = !s.VoiceReplies })
		case <-m.shortcuts.ClickedCh:
			if m.openSettings != nil {
				m.openSettings("shortcuts")
			}
		case <-m.settings.ClickedCh:
			if m.openSettings != nil {
				m.openSettings("settings")
			}
		case <-m.quit.ClickedCh:
			cancel()
			return
		}
	}
}

func (m *menu) render(s state.Snapshot) {
	label := s.Label()
	systray.SetTitle(titles[label])
	systray.SetTooltip("Assistant: " + label)
	m.status.SetTitle(strings.ToUpper(label[:1]) + label[1:])
	setChecked(m.pause, s.Paused)
	setChecked(m.wake, s.WakeWord)
	setChecked(m.voice, s.VoiceReplies)
}

func setChecked(item *systray.MenuItem, on bool) {
	if on {
		item.Check()
	} else {
		item.Uncheck()
	}
}
