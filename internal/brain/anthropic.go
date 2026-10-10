package brain

// This file is the Anthropic Messages API wire format, written by hand instead
// of using an SDK so the protocol is visible. One request looks like:
//
//	POST /v1/messages
//	x-api-key: ...            anthropic-version: 2023-06-01
//	{"model": "...", "max_tokens": 300, "system": "...",
//	 "tools": [{"name": "open_app", "description": "...", "input_schema": {...}}],
//	 "messages": [{"role": "user", "content": [{"type": "text", "text": "open chrome"}]}]}
//
// When Claude wants to act it answers with stop_reason "tool_use" and content
// blocks like {"type": "tool_use", "id": "toolu_1", "name": "open_app", "input": {...}}.
// We run each tool and send back a user message containing
// {"type": "tool_result", "tool_use_id": "toolu_1", "content": "..."} blocks,
// repeating until stop_reason is "end_turn".

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
)

// APIVersion is the anthropic-version header value.
const APIVersion = "2023-06-01"

// Request is the body of POST /v1/messages.
type Request struct {
	Model        string        `json:"model"`
	MaxTokens    int           `json:"max_tokens"`
	System       SystemPrompt  `json:"system,omitempty"`
	Tools        []Tool        `json:"tools,omitempty"`
	Messages     []Message     `json:"messages"`
	Thinking     *Thinking     `json:"thinking,omitempty"`
	OutputConfig *OutputConfig `json:"output_config,omitempty"`
	CacheControl *CacheControl `json:"cache_control,omitempty"`
}

// SystemPrompt is sent as one text block with a cache breakpoint, so the
// tools and instructions (~10k tokens) are read from the prompt cache on
// every command instead of being processed again.
type SystemPrompt string

func (p SystemPrompt) MarshalJSON() ([]byte, error) {
	return json.Marshal([]struct {
		Type         string        `json:"type"`
		Text         string        `json:"text"`
		CacheControl *CacheControl `json:"cache_control"`
	}{{"text", string(p), &CacheControl{Type: "ephemeral"}}})
}

func (p *SystemPrompt) UnmarshalJSON(data []byte) error {
	var str string
	if json.Unmarshal(data, &str) == nil {
		*p = SystemPrompt(str)
		return nil
	}
	var blocks []struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(data, &blocks); err != nil {
		return err
	}
	var all string
	for _, b := range blocks {
		all += b.Text
	}
	*p = SystemPrompt(all)
	return nil
}

// Thinking is {"type": "disabled"} or {"type": "adaptive"}.
type Thinking struct {
	Type string `json:"type"`
}

// OutputConfig carries effort: low, medium, high (Claude 4.6+ / 5.x models).
type OutputConfig struct {
	Effort string `json:"effort,omitempty"`
}

// CacheControl at the top level caches the longest reusable prefix, which
// matters in multi-step screen tasks where every request resends the
// screenshots so far.
type CacheControl struct {
	Type string `json:"type"`
}

// Tool is either a function we define (Name, Description, InputSchema) or an
// Anthropic-defined toolset identified only by Type, such as
// {"type": "computer_toolset_20260801"}.
type Tool struct {
	Type        string          `json:"type,omitempty"`
	Name        string          `json:"name,omitempty"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema,omitempty"`
}

// Message is one conversation turn.
type Message struct {
	Role    string  `json:"role"` // "user" or "assistant"
	Content []Block `json:"content"`
}

// Block is a content block. Which fields are set depends on Type:
//
//	text:        Text
//	tool_use:    ID, Name, Input, ToolsetName           (from Claude)
//	tool_result: ToolUseID, Content or Images, IsError (from us)
//
// Computer toolset calls are tool_use blocks whose Name is the action
// (screenshot, left_click, ...) and whose ToolsetName is "computer"; their
// results must echo ToolsetName.
type Block struct {
	Type        string          `json:"type"`
	Text        string          `json:"text,omitempty"`
	ID          string          `json:"id,omitempty"`
	Name        string          `json:"name,omitempty"`
	Input       json.RawMessage `json:"input,omitempty"`
	ToolsetName string          `json:"toolset_name,omitempty"`
	ToolUseID   string          `json:"tool_use_id,omitempty"`
	Content     string          `json:"content,omitempty"`
	IsError     bool            `json:"is_error,omitempty"`

	// Images, if set, make a tool_result's content an array of images
	// (screenshots) instead of the Content string.
	Images []Image `json:"-"`

	// raw is the block exactly as the API sent it. Assistant turns are echoed
	// back verbatim, including fields this struct doesn't model.
	raw json.RawMessage
}

// Image is a base64-encoded picture for a tool_result.
type Image struct {
	MediaType string // image/jpeg or image/png
	Data      string // base64
}

type plainBlock Block

