// Package ui is the settings window: first-run setup (API key, speech
// models, the Hammerspoon bridge, permissions), the user's shortcuts, and
// preferences. It is a native WKWebView window (webview_go) running in its
// own process (`jarvis -settings`), because Cocoa wants one UI event loop on
// the main thread and the main process's belongs to the menu bar icon.
//
// The page talks to Go through bound functions (window.jarvis_*). Long jobs
// (downloads, the Hammerspoon install) run in goroutines and the page polls
// their progress.
package ui

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	webview "github.com/webview/webview_go"

	"github.com/arjunrebel/arjunjarvis/internal/bridge"
	"github.com/arjunrebel/arjunjarvis/internal/config"
	"github.com/arjunrebel/arjunjarvis/internal/keychain"
	"github.com/arjunrebel/arjunjarvis/internal/setup"
	"github.com/arjunrebel/arjunjarvis/internal/shortcuts"
	"github.com/arjunrebel/arjunjarvis/internal/speech"
)

//go:embed index.html
var page string

// Launch-at-login hooks, provided by the app (setup.LaunchAtLogin).
var (
	LaunchAtLogin    = func() bool { return false }
	SetLaunchAtLogin = func(bool) error { return errors.New("only available in Jarvis.app") }
)

// job is a long-running task the page polls.
type job struct {
	mu       sync.Mutex
	running  bool
	item     string
	done     int64
	total    int64
	err      string
	finished bool
}

func (j *job) start(fn func(ctx context.Context, progress setup.Progress) error) bool {
	j.mu.Lock()
	if j.running {
		j.mu.Unlock()
		return false
	}
	*j = job{running: true}
	j.mu.Unlock()
	go func() {
		err := fn(context.Background(), func(item string, done, total int64) {
			j.mu.Lock()
			j.item, j.done, j.total = item, done, total
			j.mu.Unlock()
		})
		j.mu.Lock()
		j.running, j.finished = false, true
		if err != nil {
			j.err = err.Error()
		}
		j.mu.Unlock()
	}()
	return true
}

func (j *job) snapshot() map[string]any {
	j.mu.Lock()
	defer j.mu.Unlock()
	return map[string]any{"running": j.running, "item": j.item, "done": j.done, "total": j.total,
		"error": j.err, "finished": j.finished}
}

// Run opens the window on tab ("setup", "shortcuts" or "settings") and
// blocks until it is closed. Call it from the main goroutine.
func Run(tab string) error {
	paths := setup.Default()
	store := &shortcuts.Store{Path: paths.Shortcuts}
	var models, hammer job

	w := webview.New(false)
	if w == nil {
		return errors.New("could not open the settings window")
	}
	defer w.Destroy()
	w.SetTitle("Jarvis")
	w.SetSize(760, 700, webview.HintNone)
	activate()

	bind := func(name string, fn any) {
		if err := w.Bind("jarvis_"+name, fn); err != nil {
			panic(err)
		}
	}

	bind("status", func() map[string]any {
		key, _ := keychain.APIKey()
		hs := setup.Hammerspoon(paths)
		st := map[string]any{
			"apiKey":        mask(key),
			"modelsReady":   setup.ModelsReady(paths),
			"hammerspoon":   hs,
			"launchAtLogin": LaunchAtLogin(),
			"inApp":         setup.InApp(),
		}
		if hs.Running {
			if perms, err := bridgeCall(paths, "permissions"); err == nil {
				st["permissions"] = perms
			}
		}
		return st
	})
	bind("saveAPIKey", func(key string) (string, error) {
		key = strings.TrimSpace(key)
		if err := checkAPIKey(key); err != nil {
			return "", err
		}
		if err := keychain.SetAPIKey(key); err != nil {
			return "", fmt.Errorf("couldn't save to the keychain: %w", err)
		}
		touchSettings(paths) // tells the running app to reload
		return mask(key), nil
	})
	bind("downloadModels", func() bool {
		return models.start(func(ctx context.Context, p setup.Progress) error { return setup.DownloadModels(ctx, paths, p) })
	})
	bind("modelsProgress", func() map[string]any { return models.snapshot() })
	bind("installHammerspoon", func() bool {
		return hammer.start(func(ctx context.Context, p setup.Progress) error { return setup.InstallHammerspoon(ctx, paths, p) })
	})
	bind("hammerspoonProgress", func() map[string]any { return hammer.snapshot() })
	bind("openPrivacy", func(pane string) error {
		anchors := map[string]string{
			"microphone":    "Privacy_Microphone",
			"accessibility": "Privacy_Accessibility",
			"screen":        "Privacy_ScreenCapture",
		}
		a, ok := anchors[pane]
		if !ok {
			return fmt.Errorf("unknown pane %q", pane)
		}
		return exec.Command("/usr/bin/open", "x-apple.systempreferences:com.apple.preference.security?"+a).Run()
	})
	bind("setLaunchAtLogin", func(on bool) error { return SetLaunchAtLogin(on) })

	bind("settings", func() (map[string]any, error) {
		vals, err := config.LoadSettings(paths.Settings)
		if err != nil {
			return nil, err
		}
		return map[string]any{"values": vals, "voices": speech.KokoroVoices}, nil
	})
	bind("saveSettings", func(vals map[string]string) error {
		return config.SaveSettings(paths.Settings, vals)
	})
	bind("previewVoice", func(voice, speed string) error {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		args := []string{"-say", "Hi. This is how I'll sound.", "-voice", voice}
		cmd := exec.Command(exe, args...)
		cmd.Env = append(os.Environ(), "JARVIS_SPEED="+speed)
		return cmd.Start()
	})

	bind("shortcuts", func() ([]shortcuts.Shortcut, error) {
		list, err := store.List()
		if list == nil {
			list = []shortcuts.Shortcut{}
		}
		return list, err
	})
	bind("saveShortcuts", func(list []shortcuts.Shortcut) error { return store.Replace(list) })

	bind("close", func() { w.Terminate() })

	w.SetHtml(strings.Replace(page, "{{TAB}}", jsString(tab), 1))
	w.Run()
	return nil
}

func mask(key string) string {
	if len(key) < 12 {
		return ""
	}
	return key[:7] + "…" + key[len(key)-4:]
}

// checkAPIKey makes the cheapest authenticated call there is.
func checkAPIKey(key string) error {
	if !strings.HasPrefix(key, "sk-ant-") {
		return errors.New("that doesn't look like an Anthropic API key (they start with sk-ant-)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, config.DefaultAPIBase+"/v1/models?limit=1", nil)
	req.Header.Set("x-api-key", key)
	req.Header.Set("anthropic-version", "2023-06-01")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("couldn't reach Anthropic: %w", err)
	}
	resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return errors.New("Anthropic rejected that key")
	case resp.StatusCode/100 != 2:
		return fmt.Errorf("Anthropic answered %s", resp.Status)
	}
	return nil
}

func bridgeCall(paths setup.Paths, action string) (json.RawMessage, error) {
	tok, err := os.ReadFile(paths.Token)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return bridge.New("http://127.0.0.1:8765", strings.TrimSpace(string(tok))).Call(ctx, action, nil)
}

// touchSettings rewrites settings.json unchanged; the app watches its mtime.
func touchSettings(paths setup.Paths) {
	vals, err := config.LoadSettings(paths.Settings)
	if err == nil {
		_ = config.SaveSettings(paths.Settings, vals)
	}
}

func jsString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
