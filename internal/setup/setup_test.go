package setup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// rangeServer serves data with Range support (http.ServeContent) and can
// cut the connection after `cut` bytes to simulate a dropped download.
func rangeServer(t *testing.T, data []byte, cut int) (*httptest.Server, *atomic.Int32) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if cut > 0 && n == 1 && r.Header.Get("Range") == "" {
			w.Header().Set("Content-Length", fmt.Sprint(len(data)))
			w.WriteHeader(http.StatusOK)
			w.Write(data[:cut])
			if hj, ok := w.(http.Hijacker); ok {
				conn, _, _ := hj.Hijack()
				conn.Close()
			}
			return
		}
		http.ServeContent(w, r, "f", time.Time{}, bytes.NewReader(data))
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func TestDownloadResumesAfterDrop(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789"), 100_000) // 1 MB
	srv, calls := rangeServer(t, data, 300_000)
	dest := filepath.Join(t.TempDir(), "model.bin")
	f := remoteFile{Name: "m", URL: srv.URL, Size: int64(len(data)), SHA256: sum(data)}

	err := download(context.Background(), srv.Client(), f, dest, nil)
	if err == nil {
		t.Fatal("first attempt should fail on the dropped connection")
	}
	st, _ := os.Stat(dest + ".part")
	if st == nil || st.Size() == 0 || st.Size() >= int64(len(data)) {
		t.Fatalf("expected a partial .part file, got %v", st)
	}

	var last int64
	err = download(context.Background(), srv.Client(), f, dest, func(_ string, done, _ int64) { last = done })
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	got, _ := os.ReadFile(dest)
	if !bytes.Equal(got, data) {
		t.Fatal("resumed file differs")
	}
	if last != int64(len(data)) {
		t.Errorf("final progress %d, want %d", last, len(data))
	}
	if calls.Load() != 2 {
		t.Errorf("calls = %d, want 2 (drop + ranged resume)", calls.Load())
	}
	if _, err := os.Stat(dest + ".part"); !os.IsNotExist(err) {
		t.Error(".part left behind")
	}
}

func TestDownloadRejectsBadChecksum(t *testing.T) {
	data := []byte("hello world")
	srv, _ := rangeServer(t, data, 0)
	dest := filepath.Join(t.TempDir(), "x")
	f := remoteFile{URL: srv.URL, Size: int64(len(data)), SHA256: sum([]byte("other"))}
	if err := download(context.Background(), srv.Client(), f, dest, nil); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("err = %v", err)
	}
	for _, p := range []string{dest, dest + ".part"} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s should not exist after a bad checksum", p)
		}
	}
}

func TestDownloadHonoursContext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000000")
		w.WriteHeader(200)
		w.Write(make([]byte, 1000))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	err := download(ctx, srv.Client(), remoteFile{URL: srv.URL, Size: 1000000}, filepath.Join(t.TempDir(), "x"), nil)
	if err == nil {
		t.Fatal("expected cancellation error")
	}
}

// The user's real models, linked into a scratch Paths, count as ready.
func TestModelsReadyWithRealModels(t *testing.T) {
	home, _ := os.UserHomeDir()
	whisper := filepath.Join(home, "models/whisper/ggml-small.en.bin")
	kokoro := filepath.Join(home, "models/kokoro/kokoro-multi-lang-v1_0")
	if _, err := os.Stat(whisper); err != nil {
		t.Skip("no local models")
	}
	dir := t.TempDir()
	p := Paths{WhisperModel: filepath.Join(dir, "whisper", "ggml-small.en.bin"), KokoroDir: filepath.Join(dir, "kokoro", "kokoro-multi-lang-v1_0")}
	if ModelsReady(p) {
		t.Fatal("empty dir reported ready")
	}
	os.MkdirAll(filepath.Dir(p.WhisperModel), 0o755)
	os.MkdirAll(filepath.Dir(p.KokoroDir), 0o755)
	os.Symlink(whisper, p.WhisperModel)
	if ModelsReady(p) {
		t.Fatal("ready without kokoro")
	}
	os.Symlink(kokoro, p.KokoroDir)
	if !ModelsReady(p) {
		t.Fatal("real models not detected as ready")
	}
}

