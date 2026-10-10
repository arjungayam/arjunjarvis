// Command jarvis is an always-on voice assistant for macOS.
//
//	jarvis           listen on the microphone (menu bar app)
//	jarvis -text     type commands instead of speaking
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/arjunrebel/arjunjarvis/internal/assistant"
	"github.com/arjunrebel/arjunjarvis/internal/audio"
	"github.com/arjunrebel/arjunjarvis/internal/brain"
	"github.com/arjunrebel/arjunjarvis/internal/bridge"
	"github.com/arjunrebel/arjunjarvis/internal/config"
	"github.com/arjunrebel/arjunjarvis/internal/speech"
	"github.com/arjunrebel/arjunjarvis/internal/state"
	"github.com/arjunrebel/arjunjarvis/internal/stt"
	"github.com/arjunrebel/arjunjarvis/internal/tray"
	"github.com/arjunrebel/arjunjarvis/internal/wake"
)

// options are the command-line flags.
type options struct {
	text, mute, noTray, verbose bool
	envFile, say, voice         string
}

func main() {
	var o options
	flag.BoolVar(&o.text, "text", false, "type commands instead of speaking")
	flag.StringVar(&o.envFile, "env", ".env", "path to .env file")
	flag.BoolVar(&o.mute, "mute", false, "don't speak replies")
	flag.BoolVar(&o.noTray, "notray", false, "voice mode without the menu bar icon")
	flag.BoolVar(&o.verbose, "v", false, "debug logging")
	flag.StringVar(&o.say, "say", "", "speak this text with the configured voice and exit (try voices)")
	flag.StringVar(&o.voice, "voice", "", "override JARVIS_VOICE")
	flag.Parse()

	level := slog.LevelInfo
	if o.verbose {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(log)

	if err := run(o, log); err != nil && !errors.Is(err, context.Canceled) {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

// newSpeaker loads the configured TTS engine, falling back to macOS `say`
// if Kokoro isn't available so the assistant still works.
func newSpeaker(cfg config.Config, meter *audio.Meter, log *slog.Logger) (assistant.Speaker, func()) {
	if cfg.TTS == "kokoro" {
		start := time.Now()
		k, err := speech.NewKokoro(cfg.KokoroDir, cfg.Voice, cfg.Speed)
		if err == nil {
			k.Log = log
			k.Meter = meter
			log.Info("voice ready", "engine", "kokoro", "voice", cfg.Voice, "load", time.Since(start).Round(time.Millisecond))
			return k, k.Close
		}
		log.Warn("kokoro unavailable, falling back to say", "err", err)
		cfg.Voice = config.DefaultSayVoice
	}
	return speech.Say{Voice: cfg.Voice}, func() {}
}

func run(o options, log *slog.Logger) error {
	cfg, err := config.Load(o.envFile)
	if err != nil {
		return err
	}
	if o.voice != "" {
		cfg.Voice = o.voice
	}

	// Root context: cancelled by Ctrl+C / SIGTERM. Everything downstream
	// (HTTP calls, speech, the audio pipeline, whisper-server) hangs off it.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// A second cancel source for the menu bar's Quit item.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// The speaker reports its playback level here; the segmenter reads it to
	// tell the assistant's own echo from the user talking over it.
	meter := &audio.Meter{}
	speaker, closeSpeaker := newSpeaker(cfg, meter, log)
	defer closeSpeaker()
	if o.say != "" {
		return speaker.Say(ctx, o.say)
	}

	if cfg.APIKey == "" {
		return errors.New("ANTHROPIC_API_KEY is not set (put it in .env)")
	}
	token, err := cfg.ReadToken()
	if err != nil {
		return err
	}

	b := brain.New(brain.NewClaude(cfg.APIBase, cfg.APIKey), bridge.New(cfg.BridgeURL, token), cfg.Model)
	b.Log = log
	b.Announce = cfg.Announce
	store := state.New(state.Snapshot{WakeWord: true, VoiceReplies: !o.mute})
	vadCfg := audio.DefaultVADConfig()
	vadCfg.Hangover = cfg.Silence
	asst := &assistant.Assistant{
		Brain:      b,
		Speaker:    speaker,
		State:      store,
		Log:        log,
		Wake:       wake.NewMatcher(cfg.WakeWord),
		Ack:        speech.Chime,
		BargeIn:    cfg.BargeIn,
		Meter:      meter,
		SampleRate: vadCfg.SampleRate,
		FollowUp:   cfg.FollowUp,
		EchoGuard:  250 * time.Millisecond,
	}

	if o.text {
		return runText(ctx, asst, cfg)
	}
	voice := func() error { return runVoice(ctx, asst, b.Exec, cfg, vadCfg, log) }
	if o.noTray {
		return voice()
	}
	return tray.Run(ctx, store, asst.Wake.Word, cancel, voice)
}

// runVoice starts whisper-server and the three pipeline goroutines (see
// internal/assistant/voice.go for the design). errgroup ties their lifetimes
// together: if any returns an error, gctx is cancelled and the rest unwind.
func runVoice(ctx context.Context, a *assistant.Assistant, exec brain.Executor, cfg config.Config, vadCfg audio.VADConfig, log *slog.Logger) error {
	prompt := cfg.WhisperPrompt
	if prompt == "" {
		prompt = vocabularyPrompt(ctx, exec, cfg.Vocab)
		log.Debug("whisper vocabulary", "prompt", prompt)
	}
	whisper, err := stt.Start(ctx, stt.ServerConfig{
		Bin: cfg.WhisperBin, Model: cfg.WhisperModel, Port: cfg.WhisperPort, Prompt: prompt,
	}, log)
	if err != nil {
		return err
	}
	// Runs on every exit path: normal return, error, Ctrl+C.
	defer whisper.Stop()
	a.STT = stt.NewClient(whisper.URL)

	g, gctx := errgroup.WithContext(ctx)
	frames := make(chan []int16, 64) // ~2s of 30ms frames
	utterances := make(chan []int16)
	mic := &audio.Mic{
		SampleRate: vadCfg.SampleRate,
		FrameSize:  vadCfg.FrameSize,
		OnSlowOpen: func() {
			log.Warn("still waiting for the microphone; grant your terminal Microphone access in System Settings > Privacy & Security")
		},
	}
	var source interface {
		Run(context.Context, chan<- []int16) error
		Dropped() uint64
	} = mic

	// Echo cancellation: one voice-processing unit records the mic and plays
	// the replies, so the mic doesn't hear them and the user can interrupt.
	if cfg.AEC {
		if d, err := audio.StartDuplex(vadCfg.SampleRate, vadCfg.FrameSize); err != nil {
			log.Warn("echo cancellation unavailable, using the plain mic", "err", err)
		} else {
			defer d.Close()
			source = d
			a.AEC = true
			// Replies still play through the ordinary output device
			// (audio.Play), not through the unit: macOS cancels everything
			// the Mac plays from the mic, not only the unit's own output
			// (measured: residual echo 6 vs 43 RMS through the unit), and
			// the unit's output path made the voice break up.
			log.Info("echo cancellation on")
		}
	}

	g.Go(func() error { return source.Run(gctx, frames) })
	g.Go(func() error { return a.Segment(gctx, frames, audio.NewVAD(vadCfg), utterances) })
	g.Go(func() error { return a.Run(gctx, utterances) })
	g.Go(func() error {
		select {
		case <-whisper.Exited():
			return errors.New("whisper-server exited unexpectedly")
		case <-gctx.Done():
			return nil
		}
	})

	log.Info(fmt.Sprintf("listening; say \"%s, ...\"", a.Wake.Word), "model", cfg.Model, "voice", cfg.Voice)
	err = g.Wait()
	if d := source.Dropped(); d > 0 {
		log.Warn("dropped mic frames", "count", d)
	}
	if err == nil {
		err = ctx.Err()
	}
	return err
}

// runText is a REPL for testing the brain without a microphone. Reading stdin
// happens in its own goroutine so Ctrl+C can interrupt a blocked read.
func runText(ctx context.Context, a *assistant.Assistant, cfg config.Config) error {
	fmt.Printf("Jarvis (text mode, %s). Type a command, Ctrl+C to quit.\n", cfg.Model)
	lines := make(chan string)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(os.Stdin)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()
	for {
		fmt.Print("> ")
		select {
		case <-ctx.Done():
			fmt.Println()
			return ctx.Err()
		case line, ok := <-lines:
			if !ok {
				return nil
			}
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			reply, err := a.Command(ctx, line)
			if errors.Is(err, context.Canceled) {
				return err
			}
			if reply == "" {
				reply = "(done)"
			}
			fmt.Println("Jarvis:", reply)
		}
	}
}

// vocabularyPrompt builds whisper's initial prompt from the names the user is
// likely to say: their browser, the apps they have open, and JARVIS_VOCAB.
// Measured on synthesized commands with small.en (9/15 -> 11/15), it fixed "comment tabs"
// -> "Comet tabs" and "demos" -> "Desmos" without hurting the "hey" prefix.
// (Biasing toward a wake *name* is different: prompting with "Jarvis" made
// whisper drop the name from transcripts.)
func vocabularyPrompt(ctx context.Context, exec brain.Executor, extra []string) string {
	seen := map[string]bool{}
	var words []string
	add := func(w string) {
		if w != "" && !seen[strings.ToLower(w)] && len(words) < 30 {
			seen[strings.ToLower(w)] = true
			words = append(words, w)
		}
	}
	for _, w := range extra {
		add(w)
	}
	var sys struct {
		DefaultBrowser string `json:"default_browser"`
	}
	if raw, err := exec.Call(ctx, "system_info", nil); err == nil && json.Unmarshal(raw, &sys) == nil {
		add(sys.DefaultBrowser)
	}
	var wins []struct {
		App string `json:"app"`
	}
	if raw, err := exec.Call(ctx, "list_windows", nil); err == nil && json.Unmarshal(raw, &wins) == nil {
		for _, w := range wins {
			add(w.App)
		}
	}
	for _, w := range []string{"Terminal", "Messages", "Chrome", "Slack", "Spotify", "LinkedIn", "YouTube"} {
		add(w)
	}
	return strings.Join(words, ", ") + "."
}
