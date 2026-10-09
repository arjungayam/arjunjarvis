package wake

import "testing"

func TestExtractHey(t *testing.T) {
	m := NewMatcher("")
	cases := []struct {
		in    string
		cmd   string
		found bool
	}{
		{"Hey, open Chrome on the left monitor.", "open Chrome on the left monitor", true},
		{" hey open chrome", "open chrome", true},
		{"Hey there, mute.", "mute", true},
		{"Heya, next song.", "next song", true},
		{"Hi, close Slack.", "close Slack", true},
		{"Hay, open Safari.", "open Safari", true},
		{"\"Hey, mute.\"", "mute", true},
		{"Hey.", "", true},
		{"Hey!", "", true},
		{"Open Chrome, hey.", "Open Chrome, hey", false},  // only at the start
		{"I said hey to him", "I said hey to him", false}, // mid-sentence
		{"Heyday was great", "Heyday was great", false},   // word boundary
		{"Highlight this", "Highlight this", false},       // "hi" is a whole word only
		{"Open Chrome.", "Open Chrome", false},
	}
	for _, c := range cases {
		cmd, found := m.Extract(c.in)
		if cmd != c.cmd || found != c.found {
			t.Errorf("Extract(%q) = (%q, %v), want (%q, %v)", c.in, cmd, found, c.cmd, c.found)
		}
	}
}

func TestExtractCustomWord(t *testing.T) {
	m := NewMatcher("Computer")
	if cmd, ok := m.Extract("Open Chrome, computer."); !ok || cmd != "Open Chrome" {
		t.Errorf("got (%q, %v)", cmd, ok)
	}
	if _, ok := m.Extract("Hey, open Chrome."); ok {
		t.Error("custom word should not match hey")
	}
}

func TestExtractJarvis(t *testing.T) {
	m := NewMatcher("jarvis")
	cases := []struct {
		in    string
		cmd   string
		found bool
	}{
		{"Jarvis, open Chrome on the left monitor.", "open Chrome on the left monitor", true},
		{" Jarvis open Chrome on the left monitor", "open Chrome on the left monitor", true},
		{"Open Chrome on the left monitor, Jarvis.", "Open Chrome on the left monitor", true},
		{"Open Chrome, Jarvis, on the left monitor.", "Open Chrome, on the left monitor", true},
		{"Hey Jarvis, play some music.", "play some music", true},
		{"OK, Jarvis. Mute.", "Mute", true},
		{"jervis next track", "next track", true},
		{"JARVIS!", "", true},
		{"Hey, Jarvis.", "", true},
		{"Jarvis?", "", true},
		{"Open Chrome on the left monitor.", "Open Chrome on the left monitor", false},
		{"Travis Scott is playing", "Travis Scott is playing", false},
		{"Jarvisville is a town", "Jarvisville is a town", false}, // word boundary
		{"", "", false},
	}
	for _, c := range cases {
		cmd, found := m.Extract(c.in)
		if cmd != c.cmd || found != c.found {
			t.Errorf("Extract(%q) = (%q, %v), want (%q, %v)", c.in, cmd, found, c.cmd, c.found)
		}
	}
}

func TestCleanAndIsNoise(t *testing.T) {
	cases := []struct {
		in    string
		noise bool
	}{
		{" Thank you.", true},
		{"Thanks for watching!", true},
		{"[BLANK_AUDIO]", true},
		{"(wind blowing)", true},
		{"♪♪", true},
		{"...", true},
		{"you", true},
		{"Jarvis, thank you.", false},
		{"Open Chrome.", false},
		{"[BLANK_AUDIO] Jarvis, mute", false},
	}
	for _, c := range cases {
		if got := IsNoise(Clean(c.in)); got != c.noise {
			t.Errorf("IsNoise(Clean(%q)) = %v, want %v", c.in, got, c.noise)
		}
	}
	if got := Clean("[BLANK_AUDIO]  Jarvis,   mute (cough)"); got != "Jarvis, mute" {
		t.Errorf("Clean = %q", got)
	}
}
