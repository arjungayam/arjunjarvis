// Package setup is everything a fresh Mac needs before Jarvis can run: where
// the app keeps its files, downloading the speech models, and installing the
// Hammerspoon bridge. The onboarding window and the app's startup use it.
package setup

import (
	"context"
	"os"
	"path/filepath"
)

// Paths are the files Jarvis uses. Inside Jarvis.app, whisper-server comes
// from Contents/MacOS and the bridge script from Contents/Resources; in a
// source checkout they fall back to the developer's locations (brew's
// whisper-server, ./hammerspoon).
type Paths struct {
	Support        string // ~/Library/Application Support/Jarvis
	Settings       string // Support/settings.json
	Shortcuts      string // Support/shortcuts.json
	Models         string // Support/models
	WhisperModel   string // Models/whisper/ggml-small.en.bin
	KokoroDir      string // Models/kokoro/kokoro-multi-lang-v1_0
	WhisperServer  string // Contents/MacOS/whisper-server, or "whisper-server" on $PATH
	HammerspoonLua string // jarvis.lua to install into ~/.hammerspoon
	Token          string // ~/.jarvis_token, shared with the bridge
}

// Default returns the paths for this user and this build.
func Default() Paths {
	home, _ := os.UserHomeDir()
	support := filepath.Join(home, "Library", "Application Support", "Jarvis")
	models := filepath.Join(support, "models")
	p := Paths{
		Support:       support,
		Settings:      filepath.Join(support, "settings.json"),
		Shortcuts:     filepath.Join(support, "shortcuts.json"),
		Models:        models,
		WhisperModel:  filepath.Join(models, "whisper", "ggml-small.en.bin"),
		KokoroDir:     filepath.Join(models, "kokoro", "kokoro-multi-lang-v1_0"),
		WhisperServer: "whisper-server",
		Token:         filepath.Join(home, ".jarvis_token"),
	}
	if res := Resources(); res != "" {
		// whisper-server sits next to the main binary, with the ggml
		// backends (.so) it loads from its own directory.
		p.WhisperServer = filepath.Join(filepath.Dir(res), "MacOS", "whisper-server")
		p.HammerspoonLua = filepath.Join(res, "hammerspoon", "jarvis.lua")
	}
	return p
}

// Resources is Contents/Resources when running from Jarvis.app, else "".
func Resources() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	exe, _ = filepath.EvalSymlinks(exe)
	res := filepath.Join(filepath.Dir(exe), "..", "Resources")
	if _, err := os.Stat(filepath.Join(res, "hammerspoon", "jarvis.lua")); err != nil {
		return ""
	}
	return filepath.Clean(res)
}

// InApp reports whether this process runs from an app bundle.
func InApp() bool { return Resources() != "" }

// Progress reports download progress; total is -1 when unknown.
type Progress func(item string, done, total int64)

// ModelsReady reports whether both speech models are fully downloaded.
func ModelsReady(p Paths) bool { return modelsReady(p) }

// DownloadModels fetches the whisper and Kokoro models into p.Models,
// resuming partial downloads and skipping what is already there.
func DownloadModels(ctx context.Context, p Paths, progress Progress) error {
	return downloadModels(ctx, p, progress)
}

// HammerspoonState is what the onboarding checklist shows.
type HammerspoonState struct {
	Installed  bool // /Applications/Hammerspoon.app exists
	Configured bool // ~/.hammerspoon/init.lua loads jarvis and jarvis.lua is current
	Running    bool // the bridge answers on localhost:8765
}

// Hammerspoon checks the bridge's install state.
func Hammerspoon(p Paths) HammerspoonState { return hammerspoonState(p) }

// InstallHammerspoon downloads Hammerspoon if needed, installs the bridge
// script and config (without clobbering the user's own init.lua), creates
// the token, and starts Hammerspoon.
func InstallHammerspoon(ctx context.Context, p Paths, progress Progress) error {
	return installHammerspoon(ctx, p, progress)
}
