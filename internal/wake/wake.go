// Package wake finds the wake word in a transcript and filters the phrases
// Whisper invents when it is fed silence or noise.
package wake

import (
	"regexp"
	"strings"
	"unicode"
)

// Matcher finds a wake word in a transcript and strips it out.
//
// A name like "jarvis" is matched anywhere in the sentence ("Open Chrome,
// Jarvis"). A bare "hey" is far too common in conversation for that, so it
// only counts as the first word of an utterance ("Hey, open Chrome").
type Matcher struct {
	Word      string // as configured, for display
	re        *regexp.Regexp
	startOnly bool
}

// NewMatcher returns a matcher for word; "" means "hey".
func NewMatcher(word string) *Matcher {
	w := strings.ToLower(strings.TrimSpace(word))
	switch w {
	case "", "hey":
		// Whisper writes the greeting several ways. Longer forms first:
		// alternation is leftmost-first, and "hey there" must win over "hey".
		return &Matcher{Word: "hey", startOnly: true,
			re: regexp.MustCompile(`(?i)^[\s"'“]*(?:hey there|heya|hey|hay|hi)\b`)}
	case "jarvis":
		// The name plus the spellings Whisper commonly produces for it.
		return &Matcher{Word: "Jarvis",
			re: regexp.MustCompile(`(?i)\b(?:(?:hey|hi|ok|okay|yo)[\s,]+)?(?:jarvis|jarviss|jervis|javis|jarvas|jarves|jarbis|jar vis)\b`)}
	default:
		return &Matcher{Word: word,
			re: regexp.MustCompile(`(?i)\b(?:(?:hey|hi|ok|okay|yo)[\s,]+)?` + regexp.QuoteMeta(w) + `\b`)}
	}
}

var (
	repeatedPunct = regexp.MustCompile(`([,;:])(?:\s*[,;:])+`)
	spaceBefore   = regexp.MustCompile(`\s+([,.;:!?])`)
	bracketed     = regexp.MustCompile(`\[[^\]]*\]|\([^)]*\)|\*[^*]*\*|♪+`)
)

const edgePunct = " \t\n,.;:!?-–—\"'"

// Extract reports whether the transcript contains the wake word and returns
// the command with the wake word removed. With "hey":
//
//	"Hey, open Chrome on the left monitor."  -> "open Chrome on the left monitor", true
//	"Hey."                                    -> "", true   (wake word alone)
//	"Open Chrome, hey."                       -> "Open Chrome, hey", false
//
// With "jarvis": "Open Chrome, Jarvis." -> "Open Chrome", true.
func (m *Matcher) Extract(transcript string) (command string, found bool) {
	if !m.re.MatchString(transcript) {
		return strings.Trim(transcript, edgePunct), false
	}
	var s string
	if m.startOnly {
		s = transcript[m.re.FindStringIndex(transcript)[1]:]
	} else {
		s = m.re.ReplaceAllString(transcript, " ")
	}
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
