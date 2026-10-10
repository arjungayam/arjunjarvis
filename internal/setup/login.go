package setup

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// LaunchAgentLabel identifies Jarvis's login item.
const LaunchAgentLabel = "ai.rebelinc.jarvis"

// launchAgentPath is overridable in tests.
var launchAgentPath = func() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Library", "LaunchAgents", LaunchAgentLabel+".plist")
}

// AppBundle is the path of the running Jarvis.app, or "" outside one.
func AppBundle() string {
	res := Resources()
	if res == "" {
		return ""
	}
	return filepath.Dir(filepath.Dir(res)) // .../Jarvis.app/Contents/Resources -> .../Jarvis.app
}

// LaunchAtLogin reports whether the login item is installed.
func LaunchAtLogin() bool {
	_, err := os.Stat(launchAgentPath())
	return err == nil
}

// SetLaunchAtLogin installs or removes a LaunchAgent that opens Jarvis.app at
// login. A LaunchAgent (rather than SMAppService) works for an unsigned app.
// It runs `open`, so the app starts the same way as a double-click and gets
// the same permissions.
func SetLaunchAtLogin(enabled bool) error {
	return setLaunchAtLogin(enabled, AppBundle())
}

func setLaunchAtLogin(enabled bool, bundle string) error {
	path := launchAgentPath()
	if !enabled {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if bundle == "" {
		return errors.New("start at login only works when running Jarvis.app")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return writeAtomic(path, launchAgentPlist(bundle), 0o644)
}

func launchAgentPlist(bundle string) []byte {
	var b bytes.Buffer
	esc := func(s string) string {
		var e bytes.Buffer
		for _, r := range s {
			switch r {
			case '&':
				e.WriteString("&amp;")
			case '<':
				e.WriteString("&lt;")
			case '>':
				e.WriteString("&gt;")
			default:
				e.WriteRune(r)
			}
		}
		return e.String()
	}
	fmt.Fprintf(&b, `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>%s</string>
	<key>ProgramArguments</key>
	<array>
		<string>/usr/bin/open</string>
		<string>-a</string>
		<string>%s</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
</dict>
</plist>
`, LaunchAgentLabel, esc(bundle))
	return b.Bytes()
}
