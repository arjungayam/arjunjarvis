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
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/arjunrebel/arjunjarvis/internal/assistant"
	"github.com/arjunrebel/arjunjarvis/internal/audio"
	"github.com/arjunrebel/arjunjarvis/internal/brain"
	"github.com/arjunrebel/arjunjarvis/internal/bridge"
	"github.com/arjunrebel/arjunjarvis/internal/config"
	"github.com/arjunrebel/arjunjarvis/internal/setup"
	"github.com/arjunrebel/arjunjarvis/internal/shortcuts"
	"github.com/arjunrebel/arjunjarvis/internal/speech"
	"github.com/arjunrebel/arjunjarvis/internal/state"
	"github.com/arjunrebel/arjunjarvis/internal/stt"
	"github.com/arjunrebel/arjunjarvis/internal/tray"
	"github.com/arjunrebel/arjunjarvis/internal/ui"
	"github.com/arjunrebel/arjunjarvis/internal/wake"
)

// options are the command-line flags.
type options struct {
	text, mute, noTray, verbose bool
	envFile, say, voice         string
	settings                    string
}

// version is set by scripts/build-app.sh (-X main.version=...).
var version = "dev"

// restart is set when settings changed: main re-executes itself once run
// has shut everything down (whisper-server, audio), so new settings apply.
var restart atomic.Bool

func main() {
	var o options
	flag.BoolVar(&o.text, "text", false, "type commands instead of speaking")
	flag.StringVar(&o.envFile, "env", ".env", "path to .env file")
	flag.BoolVar(&o.mute, "mute", false, "don't speak replies")
	flag.BoolVar(&o.noTray, "notray", false, "voice mode without the menu bar icon")
	flag.BoolVar(&o.verbose, "v", false, "debug logging")
	flag.StringVar(&o.say, "say", "", "speak this text with the configured voice and exit (try voices)")
	flag.StringVar(&o.voice, "voice", "", "override JARVIS_VOICE")
	flag.StringVar(&o.settings, "settings", "", "open the settings window on a tab (setup, shortcuts, settings) and exit when it closes")
	flag.Parse()

	if o.settings != "" {
		ui.LaunchAtLogin, ui.SetLaunchAtLogin = launchAtLoginHooks()
		if err := ui.Run(o.settings); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	level := slog.LevelInfo
	if o.verbose {
		level = slog.LevelDebug
	}
	out := io.Writer(os.Stderr)
	if setup.InApp() {
		// Launched from Finder there is no terminal; keep a log file instead.
		home, _ := os.UserHomeDir()
		if f, err := os.OpenFile(filepath.Join(home, "Library", "Logs", "Jarvis.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
			out = f
		}
	}
	log := slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(log)
	log.Info("Jarvis starting", "version", version)

	err := run(o, log)
	if restart.Load() {
		log.Info("settings changed; restarting")
		exe, _ := os.Executable()
		if xerr := syscall.Exec(exe, os.Args, os.Environ()); xerr != nil {
			log.Error("restart failed", "err", xerr)
		}
	}
	if err != nil && !errors.Is(err, context.Canceled) {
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

	paths := setup.Default()
	settings := &settingsWindow{log: log}
	store := state.New(state.Snapshot{WakeWord: true, VoiceReplies: !o.mute})

	if !o.text {
		// Restart when the settings window saves (or a new API key lands).
		go watchSettings(ctx, paths.Settings, func() { restart.Store(true); cancel() })

		// First run, or something broke: open setup and wait for it.
		if why := notReady(ctx, cfg); why != "" {
			log.Info("setup needed", "why", why)
			return tray.Run(ctx, store, cfg.WakeWord, cancel, settings.Open, func() error {
				settings.Open("setup")
				for {
					select {
					case <-ctx.Done():
						return nil
					case <-time.After(2 * time.Second):
					}
					if c, err := config.Load(o.envFile); err == nil && notReady(ctx, c) == "" {
						restart.Store(true) // start for real with the finished setup
						cancel()
						return nil
					}
				}
			})
		}
	}

	if cfg.APIKey == "" {
		return errors.New("no API key: open Settings, or put ANTHROPIC_API_KEY in .env")
	}
	token, err := cfg.ReadToken()
	if err != nil {
		return err
	}

	b := brain.New(brain.NewClaude(cfg.APIBase, cfg.APIKey), bridge.New(cfg.BridgeURL, token), cfg.Model)
	b.Log = log
	b.Announce = cfg.Announce
	b.Shortcuts = &shortcuts.Store{Path: paths.Shortcuts}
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
	return tray.Run(ctx, store, asst.Wake.Word, cancel, settings.Open, voice)
}

// notReady says what's missing before Jarvis can listen, or "".
func notReady(ctx context.Context, cfg config.Config) string {
	if cfg.APIKey == "" {
		return "no API key"
	}
	if _, err := os.Stat(cfg.WhisperModel); err != nil {
		return "speech recognition model missing"
	}
	if _, err := os.Stat(filepath.Join(cfg.KokoroDir, "voices.bin")); err != nil && cfg.TTS == "kokoro" {
		return "voice model missing"
	}
	token, err := cfg.ReadToken()
	if err != nil {
		return "no bridge token"
	}
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, err := bridge.New(cfg.BridgeURL, token).Call(cctx, "list_screens", nil); err != nil {
		return "Hammerspoon bridge not answering"
	}
	return ""
}

// settingsWindow runs the settings UI as a child process (`jarvis
// -settings tab`), at most one at a time.
type settingsWindow struct {
	log *slog.Logger
	mu  sync.Mutex
	cmd *exec.Cmd
}

func (s *settingsWindow) Open(tab string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cmd != nil {
		return // already open
	}
	exe, err := os.Executable()
	if err != nil {
		s.log.Error("open settings", "err", err)
		return
	}
	cmd := exec.Command(exe, "-settings", tab)
	if err := cmd.Start(); err != nil {
		s.log.Error("open settings", "err", err)
		return
	}
	s.cmd = cmd
	go func() {
		_ = cmd.Wait()
		s.mu.Lock()
		s.cmd = nil
		s.mu.Unlock()
	}()
}

// watchSettings calls changed once when settings.json's modification time
// moves (the settings window saved, or a new API key was stored).
func watchSettings(ctx context.Context, path string, changed func()) {
	stamp := func() time.Time {
		fi, err := os.Stat(path)
		if err != nil {
			return time.Time{}
		}
		return fi.ModTime()
	}
	last := stamp()
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
		if now := stamp(); !now.Equal(last) {
			changed()
			return
		}
	}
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

// launchAtLoginHooks connects the settings window's toggle to setup's
// LaunchAgent helpers.
func launchAtLoginHooks() (func() bool, func(bool) error) {
	if !setup.InApp() {
		return func() bool { return false }, func(bool) error { return errors.New("available in Jarvis.app") }
	}
	return setup.LaunchAtLogin, setup.SetLaunchAtLogin
}
