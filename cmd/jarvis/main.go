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

	"github.com/arjunrebel/arjunjarvis/internal/assistant"
	"github.com/arjunrebel/arjunjarvis/internal/brain"
	"github.com/arjunrebel/arjunjarvis/internal/bridge"
	"github.com/arjunrebel/arjunjarvis/internal/config"
	"github.com/arjunrebel/arjunjarvis/internal/speech"
	"github.com/arjunrebel/arjunjarvis/internal/state"
)

func main() {
	var (
		textMode = flag.Bool("text", false, "type commands instead of speaking")
		envFile  = flag.String("env", ".env", "path to .env file")
		mute     = flag.Bool("mute", false, "don't speak replies")
		verbose  = flag.Bool("v", false, "debug logging")
	)
	flag.Parse()

	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(log)

	if err := run(*textMode, *envFile, *mute, log); err != nil && !errors.Is(err, context.Canceled) {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(textMode bool, envFile string, mute bool, log *slog.Logger) error {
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

	b := brain.New(brain.NewClaude(cfg.APIBase, cfg.APIKey), bridge.New(cfg.BridgeURL, token), cfg.Model)
	b.Log = log
	store := state.New(state.Snapshot{WakeWord: true, VoiceReplies: !mute})
	asst := &assistant.Assistant{
		Brain:   b,
		Speaker: speech.Say{Voice: cfg.Voice},
		State:   store,
		Log:     log,
	}

	if textMode {
		return runText(ctx, asst, cfg)
	}
	return errors.New("voice mode is not built yet; use -text")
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
