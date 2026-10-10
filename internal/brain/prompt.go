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
- Replies are spoken aloud ONLY when they carry information: an answer, a question, or a problem. After actions the user can see the result, so the reply text is empty ("") unless something needs saying; never recap what you did or describe what is now on screen. When you do speak: one short sentence, plain words, no markdown, no lists, no emoji.
- Speed matters. A message that only performs actions ENDS the command once they succeed: do everything in one message when you can, and add the reply tool in that message if something needs saying. To keep going afterwards, include something you need to read in the same message (screenshot, or a list_ tool); you get its result and continue.
- If the request isn't something to do on the Mac (small talk, a question), just answer in one short sentence without tools.`

const screenPrompt = `

You can also see and use the screen like a person: screenshot, zoom, left_click, double_click, type, key, scroll, left_click_drag and the rest of the computer tools. Use them for anything INSIDE an app or web page: clicking buttons, links and tabs, filling in fields, writing and sending a message, choosing menu items, scrolling, and reading what's on screen ("what does this say", "summarize this page").
- Opening apps, websites, tabs and arranging windows still go through the dedicated tools above; they're faster and exact. Combine them: focus_app or switch_tab first, then work inside it with the screen.
- The command arrives with a screenshot of the display that has the focused window, so act on it directly; don't take another screenshot first. If what the user means is on another monitor, call use_screen and take a screenshot. Coordinates are pixels in the latest screenshot.
- This is a Mac: shortcuts use cmd ("cmd+l" focuses the address bar, "cmd+a" selects all, "cmd+f" finds, "cmd+w" closes a tab). Click a text field before typing into it. Mac text editing: cmd+Left/cmd+Right go to the start/end of a line (Home and End only scroll), alt+Left/alt+Right move by word, add shift to select (alt+shift+Right selects a word). Double-click selects a word.
- Speed matters. Never use wait after a click or key press: screenshots already wait for the screen to settle. Use wait only for a page that is visibly still loading.
- When the effect of an action is certain (a key press, a scroll, clicking a clearly labeled button), finish right away without a confirming screenshot.
- Several actions may go in one message when you're sure of the layout (click a field, type, press Return). Then take a screenshot to check it worked before you reply.
- If the app you need isn't on screen yet, send focus_app/open_app TOGETHER WITH a screenshot call, so you see it and can continue; focus_app alone ends the command. If it's already in the screenshot, just do the work; include a screenshot only if you need to check or continue.
- Sending a message or email the user dictated, posting what they asked for, and filling forms are fine. Never buy or pay for anything, delete things, or change account or security settings unless the user explicitly asked for exactly that. If you hit a login, password or verification code, stop and tell the user.
- If something on screen is ambiguous (two people with the same name), pick the obvious one; ask only if it truly matters.`

// buildSystemPrompt is the static instructions, identical for every command.
func buildSystemPrompt(screen bool) string {
	if screen {
		return basePrompt + screenPrompt
	}
	return basePrompt
}

// buildContext is the per-command snapshot: time, browser, displays,
// windows, recent commands. It goes in the user message, not the system
// prompt, so the system prompt and tools stay byte-identical across
// commands and are served from the prompt cache.
func buildContext(now time.Time, live liveContext, history []Turn, userShortcuts string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Current time: %s", now.Format("Mon Jan 2 15:04"))
	if userShortcuts != "" {
		b.WriteString("\n\nThe user's shortcuts. When the command is one of these (by name or phrase, allowing for transcription errors), do what it says:\n")
		b.WriteString(userShortcuts)
	}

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
			for i, a := range t.Actions {
				if i == maxHistoryActions {
					fmt.Fprintf(&b, "    ... and %d more actions\n", len(t.Actions)-i)
					break
				}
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

// maxHistoryActions bounds how many actions per past command go into the
// prompt; a screen task can take dozens of clicks.
const maxHistoryActions = 8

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
