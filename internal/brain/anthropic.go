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
	Model     string    `json:"model"`
	MaxTokens int       `json:"max_tokens"`
	System    string    `json:"system,omitempty"`
	Tools     []Tool    `json:"tools,omitempty"`
	Messages  []Message `json:"messages"`
}

// Tool describes one callable function with a JSON Schema for its input.
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}

// Message is one conversation turn.
type Message struct {
	Role    string  `json:"role"` // "user" or "assistant"
	Content []Block `json:"content"`
}

// Block is a content block. Which fields are set depends on Type:
//
//	text:        Text
//	tool_use:    ID, Name, Input           (from Claude)
//	tool_result: ToolUseID, Content, IsError (from us)
type Block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   string          `json:"content,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
}

// Response is the body of a successful /v1/messages call.
type Response struct {
	ID         string  `json:"id"`
	Model      string  `json:"model"`
	Content    []Block `json:"content"`
	StopReason string  `json:"stop_reason"` // end_turn, tool_use, max_tokens, ...
	Usage      struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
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
