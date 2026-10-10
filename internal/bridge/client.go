// Package bridge is the Go client for the Hammerspoon HTTP bridge
// (hammerspoon/jarvis.lua).
package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// Client posts {action, args} to the bridge. It is safe for concurrent use
// because http.Client is.
type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
}

// New returns a client with a short timeout: every bridge action is local
// and fast, and open_app replies before its window is placed.
func New(baseURL, token string) *Client {
	return &Client{BaseURL: baseURL, Token: token, HTTP: &http.Client{Timeout: 20 * time.Second}}
}

type request struct {
	Action string          `json:"action"`
	Args   json.RawMessage `json:"args"`
}

type response struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result"`
	Error  string          `json:"error"`
}

// ActionError is an error reported by Hammerspoon itself (bad screen name,
// app not running, and so on). These go back to Claude so it can recover.
type ActionError struct {
	Action, Msg string
}

func (e *ActionError) Error() string { return e.Action + ": " + e.Msg }

// Call runs one action. args may be nil.
func (c *Client) Call(ctx context.Context, action string, args json.RawMessage) (json.RawMessage, error) {
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	body, err := json.Marshal(request{Action: action, Args: args})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Jarvis-Token", c.Token)

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("hammerspoon bridge unreachable (is Hammerspoon running?): %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20)) // screenshots are ~0.5 MB
	if err != nil {
		return nil, err
	}

	var r response
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("bridge returned %s: %s", resp.Status, bytes.TrimSpace(raw))
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, fmt.Errorf("bridge rejected token: %s", r.Error)
	}
	if !r.OK {
		return nil, &ActionError{Action: action, Msg: r.Error}
	}
	return r.Result, nil
}
