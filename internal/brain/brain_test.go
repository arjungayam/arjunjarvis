package brain_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arjunrebel/arjunjarvis/internal/brain"
	"github.com/arjunrebel/arjunjarvis/internal/bridge"
)

// fakeHammerspoon mimics hammerspoon/jarvis.lua and records every action.
type fakeHammerspoon struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeHammerspoon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Jarvis-Token") != "tok" {
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"ok":false,"error":"bad token"}`)
		return
	}
	var req struct {
		Action string          `json:"action"`
		Args   json.RawMessage `json:"args"`
	}
	json.NewDecoder(r.Body).Decode(&req)
	f.mu.Lock()
	f.calls = append(f.calls, req.Action+" "+string(req.Args))
	f.mu.Unlock()

	switch req.Action {
	case "list_screens":
		io.WriteString(w, `{"ok":true,"result":[
			{"index":1,"name":"DELL U2723QE","builtin":false,"primary":false,"frame":{"x":-2560,"y":0,"w":2560,"h":1415}},
			{"index":2,"name":"Built-in Retina Display","builtin":true,"primary":true,"focused":true,"frame":{"x":0,"y":0,"w":1512,"h":944}}]}`)
	case "system_info":
		io.WriteString(w, `{"ok":true,"result":{"default_browser":"Comet","frontmost_app":"Slack"}}`)
	case "list_windows":
		io.WriteString(w, `{"ok":true,"result":[{"app":"Slack","title":"general","screen":2,"focused":true,"frame":{"x":0,"y":0,"w":1512,"h":944}}]}`)
	case "open_app":
		io.WriteString(w, `{"ok":true,"result":{"launched":"Google Chrome","placing":true,"screen":1}}`)
	case "move_window":
		// Real results lead with the moved window (long title) and end with
		// the previous placement.
		io.WriteString(w, `{"ok":true,"result":{"moved":{"app":"Terminal","title":"`+strings.Repeat("x", 250)+
			`","screen":2,"frame":{"x":864,"y":33,"w":864,"h":1039}},"previous":{"screen":1,"frame":{"x":-1920,"y":67,"w":863,"h":1030}}}}`)
	case "quit_app":
		io.WriteString(w, `{"ok":false,"error":"app is not running: Spotfy"}`)
	default:
		io.WriteString(w, `{"ok":false,"error":"unknown action"}`)
	}
}

func (f *fakeHammerspoon) actions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// fakeClaude serves scripted responses in order and records requests.
type fakeClaude struct {
	t         *testing.T
	mu        sync.Mutex
	responses []string
	requests  []brain.Request
}

func (f *fakeClaude) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/messages" || r.Header.Get("x-api-key") != "sk-test" ||
		r.Header.Get("anthropic-version") != brain.APIVersion {
		f.t.Errorf("bad request: %s %v", r.URL.Path, r.Header)
	}
	var req brain.Request
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		f.t.Fatalf("decode: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, req)
	if len(f.responses) == 0 {
		f.t.Fatal("unexpected extra Claude call")
	}
	resp := f.responses[0]
	f.responses = f.responses[1:]
	if strings.HasPrefix(resp, "STATUS:") {
		code := 529
		w.WriteHeader(code)
		io.WriteString(w, `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`)
		return
	}
	io.WriteString(w, resp)
}

func setup(t *testing.T, responses ...string) (*brain.Brain, *fakeClaude, *fakeHammerspoon) {
	t.Helper()
	hs := &fakeHammerspoon{}
	hsSrv := httptest.NewServer(hs)
	t.Cleanup(hsSrv.Close)

	fc := &fakeClaude{t: t, responses: responses}
	apiSrv := httptest.NewServer(fc)
	t.Cleanup(apiSrv.Close)

	llm := brain.NewClaude(apiSrv.URL, "sk-test")
	llm.Backoff = time.Millisecond
	b := brain.New(llm, bridge.New(hsSrv.URL, "tok"), "test-model")
	b.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	b.Now = func() time.Time { return time.Date(2026, 10, 9, 9, 30, 0, 0, time.UTC) }
	return b, fc, hs
}

// A tool call with no spoken sentence: forces the full two-call loop.
const openChromeToolUse = `{"id":"msg_1","model":"test-model","stop_reason":"tool_use","content":[
	{"type":"tool_use","id":"toolu_1","name":"open_app","input":{"name":"Google Chrome","screen":"left"}}]}`

