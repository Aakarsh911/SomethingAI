// Package llm runs `llm` workflow steps on the workflow owner's own model:
// OpenAI, Anthropic, Google Gemini, or any OpenAI-compatible endpoint.
package llm

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// Model runs one step. It returns the reply and the tokens the provider
// billed for it, so the runner can enforce a per-run limit.
type Model interface {
	Transform(ctx context.Context, instruction, input string) (string, int, error)
}

// Config mirrors a UserModelKey row with the key already decrypted.
type Config struct {
	Provider string // OPENAI, ANTHROPIC, GOOGLE or CUSTOM
	Model    string
	BaseURL  string // CUSTOM only
	APIKey   string
}

func New(cfg Config) (Model, error) {
	if cfg.APIKey == "" || cfg.Model == "" {
		return nil, errors.New("the saved AI key is incomplete; add it again under Settings → AI model")
	}
	switch cfg.Provider {
	case "OPENAI":
		return newOpenAI(cfg.APIKey, cfg.Model), nil
	case "ANTHROPIC":
		return newAnthropic(cfg.APIKey, cfg.Model), nil
	case "GOOGLE":
		return newGoogle(cfg.APIKey, cfg.Model), nil
	case "CUSTOM":
		return newCompat(cfg.BaseURL, cfg.APIKey, cfg.Model)
	default:
		return nil, fmt.Errorf("unknown AI provider %q", cfg.Provider)
	}
}

// maxInputChars caps the previous step's output sent to the model; a Gmail
// fetch is far larger than a summary needs.
const maxInputChars = 100_000

// maxOutputTokens bounds one step's reply where the API requires a bound.
const maxOutputTokens = 16000

func systemPrompt(webSearch bool) string {
	search := "Search the web when the instruction needs current or external facts. "
	if !webSearch {
		search = "You cannot browse the web; work only from the input. "
	}
	return "You transform data inside an automation workflow. " + search +
		"Follow the instruction exactly and reply with the result only — no preamble, no commentary, no markdown fences."
}

func userPrompt(instruction, input string) string {
	return "INSTRUCTION\n" + instruction + "\n\nINPUT\n" + renderInput(input)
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

// statusError words a provider's HTTP failure so the run log tells the user
// what to fix. The same cases as src/lib/ai/model-client.ts.
func statusError(provider string, status int, detail string) error {
	lower := strings.ToLower(detail)
	switch {
	case status == 401 || status == 403:
		return fmt.Errorf("model step: %s refused your API key. Check it under Settings → AI model", provider)
	case status == 402 || strings.Contains(lower, "quota") || strings.Contains(lower, "credit") ||
		strings.Contains(lower, "billing") || strings.Contains(lower, "insufficient"):
		return fmt.Errorf("model step: your %s account is out of credits or over its quota", provider)
	case status == 429:
		return fmt.Errorf("model step: %s is rate-limiting your key; try again shortly", provider)
	case status == 404:
		return fmt.Errorf("model step: %s does not recognise the model saved under Settings → AI model", provider)
	case status == 500 || status == 502 || status == 503 || status == 529:
		return fmt.Errorf("model step: %s is overloaded right now (%d); try again shortly", provider, status)
	}
	if len(detail) > 300 {
		detail = detail[:300]
	}
	return fmt.Errorf("model step: %s returned %d: %s", provider, status, detail)
}
