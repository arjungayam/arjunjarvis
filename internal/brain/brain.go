// Package brain turns a spoken command into actions by running Claude's
// tool-use loop against the Hammerspoon bridge.
package brain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/arjunrebel/arjunjarvis/internal/shortcuts"
)

// LLM is the part of the Claude client the brain needs (fakeable in tests).
type LLM interface {
	Create(ctx context.Context, req *Request) (*Response, error)
}

// Executor runs a bridge action (implemented by *bridge.Client).
type Executor interface {
	Call(ctx context.Context, action string, args json.RawMessage) (json.RawMessage, error)
}

// maxHistoryResult bounds each tool result kept in history. It must be large
// enough to keep move_window's "previous" frame, which "put it back" needs.
const maxHistoryResult = 1000

// Brain holds no per-command state besides History, so one Brain serves the
// whole process. Handle is called from a single goroutine (the assistant
// loop), which is what keeps commands strictly ordered.
type Brain struct {
	LLM       LLM
	Exec      Executor
	Model     string
	MaxTokens int
	MaxSteps  int // tool-use round trips per command
	History   *History
	Log       *slog.Logger
	Now       func() time.Time

	// Screen enables seeing and controlling the screen (Claude's computer
	// toolset). New turns it on for models that support the toolset.
	Screen bool
	// Effort is output_config.effort for models that take it ("" = omit).
	Effort string
	// Shortcuts, if set, are the user's own commands: described to Claude
	// with every command and writable through the save_shortcut tool.
	Shortcuts *shortcuts.Store

	// Announce speaks a confirmation after successful actions too
	// (JARVIS_ANNOUNCE=true). Off by default: the user sees what happened.
	Announce bool
	// NoThinking sends thinking {"type": "disabled"} (Haiku 5.x): replies
	// come back faster, which matters more here than deliberation.
	NoThinking bool
}

// New returns a Brain with defaults for model.
func New(llm LLM, exec Executor, model string) *Brain {
	b := &Brain{
		LLM: llm, Exec: exec, Model: model,
		MaxTokens: 1024, MaxSteps: 30,
		History: NewHistory(5),
		Log:     slog.Default(),
		Now:     time.Now,
	}
	b.Screen = SupportsScreen(model)
	if takesEffort(model) {
		b.Effort = envOr("JARVIS_EFFORT", "low")
		b.NoThinking = strings.HasPrefix(model, "claude-haiku-5")
	}
	return b
}

// SupportsScreen reports whether model accepts computer_toolset_20260801.
// Haiku 4.5 does not; every Claude 5 model and Opus 4.8 do.
func SupportsScreen(model string) bool {
	for _, p := range []string{"claude-haiku-5", "claude-sonnet-5", "claude-opus-5", "claude-fable-5", "claude-mythos-5", "claude-opus-4-8"} {
		if strings.HasPrefix(model, p) {
			return true
		}
	}
	return false
}

// takesEffort: Claude 5 models (and Opus 4.8) accept output_config.effort;
// Haiku 4.5 rejects it.
func takesEffort(model string) bool { return SupportsScreen(model) }

// tools is the tool list for this brain's model.
func (b *Brain) tools() []Tool {
	tools := append([]Tool{}, Tools...)
	if b.Shortcuts != nil {
		tools = append(tools, ShortcutTools...)
	}
	if b.Screen {
		tools = append(tools, ScreenTools...)
	}
	return tools
}

// shortcutContext lists the user's shortcuts for this command.
func (b *Brain) shortcutContext() string {
	if b.Shortcuts == nil {
		return ""
	}
	list, err := b.Shortcuts.List()
	if err != nil {
		b.Log.Warn("shortcuts unreadable", "err", err)
		return ""
	}
	return shortcuts.Describe(list)
}

