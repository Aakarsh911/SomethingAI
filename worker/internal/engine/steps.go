package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"somethingai/worker/internal/graph"
)

// RejectedError is a tool refusing its arguments, which a corrected call may
// fix. Other tool errors (auth, network, timeouts) are not retried.
type RejectedError struct{ Err error }

func (e *RejectedError) Error() string { return e.Err.Error() }
func (e *RejectedError) Unwrap() error { return e.Err }

// maxRepairs caps how many corrected calls one rejected tool call gets.
const maxRepairs = 2

// maxEarlierChars caps each earlier step's output shown to a model step.
const maxEarlierChars = 20_000

// stepRun is what running one node needs beyond the node itself.
type stepRun struct {
	env   Env
	now   func() time.Time
	byID  map[string]*graph.Node
	needs map[string][]fieldNeed
	// trace records the calls of the step being run.
	trace *stepTrace
}

// runModel runs an llm node with today's date, the earlier steps' outputs and
// the fields later steps will read from its reply.
func (r stepRun) runModel(ctx context.Context, node *graph.Node, scope Scope) (map[string]any, string, error) {
	resolved, err := Resolve(node.Instruction, scope)
	if err != nil {
		return map[string]any{"instruction": node.Instruction}, "", err
	}
	instruction := jsString(resolved)
	if format := outputFormat(r.needs[node.ID], scope); format != "" {
		instruction += "\n\n" + format
	}
	input := map[string]any{"instruction": instruction}

	call := ModelCall{
		Instruction: instruction,
		Input:       scope.Previous,
		Context:     r.context(scope),
	}
	i := r.trace.begin("model", "", call)
	output, err := r.env.CallModel(ctx, call)
	r.trace.end(i, output, err)
	return input, output, err
}

// outputFormat tells a model step which fields later steps read from it,
// leaving out top-level fields an earlier step already provides.
func outputFormat(needs []fieldNeed, scope Scope) string {
	var lines []string
	byStep := map[string][]string{}
	var steps []string
	for _, need := range needs {
		if _, err := lookupField([]string{need.Name}, scope, need.Name); err == nil {
			continue
		}
		if _, ok := byStep[need.Step]; !ok {
			steps = append(steps, need.Step)
		}
		byStep[need.Step] = append(byStep[need.Step], need.Name)
	}
	if len(steps) == 0 {
		return ""
	}
	for _, step := range steps {
		lines = append(lines, fmt.Sprintf("- %q reads: %s", step, strings.Join(byStep[step], ", ")))
	}
	return "OUTPUT FORMAT\n" +
		"Reply with one JSON object and nothing else. Later steps read these fields from it:\n" +
		strings.Join(lines, "\n") + "\n" +
		"Each value must be exactly what that step uses, e.g. one complete SQL statement, a finished email body or an address, never a description of one.\n" +
		"When a step must run once per record (e.g. once per lead), put an \"items\" array of objects at the top level instead, each holding every field that step reads; the step runs once per object. Fields a step needs only once go at the top level.\n" +
		"If there is nothing for later steps to act on, reply {\"items\": []}.\n" +
		"Leave a field out only if neither the instruction nor the input lets you produce it."
}

// context gives a model step today's date and the outputs of every earlier
// step but the previous one, newest first, so it can combine several results.
func (r stepRun) context(scope Scope) string {
	parts := []string{"Today is " + r.now().Format("Monday, 2006-01-02 15:04 MST") + "."}
	if len(scope.Order) > 1 {
		parts = append(parts, "Earlier steps, newest first:")
	}
	for i := len(scope.Order) - 2; i >= 0; i-- {
		id := scope.Order[i]
		name := id
		if node := r.byID[id]; node != nil {
			name = fmt.Sprintf("%s (%s)", id, stepName(node))
		}
		text := Stringify(structured(scope.Steps[id]))
		if len(text) > maxEarlierChars {
			text = text[:maxEarlierChars] + "\n…(truncated)"
		}
		parts = append(parts, "["+name+"]\n"+text)
	}
	return strings.Join(parts, "\n\n")
}

