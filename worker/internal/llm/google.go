package llm

// Google Gemini through the Interactions API, grounded with Google Search when
// the model decides it needs current facts.
//
// Not generateContent: Google closed that endpoint to keys created after late
// 2026 ("no longer available to new users"), while Interactions accepts both
// old and new keys.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

const googleBaseURL = "https://generativelanguage.googleapis.com/v1beta"

type googleClient struct {
	baseURL string
	apiKey  string
	model   string
	http    *http.Client
}

func newGoogle(apiKey, model string) *googleClient {
	return &googleClient{baseURL: googleBaseURL, apiKey: apiKey, model: model, http: &http.Client{}}
}

type googleContent struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

type googleStep struct {
	Type    string          `json:"type"`
	Content []googleContent `json:"content,omitempty"`
}

// googleError is the error envelope. A refused key comes back wrapped in a
// one-element array, and its code is a number there but a string elsewhere.
type googleError struct {
	Message string `json:"message"`
}

func parseGoogleError(raw []byte) string {
	var one struct {
		Error *googleError `json:"error"`
	}
	if json.Unmarshal(raw, &one) == nil && one.Error != nil {
		return one.Error.Message
	}
	var many []struct {
		Error *googleError `json:"error"`
	}
	if json.Unmarshal(raw, &many) == nil && len(many) > 0 && many[0].Error != nil {
		return many[0].Error.Message
	}
	return ""
}

func (c *googleClient) Transform(ctx context.Context, instruction, input string) (string, int, error) {
	text, tokens, status, err := c.interact(ctx, instruction, input, true)
	// Search grounding has its own quota, and free-tier keys often have none
	// left. A step that can run without the web beats a failed run.
	if err != nil && status == http.StatusTooManyRequests {
		var plainTokens int
		text, plainTokens, _, err = c.interact(ctx, instruction, input, false)
		tokens += plainTokens
	}
	if err != nil {
		return "", tokens, err
	}
	return text, tokens, nil
}

// interact makes one request. status is set on HTTP errors so the caller can
// decide whether to retry.
func (c *googleClient) interact(ctx context.Context, instruction, input string, search bool) (
	text string, tokens int, status int, err error,
) {
	request := map[string]any{
		"model":              c.model,
		"store":              false,
		"system_instruction": systemPrompt(search),
		"input": []googleStep{{
			Type:    "user_input",
			Content: []googleContent{{Type: "text", Text: userPrompt(instruction, input)}},
		}},
		"generation_config": map[string]any{"max_output_tokens": maxOutputTokens},
	}
	if search {
		request["tools"] = []map[string]any{{"type": "google_search"}}
	}
	payload, err := json.Marshal(request)
	if err != nil {
		return "", 0, 0, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/interactions", bytes.NewReader(payload))
	if err != nil {
		return "", 0, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", c.apiKey)

	resp, err := c.http.Do(req)
	if err != nil {
		return "", 0, 0, fmt.Errorf("model step: could not reach Google: %w", err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", 0, 0, fmt.Errorf("model step: read response: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		detail := parseGoogleError(raw)
		if detail == "" {
			detail = resp.Status
		}
		status = resp.StatusCode
		// A bad key comes back as 400 API_KEY_INVALID, not 401.
		if strings.Contains(detail, "API key not valid") || strings.Contains(detail, "API_KEY_INVALID") {
			status = http.StatusUnauthorized
		}
		return "", 0, status, statusError("Google", status, detail)
	}

	var body struct {
		Status string       `json:"status"`
		Steps  []googleStep `json:"steps"`
		Errors []struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
		Usage *struct {
			TotalTokens int `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return "", 0, 0, fmt.Errorf("model step: unreadable response from Google (%s)", resp.Status)
	}
	if body.Usage != nil {
		tokens = body.Usage.TotalTokens
	}
	if body.Status == "failed" || body.Status == "cancelled" {
		reason := body.Status
		if len(body.Errors) > 0 {
			reason = body.Errors[0].Code + ": " + body.Errors[0].Message
		}
		return "", tokens, 0, fmt.Errorf("model step: Gemini did not finish this step (%s)", reason)
	}

	var out strings.Builder
	for _, step := range body.Steps {
		if step.Type != "model_output" {
			continue
		}
		for _, part := range step.Content {
			if part.Type == "text" {
				out.WriteString(part.Text)
			}
		}
	}
	return out.String(), tokens, 0, nil
}