func TestExtractKokoroSkipsInt8(t *testing.T) {
	src := filepath.Join(t.TempDir(), "kokoro-multi-lang-v1_0")
	os.MkdirAll(filepath.Join(src, "espeak-ng-data"), 0o755)
	os.MkdirAll(filepath.Join(src, "dict"), 0o755)
	for _, f := range []string{"model.onnx", "model.int8.onnx", "voices.bin", "tokens.txt", "lexicon-us-en.txt", "lexicon-gb-en.txt"} {
		os.WriteFile(filepath.Join(src, f), []byte(f), 0o644)
	}
	archive := filepath.Join(t.TempDir(), "k.tar.bz2")
	if out, err := exec.Command("/usr/bin/tar", "-cjf", archive, "-C", filepath.Dir(src), "kokoro-multi-lang-v1_0").CombinedOutput(); err != nil {
		t.Fatalf("tar: %v %s", err, out)
	}
	dest := filepath.Join(t.TempDir(), "kokoro-multi-lang-v1_0")
	if err := extractKokoro(context.Background(), archive, dest); err != nil {
		t.Fatal(err)
	}
	if !kokoroReady(dest) {
		t.Error("extracted model not ready")
	}
	if _, err := os.Stat(filepath.Join(dest, "model.int8.onnx")); !os.IsNotExist(err) {
		t.Error("int8 model should be skipped")
	}
	entries, _ := os.ReadDir(filepath.Dir(dest))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".unpack-") {
			t.Error("temp unpack dir left behind")
		}
	}
}