// Handle runs one command to completion and returns the sentence to speak.
func (b *Brain) Handle(ctx context.Context, command string) (string, error) {
	turn := Turn{At: b.Now(), Command: command}

	// session ties this command's screen actions together in the bridge
	// (which display is being looked at, the last screenshot's geometry).
	session := fmt.Sprintf("%d", turn.At.UnixNano())
	live := b.liveContext(ctx, session)

	// The context and (on screen-capable models) a screenshot ride along with
	// the command, which saves screen tasks a round trip just to look.
	content := []Block{{Type: "text", Text: "<context>\n" + buildContext(turn.At, live, b.History.Recent(), b.shortcutContext()) + "</context>"}}
	if live.Shot != nil {
		content = append(content, Block{Type: "text", Text: "Screenshot of the display with the focused window:"}, *live.Shot)
	}
	content = append(content, Block{Type: "text", Text: command})

	req := &Request{
		Model:     b.Model,
		MaxTokens: b.MaxTokens,
		System:    SystemPrompt(buildSystemPrompt(b.Screen)),
		Tools:     b.tools(),
		Messages:  []Message{{Role: "user", Content: content}},
	}
	if b.Effort != "" {
		req.OutputConfig = &OutputConfig{Effort: b.Effort}
	}
	if b.NoThinking {
		req.Thinking = &Thinking{Type: "disabled"}
	}
	if b.Screen {
		req.CacheControl = &CacheControl{Type: "ephemeral"}
	}
	var lastReply string
	// acted: something on the Mac changed. failed: some action errored.
	// Successful actions are not announced (the user can see them); only
	// answers, questions and problems are spoken.
	var acted, failed bool
	done := func() (string, error) {
		b.History.Add(turn)
		if acted && !failed && !b.Announce {
			b.Log.Debug("silent: actions succeeded", "would_say", turn.Reply)
			return "", nil
		}
		return turn.Reply, nil
	}

	for step := 0; step < b.MaxSteps; step++ {
		resp, err := b.LLM.Create(ctx, req)
		if err != nil {
			return "", fmt.Errorf("claude: %w", err)
		}
		b.Log.Debug("claude", "step", step, "stop", resp.StopReason,
			"in", resp.Usage.InputTokens, "out", resp.Usage.OutputTokens,
			"cache_write", resp.Usage.CacheCreationInputTokens, "cache_read", resp.Usage.CacheReadInputTokens)

		// The assistant turn must be echoed back verbatim (including tool_use
		// blocks) so the tool_result blocks we send next have something to
		// refer to.
		req.Messages = append(req.Messages, Message{Role: "assistant", Content: resp.Content})

		if resp.StopReason != "tool_use" {
			turn.Reply = spokenText(resp.Content)
			if turn.Reply == "" {
				turn.Reply = lastReply // said everything through the reply tool
			}
			if turn.Reply == "" {
				turn.Reply = "Done."
			}
			return done()
		}

		// Run tools sequentially, in the order Claude asked. Window operations
		// depend on each other ("open Chrome, then move Slack beside it"), so
		// parallelism here would be a bug, not a speedup.
		var results []Block
		var replied string
		sentReply := false // replied may be "": nothing to say
		allOK, onlyActions := true, true
		screenFailed := false
		changedBy := "" // last non-screen action in this message, until a screenshot
		for _, blk := range resp.Content {
			if blk.Type != "tool_use" {
				continue
			}
			if blk.Name == ReplyTool {
				sentReply = true
				replied = replyText(blk.Input)
				lastReply = replied
				results = append(results, Block{Type: "tool_result", ToolUseID: blk.ID, Content: "spoken"})
				continue
			}
			if blk.ToolsetName == "computer" {
				// A batch of screen actions stops at the first failure:
				// clicking on after a miss would act on the wrong thing.
				var res Block
				if changedBy != "" && screenInputActions[blk.Name] {
					// Clicking or typing into a screen Claude hasn't seen since
					// an app or tab changed lands in the wrong place.
					res = Block{Type: "tool_result", ToolUseID: blk.ID, ToolsetName: "computer", IsError: true,
						Content: "Not executed: " + changedBy + " changed the screen. Take a screenshot first, then act on what you see."}
				} else if screenFailed {
					res = Block{Type: "tool_result", ToolUseID: blk.ID, ToolsetName: "computer", IsError: true,
						Content: "Not executed: an earlier computer action in this turn failed."}
				} else {
					res = b.runComputer(ctx, blk, session, &turn)
				}
				screenFailed = screenFailed || res.IsError && !strings.HasPrefix(res.Content, "Not executed: "+changedBy)
				if blk.Name == "screenshot" && !res.IsError {
					changedBy = ""
				}
				acted = acted || !screenImageActions[blk.Name] && blk.Name != "cursor_position"
				results = append(results, res)
				allOK = allOK && !res.IsError
				// A screenshot must go back to Claude; a click or key sent
				// with reply means Claude is sure of the outcome.
				onlyActions = onlyActions && !screenImageActions[blk.Name] && blk.Name != "cursor_position"
				continue
			}
			if blk.Name == SaveShortcutTool {
				res := b.saveShortcut(blk, &turn)
				results = append(results, res)
				allOK = allOK && !res.IsError
				continue
			}
			if blk.Name == UseScreenTool {
				blk.Input = withSession(blk.Input, session)
			}
			res := b.runTool(ctx, blk, &turn)
			if !res.IsError && !readOnlyTools[blk.Name] && blk.Name != UseScreenTool {
				changedBy = blk.Name
			}
			results = append(results, res)
			allOK = allOK && !res.IsError
			onlyActions = onlyActions && !readOnlyTools[blk.Name]
			acted = acted || !readOnlyTools[blk.Name] && blk.Name != UseScreenTool
		}

		// Fast path: Claude calls the reply tool in the same message as its
		// actions, so once every action has succeeded the spoken sentence is
		// already correct and the second round trip (~0.5-1s) can be skipped.
		// Failures, and lookups whose results Claude still has to read, fall
		// through to the normal loop.
		// Fast path: a message of actions that all worked ends the command,
		// with or without a reply call. Claude keeps a task going by asking
		// for something it must read (a screenshot, a list_ tool) in the
		// same message. Failures go back to Claude to recover.
		if allOK && onlyActions && (sentReply || len(results) > 0) {
			b.Log.Debug("fast path: reply sent alongside the actions")
			turn.Reply = replied
			return done()
		}
		failed = failed || !allOK
		req.Messages = append(req.Messages, Message{Role: "user", Content: results})
	}

	turn.Reply = "Sorry, I couldn't finish that."
	failed = true
	b.History.Add(turn)
	return turn.Reply, nil
}

