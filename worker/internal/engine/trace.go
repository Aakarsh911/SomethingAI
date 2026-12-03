package engine

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

// Call is one tool or model call made inside a step, kept for debugging.
type Call struct {
	// Kind is "tool", "model" or "repair" (the model fixing rejected arguments).
	Kind string `json:"kind"`
	// Item is the 1-based record a per-item call ran for; 0 when not per item.
	Item       int        `json:"item,omitempty"`
	Tool       string     `json:"tool,omitempty"`
	Input      any        `json:"input,omitempty"`
	Output     any        `json:"output,omitempty"`
	Error      string     `json:"error,omitempty"`
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
}

// maxTraceChars caps each traced input or output, since a trace is rewritten on every call.
const maxTraceChars = 8_000

// stepTrace records a step's calls and reports progress while it runs.
type stepTrace struct {
	base  StepOutcome
	calls []Call
	item  int
	now   func() time.Time
	emit  func(StepOutcome)
}

// progress reports the step as still running, with its calls so far.
func (t *stepTrace) progress() {
	if t == nil || t.emit == nil {
		return
	}
	out := t.base
	out.Status = StepRunning
	out.Calls = slices.Clone(t.calls)
	t.emit(out)
}

// begin records a call before it is sent, so a hung call is visible.
func (t *stepTrace) begin(kind, tool string, input any) int {
	if t == nil {
		return -1
	}
	t.calls = append(t.calls, Call{Kind: kind, Item: t.item, Tool: tool, Input: clip(input), StartedAt: t.now()})
	t.progress()
	return len(t.calls) - 1
}

// end fills in a call's result.
func (t *stepTrace) end(i int, output any, err error) {
	if t == nil || i < 0 {
		return
	}
	finished := t.now()
	t.calls[i].FinishedAt = &finished
	t.calls[i].Output = clip(output)
	if err != nil {
		t.calls[i].Error = err.Error()
	}
}

// clip shortens a value whose JSON is too long to trace in full.
func clip(value any) any {
	if value == nil {
		return nil
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprintf("%v", value)
	}
	if len(encoded) <= maxTraceChars {
		return value
	}
	return fmt.Sprintf("%s…(truncated, %d bytes in all)", encoded[:maxTraceChars], len(encoded))
}
