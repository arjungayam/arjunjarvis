package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestParseEnvFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	content := `# comment
ANTHROPIC_API_KEY=sk-test
export JARVIS_VOICE="Serena"
JARVIS_MODEL='claude-sonnet-5-5'
WHISPER_MODEL=~/models/ggml-base.en.bin # trailing comment

`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ParseEnvFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"ANTHROPIC_API_KEY": "sk-test",
		"JARVIS_VOICE":      "Serena",
		"JARVIS_MODEL":      "claude-sonnet-5-5",
		"WHISPER_MODEL":     "~/models/ggml-base.en.bin",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
}

func TestLoadPrecedenceAndDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	os.WriteFile(path, []byte("JARVIS_MODEL=from-file\nJARVIS_VOICE=FileVoice\n"), 0o600)
	t.Setenv("JARVIS_MODEL", "from-env")
	t.Setenv("JARVIS_VOICE", "")
	t.Setenv("HOME", "/home/test")

	c, err := Load(path)
	if err != nil || c.FollowUp != 6*time.Second || c.WhisperPort != 8178 {
		t.Fatalf("defaults not applied: %+v %v", c, err)
	}
	t.Setenv("JARVIS_FOLLOWUP", "9s")
	c, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.Model != "from-file" {
		t.Errorf("Model = %q, .env should beat the environment", c.Model)
	}
	if c.Voice != "FileVoice" {
		t.Errorf("Voice = %q", c.Voice)
	}
	if c.FollowUp != 9*time.Second {
		t.Errorf("FollowUp = %v, env should fill keys the file lacks", c.FollowUp)
	}
	if c.TokenPath != "/home/test/.jarvis_token" {
		t.Errorf("TokenPath = %q", c.TokenPath)
	}
}

func TestLoadMissingFileIsFine(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "nope")); err != nil {
		t.Fatal(err)
	}
}
