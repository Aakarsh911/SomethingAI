package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

func decodeBody(t *testing.T, r *http.Request) map[string]any {
	t.Helper()
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("request body: %v", err)
	}
	return body
}

func TestAnthropicResumesPausedTurnsAndDropsPreamble(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		body := decodeBody(t, r)
		tools := body["tools"].([]any)
		if tools[0].(map[string]any)["type"] != "web_search_20260209" {
			t.Errorf("tool = %v", tools[0])
		}
		if body["fallbacks"] != "default" || !strings.Contains(r.Header.Get("anthropic-beta"), "server-side-fallback-2026-07-01") {
			t.Errorf("fallbacks not opted in: %v / %q", body["fallbacks"], r.Header.Get("anthropic-beta"))
		}
		// The SDK sends the key as a bearer token.
		if r.Header.Get("x-api-key") != "sk-ant-test" && r.Header.Get("Authorization") != "Bearer sk-ant-test" {
			t.Errorf("key not sent: %v", r.Header)
		}
		w.Header().Set("Content-Type", "application/json")
		if calls == 1 {
			io.WriteString(w, `{"id":"m1","type":"message","role":"assistant","model":"claude-opus-5-5",
				"stop_reason":"pause_turn","content":[{"type":"text","text":"Let me look."},
				{"type":"server_tool_use","id":"s1","name":"web_search","input":{"query":"x"}}],
				"usage":{"input_tokens":10,"output_tokens":5}}`)
			return
		}
		if n := len(body["messages"].([]any)); n != 2 {
			t.Errorf("resume sent %d messages, want 2", n)
		}
		io.WriteString(w, `{"id":"m2","type":"message","role":"assistant","model":"claude-opus-5-5",
			"stop_reason":"end_turn","content":[
			{"type":"web_search_tool_result","tool_use_id":"s1","content":[]},
			{"type":"text","text":"Acme raised a Series B."}],
			"usage":{"input_tokens":20,"output_tokens":7}}`)
	}))
	defer server.Close()

	client := newAnthropic("sk-ant-test", "claude-opus-5-5", option.WithBaseURL(server.URL))
	text, tokens, err := client.Transform(context.Background(), "research", "Acme")
	if err != nil {
		t.Fatal(err)
	}
	if text != "Acme raised a Series B." || tokens != 42 || calls != 2 {
		t.Fatalf("text=%q tokens=%d calls=%d", text, tokens, calls)
	}
}

func TestAnthropicOlderModelsGetBasicSearchAndNoFallbacks(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := decodeBody(t, r)
		if got := body["tools"].([]any)[0].(map[string]any)["type"]; got != "web_search_20250305" {
			t.Errorf("tool = %v", got)
		}
		if _, ok := body["fallbacks"]; ok {
			t.Error("fallbacks sent for a model that rejects them")
		}
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`)
	}))
	defer server.Close()

	_, _, err := newAnthropic("bad", "claude-haiku-4-5", option.WithBaseURL(server.URL)).
		Transform(context.Background(), "x", "y")
	if err == nil || !strings.Contains(err.Error(), "refused your API key") {
		t.Fatalf("err = %v", err)
	}
}

func TestGoogleSendsSearchToolAndReadsText(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/interactions" || r.Header.Get("x-goog-api-key") != "AIza-test" {
			t.Errorf("path=%s key=%q", r.URL.Path, r.Header.Get("x-goog-api-key"))
		}
		body := decodeBody(t, r)
		if body["model"] != "gemini-x" || body["store"] != false {
			t.Errorf("model=%v store=%v", body["model"], body["store"])
		}
		if body["tools"].([]any)[0].(map[string]any)["type"] != "google_search" {
			t.Errorf("tools = %v", body["tools"])
		}
		io.WriteString(w, `{"status":"completed","steps":[
			{"type":"thought","signature":"abc"},
			{"type":"google_search_call"},
			{"type":"model_output","content":[{"type":"text","text":"Hello "},{"type":"text","text":"world"}]}],
			"usage":{"total_tokens":33}}`)
	}))
	defer server.Close()

	c := &googleClient{baseURL: server.URL, apiKey: "AIza-test", model: "gemini-x", http: server.Client()}
	text, tokens, err := c.Transform(context.Background(), "greet", "")
	if err != nil || text != "Hello world" || tokens != 33 {
		t.Fatalf("text=%q tokens=%d err=%v", text, tokens, err)
	}
}

func TestGoogleTreatsInvalidKeyAsRefused(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		// The real API wraps this one in an array.
		io.WriteString(w, `[{"error":{"code":400,"message":"API key not valid. Please pass a valid API key.","status":"INVALID_ARGUMENT"}}]`)
	}))
	defer server.Close()

	c := &googleClient{baseURL: server.URL, apiKey: "x", model: "m", http: server.Client()}
	if _, _, err := c.Transform(context.Background(), "a", "b"); err == nil || !strings.Contains(err.Error(), "refused your API key") {
		t.Fatalf("err = %v", err)
	}
}

func TestGoogleRetriesWithoutSearchWhenSearchQuotaIsGone(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if _, withSearch := decodeBody(t, r)["tools"]; withSearch {
			w.WriteHeader(http.StatusTooManyRequests)
			io.WriteString(w, `{"error":{"message":"You exceeded your current quota","code":"too_many_requests"}}`)
			return
		}
		io.WriteString(w, `{"status":"completed","steps":[{"type":"model_output","content":[{"type":"text","text":"ok"}]}],"usage":{"total_tokens":5}}`)
	}))
	defer server.Close()

	c := &googleClient{baseURL: server.URL, apiKey: "k", model: "m", http: server.Client()}
	text, _, err := c.Transform(context.Background(), "a", "b")
	if err != nil || text != "ok" || calls != 2 {
		t.Fatalf("text=%q calls=%d err=%v", text, calls, err)
	}
}

func TestGoogleReportsUnknownModel(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"error":{"message":"Model 'gemini-nope' not found.","code":"not_found"}}`)
	}))
	defer server.Close()

	c := &googleClient{baseURL: server.URL, apiKey: "k", model: "gemini-nope", http: server.Client()}
	if _, _, err := c.Transform(context.Background(), "a", "b"); err == nil || !strings.Contains(err.Error(), "does not recognise") {
		t.Fatalf("err = %v", err)
	}
}