// The same call with the reply written alongside it: eligible for the fast path.
const openChromeWithReply = `{"id":"msg_1","model":"test-model","stop_reason":"tool_use","content":[
	{"type":"tool_use","id":"toolu_1","name":"open_app","input":{"name":"Google Chrome","screen":"left"}},
	{"type":"tool_use","id":"toolu_2","name":"reply","input":{"text":"Chrome is on the left monitor."}}]}`

const doneText = `{"id":"msg_2","model":"test-model","stop_reason":"end_turn","content":[
	{"type":"text","text":"Chrome is on the **left** monitor."}]}`

func TestToolLoop(t *testing.T) {
	b, fc, hs := setup(t, openChromeToolUse, doneText)

	reply, err := b.Handle(context.Background(), "open chrome on the left monitor")
	if err != nil {
		t.Fatal(err)
	}
	if reply != "Chrome is on the left monitor." {
		t.Errorf("reply = %q (markdown should be stripped)", reply)
	}

	// The bridge saw the three context lookups (run concurrently, so in any
	// order), then exactly the tool Claude chose.
	got := hs.actions()
	if len(got) != 4 {
		t.Fatalf("bridge calls = %q", got)
	}
	lookups := []string{got[0], got[1], got[2]}
	sort.Strings(lookups)
	if strings.Join(lookups, "|") != "list_screens {}|list_windows {}|system_info {}" ||
		got[3] != `open_app {"name":"Google Chrome","screen":"left"}` {
		t.Errorf("bridge calls = %q", got)
	}

	if len(fc.requests) != 2 {
		t.Fatalf("claude calls = %d, want 2", len(fc.requests))
	}
	first := fc.requests[0]
	if first.Model != "test-model" || len(first.Tools) != len(brain.Tools) {
		t.Errorf("first request model=%q tools=%d", first.Model, len(first.Tools))
	}
	if !strings.Contains(first.System, "1. DELL U2723QE (external)") ||
		!strings.Contains(first.System, "2. Built-in Retina Display (laptop, primary, has focus)") {
		t.Errorf("system prompt lacks live screen layout:\n%s", first.System)
	}
	if !strings.Contains(first.System, "The user's browser is Comet.") {
		t.Errorf("system prompt lacks the default browser:\n%s", first.System)
	}
	if !strings.Contains(first.System, `Slack: "general" on screen 2`) {
		t.Errorf("system prompt lacks windows:\n%s", first.System)
	}

	// Second request: user, assistant(tool_use echoed), user(tool_result).
	second := fc.requests[1]
	if len(second.Messages) != 3 {
		t.Fatalf("second request has %d messages, want 3", len(second.Messages))
	}
	echo := second.Messages[1]
	if echo.Role != "assistant" || echo.Content[0].Type != "tool_use" || echo.Content[0].ID != "toolu_1" {
		t.Errorf("assistant turn not echoed: %+v", echo)
	}
	result := second.Messages[2].Content[0]
	if result.Type != "tool_result" || result.ToolUseID != "toolu_1" || result.IsError ||
		!strings.Contains(result.Content, `"launched":"Google Chrome"`) {
		t.Errorf("tool_result = %+v", result)
	}
}

func TestToolErrorIsReportedToClaude(t *testing.T) {
	b, fc, _ := setup(t,
		`{"stop_reason":"tool_use","content":[{"type":"tool_use","id":"toolu_9","name":"quit_app","input":{"name":"Spotfy"}}]}`,
		`{"stop_reason":"end_turn","content":[{"type":"text","text":"Spotify isn't running."}]}`,
	)
	if _, err := b.Handle(context.Background(), "quit spotfy"); err != nil {
		t.Fatal(err)
	}
	res := fc.requests[1].Messages[2].Content[0]
	if !res.IsError || !strings.Contains(res.Content, "app is not running: Spotfy") {
		t.Errorf("want is_error tool_result, got %+v", res)
	}
}

