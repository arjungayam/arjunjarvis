package brain_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arjunrebel/arjunjarvis/internal/brain"
	"github.com/arjunrebel/arjunjarvis/internal/bridge"
	"github.com/arjunrebel/arjunjarvis/internal/shortcuts"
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
	case "computer":
		var args struct {
			Action string `json:"action"`
		}
		json.Unmarshal(req.Args, &args)
		switch args.Action {
		case "screenshot":
			io.WriteString(w, `{"ok":true,"result":{"image":"/9j/AAAA","media_type":"image/jpeg","width":1456,"height":819}}`)
		case "left_click", "type", "key":
			io.WriteString(w, `{"ok":true,"result":"OK"}`)
		default:
			io.WriteString(w, `{"ok":false,"error":"unsupported computer action: `+args.Action+`"}`)
		}
	case "use_screen":
		io.WriteString(w, `{"ok":true,"result":{"screen":1,"name":"DELL U2723QE"}}`)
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
	bodies    []string // raw request bodies, for checking the wire format
}

func (f *fakeClaude) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/messages" || r.Header.Get("x-api-key") != "sk-test" ||
		r.Header.Get("anthropic-version") != brain.APIVersion {
		f.t.Errorf("bad request: %s %v", r.URL.Path, r.Header)
	}
	body, _ := io.ReadAll(r.Body)
	var req brain.Request
	if err := json.Unmarshal(body, &req); err != nil {
		f.t.Fatalf("decode: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, req)
	f.bodies = append(f.bodies, string(body))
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
	b.Announce = true // most tests check the sentence; TestSilentAfterSuccess covers the default
	return b, fc, hs
}

// An action plus a lookup Claude must read: forces the full two-call loop.
const openChromeToolUse = `{"id":"msg_1","model":"test-model","stop_reason":"tool_use","content":[
	{"type":"tool_use","id":"toolu_1","name":"open_app","input":{"name":"Google Chrome","screen":"left"}},
	{"type":"tool_use","id":"toolu_9","name":"list_windows","input":{}}]}`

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
	if len(got) != 5 { // 3 lookups + open_app + list_windows
		t.Fatalf("bridge calls = %q", got)
	}
	if len(got) < 4 {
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
	if !strings.Contains(promptOf(first), "1. DELL U2723QE (external)") ||
		!strings.Contains(promptOf(first), "2. Built-in Retina Display (laptop, primary, has focus)") {
		t.Errorf("system prompt lacks live screen layout:\n%s", promptOf(first))
	}
	if !strings.Contains(promptOf(first), "The user's browser is Comet.") {
		t.Errorf("system prompt lacks the default browser:\n%s", promptOf(first))
	}
	if !strings.Contains(promptOf(first), `Slack: "general" on screen 2`) {
		t.Errorf("system prompt lacks windows:\n%s", promptOf(first))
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
	sys := promptOf(fc.requests[2])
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
	if err != nil || !strings.Contains(reply, "couldn't finish") {
		t.Fatalf("reply=%q err=%v", reply, err)
	}
}

func TestHistoryKeepsPreviousFrameForPutItBack(t *testing.T) {
	b, fc, _ := setup(t,
		`{"stop_reason":"tool_use","content":[{"type":"tool_use","id":"t1","name":"move_window","input":{"app":"Terminal","screen":"laptop","position":"right"}}]}`,
		`{"stop_reason":"end_turn","content":[{"type":"text","text":"Okay."}]}`)
	ctx := context.Background()
	b.Handle(ctx, "put terminal on the right half of my laptop") // one call: actions-only message
	b.Handle(ctx, "put it back")
	if sys := promptOf(fc.requests[1]); !strings.Contains(sys, `"previous":{"screen":1,"frame":{"x":-1920,"y":67,"w":863,"h":1030}}`) {
		t.Errorf("previous frame missing from history:\n%s", sys)
	}
}

// A malformed schema would make every API request fail with a 400.
func TestToolSchemasAreValidJSON(t *testing.T) {
	seen := map[string]bool{}
	for _, tool := range append(append([]brain.Tool{}, brain.Tools...), brain.ScreenTools...) {
		if tool.Type != "" {
			continue // Anthropic-defined toolset: no schema of ours
		}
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

func setupModel(t *testing.T, model string, responses ...string) (*brain.Brain, *fakeClaude, *fakeHammerspoon) {
	t.Helper()
	b, fc, hs := setup(t, responses...)
	nb := brain.New(b.LLM, b.Exec, model)
	nb.Log, nb.Now, nb.Announce = b.Log, b.Now, b.Announce
	return nb, fc, hs
}

func TestScreenToolsOnlyForSupportingModels(t *testing.T) {
	b, fc, _ := setupModel(t, "claude-haiku-5-5", doneText)
	b.Handle(context.Background(), "hello")
	body := fc.bodies[0]
	for _, want := range []string{`{"type":"computer_toolset_20260801"}`, `"name":"use_screen"`,
		`"thinking":{"type":"disabled"}`, `"output_config":{"effort":"low"}`, `"cache_control":{"type":"ephemeral"}`} {
		if !strings.Contains(body, want) {
			t.Errorf("haiku 5.5 request is missing %s", want)
		}
	}

	old, fc2, _ := setupModel(t, "claude-haiku-4-5-20251001", doneText)
	old.Handle(context.Background(), "hello")
	for _, bad := range []string{"computer_toolset", "output_config", "thinking"} {
		if strings.Contains(fc2.bodies[0], bad) {
			t.Errorf("haiku 4.5 request must not contain %s (it 400s)", bad)
		}
	}
}

// A screen task: screenshot, then a batch of click + type + key, then reply.
// Checks the wire format the computer toolset requires: tool_use blocks
// echoed verbatim (toolset_name, caller), image results, toolset_name on
// every result.
func TestComputerToolsetLoop(t *testing.T) {
	b, fc, hs := setupModel(t, "claude-haiku-5-5",
		`{"stop_reason":"tool_use","content":[{"type":"tool_use","id":"s1","name":"screenshot","input":{},"toolset_name":"computer","caller":{"type":"direct"}}]}`,
		`{"stop_reason":"tool_use","content":[
			{"type":"tool_use","id":"c1","name":"left_click","input":{"coordinate":[500,700]},"toolset_name":"computer","caller":{"type":"direct"}},
			{"type":"tool_use","id":"c2","name":"type","input":{"text":"hi"},"toolset_name":"computer","caller":{"type":"direct"}},
			{"type":"tool_use","id":"c3","name":"key","input":{"text":"Return"},"toolset_name":"computer","caller":{"type":"direct"}},
			{"type":"tool_use","id":"s2","name":"screenshot","input":{},"toolset_name":"computer","caller":{"type":"direct"}}]}`,
		`{"stop_reason":"end_turn","content":[{"type":"text","text":"Sent hi to Instinct."}]}`)
	reply, err := b.Handle(context.Background(), "text instinct saying hi")
	if err != nil || reply != "Sent hi to Instinct." {
		t.Fatalf("reply=%q err=%v", reply, err)
	}
	if len(fc.requests) != 3 {
		t.Fatalf("claude calls = %d, want 3", len(fc.requests))
	}
	second := fc.bodies[1]
	for _, want := range []string{
		`"caller":{"type":"direct"}`, // assistant turn echoed verbatim
		`{"type":"tool_result","tool_use_id":"s1","toolset_name":"computer","content":[{"type":"image","source":{"type":"base64","media_type":"image/jpeg","data":"/9j/AAAA"}}]}`,
	} {
		if !strings.Contains(second, want) {
			t.Errorf("second request missing %s\n%s", want, second)
		}
	}
	if third := fc.bodies[2]; strings.Count(third, `{"type":"tool_result","toolset_name":"computer","tool_use_id":"c`) != 3 || strings.Count(third, `"content":"OK"`) != 3 {
		t.Errorf("want three OK results with toolset_name:\n%s", third)
	}
	var clicks int
	for _, a := range hs.actions() {
		if strings.HasPrefix(a, "computer ") {
			clicks++
			if !strings.Contains(a, `"session":"`) {
				t.Errorf("computer call without session: %s", a)
			}
		}
	}
	if clicks != 6 { // 5 from Claude + the screenshot sent with the command
		t.Errorf("computer calls = %d, want 6", clicks)
	}
	first := fc.bodies[0]
	for _, want := range []string{
		`"system":[{"type":"text","text":"You are a voice assistant`, // static, cacheable
		`"cache_control":{"type":"ephemeral"}}]`,
		`{"type":"image","source":{"type":"base64","media_type":"image/jpeg","data":"/9j/AAAA"}}`,
	} {
		if !strings.Contains(first, want) {
			t.Errorf("first request missing %s", want)
		}
	}
	if strings.Contains(first[:strings.Index(first, `"messages"`)], "Current time") {
		t.Errorf("per-command context leaked into the cached prefix")
	}
}

func TestComputerBatchStopsAtFirstFailure(t *testing.T) {
	b, fc, hs := setupModel(t, "claude-haiku-5-5",
		`{"stop_reason":"tool_use","content":[
			{"type":"tool_use","id":"c1","name":"hold_mouse","input":{},"toolset_name":"computer"},
			{"type":"tool_use","id":"c2","name":"left_click","input":{"coordinate":[1,1]},"toolset_name":"computer"}]}`,
		`{"stop_reason":"end_turn","content":[{"type":"text","text":"That didn't work."}]}`)
	b.Handle(context.Background(), "do something")
	if n := strings.Count(strings.Join(hs.actions(), "\n"), "left_click"); n != 0 {
		t.Errorf("the click after a failed action ran")
	}
	if !strings.Contains(fc.bodies[1], "Not executed: an earlier computer action in this turn failed.") {
		t.Errorf("skipped action needs an error result:\n%s", fc.bodies[1])
	}
}

func TestReplyToolThenEndTurnKeepsSentence(t *testing.T) {
	b, _, _ := setupModel(t, "claude-haiku-5-5",
		`{"stop_reason":"tool_use","content":[
			{"type":"tool_use","id":"c1","name":"left_click","input":{"coordinate":[1,1]},"toolset_name":"computer"},
			{"type":"tool_use","id":"r","name":"reply","input":{"text":"Clicked it."}}]}`,
		`{"stop_reason":"end_turn","content":[]}`)
	reply, _ := b.Handle(context.Background(), "click it")
	if reply != "Clicked it." {
		t.Errorf("reply = %q", reply)
	}
}

func TestUseScreenGetsSession(t *testing.T) {
	b, _, hs := setupModel(t, "claude-haiku-5-5",
		`{"stop_reason":"tool_use","content":[{"type":"tool_use","id":"u","name":"use_screen","input":{"screen":"left"}}]}`,
		doneText)
	b.Handle(context.Background(), "click the thing on my left monitor")
	found := false
	for _, a := range hs.actions() {
		if strings.HasPrefix(a, "use_screen ") && strings.Contains(a, `"session":"`) && strings.Contains(a, `"screen":"left"`) {
			found = true
		}
	}
	if !found {
		t.Errorf("use_screen not forwarded with a session: %v", hs.actions())
	}
}

// By default a command whose actions all worked is not announced; answers,
// questions and failures still are.
func TestSilentAfterSuccess(t *testing.T) {
	quiet := func(responses ...string) *brain.Brain {
		b, _, _ := setupModel(t, "claude-haiku-5-5", responses...)
		b.Announce = false
		return b
	}
	ctx := context.Background()

	if r, _ := quiet(openChromeWithReply).Handle(ctx, "open chrome"); r != "" {
		t.Errorf("successful action was announced: %q", r)
	}
	if r, _ := quiet(doneText).Handle(ctx, "what time is it"); r == "" {
		t.Errorf("an answer with no actions must be spoken")
	}
	failed := quiet(
		`{"stop_reason":"tool_use","content":[{"type":"tool_use","id":"t","name":"quit_app","input":{"name":"Spotfy"}}]}`,
		`{"stop_reason":"end_turn","content":[{"type":"text","text":"Spotify isn't running."}]}`)
	if r, _ := failed.Handle(ctx, "quit spotfy"); r != "Spotify isn't running." {
		t.Errorf("a failure must be spoken, got %q", r)
	}
	look := quiet(
		`{"stop_reason":"tool_use","content":[{"type":"tool_use","id":"s","name":"screenshot","input":{},"toolset_name":"computer"}]}`,
		`{"stop_reason":"end_turn","content":[{"type":"text","text":"It says build passed."}]}`)
	if r, _ := look.Handle(ctx, "what does the terminal say"); r != "It says build passed." {
		t.Errorf("reading the screen is an answer and must be spoken, got %q", r)
	}
}

// promptOf is everything Claude was told besides the tools: the static system
// prompt plus the per-command context in the first user message.
func promptOf(req brain.Request) string {
	out := string(req.System)
	if len(req.Messages) > 0 {
		for _, b := range req.Messages[0].Content {
			out += "\n" + b.Text
		}
	}
	return out
}

func TestActionsOnlyMessageEndsCommand(t *testing.T) {
	b, fc, _ := setup(t, `{"stop_reason":"tool_use","content":[{"type":"tool_use","id":"t","name":"open_app","input":{"name":"Terminal"}}]}`)
	b.Announce = false
	reply, err := b.Handle(context.Background(), "focus terminal")
	if err != nil || reply != "" || len(fc.requests) != 1 {
		t.Errorf("want one call and silence: reply=%q calls=%d err=%v", reply, len(fc.requests), err)
	}
}

// Opening an app and typing in the same message would type into whatever
// was in front before; the input is refused until Claude has looked.
func TestNoBlindInputAfterAppChange(t *testing.T) {
	b, fc, hs := setupModel(t, "claude-haiku-5-5",
		`{"stop_reason":"tool_use","content":[
			{"type":"tool_use","id":"o","name":"open_app","input":{"name":"TextEdit"}},
			{"type":"tool_use","id":"k","name":"key","input":{"text":"cmd+n"},"toolset_name":"computer"},
			{"type":"tool_use","id":"s","name":"screenshot","input":{},"toolset_name":"computer"},
			{"type":"tool_use","id":"t","name":"type","input":{"text":"hi"},"toolset_name":"computer"}]}`,
		`{"stop_reason":"end_turn","content":[]}`)
	b.Handle(context.Background(), "open textedit and type hi")
	var keys, types int
	for _, a := range hs.actions() {
		keys += strings.Count(a, `"action":"key"`)
		types += strings.Count(a, `"action":"type"`)
	}
	if keys != 0 {
		t.Errorf("cmd+n ran before Claude saw TextEdit")
	}
	if types != 1 {
		t.Errorf("typing after the screenshot should run, got %d", types)
	}
	if !strings.Contains(fc.bodies[1], "Not executed: open_app changed the screen") {
		t.Errorf("refused input needs an explanation:\n%s", fc.bodies[1])
	}
}

func TestShortcutsInContextAndSavedByVoice(t *testing.T) {
	b, fc, hs := setupModel(t, "claude-haiku-5-5",
		`{"stop_reason":"tool_use","content":[{"type":"tool_use","id":"s","name":"save_shortcut","input":{"name":"bedtime","phrases":["good night"],"do":"Set the volume to 10 and quit Slack."}}]}`,
		doneText)
	store := &shortcuts.Store{Path: filepath.Join(t.TempDir(), "shortcuts.json")}
	store.Save(shortcuts.Shortcut{Name: "work mode", Do: "Open Slack."})
	b.Shortcuts = store

	b.Handle(context.Background(), "save that as bedtime")
	if !strings.Contains(promptOf(fc.requests[0]), `"work mode": Open Slack.`) {
		t.Errorf("shortcuts missing from context:\n%s", promptOf(fc.requests[0]))
	}
	if !strings.Contains(fc.bodies[0], `"name":"save_shortcut"`) {
		t.Errorf("save_shortcut tool not offered")
	}
	list, _ := store.List()
	if len(list) != 2 || list[1].Name != "bedtime" || list[1].Phrases[0] != "good night" {
		t.Errorf("shortcut not saved: %+v", list)
	}
	for _, a := range hs.actions() {
		if strings.HasPrefix(a, "save_shortcut") {
			t.Errorf("save_shortcut must not go to the bridge")
		}
	}
	b.Handle(context.Background(), "good night")
	if !strings.Contains(promptOf(fc.requests[1]), `"bedtime" / "good night": Set the volume to 10 and quit Slack.`) {
		t.Errorf("new shortcut not in the next command's context")
	}
}
