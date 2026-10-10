// Package keychain stores the Anthropic API key in the macOS login keychain
// through /usr/bin/security, so it never sits in a plain file.
package keychain

import (
	"errors"
	"os/exec"
	"strings"
)

const (
	service = "ai.rebelinc.jarvis"
	account = "anthropic-api-key"
)

// ErrNotFound means no key has been saved yet.
var ErrNotFound = errors.New("no API key in the keychain")

// APIKey returns the saved key.
func APIKey() (string, error) {
	out, err := exec.Command("/usr/bin/security", "find-generic-password", "-s", service, "-a", account, "-w").Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 44 { // errSecItemNotFound
			return "", ErrNotFound
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// SetAPIKey saves (or replaces) the key. An empty key deletes it.
func SetAPIKey(key string) error {
	if key == "" {
		err := exec.Command("/usr/bin/security", "delete-generic-password", "-s", service, "-a", account).Run()
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 44 {
			return nil
		}
		return err
	}
	// -U updates an existing item. The key is passed as an argument, which is
	// briefly visible to `ps` for this user only; security(1) has no stdin
	// mode that works non-interactively.
	out, err := exec.Command("/usr/bin/security", "add-generic-password", "-U", "-s", service, "-a", account,
		"-l", "Jarvis Anthropic API key", "-w", key).CombinedOutput()
	if err != nil {
		return errors.New(strings.TrimSpace(string(out)))
	}
	return nil
}