// replyText extracts the sentence from a reply tool call.
func replyText(input json.RawMessage) string {
	var in struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(input, &in)
	return spokenText([]Block{{Type: "text", Text: in.Text}})
}

// readOnlyTools return information Claude must read before it can answer.
var readOnlyTools = map[string]bool{"list_screens": true, "list_windows": true, "list_tabs": true}

// liveContext is the per-command snapshot of the desktop that goes into the
// system prompt.
type liveContext struct {
	Screens, Windows, System json.RawMessage
	Shot                     *Block // image block of the focused display, if Screen
}

// liveContext fetches the display layout, window list and system facts
// concurrently. They are independent bridge calls, so this costs one round
// trip instead of three. Each goroutine writes only its own field, and
// wg.Wait makes those writes visible to the caller. Failures are not fatal:
// Claude can still answer, and will see the bridge error if it tries a tool.
func (b *Brain) liveContext(ctx context.Context, session string) liveContext {
	var (
		lc liveContext
		wg sync.WaitGroup
	)
	fetch := func(action string, dst *json.RawMessage) {
		defer wg.Done()
		out, err := b.Exec.Call(ctx, action, nil)
		if err != nil {
			b.Log.Warn(action+" failed", "err", err)
			return
		}
		*dst = out
	}
	wg.Add(3)
	go fetch("list_screens", &lc.Screens)
	go fetch("list_windows", &lc.Windows)
	go fetch("system_info", &lc.System)
	if b.Screen {
		wg.Add(1)
		go func() {
			defer wg.Done()
			args, _ := json.Marshal(map[string]string{"action": "screenshot", "session": session})
			out, err := b.Exec.Call(ctx, "computer", args)
			var img struct {
				Image     string `json:"image"`
				MediaType string `json:"media_type"`
			}
			if err != nil || json.Unmarshal(out, &img) != nil || img.Image == "" {
				b.Log.Warn("screenshot for context failed", "err", err)
				return
			}
			lc.Shot = &Block{Type: "image", Images: []Image{{MediaType: img.MediaType, Data: img.Image}}}
		}()
	}
	wg.Wait()
	return lc
}

func (b *Brain) runTool(ctx context.Context, blk Block, turn *Turn) Block {
	input := blk.Input
	if len(input) == 0 {
		input = json.RawMessage(`{}`)
	}
	b.Log.Info("tool", "name", blk.Name, "input", string(input))

	res := Block{Type: "tool_result", ToolUseID: blk.ID}
	out, err := b.Exec.Call(ctx, blk.Name, input)
	if err != nil {
		res.IsError = true
		res.Content = err.Error()
		if errors.Is(err, context.Canceled) {
			res.Content = "cancelled"
		}
	} else {
		res.Content = string(out)
	}
	turn.Actions = append(turn.Actions, Action{
		Tool: blk.Name, Input: compact(input), Result: truncate(res.Content, maxHistoryResult), Failed: res.IsError,
	})
	return res
}

