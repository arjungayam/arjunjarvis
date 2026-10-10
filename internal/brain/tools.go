package brain

import "encoding/json"

// Tool names match bridge actions one to one, so a tool_use block's name and
// input are forwarded to Hammerspoon unchanged.

const screenDesc = `Target screen: a number (1 = leftmost, counting left to right), "left", "right", "main", "laptop", "external", or part of the screen's name. Omit to keep the current screen.`

const positionDesc = `Where on the screen: full, fullscreen (native macOS fullscreen space), minimize, center, left, right, top, bottom, top_left, top_right, bottom_left, bottom_right, left_third, center_third, right_third, left_two_thirds, right_two_thirds.`

func schema(s string) json.RawMessage { return json.RawMessage(s) }

// ReplyTool is handled by the brain itself, never forwarded to Hammerspoon.
// It exists so Claude can deliver the spoken sentence in the same message as
// its actions (see the fast path in Brain.Handle).
const ReplyTool = "reply"

// ComputerToolset is Claude's built-in screen control: screenshot, zoom,
// clicks, drags, typing, keys and scrolling. Claude calls its members as
// tool_use blocks named after the action with toolset_name "computer"; the
// brain forwards them to the bridge's "computer" action.
var ComputerToolset = Tool{Type: "computer_toolset_20260801"}

// SaveShortcutTool is handled by the brain: it adds a user shortcut.
const SaveShortcutTool = "save_shortcut"

// ShortcutTools are offered when the brain has a shortcut store.
var ShortcutTools = []Tool{{
	Name: SaveShortcutTool,
	Description: "Save a voice shortcut the user can trigger later by saying its name or one of its phrases. " +
		"Use it when the user asks to make, save or remember a shortcut, e.g. \"save that as work mode\" (then write `do` from the recent command it refers to).",
	InputSchema: schema(`{"type":"object","properties":{
		"name":{"type":"string","description":"Short name the user will say, e.g. work mode"},
		"phrases":{"type":"array","items":{"type":"string"},"description":"Other ways to say it (optional)"},
		"do":{"type":"string","description":"What to do, in plain words a future you can follow without context, e.g. \"Put Slack and Messages in split screen on the left monitor and set the volume to 20.\""}
	},"required":["name","do"]}`),
}}

// UseScreenTool picks which display the computer toolset sees.
const UseScreenTool = "use_screen"

// ScreenTools go with ComputerToolset on models that support it.
var ScreenTools = []Tool{
	ComputerToolset,
	{
		Name: UseScreenTool,
		Description: "Choose which display the screenshot and click tools act on. By default they use the screen with the focused window. " +
			"Call this first when what the user means is on another monitor.",
		InputSchema: schema(`{"type":"object","properties":{"screen":{"type":"string","description":` + quote(screenDesc) + `}},"required":["screen"]}`),
	},
}

