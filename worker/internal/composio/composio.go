// Package composio executes tools against a user's Composio connected account
// over the REST API (there is no Go SDK). Every call asks for the "latest"
// toolkit version, since nothing in the app pins one yet.
package composio

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const defaultBaseURL = "https://backend.composio.dev"

type Client struct {
	apiKey  string
	baseURL string
	http    *http.Client
}

func New(apiKey, baseURL string) *Client {
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	return &Client{
		apiKey:  apiKey,
		baseURL: strings.TrimRight(baseURL, "/"),
		http:    &http.Client{},
	}
}

type ExecuteRequest struct {
	UserID             string
	ToolSlug           string
	Arguments          map[string]any
	ConnectedAccountID string
}

// rateLimitWaits are the pauses before each retry of a rate-limited call.
var rateLimitWaits = []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second}

// Execute runs one tool and returns its `data`, retrying rate-limited calls.
func (c *Client) Execute(ctx context.Context, req ExecuteRequest) (any, error) {
	for attempt := 0; ; attempt++ {
		out, err := c.execute(ctx, req)
		if err == nil || !rateLimited(err) {
			return out, err
		}
		if attempt >= len(rateLimitWaits) || !wait(ctx, rateLimitWaits[attempt]) {
			return nil, &RateLimitError{msg: err.Error()}
		}
	}
}

// execute makes one call. Composio reports tool failures in a 200 body, so
// `successful` is checked explicitly.
func (c *Client) execute(ctx context.Context, req ExecuteRequest) (any, error) {
	if c.apiKey == "" {
		return nil, errors.New("COMPOSIO_API_KEY is not set, so tools cannot run.")
	}

	body := map[string]any{
		"user_id":   req.UserID,
		"arguments": req.Arguments,
		"version":   "latest",
	}
	if req.ConnectedAccountID != "" {
		body["connected_account_id"] = req.ConnectedAccountID
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("%s: encode arguments: %w", req.ToolSlug, err)
	}

	endpoint := c.baseURL + "/api/v3.1/tools/execute/" + url.PathEscape(req.ToolSlug)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("x-api-key", c.apiKey)

	resp, err := c.http.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", req.ToolSlug, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("%s: read response: %w", req.ToolSlug, err)
	}

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var err error
		if detail := extractError(raw); detail != "" {
			err = fmt.Errorf("%s: %s", req.ToolSlug, detail)
		} else {
			err = fmt.Errorf("%s: Composio answered %s", req.ToolSlug, resp.Status)
		}
		if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnprocessableEntity {
			return nil, &ToolError{Err: err}
		}
		return nil, err
	}

	var result struct {
		Data       any     `json:"data"`
		Error      *string `json:"error"`
		Successful bool    `json:"successful"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&result); err != nil {
		return nil, fmt.Errorf("%s: unreadable response from Composio: %w", req.ToolSlug, err)
	}

	if !result.Successful {
		if result.Error != nil && *result.Error != "" {
			return nil, &ToolError{Err: errors.New(*result.Error)}
		}
		return nil, &ToolError{Err: fmt.Errorf("%s failed.", req.ToolSlug)}
	}
	return result.Data, nil
}

// ToolError is the tool itself refusing the call, usually over its arguments,
// as opposed to a network or Composio failure.
type ToolError struct{ Err error }

func (e *ToolError) Error() string { return e.Err.Error() }
func (e *ToolError) Unwrap() error { return e.Err }

// RateLimitError is a call still rate limited after retries. It does not
// unwrap to ToolError, so the engine will not try to "fix" the arguments.
type RateLimitError struct{ msg string }

func (e *RateLimitError) Error() string {
	return "rate limited even after retrying, try again in a minute: " + e.msg
}

// rateLimited reports whether err is a quota or rate limit, not bad arguments.
func rateLimited(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "RESOURCE_EXHAUSTED") ||
		strings.Contains(msg, "RATE_LIMIT_EXCEEDED") ||
		strings.Contains(msg, "Quota exceeded") ||
		strings.Contains(msg, "429 Too Many Requests")
}

// wait sleeps for d, or returns false if ctx ends first or would end during it.
func wait(ctx context.Context, d time.Duration) bool {
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < d {
		return false
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// extractError returns the innermost message in an error body (the provider's,
// not Composio's generic wrapper), plus suggested_fix when it adds anything.
func extractError(raw []byte) string {
	var body any
	if json.Unmarshal(raw, &body) != nil {
		return ""
	}

	var message, fix string
	var walk func(value any, depth int)
	walk = func(value any, depth int) {
		if depth > 6 {
			return
		}
		switch v := value.(type) {
		case map[string]any:
			if s, ok := v["message"].(string); ok && strings.TrimSpace(s) != "" {
				message = strings.TrimSpace(s)
			}
			if s, ok := v["suggested_fix"].(string); ok && strings.TrimSpace(s) != "" {
				fix = strings.TrimSpace(s)
			}
			for _, nested := range v {
				walk(nested, depth+1)
			}
		case []any:
			for _, nested := range v {
				walk(nested, depth+1)
			}
		}
	}
	walk(body, 0)

	if message == "" {
		return ""
	}
	if fix != "" && fix != message {
		return message + " " + fix
	}
	return message
}
