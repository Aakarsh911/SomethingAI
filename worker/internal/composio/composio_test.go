package composio

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const quotaBody = `{"successful":false,"data":null,"error":"Failed to fetch data: {\"error\":{\"code\":429,\"message\":\"Quota exceeded for quota metric 'Read requests'\",\"status\":\"RESOURCE_EXHAUSTED\"}}"}`

// server answers with the given bodies in turn, repeating the last.
func server(t *testing.T, bodies ...string) (*Client, *int) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		body := bodies[min(calls, len(bodies)-1)]
		calls++
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	old := rateLimitWaits
	rateLimitWaits = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	t.Cleanup(func() { rateLimitWaits = old })
	return New("key", srv.URL), &calls
}

func TestRateLimitIsRetried(t *testing.T) {
	c, calls := server(t, quotaBody, quotaBody, `{"successful":true,"data":{"ok":true}}`)
	out, err := c.Execute(context.Background(), ExecuteRequest{ToolSlug: "T"})
	if err != nil || out.(map[string]any)["ok"] != true || *calls != 3 {
		t.Fatalf("out = %v, err = %v, calls = %d", out, err, *calls)
	}
}

func TestRateLimitIsNotAToolError(t *testing.T) {
	c, calls := server(t, quotaBody)
	_, err := c.Execute(context.Background(), ExecuteRequest{ToolSlug: "T"})
	var tool *ToolError
	var limited *RateLimitError
	if errors.As(err, &tool) || !errors.As(err, &limited) || *calls != 4 {
		t.Fatalf("err = %v, calls = %d", err, *calls)
	}
}

func TestBadArgumentsAreNotRetried(t *testing.T) {
	c, calls := server(t, `{"successful":false,"error":"no such column: Status"}`)
	_, err := c.Execute(context.Background(), ExecuteRequest{ToolSlug: "T"})
	var tool *ToolError
	if !errors.As(err, &tool) || !strings.Contains(err.Error(), "Status") || *calls != 1 {
		t.Fatalf("err = %v, calls = %d", err, *calls)
	}
}
