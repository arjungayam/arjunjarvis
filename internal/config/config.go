// Package config loads Jarvis settings. Sources, highest precedence first:
//
//  1. a .env file (developer checkouts)
//  2. settings.json in Application Support (written by the settings window)
//  3. the keychain, for the API key only
//  4. the environment
//  5. defaults
//
// Files beat the environment because the environment can carry unrelated
// values (for example an ANTHROPIC_API_KEY exported globally for another tool).
package config

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/arjunrebel/arjunjarvis/internal/keychain"
	"github.com/arjunrebel/arjunjarvis/internal/setup"
)

// Config is everything Jarvis needs at runtime.
type Config struct {
	APIKey  string // ANTHROPIC_API_KEY
	APIBase string // ANTHROPIC_BASE_URL, default https://api.anthropic.com
	Model   string // JARVIS_MODEL

	TTS       string  // JARVIS_TTS: "kokoro" (neural, local) or "say" (macOS)
	Voice     string  // JARVIS_VOICE: Kokoro voice (af_heart) or `say -v` name
	Speed     float32 // JARVIS_SPEED: Kokoro speaking rate, 1.0 = normal
	KokoroDir string  // KOKORO_DIR: extracted kokoro-multi-lang-v1_0 model

	WhisperBin    string // WHISPER_SERVER_BIN, path to whisper.cpp's whisper-server
	WhisperModel  string // WHISPER_MODEL, path to a ggml model file
	WhisperPort   int    // WHISPER_PORT
	WhisperPrompt string // WHISPER_PROMPT, optional initial prompt (off by default: it made whisper drop the wake word)

	BridgeURL string // JARVIS_BRIDGE_URL, the Hammerspoon bridge
	TokenPath string // JARVIS_TOKEN_PATH

	FollowUp time.Duration // JARVIS_FOLLOWUP, window after a reply where no wake word is needed
	Silence  time.Duration // JARVIS_SILENCE, pause that ends an utterance
	WakeWord string        // JARVIS_WAKE_WORD: "hey" (start of sentence) or a name like "jarvis" (anywhere)
	BargeIn  bool          // JARVIS_BARGE_IN: talking over a reply stops it
	Announce bool          // JARVIS_ANNOUNCE: also speak a confirmation after successful actions
	AEC      bool          // JARVIS_AEC: echo-cancelled audio (macOS voice processing) so barge-in hears the user
	Vocab    []string      // JARVIS_VOCAB: extra words to bias recognition toward (comma separated)
}

// Defaults.
const (
	DefaultModel       = "claude-haiku-5-5"
	DefaultKokoroVoice = "af_heart"
	DefaultSayVoice    = "Daniel" // en_GB
	DefaultAPIBase     = "https://api.anthropic.com"
)