func TestCompatReadsChatCompletions(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer gsk-test" {
			t.Errorf("path=%s auth=%q", r.URL.Path, r.Header.Get("Authorization"))
		}
		body := decodeBody(t, r)
		if _, ok := body["tools"]; ok {
			t.Error("compat request should not send tools")
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"done"}}],"usage":{"total_tokens":12}}`)
	}))
	defer server.Close()

	// The real client refuses loopback; this exercises the protocol only.
	c := &compatClient{baseURL: server.URL + "/v1", apiKey: "gsk-test", model: "llama", http: server.Client()}
	text, tokens, err := c.Transform(context.Background(), "x", "y")
	if err != nil || text != "done" || tokens != 12 {
		t.Fatalf("text=%q tokens=%d err=%v", text, tokens, err)
	}
}

func TestCompatRefusesPrivateAddresses(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("request reached a loopback server")
	}))
	defer server.Close()

	c, err := newCompat(server.URL+"/v1", "k", "m")
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = c.Transform(context.Background(), "x", "y")
	if err == nil || !errors.Is(err, errPrivateAddress) {
		t.Fatalf("err = %v", err)
	}
}

func TestCheckBaseURL(t *testing.T) {
	for _, bad := range []string{"http://api.groq.com/v1", "https://user:pw@x.com", "https://x.com/v1?k=1", "not a url"} {
		if _, err := checkBaseURL(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if got, err := checkBaseURL("https://api.groq.com/openai/v1/"); err != nil || got != "https://api.groq.com/openai/v1" {
		t.Errorf("got %q, %v", got, err)
	}
}

func TestPublicAddress(t *testing.T) {
	for _, addr := range []string{"127.0.0.1", "10.1.2.3", "169.254.170.2", "192.168.0.1", "100.64.0.1", "::1", "fe80::1", "fd00::1", "::ffff:127.0.0.1", "0.0.0.0"} {
		if publicAddress(netip.MustParseAddr(addr)) {
			t.Errorf("%s treated as public", addr)
		}
	}
	for _, addr := range []string{"8.8.8.8", "104.18.0.1", "2606:4700::1"} {
		if !publicAddress(netip.MustParseAddr(addr)) {
			t.Errorf("%s treated as private", addr)
		}
	}
}

func TestNewRejectsUnknownProviderAndEmptyKey(t *testing.T) {
	if _, err := New(Config{Provider: "NOPE", Model: "m", APIKey: "k"}); err == nil {
		t.Error("unknown provider accepted")
	}
	if _, err := New(Config{Provider: "OPENAI", Model: "m"}); err == nil {
		t.Error("empty key accepted")
	}
}
