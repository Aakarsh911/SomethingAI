// Package llm runs `llm` workflow steps against the OpenAI Responses API.
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"
)

const defaultBaseURL = "https://api.openai.com/v1"

const systemPrompt = "You transform data inside an automation workflow. Search the web when the instruction needs current or external facts. Follow the instruction exactly and reply with the result only — no preamble, no commentary, no markdown fences."

// maxInputChars caps the previous step's output sent to the model; a Gmail
// fetch is far larger than a summary needs.
const maxInputChars = 100_000

type Client struct {
	apiKey  string
	baseURL string
	model   string
	http    *http.Client
}

func New(apiKey, baseURL, model string) *Client {
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	return &Client{
		apiKey:  apiKey,
		baseURL: strings.TrimRight(baseURL, "/"),
		model:   model,
		http:    &http.Client{},
	}
}

// Transform applies instruction to input (the previous step's output, as
// text) and returns the model's reply along with the tokens OpenAI billed
// for the call, so callers can enforce a usage limit.
func (c *Client) Transform(ctx context.Context, instruction, input string) (string, int, error) {
	if c.apiKey == "" {
		return "", 0, errors.New("OPENAI_API_KEY is not set, so model steps cannot run.")
	}

	payload, err := json.Marshal(map[string]any{
		"model": c.model,
		"tools": []map[string]string{{"type": "web_search"}},
		"input": []map[string]string{
			{"role": "system", "content": systemPrompt},
			{"role": "user", "content": "INSTRUCTION\n" + instruction + "\n\nINPUT\n" + renderInput(input)},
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
		return "", 0, fmt.Errorf("model step: %w", err)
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
		Output []struct {
			Type    string `json:"type"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
		Usage *struct {
			TotalTokens int `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return "", 0, fmt.Errorf("model step: unreadable response (%s)", resp.Status)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		if body.Error != nil && body.Error.Message != "" {
			return "", 0, fmt.Errorf("model step: %s", body.Error.Message)
		}
		return "", 0, fmt.Errorf("model step: OpenAI answered %s", resp.Status)
	}

	// The SDKs' output_text, by hand: every text part of every message.
	// web_search_call items are skipped; the final message carries the answer.
	return outputText(body.Output), nil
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

	tokens := 0
	if body.Usage != nil {
		tokens = body.Usage.TotalTokens
	}
	return text.String(), tokens, nil
}

func renderInput(text string) string {
	if text == "" {
		return "(no input)"
	}
	if len(text) > maxInputChars {
		cut := maxInputChars
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		return text[:cut] + "\n…(truncated)"
	}
	return text
}
