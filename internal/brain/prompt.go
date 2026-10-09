package brain

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const basePrompt = `You are a voice assistant that controls the user's Mac through tools. You have no name.
The user's words come from speech recognition, so expect small transcription errors ("crome" means Chrome) and resolve them sensibly.

Rules:
- Act; don't ask clarifying questions unless the request is truly impossible to interpret.
- Use the exact application names macOS uses (Google Chrome, Visual Studio Code, Microsoft Teams, Spotify).
- "Left monitor"/"right monitor" mean the leftmost/rightmost screen. "My laptop" means the built-in screen.
- "It" or "that" usually refers to the app or window from the most recent command.
- To undo or "put it back", use move_window with the previous frame from the recent history.
- TWO APPS SPLIT: whenever the user wants two apps split screen, side by side, or one on the left and one on the right of the same screen, call split_screen exactly once (it opens the apps too, and makes a real full-screen Split View). Never use open_app or move_window for this. The first app named goes left unless they say otherwise.
- THREE apps side by side: move_window with left_third, center_third and right_third, in the order named (or as described). Don't ask; pick the obvious layout.
- "Unsplit", "exit full screen", "undo the split": exit_split.
- Websites are tabs, not apps. "Open YouTube and Gmail" opens two tabs (open_url twice). To put two websites side by side, open each with open_url using new_window plus screen and position left/right. To show a site that is already open, use switch_tab.
- Chrome may have a "Who's using Chrome?" profile picker window; never move or place that window.
- If a tool fails, try a sensible fix once (another app name, list_windows to find the window) before giving up.
- Your reply is spoken aloud: ONE short sentence, plain words, no markdown, no lists, no emoji. Example: "Chrome is on the left monitor."
- Speed matters. Whenever you call action tools, call the reply tool in the SAME message, phrased as already done ("Chrome is on the left monitor."). Never send actions without reply. Only when you first need information from a list_ tool, look it up first and reply afterwards.
- If the request isn't something to do on the Mac (small talk, a question), just answer in one short sentence without tools.`

// buildSystemPrompt combines the static instructions with live context:
// the current display layout, the front windows, and recent commands.
func buildSystemPrompt(now time.Time, live liveContext, history []Turn) string {
	var b strings.Builder
	b.WriteString(basePrompt)
	fmt.Fprintf(&b, "\n\nCurrent time: %s", now.Format("Mon Jan 2 15:04"))

	var sys struct {
		DefaultBrowser string `json:"default_browser"`
		FrontmostApp   string `json:"frontmost_app"`
	}
	if json.Unmarshal(live.System, &sys) == nil && sys.DefaultBrowser != "" {
		fmt.Fprintf(&b, "\n\nThe user's browser is %s. Use it for every website and tab request unless they name another browser. "+
			"Speech recognition may mangle its name into a similar word (Comet is often heard as \"comment\", e.g. \"open LinkedIn and comment\" means open LinkedIn in Comet); treat near-misses of %s as %s. "+
			"Frontmost app: %s.", sys.DefaultBrowser, sys.DefaultBrowser, sys.DefaultBrowser, sys.FrontmostApp)
	}

	b.WriteString("\n\nDisplays (numbered left to right):\n")
	b.WriteString(describeScreens(live.Screens))

	if w := describeWindows(live.Windows, 12); w != "" {
		b.WriteString("\nVisible windows, front to back:\n")
		b.WriteString(w)
	}

	if len(history) > 0 {
		b.WriteString("\nRecent commands, oldest first:\n")
		for _, t := range history {
			fmt.Fprintf(&b, "- [%s] %q\n", t.At.Format("15:04:05"), t.Command)
			for _, a := range t.Actions {
				status := "ok"
				if a.Failed {
					status = "error"
				}
				fmt.Fprintf(&b, "    %s %s -> %s: %s\n", a.Tool, a.Input, status, a.Result)
			}
			if t.Reply != "" {
				fmt.Fprintf(&b, "    replied: %q\n", t.Reply)
			}
		}
	}
	return b.String()
}

type screenInfo struct {
	Index   int    `json:"index"`
	Name    string `json:"name"`
	Primary bool   `json:"primary"`
	Focused bool   `json:"focused"`
	Builtin bool   `json:"builtin"`
	Frame   rect   `json:"frame"`
}

type windowInfo struct {
	App     string `json:"app"`
	Title   string `json:"title"`
	Screen  int    `json:"screen"`
	Focused bool   `json:"focused"`
	Frame   rect   `json:"frame"`
}

type rect struct {
	X, Y, W, H float64
}

func describeScreens(raw json.RawMessage) string {
	var screens []screenInfo
	if err := json.Unmarshal(raw, &screens); err != nil || len(screens) == 0 {
		return "(unknown: the Hammerspoon bridge did not answer)\n"
	}
	var b strings.Builder
	for _, s := range screens {
		var tags []string
		if s.Builtin {
			tags = append(tags, "laptop")
		} else {
			tags = append(tags, "external")
		}
		if s.Primary {
			tags = append(tags, "primary")
		}
		if s.Focused {
			tags = append(tags, "has focus")
		}
		fmt.Fprintf(&b, "%d. %s (%s) %gx%g at x=%g\n", s.Index, s.Name, strings.Join(tags, ", "), s.Frame.W, s.Frame.H, s.Frame.X)
	}
	return b.String()
}

func describeWindows(raw json.RawMessage, limit int) string {
	var wins []windowInfo
	if err := json.Unmarshal(raw, &wins); err != nil {
		return ""
	}
	var b strings.Builder
	for i, w := range wins {
		if i == limit {
			fmt.Fprintf(&b, "... and %d more\n", len(wins)-limit)
			break
		}
		focus := ""
		if w.Focused {
			focus = " [focused]"
		}
		fmt.Fprintf(&b, "- %s: %q on screen %d, frame {x:%g y:%g w:%g h:%g}%s\n",
			w.App, truncate(w.Title, 60), w.Screen, w.Frame.X, w.Frame.Y, w.Frame.W, w.Frame.H, focus)
	}
	return b.String()
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
