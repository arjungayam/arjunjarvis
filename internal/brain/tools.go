package brain

import "encoding/json"

// Tool names match bridge actions one to one, so a tool_use block's name and
// input are forwarded to Hammerspoon unchanged.

const screenDesc = `Target screen: a number (1 = leftmost, counting left to right), "left", "right", "main", "laptop", "external", or part of the screen's name. Omit to keep the current screen.`

const positionDesc = `Where on the screen: full, fullscreen (native macOS fullscreen space), minimize, center, left, right, top, bottom, top_left, top_right, bottom_left, bottom_right, left_third, center_third, right_third, left_two_thirds, right_two_thirds.`

func schema(s string) json.RawMessage { return json.RawMessage(s) }

// Tools is the tool list sent with every request.
var Tools = []Tool{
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
		Name:        "open_url",
		Description: "Open a URL in the default browser, or in a specific browser by bundle id (com.google.Chrome, com.apple.Safari, company.thebrowser.Browser for Arc).",
		InputSchema: schema(`{"type":"object","properties":{"url":{"type":"string"},"bundle_id":{"type":"string"}},"required":["url"]}`),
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