func TestHistoryFeedsNextPrompt(t *testing.T) {
	b, fc, _ := setup(t, openChromeToolUse, doneText,
		`{"stop_reason":"end_turn","content":[{"type":"text","text":"Okay."}]}`)
	ctx := context.Background()
	if _, err := b.Handle(ctx, "open chrome on the left monitor"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Handle(ctx, "put it back"); err != nil {
		t.Fatal(err)
	}
	sys := fc.requests[2].System
	for _, want := range []string{
		`"open chrome on the left monitor"`,
		`open_app {"name":"Google Chrome","screen":"left"} -> ok`,
		`replied: "Chrome is on the left monitor."`,
	} {
		if !strings.Contains(sys, want) {
			t.Errorf("history missing %q in:\n%s", want, sys)
		}
	}
}

func TestRetriesOverloaded(t *testing.T) {
	b, fc, _ := setup(t, "STATUS:529", doneText)
	reply, err := b.Handle(context.Background(), "hello")
	if err != nil || reply != "Chrome is on the left monitor." {
		t.Fatalf("reply=%q err=%v", reply, err)
	}
	if len(fc.requests) != 2 {
		t.Errorf("want 1 retry, got %d calls", len(fc.requests))
	}
}

func TestStepLimit(t *testing.T) {
	loop := `{"stop_reason":"tool_use","content":[{"type":"tool_use","id":"t","name":"list_windows","input":{}}]}`
	b, _, _ := setup(t, loop, loop, loop)
	b.MaxSteps = 3
	reply, err := b.Handle(context.Background(), "loop forever")
	if err != nil || !strings.Contains(reply, "too many steps") {
		t.Fatalf("reply=%q err=%v", reply, err)
	}
}

func TestHistoryKeepsPreviousFrameForPutItBack(t *testing.T) {
	b, fc, _ := setup(t,
		`{"stop_reason":"tool_use","content":[{"type":"tool_use","id":"t1","name":"move_window","input":{"app":"Terminal","screen":"laptop","position":"right"}}]}`,
		`{"stop_reason":"end_turn","content":[{"type":"text","text":"Done."}]}`,
		`{"stop_reason":"end_turn","content":[{"type":"text","text":"Okay."}]}`)
	ctx := context.Background()
	b.Handle(ctx, "put terminal on the right half of my laptop")
	b.Handle(ctx, "put it back")
	if sys := fc.requests[2].System; !strings.Contains(sys, `"previous":{"screen":1,"frame":{"x":-1920,"y":67,"w":863,"h":1030}}`) {
		t.Errorf("previous frame missing from history:\n%s", sys)
	}
}

// A malformed schema would make every API request fail with a 400.
func TestToolSchemasAreValidJSON(t *testing.T) {
	seen := map[string]bool{}
	for _, tool := range brain.Tools {
		var s struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(tool.InputSchema, &s); err != nil || s.Type != "object" {
			t.Errorf("%s: invalid input_schema: %v", tool.Name, err)
		}
		if seen[tool.Name] {
			t.Errorf("duplicate tool %s", tool.Name)
		}
		seen[tool.Name] = true
	}
}

func TestFastPathSkipsSecondCall(t *testing.T) {
	b, fc, hs := setup(t, openChromeWithReply)
	reply, err := b.Handle(context.Background(), "open chrome on the left monitor")
	if err != nil || reply != "Chrome is on the left monitor." {
		t.Fatalf("reply=%q err=%v", reply, err)
	}
	if len(fc.requests) != 1 {
		t.Errorf("claude calls = %d, want 1", len(fc.requests))
	}
	if got := hs.actions(); got[len(got)-1] != `open_app {"name":"Google Chrome","screen":"left"}` {
		t.Errorf("action not executed, or reply leaked to the bridge: %q", got)
	}
}

func TestFastPathNotTakenOnError(t *testing.T) {
	b, fc, _ := setup(t,
		`{"stop_reason":"tool_use","content":[{"type":"tool_use","id":"t","name":"quit_app","input":{"name":"Spotfy"}},{"type":"tool_use","id":"r","name":"reply","input":{"text":"Spotify is closed."}}]}`,
		`{"stop_reason":"end_turn","content":[{"type":"text","text":"Spotify isn't running."}]}`)
	reply, _ := b.Handle(context.Background(), "quit spotfy")
	if len(fc.requests) != 2 || reply != "Spotify isn't running." {
		t.Errorf("a failed action must go back to Claude: calls=%d reply=%q", len(fc.requests), reply)
	}
}

func TestFastPathNotTakenForLookups(t *testing.T) {
	b, fc, _ := setup(t,
		`{"stop_reason":"tool_use","content":[{"type":"tool_use","id":"t","name":"list_windows","input":{}},{"type":"tool_use","id":"r","name":"reply","input":{"text":"Let me look."}}]}`,
		`{"stop_reason":"end_turn","content":[{"type":"text","text":"Slack is on your laptop."}]}`)
	reply, _ := b.Handle(context.Background(), "where is slack")
	if len(fc.requests) != 2 || reply != "Slack is on your laptop." {
		t.Errorf("lookup results must go back to Claude: calls=%d reply=%q", len(fc.requests), reply)
	}
}
