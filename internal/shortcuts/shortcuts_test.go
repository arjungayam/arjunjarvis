package shortcuts

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestSaveReplacesByNameAndDescribe(t *testing.T) {
	s := &Store{Path: filepath.Join(t.TempDir(), "shortcuts.json")}
	if list, err := s.List(); err != nil || len(list) != 0 {
		t.Fatalf("missing file: %v %v", list, err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.Save(Shortcut{Name: "work mode", Phrases: []string{" start work ", ""}, Do: "open Slack"}))
	must(s.Save(Shortcut{Name: "Work Mode", Do: "open Slack and Messages split screen"}))
	must(s.Save(Shortcut{Name: "quiet", Do: "set volume to 10", Off: true}))
	if err := s.Save(Shortcut{Name: "empty"}); err == nil {
		t.Errorf("a shortcut without instructions must be rejected")
	}
	list, _ := s.List()
	if len(list) != 2 || list[0].Do != "open Slack and Messages split screen" {
		t.Fatalf("list = %+v", list)
	}
	d := Describe(list)
	if !strings.Contains(d, `"Work Mode": open Slack and Messages split screen`) || strings.Contains(d, "quiet") {
		t.Errorf("describe:\n%s", d)
	}
}
