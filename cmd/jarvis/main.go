// Command jarvis is an always-on voice assistant for macOS.
//
//	jarvis           listen on the microphone (menu bar app)
//	jarvis -text     type commands instead of speaking
package main

import (
	"bufio"
	"context"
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
)

func main() {
	var (
		textMode = flag.Bool("text", false, "type commands instead of speaking")
		envFile  = flag.String("env", ".env", "path to .env file")
		mute     = flag.Bool("mute", false, "don't speak replies")
		noTray   = flag.Bool("notray", false, "voice mode without the menu bar icon")
		verbose  = flag.Bool("v", false, "debug logging")
	)
	flag.Parse()

	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(log)

	if err := run(*textMode, *noTray, *envFile, *mute, log); err != nil && !errors.Is(err, context.Canceled) {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(textMode, noTray bool, envFile string, mute bool, log *slog.Logger) error {
	cfg, err := config.Load(envFile)
	if err != nil {
		return err
	}
	if cfg.APIKey == "" {
		return errors.New("ANTHROPIC_API_KEY is not set (put it in .env)")
	}
	token, err := cfg.ReadToken()
	if err != nil {
		return err
	}

	// Root context: cancelled by Ctrl+C / SIGTERM. Everything downstream
	// (HTTP calls, `say`, the audio pipeline, whisper-server) hangs off it.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// A second cancel source for the menu bar's Quit item.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	b := brain.New(brain.NewClaude(cfg.APIBase, cfg.APIKey), bridge.New(cfg.BridgeURL, token), cfg.Model)
	b.Log = log
	store := state.New(state.Snapshot{WakeWord: true, VoiceReplies: !mute})
	vadCfg := audio.DefaultVADConfig()
	asst := &assistant.Assistant{
		Brain:      b,
		Speaker:    speech.Say{Voice: cfg.Voice},
		State:      store,
		Log:        log,
		SampleRate: vadCfg.SampleRate,
		FollowUp:   cfg.FollowUp,
		EchoGuard:  250 * time.Millisecond,
	}

	if textMode {
		return runText(ctx, asst, cfg)
	}
	voice := func() error { return runVoice(ctx, asst, cfg, vadCfg, log) }
	if noTray {
		return voice()
	}
	return tray.Run(ctx, store, cancel, voice)
}

// runVoice starts whisper-server and the three pipeline goroutines (see
// internal/assistant/voice.go for the design). errgroup ties their lifetimes
// together: if any returns an error, gctx is cancelled and the rest unwind.
func runVoice(ctx context.Context, a *assistant.Assistant, cfg config.Config, vadCfg audio.VADConfig, log *slog.Logger) error {
	whisper, err := stt.Start(ctx, stt.ServerConfig{
		Bin: cfg.WhisperBin, Model: cfg.WhisperModel, Port: cfg.WhisperPort, Prompt: cfg.WhisperPrompt,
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

	g.Go(func() error { return mic.Run(gctx, frames) })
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

	log.Info("listening; say \"Jarvis, ...\"", "model", cfg.Model, "voice", cfg.Voice)
	err = g.Wait()
	if d := mic.Dropped(); d > 0 {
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
			fmt.Println("Jarvis:", reply)
		}
	}
}