// UnmarshalJSON keeps the original bytes so the block round-trips unchanged.
func (b *Block) UnmarshalJSON(data []byte) error {
	// content is a string in our tool results but may be an array of
	// blocks (image results, server tool results); only the string form is
	// kept in Content, and raw preserves the rest.
	var p struct {
		plainBlock
		Content json.RawMessage `json:"content,omitempty"`
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	*b = Block(p.plainBlock)
	_ = json.Unmarshal(p.Content, &b.Content)
	b.raw = append(json.RawMessage(nil), data...)
	return nil
}

// MarshalJSON echoes received blocks verbatim and renders image results as
// {"content": [{"type": "image", "source": {...}}, ...]}.
func (b Block) MarshalJSON() ([]byte, error) {
	if b.raw != nil {
		return b.raw, nil
	}
	if len(b.Images) == 0 {
		return json.Marshal(plainBlock(b))
	}
	type source struct {
		Type      string `json:"type"`
		MediaType string `json:"media_type"`
		Data      string `json:"data"`
	}
	if b.Type == "image" { // a bare image block in a user message
		img := b.Images[0]
		return json.Marshal(struct {
			Type   string `json:"type"`
			Source source `json:"source"`
		}{"image", source{"base64", img.MediaType, img.Data}})
	}
	type part struct {
		Type   string  `json:"type"`
		Text   string  `json:"text,omitempty"`
		Source *source `json:"source,omitempty"`
	}
	var parts []part
	for _, img := range b.Images {
		parts = append(parts, part{Type: "image", Source: &source{Type: "base64", MediaType: img.MediaType, Data: img.Data}})
	}
	if b.Content != "" {
		parts = append(parts, part{Type: "text", Text: b.Content})
	}
	return json.Marshal(struct {
		Type        string `json:"type"`
		ToolUseID   string `json:"tool_use_id"`
		ToolsetName string `json:"toolset_name,omitempty"`
		Content     []part `json:"content"`
		IsError     bool   `json:"is_error,omitempty"`
	}{b.Type, b.ToolUseID, b.ToolsetName, parts, b.IsError})
}

// Response is the body of a successful /v1/messages call.
type Response struct {
	ID         string  `json:"id"`
	Model      string  `json:"model"`
	Content    []Block `json:"content"`
	StopReason string  `json:"stop_reason"` // end_turn, tool_use, max_tokens, ...
	Usage      struct {
		InputTokens              int `json:"input_tokens"`
		OutputTokens             int `json:"output_tokens"`
		CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
		CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	} `json:"usage"`
}

// APIError is a non-2xx response from the API.
type APIError struct {
	Status  int
	Type    string
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("anthropic API %d %s: %s", e.Status, e.Type, e.Message)
}

// Retryable reports whether the request may succeed if sent again:
// rate limits (429), overload (529) and other server errors.
func (e *APIError) Retryable() bool {
	return e.Status == http.StatusTooManyRequests || e.Status >= 500
}

// Claude is a minimal Messages API client.
type Claude struct {
	BaseURL    string // e.g. https://api.anthropic.com
	APIKey     string
	HTTP       *http.Client
	MaxRetries int
	Backoff    time.Duration // first retry delay; doubles each attempt
}

// NewClaude returns a client with sensible defaults.
func NewClaude(baseURL, apiKey string) *Claude {
	return &Claude{
		BaseURL:    baseURL,
		APIKey:     apiKey,
		HTTP:       &http.Client{Timeout: 60 * time.Second},
		MaxRetries: 2,
		Backoff:    500 * time.Millisecond,
	}
}

// Create sends one Messages request, retrying transient failures.
func (c *Claude) Create(ctx context.Context, req *Request) (*Response, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	delay := c.Backoff
	for attempt := 0; ; attempt++ {
		resp, err := c.do(ctx, body)
		var apiErr *APIError
		if err == nil || attempt >= c.MaxRetries || !errors.As(err, &apiErr) || !apiErr.Retryable() {
			return resp, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
		}
		delay *= 2
	}
}

func (c *Claude) do(ctx context.Context, body []byte) (*Response, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/v1/messages", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("x-api-key", c.APIKey)
	httpReq.Header.Set("anthropic-version", APIVersion)
	httpReq.Header.Set("content-type", "application/json")

	httpResp, err := c.HTTP.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer httpResp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(httpResp.Body, 4<<20))
	if err != nil {
		return nil, err
	}

	if httpResp.StatusCode/100 != 2 {
		var e struct {
			Error struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		if e.Error.Message == "" {
			e.Error.Message = strconv.Quote(string(bytes.TrimSpace(raw)))
		}
		return nil, &APIError{Status: httpResp.StatusCode, Type: e.Error.Type, Message: e.Error.Message}
	}

	var resp Response
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}
	return &resp, nil
}