// Tools is the tool list sent with every request.
var Tools = []Tool{
	{
		Name: ReplyTool,
		Description: "Finish the command. Call it IN THE SAME MESSAGE as your last action tools. " +
			"text is spoken only if it carries an answer, a question or a problem; use \"\" after actions that simply worked.",
		InputSchema: schema(`{"type":"object","properties":{"text":{"type":"string","description":"One short plain sentence, or \"\" when there is nothing to say"}},"required":["text"]}`),
	},
	{
		Name: "split_screen",
		Description: "Put two apps side by side on one screen using macOS Split View: both full screen, " +
			"left and right halves, no menu bar or floating windows. Opens apps that aren't running. " +
			"ALWAYS use this (never open_app or move_window) when the user wants two apps split screen, side by side, " +
			"or one on the left and one on the right of the same screen.",
		InputSchema: schema(`{"type":"object","properties":{
			"left":{"type":"string","description":"App for the left half, e.g. Messages"},
			"right":{"type":"string","description":"App for the right half, e.g. Terminal"},
			"screen":{"type":"string","description":` + quote(screenDesc) + `},
			"native":{"type":"boolean","description":"false = ordinary windows tiled left/right instead of full-screen Split View. Only if the user asks for that."}
		},"required":["left","right"]}`),
	},
	{
		Name:        "exit_split",
		Description: "Leave full screen / Split View: for one app, or for every full-screen window on a screen.",
		InputSchema: schema(`{"type":"object","properties":{"app":{"type":"string"},"screen":{"type":"string","description":` + quote(screenDesc) + `}}}`),
	},
	{
		Name:        "list_screens",
		Description: "List connected displays, numbered left to right, with names and frames. The current layout is already in the system prompt; call this only if you need a refresh.",
		InputSchema: schema(`{"type":"object","properties":{}}`),
	},
	{
		Name:        "list_windows",
		Description: "List visible windows front to back with app, title, screen number and frame. Use it to find which window the user means.",
		InputSchema: schema(`{"type":"object","properties":{"app":{"type":"string","description":"Only windows of apps whose name contains this"}}}`),
	},
	{
		Name:        "open_app",
		Description: "Launch or focus an application, optionally placing its window. Use the real app name, e.g. \"Google Chrome\", \"Visual Studio Code\", \"Spotify\". If a screen is given without a position the window fills that screen.",
		InputSchema: schema(`{"type":"object","properties":{
			"name":{"type":"string","description":"Application name or bundle id"},
			"screen":{"type":"string","description":` + quote(screenDesc) + `},
			"position":{"type":"string","description":` + quote(positionDesc) + `}
		},"required":["name"]}`),
	},
	{
		Name:        "move_window",
		Description: "Move or resize a window. Without app it moves the focused window. Returns the window's previous screen and frame. To undo a move, pass that previous frame back as frame.",
		InputSchema: schema(`{"type":"object","properties":{
			"app":{"type":"string","description":"App whose window to move; omit for the focused window"},
			"title":{"type":"string","description":"Substring of the window title, to pick one of several windows"},
			"screen":{"type":"string","description":` + quote(screenDesc) + `},
			"position":{"type":"string","description":` + quote(positionDesc) + `},
			"frame":{"type":"object","description":"Exact absolute frame in points, used to restore a previous placement","properties":{"x":{"type":"number"},"y":{"type":"number"},"w":{"type":"number"},"h":{"type":"number"}},"required":["x","y","w","h"]}
		}}`),
	},
	{
		Name: "open_url",
		Description: "Open a URL. By default it opens as a new tab in the browser's current window. " +
			"Set new_window (or give screen/position) to open it in its own window and place that window, " +
			"which is how to put two websites side by side.",
		InputSchema: schema(`{"type":"object","properties":{
			"url":{"type":"string"},
			"browser":{"type":"string","description":"Browser name (e.g. Comet, Chrome, Safari, Arc). Omit to use the user's browser"},
			"new_window":{"type":"boolean","description":"Open in a separate window instead of a tab"},
			"screen":{"type":"string","description":` + quote(screenDesc) + `},
			"position":{"type":"string","description":` + quote(positionDesc) + `}
		},"required":["url"]}`),
	},
	{
		Name:        "browser_tab",
		Description: "Control tabs in a browser with its keyboard shortcuts: new (optionally with url), close, next, previous, goto (index 1-8), last, reopen (last closed tab), reload, back, forward.",
		InputSchema: schema(`{"type":"object","properties":{
			"command":{"type":"string","enum":["new","close","next","previous","goto","last","reopen","reload","back","forward"]},
			"index":{"type":"integer","minimum":1,"maximum":8,"description":"Tab number for goto"},
			"url":{"type":"string","description":"For new: URL to load in the new tab"},
			"browser":{"type":"string","description":"Omit to use the user's browser"}
		},"required":["command"]}`),
	},
	{
		Name:        "merge_windows",
		Description: "Combine all of the browser's windows into one window (\"put my tabs in the same window\").",
		InputSchema: schema(`{"type":"object","properties":{"browser":{"type":"string","description":"Omit to use the user's browser"}}}`),
	},
	{
		Name:        "list_tabs",
		Description: "List open tabs (window, tab number, title, url, active) in the browser (Chromium-based browsers such as Comet or Chrome, and Safari).",
		InputSchema: schema(`{"type":"object","properties":{"browser":{"type":"string"}}}`),
	},
	{
		Name:        "switch_tab",
		Description: "Bring the tab whose title or URL contains query to the front (Chromium-based browsers such as Comet or Chrome, and Safari).",
		InputSchema: schema(`{"type":"object","properties":{"query":{"type":"string","description":"e.g. youtube, gmail, a page title word"},"browser":{"type":"string"}},"required":["query"]}`),
	},
	{
		Name:        "focus_app",
		Description: "Bring an app to the front (launching it if needed).",
		InputSchema: schema(`{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}`),
	},
	{
		Name:        "hide_app",
		Description: "Hide all windows of a running app.",
		InputSchema: schema(`{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}`),
	},
	{
		Name:        "quit_app",
		Description: "Quit a running app.",
		InputSchema: schema(`{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}`),
	},
	{
		Name:        "set_volume",
		Description: "Set output volume to an absolute level (0-100) or change it by a delta (e.g. -10). Returns the previous level.",
		InputSchema: schema(`{"type":"object","properties":{"level":{"type":"number","minimum":0,"maximum":100},"delta":{"type":"number"}}}`),
	},
	{
		Name:        "media",
		Description: "Press a media key.",
		InputSchema: schema(`{"type":"object","properties":{"command":{"type":"string","enum":["playpause","next","previous","mute"]}},"required":["command"]}`),
	},
}

func quote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