// saveShortcut runs the save_shortcut tool locally.
func (b *Brain) saveShortcut(blk Block, turn *Turn) Block {
	res := Block{Type: "tool_result", ToolUseID: blk.ID, Content: "saved"}
	var sc shortcuts.Shortcut
	err := json.Unmarshal(blk.Input, &sc)
	if err == nil && b.Shortcuts == nil {
		err = errors.New("shortcuts are not available")
	}
	if err == nil {
		err = b.Shortcuts.Save(sc)
	}
	if err != nil {
		res.IsError, res.Content = true, err.Error()
	}
	b.Log.Info("tool", "name", blk.Name, "input", compact(blk.Input), "ok", err == nil)
	turn.Actions = append(turn.Actions, Action{Tool: blk.Name, Input: compact(blk.Input), Result: res.Content, Failed: res.IsError})
	return res
}

// screenInputActions act on whatever is under the cursor or has focus.
var screenInputActions = map[string]bool{
	"left_click": true, "right_click": true, "middle_click": true, "double_click": true, "triple_click": true,
	"left_click_drag": true, "left_mouse_down": true, "left_mouse_up": true, "type": true, "key": true,
	"hold_key": true, "scroll": true,
}

// screenImageActions return a picture rather than "OK".
var screenImageActions = map[string]bool{"screenshot": true, "zoom": true}

// runComputer forwards one computer toolset call to the bridge's "computer"
// action and turns a screenshot into an image result.
func (b *Brain) runComputer(ctx context.Context, blk Block, session string, turn *Turn) Block {
	input := blk.Input
	if len(input) == 0 {
		input = json.RawMessage(`{}`)
	}
	if !screenImageActions[blk.Name] {
		b.Log.Info("screen", "action", blk.Name, "input", string(input))
	} else {
		b.Log.Debug("screen", "action", blk.Name)
	}
	args, _ := json.Marshal(struct {
		Action  string          `json:"action"`
		Input   json.RawMessage `json:"input"`
		Session string          `json:"session"`
	}{blk.Name, input, session})

	res := Block{Type: "tool_result", ToolUseID: blk.ID, ToolsetName: "computer"}
	out, err := b.Exec.Call(ctx, "computer", args)
	if err != nil {
		res.IsError = true
		res.Content = err.Error()
		if errors.Is(err, context.Canceled) {
			res.Content = "cancelled"
		}
	} else if screenImageActions[blk.Name] {
		var img struct {
			Image     string `json:"image"`
			MediaType string `json:"media_type"`
		}
		if json.Unmarshal(out, &img) != nil || img.Image == "" {
			res.IsError, res.Content = true, "the bridge returned no image"
		} else {
			res.Images = []Image{{MediaType: img.MediaType, Data: img.Image}}
		}
	} else {
		var text string
		if json.Unmarshal(out, &text) != nil {
			text = string(out)
		}
		res.Content = text
	}

	// History keeps what was done, not the pixels.
	if !screenImageActions[blk.Name] || res.IsError {
		turn.Actions = append(turn.Actions, Action{
			Tool: blk.Name, Input: compact(input), Result: truncate(resultText(res), 200), Failed: res.IsError,
		})
	}
	return res
}

func resultText(res Block) string {
	if len(res.Images) > 0 {
		return "image"
	}
	return res.Content
}

// withSession adds "session" to a JSON object input.
func withSession(input json.RawMessage, session string) json.RawMessage {
	m := map[string]any{}
	_ = json.Unmarshal(input, &m)
	m["session"] = session
	out, _ := json.Marshal(m)
	return out
}

// spokenText joins the text blocks and strips anything `say` would read out
// awkwardly.
func spokenText(blocks []Block) string {
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
			parts = append(parts, strings.TrimSpace(b.Text))
		}
	}
	s := strings.Join(parts, " ")
	s = strings.NewReplacer("**", "", "*", "", "`", "", "#", "").Replace(s)
	return strings.Join(strings.Fields(s), " ")
}

func compact(raw json.RawMessage) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return string(raw)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
