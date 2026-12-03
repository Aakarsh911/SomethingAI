package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestTraceRecordsRejectedCallAndRepair(t *testing.T) {
	g := mustGraph(t, `{
		"nodes": [
			{"id": "t", "kind": "trigger"},
			{"id": "q", "kind": "tool", "serverSlug": "sheets", "toolSlug": "SQL", "inputs": {"sql": "SELECT * FROM sheet"}}
		],
		"edges": [{"from": "t", "to": "q"}]
	}`)

	var progress []StepOutcome
	r := &recorder{}
	env := r.env(func(call ToolCall) (any, error) {
		if call.Inputs["sql"] == "SELECT * FROM sheet" {
			return nil, &RejectedError{Err: errors.New(`no tab "sheet"`)}
		}
		return "rows", nil
	})
	env.CallModel = func(context.Context, ModelCall) (string, error) {
		return `{"sql": "SELECT * FROM \"Inbound Leads\""}`, nil
	}
	env.OnProgress = func(o StepOutcome) { progress = append(progress, o) }

	if result := Execute(context.Background(), g, env); result.Status != RunSucceeded {
		t.Fatalf("status = %s, error = %q", result.Status, result.Error)
	}

	calls := r.steps[0].Calls
	if len(calls) != 3 || calls[0].Kind != "tool" || calls[1].Kind != "repair" || calls[2].Kind != "tool" {
		t.Fatalf("calls = %#v", calls)
	}
	if !strings.Contains(calls[0].Error, `no tab "sheet"`) || calls[2].Error != "" || calls[2].Output != "rows" {
		t.Errorf("calls = %#v", calls)
	}
	for _, call := range calls {
		if call.FinishedAt == nil {
			t.Errorf("call %s has no finish time", call.Kind)
		}
	}

	// Once at the start, then before each of the three calls.
	if len(progress) != 4 {
		t.Fatalf("progress reported %d times, want 4", len(progress))
	}
	last := progress[3]
	if last.Status != StepRunning || len(last.Calls) != 3 || last.Calls[2].FinishedAt != nil {
		t.Errorf("last progress = %#v", last)
	}
}

func TestTraceNumbersPerItemCalls(t *testing.T) {
	g := mustGraph(t, `{
		"nodes": [
			{"id": "t", "kind": "trigger"},
			{"id": "pick", "kind": "llm", "instruction": "list leads"},
			{"id": "mail", "kind": "tool", "serverSlug": "gmail", "toolSlug": "SEND", "inputs": {"to": "{{email}}"}}
		],
		"edges": [{"from": "t", "to": "pick"}, {"from": "pick", "to": "mail"}]
	}`)

	r := &recorder{}
	env := r.env(func(ToolCall) (any, error) { return "sent", nil })
	env.CallModel = func(context.Context, ModelCall) (string, error) {
		return `{"items": [{"email": "a@x"}, {"email": "b@x"}]}`, nil
	}
	if result := Execute(context.Background(), g, env); result.Status != RunSucceeded {
		t.Fatalf("status = %s, error = %q", result.Status, result.Error)
	}

	calls := r.steps[1].Calls
	if len(calls) != 2 || calls[0].Item != 1 || calls[1].Item != 2 {
		t.Fatalf("calls = %#v", calls)
	}
}

func TestClipShortensLongValues(t *testing.T) {
	if got := clip("short"); got != "short" {
		t.Errorf("clip = %#v", got)
	}
	long, ok := clip(strings.Repeat("x", maxTraceChars*2)).(string)
	if !ok || len(long) > maxTraceChars+100 || !strings.Contains(long, "truncated") {
		t.Errorf("clip did not shorten: %d chars", len(long))
	}
}
