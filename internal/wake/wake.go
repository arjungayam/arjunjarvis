// Package wake finds the wake word in a transcript and filters the phrases
// Whisper invents when it is fed silence or noise.
package wake

import (
	"regexp"
	"strings"
	"unicode"
)

// wakeRe matches "Jarvis" anywhere, with an optional "hey"/"ok" in front,
// plus the spellings Whisper commonly produces for it.
var wakeRe = regexp.MustCompile(`(?i)\b(?:(?:hey|hi|ok|okay|yo)[\s,]+)?(?:jarvis|jarviss|jervis|javis|jarvas|jarves|jarbis|jar vis)\b`)

var (
	repeatedPunct = regexp.MustCompile(`([,;:])(?:\s*[,;:])+`)
	spaceBefore   = regexp.MustCompile(`\s+([,.;:!?])`)
	bracketed     = regexp.MustCompile(`\[[^\]]*\]|\([^)]*\)|\*[^*]*\*|♪+`)
)

const edgePunct = " \t\n,.;:!?-–—\"'"

// Extract reports whether the transcript contains the wake word and returns
// the command with the wake word removed:
//
//	"Jarvis, open Chrome on the left monitor."  -> "open Chrome on the left monitor", true
//	"Open Chrome, Jarvis."                      -> "Open Chrome", true
//	"Hey Jarvis."                               -> "", true   (wake word alone)
//	"open Chrome"                               -> "open Chrome", false
func Extract(transcript string) (command string, found bool) {
	if !wakeRe.MatchString(transcript) {
		return strings.Trim(transcript, edgePunct), false
	}
	s := wakeRe.ReplaceAllString(transcript, " ")
	s = repeatedPunct.ReplaceAllString(s, "$1")
	s = strings.Join(strings.Fields(s), " ")
	s = spaceBefore.ReplaceAllString(s, "$1")
	s = strings.Trim(s, edgePunct)
	s = repeatedPunct.ReplaceAllString(s, "$1")
	return s, true
}

// Clean removes Whisper's non-speech annotations like "[BLANK_AUDIO]",
// "(wind blowing)", "*music*" and collapses whitespace.
func Clean(transcript string) string {
	return strings.Join(strings.Fields(bracketed.ReplaceAllString(transcript, " ")), " ")
}

// hallucinations are phrases Whisper is known to produce from silence,
// breathing or background noise (it was trained on a lot of YouTube
// captions). Compared after normalization: lowercase, letters and spaces only.
var hallucinations = map[string]bool{
	"thank you": true, "thank you very much": true, "thank you so much": true,
	"thanks": true, "thanks for watching": true, "thank you for watching": true,
	"thanks for watching and see you next time": true,
	"please subscribe":                          true, "like and subscribe": true,
	"subtitles by the amaraorg community": true,
	"see you next time":                   true, "ill see you next time": true, "see you in the next video": true,
	"you": true, "bye": true, "bye bye": true, "the end": true,
	"so": true, "okay": true, "oh": true, "hmm": true, "um": true, "uh": true, "ah": true,
}

// IsNoise reports whether a (cleaned) transcript should be ignored entirely:
// empty, punctuation only, or a known hallucination.
func IsNoise(transcript string) bool {
	n := normalize(transcript)
	return n == "" || hallucinations[n]
}

func normalize(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		case unicode.IsSpace(r):
			b.WriteByte(' ')
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}
