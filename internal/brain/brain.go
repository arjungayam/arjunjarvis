// Package brain turns a spoken command into actions by running Claude's
// tool-use loop against the Hammerspoon bridge.
package brain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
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
}

// New returns a Brain with defaults.
func New(llm LLM, exec Executor, model string) *Brain {
	return &Brain{
		LLM: llm, Exec: exec, Model: model,
		MaxTokens: 400, MaxSteps: 8,
		History: NewHistory(5),
		Log:     slog.Default(),
		Now:     time.Now,
	}
}

// Handle runs one command to completion and returns the sentence to speak.
func (b *Brain) Handle(ctx context.Context, command string) (string, error) {
	turn := Turn{At: b.Now(), Command: command}

	live := b.liveContext(ctx)

	req := &Request{
		Model:     b.Model,
		MaxTokens: b.MaxTokens,
		System:    buildSystemPrompt(turn.At, live, b.History.Recent()),
		Tools:     Tools,
		Messages: []Message{{
			Role:    "user",
			Content: []Block{{Type: "text", Text: command}},
		}},
	}

	for step := 0; step < b.MaxSteps; step++ {
		resp, err := b.LLM.Create(ctx, req)
		if err != nil {
			return "", fmt.Errorf("claude: %w", err)
		}
		b.Log.Debug("claude", "step", step, "stop", resp.StopReason,
			"in", resp.Usage.InputTokens, "out", resp.Usage.OutputTokens)

		// The assistant turn must be echoed back verbatim (including tool_use
		// blocks) so the tool_result blocks we send next have something to
		// refer to.
		req.Messages = append(req.Messages, Message{Role: "assistant", Content: resp.Content})

		if resp.StopReason != "tool_use" {
			turn.Reply = spokenText(resp.Content)
			b.History.Add(turn)
			return turn.Reply, nil
		}

		// Run tools sequentially, in the order Claude asked. Window operations
		// depend on each other ("open Chrome, then move Slack beside it"), so
		// parallelism here would be a bug, not a speedup.
		var results []Block
		var replied string
		allOK, onlyActions := true, true
		for _, blk := range resp.Content {
			if blk.Type != "tool_use" {
				continue
			}
			if blk.Name == ReplyTool {
				replied = replyText(blk.Input)
				results = append(results, Block{Type: "tool_result", ToolUseID: blk.ID, Content: "spoken"})
				continue
			}
			res := b.runTool(ctx, blk, &turn)
			results = append(results, res)
			allOK = allOK && !res.IsError
			onlyActions = onlyActions && !readOnlyTools[blk.Name]
		}

		// Fast path: Claude calls the reply tool in the same message as its
		// actions, so once every action has succeeded the spoken sentence is
		// already correct and the second round trip (~0.5-1s) can be skipped.
		// Failures, and lookups whose results Claude still has to read, fall
		// through to the normal loop.
		if replied != "" && allOK && onlyActions {
			b.Log.Debug("fast path: reply sent alongside the actions")
			turn.Reply = replied
			b.History.Add(turn)
			return turn.Reply, nil
		}
		req.Messages = append(req.Messages, Message{Role: "user", Content: results})
	}

	turn.Reply = "Sorry, that took too many steps."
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
}

// liveContext fetches the display layout, window list and system facts
// concurrently. They are independent bridge calls, so this costs one round
// trip instead of three. Each goroutine writes only its own field, and
// wg.Wait makes those writes visible to the caller. Failures are not fatal:
// Claude can still answer, and will see the bridge error if it tries a tool.
func (b *Brain) liveContext(ctx context.Context) liveContext {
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
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return "Done."
	}
	return s
}

func compact(raw json.RawMessage) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return string(raw)
	}
	b, _ := json.Marshal(v)
	return string(b)
}