// fakeHS builds an environment in temp dirs with a fake release server
// whose zip holds a dummy Hammerspoon.app. Run executes ditto and xattr for
// real but only records killall/open.
func fakeHS(t *testing.T) (hsEnv, Paths, *[]string) {
	t.Helper()
	root := t.TempDir()
	appSrc := filepath.Join(root, "src", "Hammerspoon.app", "Contents")
	os.MkdirAll(appSrc, 0o755)
	os.WriteFile(filepath.Join(appSrc, "Info.plist"), []byte("<plist/>"), 0o644)
	zip := filepath.Join(root, "Hammerspoon-1.0.zip")
	if out, err := exec.Command("/usr/bin/ditto", "-c", "-k", "--keepParent", filepath.Join(root, "src", "Hammerspoon.app"), zip).CombinedOutput(); err != nil {
		t.Fatalf("zip: %v %s", err, out)
	}
	zipData, _ := os.ReadFile(zip)

	mux := http.NewServeMux()
	var base string
	mux.HandleFunc("/latest", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"assets":[{"name":"Hammerspoon-1.0.zip","browser_download_url":"%s/zip","size":%d}]}`, base, len(zipData))
	})
	mux.HandleFunc("/zip", func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "z", time.Time{}, bytes.NewReader(zipData))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	base = srv.URL

	var ran []string
	home := filepath.Join(root, "home")
	os.MkdirAll(home, 0o755)
	env := hsEnv{
		Home: home, Apps: filepath.Join(root, "Applications"),
		BridgeURL: srv.URL + "/nobridge", ReleaseAPI: srv.URL + "/latest", HTTP: srv.Client(),
		Run: func(ctx context.Context, name string, args ...string) error {
			ran = append(ran, filepath.Base(name)+" "+strings.Join(args, " "))
			if name == "/usr/bin/ditto" || name == "/usr/bin/xattr" {
				return exec.CommandContext(ctx, name, args...).Run()
			}
			return nil
		},
	}
	os.MkdirAll(env.Apps, 0o755)
	lua := filepath.Join(root, "jarvis.lua")
	os.WriteFile(lua, []byte("-- bridge v2\n"), 0o644)
	p := Paths{HammerspoonLua: lua, Token: filepath.Join(home, ".jarvis_token")}
	return env, p, &ran
}

func TestInstallHammerspoonFresh(t *testing.T) {
	env, p, ran := fakeHS(t)
	if s := env.state(p); s.Installed || s.Configured || s.Running {
		t.Fatalf("fresh state = %+v", s)
	}
	if err := env.install(context.Background(), p, nil); err != nil {
		t.Fatal(err)
	}
	s := env.state(p)
	if !s.Installed || !s.Configured {
		t.Fatalf("after install state = %+v", s)
	}
	if s.Running {
		t.Error("fake bridge can't be running")
	}
	init, _ := os.ReadFile(env.initLua())
	for _, want := range []string{ipcLine, jarvisLine, "hs.autoLaunch(true)"} {
		if !strings.Contains(string(init), want) {
			t.Errorf("init.lua missing %s", want)
		}
	}
	st, err := os.Stat(p.Token)
	if err != nil || st.Mode().Perm() != 0o600 || st.Size() < 64 {
		t.Errorf("token: %v %v", st, err)
	}
	joined := strings.Join(*ran, "\n")
	if !strings.Contains(joined, "killall Hammerspoon") || !strings.Contains(joined, "open -g "+env.app()) {
		t.Errorf("Hammerspoon not restarted: %s", joined)
	}
}

func TestInstallKeepsUserConfigAndSymlink(t *testing.T) {
	env, p, ran := fakeHS(t)
	os.MkdirAll(env.app(), 0o755) // already installed: no download
	os.MkdirAll(env.hsDir(), 0o755)
	userInit := "-- my own stuff\nhs.hotkey.bind({'cmd'}, 'x', function() end)\nrequire(\"hs.ipc\")\n"
	os.WriteFile(env.initLua(), []byte(userInit), 0o644)
	devLua := filepath.Join(t.TempDir(), "jarvis.lua")
	os.WriteFile(devLua, []byte("-- dev checkout\n"), 0o644)
	os.Symlink(devLua, env.bridgeLua())
	os.WriteFile(p.Token, []byte("existing-token\n"), 0o600)

	if err := env.install(context.Background(), p, nil); err != nil {
		t.Fatal(err)
	}
	init, _ := os.ReadFile(env.initLua())
	if !strings.HasPrefix(string(init), userInit) {
		t.Error("user's init.lua was rewritten instead of appended to")
	}
	if strings.Count(string(init), ipcLine) != 1 {
		t.Error("hs.ipc added twice")
	}
	if st, _ := os.Lstat(env.bridgeLua()); st.Mode()&os.ModeSymlink == 0 {
		t.Error("developer symlink was replaced")
	}
	if tok, _ := os.ReadFile(p.Token); string(tok) != "existing-token\n" {
		t.Error("existing token overwritten")
	}
	for _, r := range *ran {
		if strings.HasPrefix(r, "ditto -x") {
			t.Error("downloaded Hammerspoon although it was installed")
		}
	}
	// Running install again changes nothing.
	env.install(context.Background(), p, nil)
	again, _ := os.ReadFile(env.initLua())
	if !bytes.Equal(init, again) {
		t.Error("second install modified init.lua")
	}
}

func TestStaleBridgeScriptIsNotConfigured(t *testing.T) {
	env, p, _ := fakeHS(t)
	os.MkdirAll(env.app(), 0o755)
	env.install(context.Background(), p, nil)
	if !env.configured(p) {
		t.Fatal("should be configured")
	}
	os.WriteFile(p.HammerspoonLua, []byte("-- bridge v3\n"), 0o644) // app updated
	if env.configured(p) {
		t.Error("an outdated jarvis.lua must not count as configured")
	}
	env.install(context.Background(), p, nil)
	if !env.configured(p) {
		t.Error("reinstall should update the script")
	}
}

func TestLaunchAtLogin(t *testing.T) {
	dir := t.TempDir()
	orig := launchAgentPath
	launchAgentPath = func() string { return filepath.Join(dir, "LaunchAgents", LaunchAgentLabel+".plist") }
	defer func() { launchAgentPath = orig }()

	if err := setLaunchAtLogin(true, ""); err == nil {
		t.Error("enabling outside an app bundle should fail")
	}
	if err := setLaunchAtLogin(true, "/Applications/Jarvis & Co.app"); err != nil {
		t.Fatal(err)
	}
	if !LaunchAtLogin() {
		t.Fatal("not enabled")
	}
	plist, _ := os.ReadFile(launchAgentPath())
	if out, err := exec.Command("/usr/bin/plutil", "-lint", launchAgentPath()).CombinedOutput(); err != nil {
		t.Errorf("invalid plist: %s\n%s", out, plist)
	}
	if !strings.Contains(string(plist), "Jarvis &amp; Co.app") {
		t.Error("bundle path not escaped")
	}
	if err := setLaunchAtLogin(false, ""); err != nil || LaunchAtLogin() {
		t.Errorf("disable: %v", err)
	}
	if err := setLaunchAtLogin(false, ""); err != nil {
		t.Errorf("disabling twice: %v", err)
	}
}
