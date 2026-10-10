package setup

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// hsEnv is where Hammerspoon lives and how to drive it. Tests swap in temp
// directories and fakes, so they never touch the real ~/.hammerspoon or
// /Applications.
type hsEnv struct {
	Home       string // the user's home directory
	Apps       string // /Applications
	BridgeURL  string // http://127.0.0.1:8765/
	ReleaseAPI string // GitHub "latest release" endpoint for Hammerspoon
	HTTP       *http.Client
	Run        func(ctx context.Context, name string, args ...string) error // exec, fakeable
}

func defaultHSEnv() hsEnv {
	home, _ := os.UserHomeDir()
	return hsEnv{
		Home:       home,
		Apps:       "/Applications",
		BridgeURL:  "http://127.0.0.1:8765/",
		ReleaseAPI: "https://api.github.com/repos/Hammerspoon/hammerspoon/releases/latest",
		HTTP:       &http.Client{Timeout: 10 * time.Minute},
		Run: func(ctx context.Context, name string, args ...string) error {
			out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
			if err != nil {
				return fmt.Errorf("%s: %v: %s", name, err, strings.TrimSpace(string(out)))
			}
			return nil
		},
	}
}

func (e hsEnv) app() string     { return filepath.Join(e.Apps, "Hammerspoon.app") }
func (e hsEnv) hsDir() string   { return filepath.Join(e.Home, ".hammerspoon") }
func (e hsEnv) initLua() string { return filepath.Join(e.hsDir(), "init.lua") }
func (e hsEnv) bridgeLua() string {
	return filepath.Join(e.hsDir(), "jarvis.lua")
}

// The lines init.lua must contain; appended (never rewritten) when missing.
const (
	ipcLine    = `require("hs.ipc")`
	jarvisLine = `jarvis = require("jarvis")`
)

func hammerspoonState(p Paths) HammerspoonState { return defaultHSEnv().state(p) }

func installHammerspoon(ctx context.Context, p Paths, progress Progress) error {
	return defaultHSEnv().install(ctx, p, progress)
}

func (e hsEnv) state(p Paths) HammerspoonState {
	var s HammerspoonState
	_, err := os.Stat(e.app())
	s.Installed = err == nil
	s.Configured = e.configured(p)
	s.Running = e.bridgeAnswers(p)
	return s
}

func (e hsEnv) configured(p Paths) bool {
	init, err := os.ReadFile(e.initLua())
	if err != nil || !bytes.Contains(init, []byte(ipcLine)) || !bytes.Contains(init, []byte(`require("jarvis")`)) {
		return false
	}
	return e.bridgeScriptCurrent(p)
}

// bridgeScriptCurrent: a symlink is a developer's checkout and counts as
// current; a copied file must match the app's bundled script.
func (e hsEnv) bridgeScriptCurrent(p Paths) bool {
	st, err := os.Lstat(e.bridgeLua())
	if err != nil {
		return false
	}
	if st.Mode()&os.ModeSymlink != 0 {
		_, err := os.Stat(e.bridgeLua()) // not dangling
		return err == nil
	}
	if p.HammerspoonLua == "" {
		return true // source build: nothing to compare against
	}
	have, err1 := os.ReadFile(e.bridgeLua())
	want, err2 := os.ReadFile(p.HammerspoonLua)
	return err1 == nil && err2 == nil && bytes.Equal(have, want)
}

func (e hsEnv) bridgeAnswers(p Paths) bool {
	token, err := os.ReadFile(p.Token)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, e.BridgeURL,
		strings.NewReader(`{"action":"list_screens","args":{}}`))
	req.Header.Set("X-Jarvis-Token", strings.TrimSpace(string(token)))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var r struct {
		OK bool `json:"ok"`
	}
	return json.NewDecoder(resp.Body).Decode(&r) == nil && r.OK
}

func (e hsEnv) install(ctx context.Context, p Paths, progress Progress) error {
	if progress == nil {
		progress = func(string, int64, int64) {}
	}
	if _, err := os.Stat(e.app()); err != nil {
		if err := e.downloadApp(ctx, p, progress); err != nil {
			return fmt.Errorf("install Hammerspoon: %w", err)
		}
	}
	progress("configuring Hammerspoon", 0, -1)
	if err := e.writeConfig(p); err != nil {
		return err
	}
	if err := ensureToken(p.Token); err != nil {
		return err
	}
	return e.restart(ctx)
}

