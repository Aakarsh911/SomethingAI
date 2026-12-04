package llm

// OpenAI, through the Responses API with its hosted web search tool.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

const openAIBaseURL = "https://api.openai.com/v1"

type openAIClient struct {
	apiKey  string
	baseURL string
	model   string
	http    *http.Client
}

func newOpenAI(apiKey, model string) *openAIClient {
	return &openAIClient{apiKey: apiKey, baseURL: openAIBaseURL, model: model, http: &http.Client{}}
}

// Transform applies instruction to input (the previous step's output, as
// text) and returns the model's reply along with the tokens OpenAI billed
// for the call, so callers can enforce a usage limit.
func (c *openAIClient) Transform(ctx context.Context, instruction, input string) (string, int, error) {
	payload, err := json.Marshal(map[string]any{
		"model": c.model,
		"tools": []map[string]string{{"type": "web_search"}},
		"input": []map[string]string{
			{"role": "system", "content": systemPrompt(true)},
			{"role": "user", "content": userPrompt(instruction, input)},
		},
	})
	if err != nil {
		return "", 0, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/responses", bytes.NewReader(payload))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.apiKey)

	resp, err := c.http.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("model step: could not reach OpenAI: %w", err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", 0, fmt.Errorf("model step: read response: %w", err)
	}

	var body struct {
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
		Output []responseItem `json:"output"`
		Usage  *struct {
			TotalTokens int `json:"total_tokens"`
		} `json:"usage"`
	}
	parseErr := json.Unmarshal(raw, &body)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		detail := resp.Status
		if body.Error != nil && body.Error.Message != "" {
			detail = body.Error.Message
		}
		return "", 0, statusError("OpenAI", resp.StatusCode, detail)
	}
	if parseErr != nil {
		return "", 0, fmt.Errorf("model step: unreadable response from OpenAI (%s)", resp.Status)
	}

	// The SDKs' output_text, by hand: every text part of every message.
	// web_search_call items are skipped; the final message carries the answer.
	tokens := 0
	if body.Usage != nil {
		tokens = body.Usage.TotalTokens
	}
	return outputText(body.Output), tokens, nil
}

type responsePart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type responseItem struct {
	Type    string         `json:"type"`
	Content []responsePart `json:"content"`
}

func outputText(output []responseItem) string {
	var text strings.Builder
	for _, item := range output {
		if item.Type != "message" {
			continue
		}
		for _, part := range item.Content {
			if part.Type == "output_text" || part.Type == "text" {
				text.WriteString(part.Text)
			}
		}
	}
	return text.String()
}