// Load reads envFile (if it exists), falls back to the process environment
// for unset keys, and returns a Config with defaults filled in.
func Load(envFile string) (Config, error) {
	paths := setup.Default()
	vals, err := LoadSettings(paths.Settings)
	if err != nil {
		return Config{}, err
	}
	if envFile != "" {
		fileVals, err := ParseEnvFile(envFile)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return Config{}, err
		}
		for k, v := range fileVals {
			vals[k] = v
		}
	}
	if vals["ANTHROPIC_API_KEY"] == "" {
		if key, err := keychain.APIKey(); err == nil {
			vals["ANTHROPIC_API_KEY"] = key
		}
	}
	inApp := setup.InApp()
	get := func(key, def string) string {
		if v := vals[key]; v != "" {
			return v
		}
		// The app takes its key from the keychain only: a globally exported
		// ANTHROPIC_API_KEY belongs to some other tool (and may have no credit).
		if inApp && key == "ANTHROPIC_API_KEY" {
			return def
		}
		if v := os.Getenv(key); v != "" {
			return v
		}
		return def
	}

	home, _ := os.UserHomeDir()
	c := Config{
		APIKey:        get("ANTHROPIC_API_KEY", ""),
		APIBase:       strings.TrimRight(get("ANTHROPIC_BASE_URL", DefaultAPIBase), "/"),
		Model:         get("JARVIS_MODEL", DefaultModel),
		TTS:           get("JARVIS_TTS", "kokoro"),
		KokoroDir:     expandHome(get("KOKORO_DIR", paths.KokoroDir), home),
		WakeWord:      get("JARVIS_WAKE_WORD", "hey"),
		BargeIn:       get("JARVIS_BARGE_IN", "true") == "true",
		AEC:           get("JARVIS_AEC", "true") == "true",
		Announce:      get("JARVIS_ANNOUNCE", "false") == "true",
		Vocab:         splitList(get("JARVIS_VOCAB", "")),
		WhisperBin:    expandHome(get("WHISPER_SERVER_BIN", paths.WhisperServer), home),
		WhisperModel:  expandHome(get("WHISPER_MODEL", paths.WhisperModel), home),
		WhisperPrompt: get("WHISPER_PROMPT", ""),
		BridgeURL:     get("JARVIS_BRIDGE_URL", "http://127.0.0.1:8765"),
		TokenPath:     expandHome(get("JARVIS_TOKEN_PATH", paths.Token), home),
	}

	def := DefaultKokoroVoice
	if c.TTS == "say" {
		def = DefaultSayVoice
	}
	c.Voice = get("JARVIS_VOICE", def)

	speed, err := strconv.ParseFloat(get("JARVIS_SPEED", "1.1"), 32)
	if err != nil {
		return Config{}, fmt.Errorf("JARVIS_SPEED: %w", err)
	}
	c.Speed = float32(speed)
	if c.Silence, err = time.ParseDuration(get("JARVIS_SILENCE", "600ms")); err != nil {
		return Config{}, fmt.Errorf("JARVIS_SILENCE: %w", err)
	}
	if c.WhisperPort, err = strconv.Atoi(get("WHISPER_PORT", "8178")); err != nil {
		return Config{}, fmt.Errorf("WHISPER_PORT: %w", err)
	}
	if c.FollowUp, err = time.ParseDuration(get("JARVIS_FOLLOWUP", "6s")); err != nil {
		return Config{}, fmt.Errorf("JARVIS_FOLLOWUP: %w", err)
	}
	return c, nil
}

// LoadSettings reads settings.json: the same KEY=value names as .env, as a
// JSON object. A missing file is an empty map.
func LoadSettings(path string) (map[string]string, error) {
	vals := map[string]string{}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return vals, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &vals); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return vals, nil
}

// SaveSettings writes settings.json atomically. Empty values are dropped so
// the default applies.
func SaveSettings(path string, vals map[string]string) error {
	clean := map[string]string{}
	for k, v := range vals {
		if k == "ANTHROPIC_API_KEY" {
			continue // the key lives in the keychain, never in this file
		}
		if v = strings.TrimSpace(v); v != "" {
			clean[k] = v
		}
	}
	b, err := json.MarshalIndent(clean, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ReadToken returns the bridge token with surrounding whitespace removed.
func (c Config) ReadToken() (string, error) {
	b, err := os.ReadFile(c.TokenPath)
	if err != nil {
		return "", fmt.Errorf("read bridge token: %w (run scripts/install-hammerspoon.sh)", err)
	}
	t := strings.TrimSpace(string(b))
	if t == "" {
		return "", fmt.Errorf("bridge token %s is empty", c.TokenPath)
	}
	return t, nil
}

// ParseEnvFile parses KEY=VALUE lines. It supports comments, blank lines,
// an optional `export ` prefix, and single or double quoted values.
func ParseEnvFile(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	out := map[string]string{}
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("%s:%d: expected KEY=VALUE", path, n)
		}
		key, val = strings.TrimSpace(key), strings.TrimSpace(val)
		if len(val) >= 2 && (val[0] == '"' || val[0] == '\'') && val[len(val)-1] == val[0] {
			val = val[1 : len(val)-1]
		} else if i := strings.Index(val, " #"); i >= 0 {
			val = strings.TrimSpace(val[:i]) // trailing comment on an unquoted value
		}
		out[key] = val
	}
	return out, sc.Err()
}

func expandHome(p, home string) string {
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	return p
}

func splitList(s string) []string {
	var out []string
	for _, f := range strings.Split(s, ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}
