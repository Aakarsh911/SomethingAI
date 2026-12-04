package llm

// Any provider that speaks OpenAI's chat-completions protocol: Groq, Mistral,
// DeepSeek, xAI, OpenRouter, Together... There is no portable web search
// tool across them, so these steps work from their input only.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

type compatClient struct {
	baseURL string
	apiKey  string
	model   string
	http    *http.Client
}

func newCompat(baseURL, apiKey, model string) (*compatClient, error) {
	checked, err := checkBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	return &compatClient{baseURL: checked, apiKey: apiKey, model: model, http: safeHTTPClient()}, nil
}

func (c *compatClient) Transform(ctx context.Context, instruction, input string) (string, int, error) {
	payload, err := json.Marshal(map[string]any{
		"model": c.model,
		"messages": []map[string]string{
			{"role": "system", "content": systemPrompt(false)},
			{"role": "user", "content": userPrompt(instruction, input)},
		},
	})
	if err != nil {
		return "", 0, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/chat/completions", bytes.NewReader(payload))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.apiKey)

	resp, err := c.http.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("model step: could not reach %s: %w", c.host(), err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		return "", 0, fmt.Errorf("model step: read response: %w", err)
	}

	var body struct {
		Error   json.RawMessage `json:"error"`
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage *struct {
			TotalTokens int `json:"total_tokens"`
		} `json:"usage"`
	}
	parseErr := json.Unmarshal(raw, &body)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", 0, statusError(c.host(), resp.StatusCode, errorDetail(body.Error, resp.Status))
	}
	if parseErr != nil || len(body.Choices) == 0 {
		return "", 0, fmt.Errorf("model step: unreadable response from %s (%s)", c.host(), resp.Status)
	}

	tokens := 0
	if body.Usage != nil {
		tokens = body.Usage.TotalTokens
	}
	return body.Choices[0].Message.Content, tokens, nil
}

func (c *compatClient) host() string {
	host := strings.TrimPrefix(c.baseURL, "https://")
	if i := strings.IndexByte(host, '/'); i >= 0 {
		host = host[:i]
	}
	return host
}

// errorDetail reads `error` whether a provider sends an object with a
// message (OpenAI style) or a bare string.
func errorDetail(raw json.RawMessage, fallback string) string {
	var asObject struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &asObject) == nil && asObject.Message != "" {
		return asObject.Message
	}
	var asString string
	if json.Unmarshal(raw, &asString) == nil && asString != "" {
		return asString
	}
	return fallback
}
