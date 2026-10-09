package wake

import "testing"

func TestExtract(t *testing.T) {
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
		cmd, found := Extract(c.in)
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
