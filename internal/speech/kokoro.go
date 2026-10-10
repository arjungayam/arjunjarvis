package speech

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	sherpa "github.com/k2-fsa/sherpa-onnx-go/sherpa_onnx"
	"golang.org/x/sys/unix"

	"github.com/arjunrebel/arjunjarvis/internal/audio"
)

// KokoroVoices are the English voices in Kokoro v1.0, in speaker-ID order
// (read from the model's speaker_names metadata). Prefix: a = American,
// b = British; f = female, m = male. af_heart is the best rated.
var KokoroVoices = []string{
	"af_alloy", "af_aoede", "af_bella", "af_heart", "af_jessica", "af_kore", "af_nicole",
	"af_nova", "af_river", "af_sarah", "af_sky", "am_adam", "am_echo", "am_eric",
	"am_fenrir", "am_liam", "am_michael", "am_onyx", "am_puck", "am_santa",
	"bf_alice", "bf_emma", "bf_isabella", "bf_lily", "bm_daniel", "bm_fable", "bm_george", "bm_lewis",
}

// Kokoro speaks with the Kokoro-82M neural TTS model running locally through
// sherpa-onnx. Like whisper, the model is loaded once and stays in memory, so
// a one-sentence reply synthesizes in roughly a tenth of its spoken length.
type Kokoro struct {
	mu    sync.Mutex // sherpa's OfflineTts is not documented as thread-safe
	tts   *sherpa.OfflineTts
	sid   int
	speed float32
	Log   *slog.Logger
	Meter *audio.Meter // receives the playback level, for barge-in
	// Player outputs the audio; nil means audio.Play. Set it to an
	// echo-cancelling *audio.Duplex's Play so the mic can hear the user
	// over the reply.
	Player func(ctx context.Context, samples []float32, sampleRate int, meter *audio.Meter) error
}

// NewKokoro loads the model from dir (an extracted kokoro-*-v1_0 release).
func NewKokoro(dir, voice string, speed float32) (*Kokoro, error) {
	sid := -1
	for i, v := range KokoroVoices {
		if v == voice {
			sid = i
		}
	}
	if sid < 0 {
		return nil, fmt.Errorf("unknown Kokoro voice %q (try af_heart, am_michael, bf_emma, bm_george)", voice)
	}
	// Prefer full precision: on Apple Silicon the int8 model measured ~3x
	// slower (0.83s vs 0.27s for one sentence), not faster.
	model := filepath.Join(dir, "model.onnx")
	if _, err := os.Stat(model); err != nil {
		model = filepath.Join(dir, "model.int8.onnx")
	}
	for _, p := range []string{model, filepath.Join(dir, "voices.bin"), filepath.Join(dir, "tokens.txt")} {
		if _, err := os.Stat(p); err != nil {
			return nil, fmt.Errorf("kokoro model incomplete (run make kokoro-model): %w", err)
		}
	}
	lexicon := "lexicon-us-en.txt"
	if strings.HasPrefix(voice, "b") {
		lexicon = "lexicon-gb-en.txt"
	}

	cfg := sherpa.OfflineTtsConfig{MaxNumSentences: 1}
	cfg.Model.Kokoro = sherpa.OfflineTtsKokoroModelConfig{
		Model:       model,
		Voices:      filepath.Join(dir, "voices.bin"),
		Tokens:      filepath.Join(dir, "tokens.txt"),
		DataDir:     filepath.Join(dir, "espeak-ng-data"),
		DictDir:     filepath.Join(dir, "dict"),
		Lexicon:     filepath.Join(dir, lexicon),
		Lang:        "en-us",
		LengthScale: 1.0,
	}
	if strings.HasPrefix(voice, "b") {
		cfg.Model.Kokoro.Lang = "en" // eSpeak's British English; it has no "en-gb" voice
	}
	cfg.Model.NumThreads = kokoroThreads()
	tts := sherpa.NewOfflineTts(&cfg)
	if tts == nil {
		return nil, fmt.Errorf("failed to load Kokoro from %s", dir)
	}
	k := &Kokoro{tts: tts, sid: sid, speed: speed}
	k.synthesize("Ready.") // warm-up: first inference is slower
	return k, nil
}

func (k *Kokoro) synthesize(text string) *sherpa.GeneratedAudio {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.tts.Generate(text, k.sid, k.speed)
}

// Say synthesizes text and plays it, blocking until playback ends.
// Cancelling ctx stops playback immediately.
func (k *Kokoro) Say(ctx context.Context, text string) error {
	start := time.Now()
	gen := k.synthesize(text)
	if gen == nil || len(gen.Samples) == 0 {
		return fmt.Errorf("kokoro produced no audio for %q", text)
	}
	if k.Log != nil {
		k.Log.Debug("tts", "synth", time.Since(start).Round(time.Millisecond),
			"audio", time.Duration(len(gen.Samples))*time.Second/time.Duration(gen.SampleRate))
	}
	play := k.Player
	if play == nil {
		play = audio.Play
	}
	return play(ctx, gen.Samples, gen.SampleRate, k.Meter)
}

// Close frees the model.
func (k *Kokoro) Close() {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.tts != nil {
		sherpa.DeleteOfflineTts(k.tts)
		k.tts = nil
	}
}

// kokoroThreads defaults to the number of performance cores (efficiency
// cores slow ONNX inference down); KOKORO_THREADS overrides it.
func kokoroThreads() int {
	if n, err := strconv.Atoi(os.Getenv("KOKORO_THREADS")); err == nil && n > 0 {
		return n
	}
	if n, err := unix.SysctlUint32("hw.perflevel0.physicalcpu"); err == nil && n > 0 {
		return int(n)
	}
	return max(runtime.NumCPU()/2, 1)
}
