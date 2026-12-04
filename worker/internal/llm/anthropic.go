package llm

// Anthropic, through the official Go SDK, with Anthropic's server-side web
// search tool.

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// maxPauseResumes bounds how many times a step resumes a turn the API paused
// mid-search (stop_reason pause_turn) before giving up.
const maxPauseResumes = 3

// Models that take the current web search tool (with dynamic filtering).
// Everything else gets the basic one.
var currentWebSearchModels = []string{
	"claude-fable-5", "claude-mythos-5",
	"claude-opus-5", "claude-opus-4-8", "claude-opus-4-7", "claude-opus-4-6",
	"claude-sonnet-5", "claude-sonnet-4-6",
}

// Opted into server-side refusal fallbacks: on a policy decline the API
// re-runs the step on a fallback model instead of failing it. The "default"
// form is only accepted on these models.
var fallbackModels = map[string]bool{
	"claude-fable-5-2":  true,
	"claude-fable-5-1":  true,
	"claude-opus-5-5":   true,
	"claude-opus-5":     true,
	"claude-sonnet-5-5": true,
}

type anthropicClient struct {
	client anthropic.Client
	model  string
}

func newAnthropic(apiKey string, model string, opts ...option.RequestOption) *anthropicClient {
	opts = append([]option.RequestOption{option.WithAPIKey(apiKey), option.WithMaxRetries(1)}, opts...)
	return &anthropicClient{client: anthropic.NewClient(opts...), model: model}
}

func webSearchTool(model string) anthropic.BetaToolUnionParam {
	for _, prefix := range currentWebSearchModels {
		if strings.HasPrefix(model, prefix) {
			return anthropic.BetaToolUnionParam{OfWebSearchTool20260209: &anthropic.BetaWebSearchTool20260209Param{}}
		}
	}
	return anthropic.BetaToolUnionParam{OfWebSearchTool20250305: &anthropic.BetaWebSearchTool20250305Param{}}
}

func (c *anthropicClient) Transform(ctx context.Context, instruction, input string) (string, int, error) {
	params := anthropic.BetaMessageNewParams{
		Model:     anthropic.Model(c.model),
		MaxTokens: maxOutputTokens,
		System:    []anthropic.BetaTextBlockParam{{Text: systemPrompt(true)}},
		Messages: []anthropic.BetaMessageParam{
			anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(userPrompt(instruction, input))),
		},
		Tools: []anthropic.BetaToolUnionParam{webSearchTool(c.model)},
	}
	if fallbackModels[c.model] {
		params.Betas = []anthropic.AnthropicBeta{anthropic.AnthropicBetaServerSideFallback2026_07_01}
		params.Fallbacks = anthropic.BetaFallbacksParamOfDefault()
	}

	tokens := 0
	for range maxPauseResumes + 1 {
		message, err := c.client.Beta.Messages.New(ctx, params)
		if err != nil {
			var apierr *anthropic.Error
			if errors.As(err, &apierr) {
				return "", tokens, statusError("Anthropic", apierr.StatusCode, apierr.Error())
			}
			return "", tokens, fmt.Errorf("model step: could not reach Anthropic: %w", err)
		}
		usage := message.Usage
		tokens += int(usage.InputTokens + usage.OutputTokens + usage.CacheCreationInputTokens + usage.CacheReadInputTokens)

		switch message.StopReason {
		case anthropic.BetaStopReasonPauseTurn:
			// The server-side search loop hit its iteration limit. Sending the
			// turn back as-is resumes it; no extra "continue" message.
			params.Messages = append(params.Messages, message.ToParam())
			continue
		case anthropic.BetaStopReasonRefusal:
			return "", tokens, errors.New("model step: Anthropic's model declined this step")
		}
		return finalText(message.Content), tokens, nil
	}
	return "", tokens, errors.New("model step: Anthropic kept searching without finishing an answer")
}

// finalText joins the text after the last search, so narration a model
// writes before searching ("Let me look that up") stays out of the output.
func finalText(content []anthropic.BetaContentBlockUnion) string {
	start := 0
	for i, block := range content {
		if block.Type == "server_tool_use" || block.Type == "web_search_tool_result" {
			start = i + 1
		}
	}
	var text strings.Builder
	for _, block := range content[start:] {
		if block.Type == "text" {
			text.WriteString(block.Text)
		}
	}
	return strings.TrimSpace(text.String())
}