// runTool runs a tool node, once per record when its inputs read fields that
// only a list of records holds.
func (r stepRun) runTool(ctx context.Context, node *graph.Node, scope Scope) (any, any, error) {
	resolved, err := Resolve(node.Inputs, scope)
	var missing *MissingFieldError
	if err == nil {
		output, inputs, err := r.callTool(ctx, node, resolved.(map[string]any))
		return inputs, output, err
	}
	if !errors.As(err, &missing) {
		return node.Inputs, nil, err
	}
	items, ok := findItems(scope, missing.Name)
	if !ok {
		return node.Inputs, nil, err
	}

	inputs := []any{}
	outputs := []any{}
	var failures []string
	for i, item := range items {
		if r.trace != nil {
			r.trace.item = i + 1
		}
		resolved, err := Resolve(node.Inputs, scope.withItem(item))
		if err != nil {
			failures = append(failures, fmt.Sprintf("item %d: %v", i+1, err))
			continue
		}
		output, used, err := r.callTool(ctx, node, resolved.(map[string]any))
		inputs = append(inputs, used)
		if err != nil {
			if ctx.Err() != nil {
				return inputs, outputs, err
			}
			failures = append(failures, fmt.Sprintf("item %d: %v", i+1, err))
			continue
		}
		outputs = append(outputs, output)
	}
	if len(failures) > 0 {
		return inputs, outputs, fmt.Errorf("%d of %d items failed. %s", len(failures), len(items), strings.Join(failures, " "))
	}
	return inputs, outputs, nil
}

// callTool calls the tool, and when it rejects the arguments asks the model
// for corrected ones and tries again.
func (r stepRun) callTool(ctx context.Context, node *graph.Node, inputs map[string]any) (any, map[string]any, error) {
	for attempt := 0; ; attempt++ {
		i := r.trace.begin("tool", node.ToolSlug, inputs)
		output, err := r.env.CallTool(ctx, ToolCall{ServerSlug: node.ServerSlug, ToolSlug: node.ToolSlug, Inputs: inputs})
		r.trace.end(i, output, err)
		if err == nil {
			return output, inputs, nil
		}
		var rejected *RejectedError
		if attempt >= maxRepairs || r.env.CallModel == nil || ctx.Err() != nil || !errors.As(err, &rejected) {
			return nil, inputs, err
		}
		fixed, ok := r.repair(ctx, node, inputs, err)
		if !ok {
			return nil, inputs, err
		}
		inputs = fixed
	}
}

const repairInstruction = `A workflow step called a tool and the tool rejected the arguments with the error below. Reply with the corrected arguments as one JSON object using the same argument names, and nothing else. Change only what the error requires (for example use a table or column name the error lists, or fix the SQL syntax) and keep every other value exactly as it was. If changing the arguments cannot fix the error, reply with {}.`

// repair asks the model to correct arguments a tool rejected.
func (r stepRun) repair(ctx context.Context, node *graph.Node, inputs map[string]any, cause error) (map[string]any, bool) {
	call := ModelCall{
		Instruction: repairInstruction,
		Input: map[string]any{
			"step":      stepName(node),
			"tool":      node.ToolSlug,
			"arguments": inputs,
			"error":     cause.Error(),
		},
	}
	i := r.trace.begin("repair", node.ToolSlug, call.Input)
	reply, err := r.env.CallModel(ctx, call)
	r.trace.end(i, reply, err)
	if err != nil {
		return nil, false
	}
	parsed, ok := parseJSONText(reply)
	fixed, isMap := parsed.(map[string]any)
	if !ok || !isMap || len(fixed) == 0 {
		return nil, false
	}
	merged := make(map[string]any, len(inputs))
	for key, value := range inputs {
		merged[key] = value
	}
	for key, value := range fixed {
		merged[key] = value
	}
	before, _ := json.Marshal(inputs)
	after, _ := json.Marshal(merged)
	if string(before) == string(after) {
		return nil, false
	}
	return merged, true
}
