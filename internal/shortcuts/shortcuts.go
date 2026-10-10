// Package shortcuts holds the user's own voice commands: a name, the phrases
// that trigger it, and what to do, in plain words ("open Slack and Messages
// split screen on the left monitor and set the volume to 20"). Claude carries
// them out with the same tools as any command, so a shortcut can do anything
// Jarvis can.
//
// They live in shortcuts.json and are re-read for every command, so edits in
// the settings window apply immediately.
package shortcuts

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Shortcut is one user-defined command.
type Shortcut struct {
	Name    string   `json:"name"`
	Phrases []string `json:"phrases"` // what the user says; Name counts too
	Do      string   `json:"do"`      // instructions, in plain words
	Off     bool     `json:"off,omitempty"`
}

// Store reads and writes shortcuts.json. Methods are safe for concurrent use
// (the settings window and the brain are different processes; within one
// process the mutex covers read-modify-write).
type Store struct {
	Path string
	mu   sync.Mutex
}

// List returns all shortcuts; a missing file is an empty list.
func (s *Store) List() ([]Shortcut, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.read()
}

func (s *Store) read() ([]Shortcut, error) {
	b, err := os.ReadFile(s.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var list []Shortcut
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, fmt.Errorf("%s: %w", s.Path, err)
	}
	return list, nil
}

// Replace writes the whole list (the settings window saves this way).
func (s *Store) Replace(list []Shortcut) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.write(list)
}

// Save adds a shortcut, replacing one with the same name (case-insensitive).
func (s *Store) Save(sc Shortcut) error {
	sc.Name = strings.TrimSpace(sc.Name)
	sc.Do = strings.TrimSpace(sc.Do)
	if sc.Name == "" || sc.Do == "" {
		return errors.New("a shortcut needs a name and something to do")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.read()
	if err != nil {
		return err
	}
	for i := range list {
		if strings.EqualFold(list[i].Name, sc.Name) {
			list[i] = sc
			return s.write(list)
		}
	}
	return s.write(append(list, sc))
}

func (s *Store) write(list []Shortcut) error {
	clean := make([]Shortcut, 0, len(list))
	for _, sc := range list {
		sc.Name, sc.Do = strings.TrimSpace(sc.Name), strings.TrimSpace(sc.Do)
		var phrases []string
		for _, p := range sc.Phrases {
			if p = strings.TrimSpace(p); p != "" {
				phrases = append(phrases, p)
			}
		}
		sc.Phrases = phrases
		if sc.Name != "" && sc.Do != "" {
			clean = append(clean, sc)
		}
	}
	b, err := json.MarshalIndent(clean, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o755); err != nil {
		return err
	}
	tmp := s.Path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.Path)
}

// Describe renders the enabled shortcuts for Claude's context, or "" if none.
func Describe(list []Shortcut) string {
	var b strings.Builder
	for _, sc := range list {
		if sc.Off {
			continue
		}
		says := append([]string{sc.Name}, sc.Phrases...)
		for i := range says {
			says[i] = fmt.Sprintf("%q", says[i])
		}
		fmt.Fprintf(&b, "- %s: %s\n", strings.Join(says, " / "), sc.Do)
	}
	return b.String()
}