// downloadApp installs the latest Hammerspoon release into Apps.
func (e hsEnv) downloadApp(ctx context.Context, p Paths, progress Progress) error {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, e.ReleaseAPI, nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := e.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("release lookup: %s", resp.Status)
	}
	var rel struct {
		Assets []struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
			Size int64  `json:"size"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return err
	}
	var asset remoteFile
	for _, a := range rel.Assets {
		if strings.HasPrefix(a.Name, "Hammerspoon") && strings.HasSuffix(a.Name, ".zip") {
			asset = remoteFile{Name: "Hammerspoon", URL: a.URL, Size: a.Size}
			break
		}
	}
	if asset.URL == "" {
		return errors.New("no Hammerspoon zip in the latest release")
	}

	tmp, err := os.MkdirTemp("", "jarvis-hs-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	zip := filepath.Join(tmp, "Hammerspoon.zip")
	if err := download(ctx, e.HTTP, asset, zip, progress); err != nil {
		return err
	}
	unpacked := filepath.Join(tmp, "unpacked")
	if err := e.Run(ctx, "/usr/bin/ditto", "-x", "-k", zip, unpacked); err != nil {
		return err
	}
	src := filepath.Join(unpacked, "Hammerspoon.app")
	if _, err := os.Stat(src); err != nil {
		return errors.New("zip did not contain Hammerspoon.app")
	}
	// Downloaded by us, not a browser, so there's normally no quarantine
	// flag; strip it anyway so Gatekeeper doesn't block the first launch.
	_ = e.Run(ctx, "/usr/bin/xattr", "-dr", "com.apple.quarantine", src)
	return e.Run(ctx, "/usr/bin/ditto", src, e.app())
}

// writeConfig installs jarvis.lua and the two init.lua lines, preserving
// whatever else the user has in their Hammerspoon config.
func (e hsEnv) writeConfig(p Paths) error {
	if err := os.MkdirAll(e.hsDir(), 0o755); err != nil {
		return err
	}
	if st, err := os.Lstat(e.bridgeLua()); err == nil && st.Mode()&os.ModeSymlink != 0 {
		// A developer's symlink to their checkout: leave it alone.
	} else if p.HammerspoonLua != "" {
		src, err := os.ReadFile(p.HammerspoonLua)
		if err != nil {
			return fmt.Errorf("bundled bridge script: %w", err)
		}
		if err := writeAtomic(e.bridgeLua(), src, 0o644); err != nil {
			return err
		}
	} else if err != nil {
		return errors.New("no bridge script to install (run from Jarvis.app, or use scripts/install-hammerspoon.sh)")
	}

	init, err := os.ReadFile(e.initLua())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var add strings.Builder
	if !bytes.Contains(init, []byte(ipcLine)) {
		add.WriteString("\n-- lets the `hs` CLI talk to Hammerspoon\n" + ipcLine + "\n")
	}
	if !bytes.Contains(init, []byte(`require("jarvis")`)) {
		add.WriteString("\n-- Jarvis voice assistant bridge (global keeps it alive)\n" + jarvisLine + "\n")
		// Jarvis needs the bridge whenever it runs, so Hammerspoon starts
		// at login too. Only added along with the require, so a user who
		// turned it off later isn't overridden.
		add.WriteString("hs.autoLaunch(true)\n")
	}
	if add.Len() == 0 {
		return nil
	}
	f, err := os.OpenFile(e.initLua(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(add.String()); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// restart (re)launches Hammerspoon so it loads the new config. `hs.reload()`
// over IPC can wedge, so it's a quit and relaunch.
func (e hsEnv) restart(ctx context.Context) error {
	_ = e.Run(ctx, "/usr/bin/killall", "Hammerspoon") // fails harmlessly if not running
	time.Sleep(time.Second)
	return e.Run(ctx, "/usr/bin/open", "-g", e.app())
}

// ensureToken creates the shared secret the bridge checks, if missing.
func ensureToken(path string) error {
	if b, err := os.ReadFile(path); err == nil && len(bytes.TrimSpace(b)) > 0 {
		return nil
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return err
	}
	return writeAtomic(path, []byte(hex.EncodeToString(buf)+"\n"), 0o600)
}

func writeAtomic(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-")
	if err != nil {
		return err
	}
	if _, err := io.Copy(tmp, bytes.NewReader(data)); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}
