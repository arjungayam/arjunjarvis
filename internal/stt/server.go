// Package stt runs whisper.cpp's whisper-server as a child process and sends
// it utterances to transcribe. Keeping one long-lived server means the model
// is loaded into memory (and onto the GPU via Metal) once, not per utterance.
package stt

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"sync"
	"syscall"
	"time"
)

// Server is a running whisper-server child process.
type Server struct {
	URL string

	cmd      *exec.Cmd
	exited   chan struct{} // closed when the process exits
	waitErr  error         // valid after exited is closed
	output   *tailBuffer
	stopOnce sync.Once
	log      *slog.Logger
}

// ServerConfig describes how to launch whisper-server.
type ServerConfig struct {
	Bin    string // path or name on $PATH
	Model  string // ggml model file
	Port   int
	Prompt string // optional initial prompt; empty by default (see config)
}

// Start launches whisper-server and blocks until it answers HTTP requests or
// fails. The caller must call Stop (it is safe to call more than once).
func Start(ctx context.Context, cfg ServerConfig, log *slog.Logger) (*Server, error) {
	if cfg.Model == "" {
		return nil, errors.New("WHISPER_MODEL is not set (see README: make whisper-model)")
	}
	if _, err := os.Stat(cfg.Model); err != nil {
		return nil, fmt.Errorf("whisper model: %w", err)
	}
	bin, err := exec.LookPath(cfg.Bin)
	if err != nil {
		return nil, fmt.Errorf("whisper-server not found (brew install whisper-cpp): %w", err)
	}

	args := []string{
		"-m", cfg.Model,
		"--host", "127.0.0.1",
		"--port", strconv.Itoa(cfg.Port),
		"-l", "en",
		"-nt",
		"-t", strconv.Itoa(min(runtime.NumCPU(), 8)),
	}
	if cfg.Prompt != "" {
		args = append(args, "--prompt", cfg.Prompt)
	}

	// A whisper-server left over from a crashed run would answer our health
	// check while the new one fails to bind. Refuse instead of guessing.
	if conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", cfg.Port), 200*time.Millisecond); err == nil {
		conn.Close()
		return nil, fmt.Errorf("port %d is already in use (stale whisper-server? try: pkill whisper-server)", cfg.Port)
	}

	s := &Server{
		URL:    fmt.Sprintf("http://127.0.0.1:%d", cfg.Port),
		exited: make(chan struct{}),
		output: &tailBuffer{max: 4096},
		log:    log,
	}
	// Deliberately exec.Command, not CommandContext: shutdown goes through
	// Stop so we can send SIGTERM to the whole process group and wait.
	s.cmd = exec.Command(bin, args...)
	s.cmd.Stdout = s.output
	s.cmd.Stderr = s.output
	// Own process group, so Stop can signal any children too and a Ctrl+C in
	// the terminal reaches us first instead of racing to the child.
	s.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	if err := s.cmd.Start(); err != nil {
		return nil, fmt.Errorf("start whisper-server: %w", err)
	}
	log.Info("whisper-server starting", "pid", s.cmd.Process.Pid, "model", cfg.Model)

	// The only goroutine that calls Wait. Closing exited publishes waitErr.
	go func() {
		s.waitErr = s.cmd.Wait()
		close(s.exited)
	}()

	if err := s.waitReady(ctx, 60*time.Second); err != nil {
		s.Stop()
		return nil, err
	}
	log.Info("whisper-server ready", "url", s.URL)
	return s, nil
}

func (s *Server) waitReady(ctx context.Context, timeout time.Duration) error {
	deadline := time.After(timeout)
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	client := &http.Client{Timeout: time.Second}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.exited:
			return fmt.Errorf("whisper-server exited during startup (%v):\n%s", s.waitErr, s.output.String())
		case <-deadline:
			return fmt.Errorf("whisper-server not ready after %s:\n%s", timeout, s.output.String())
		case <-tick.C:
			resp, err := client.Get(s.URL + "/")
			if err == nil {
				resp.Body.Close()
				if resp.StatusCode < 500 {
					return nil
				}
			}
		}
	}
}

// Exited is closed if the server process dies, so the app can shut down
// instead of silently failing every transcription.
func (s *Server) Exited() <-chan struct{} { return s.exited }

// Stop terminates the process group: SIGTERM, then SIGKILL after 3s.
func (s *Server) Stop() {
	s.stopOnce.Do(func() {
		pgid := -s.cmd.Process.Pid
		_ = syscall.Kill(pgid, syscall.SIGTERM)
		select {
		case <-s.exited:
		case <-time.After(3 * time.Second):
			_ = syscall.Kill(pgid, syscall.SIGKILL)
			<-s.exited
		}
		s.log.Info("whisper-server stopped")
	})
}

// tailBuffer keeps the last max bytes of process output for error messages.
// exec copies the child's output from its own goroutine, hence the mutex.
type tailBuffer struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - t.max; over > 0 {
		t.buf = append(t.buf[:0], t.buf[over:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}
