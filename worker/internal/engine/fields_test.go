package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// leadsGraph mirrors a generated workflow: model steps reply with JSON and
// tool steps read bare {{field}} names from it, some once per lead.
const leadsGraph = `{
	"nodes": [
		{"id": "t", "kind": "trigger"},
		{"id": "ids", "kind": "llm", "instruction": "Find the sheet id."},
		{"id": "fetch", "kind": "tool", "serverSlug": "sheets", "toolSlug": "SQL", "inputs": {"sql": "SELECT * FROM sheet", "id": "{{sheet_id}}"}},
		{"id": "plan", "kind": "llm", "instruction": "Write an email per lead."},
		{"id": "send", "kind": "tool", "serverSlug": "gmail", "toolSlug": "SEND", "inputs": {"to": "{{email}}", "subject": "Hi {{first_name}}"}},
		{"id": "rows", "kind": "tool", "serverSlug": "sheets", "toolSlug": "APPEND", "inputs": {"id": "{{sheet_id}}", "values": "{{rows}}"}}
	],
	"edges": [
		{"from": "t", "to": "ids"}, {"from": "ids", "to": "fetch"}, {"from": "fetch", "to": "plan"},
		{"from": "plan", "to": "send"}, {"from": "send", "to": "rows"}
	]
}`

func leadsEnv(r *recorder, plan string) Env {
	env := r.env(func(call ToolCall) (any, error) {
		if call.ToolSlug == "SQL" && strings.Contains(call.Inputs["sql"].(string), "FROM sheet") {
			return nil, &RejectedError{Err: errors.New("Table 'sheet' not found. Available tables: ['Leads']")}
		}
		return map[string]any{"ok": true}, nil
	})
	env.CallModel = func(_ context.Context, call ModelCall) (string, error) {
		r.models = append(r.models, call)
		switch {
		case strings.HasPrefix(call.Instruction, "A workflow step called a tool"):
			return "```json\n{\"sql\": \"SELECT * FROM \\\"Leads\\\"\"}\n```", nil
		case strings.HasPrefix(call.Instruction, "Find"):
			return `{"sheet_id": "S1"}`, nil
		default:
			return plan, nil
		}
	}
	return env
}

func TestBareFieldsItemsAndRepair(t *testing.T) {
	r := &recorder{}
	plan := `{"rows": [["a"], ["b"]], "items": [{"email": "a@x.com", "first_name": "Ann"}, {"email": "b@x.com", "first_name": "Bo"}]}`
	result := Execute(context.Background(), mustGraph(t, leadsGraph), leadsEnv(r, plan))
	if result.Status != RunSucceeded {
		t.Fatalf("status = %s, error = %q", result.Status, result.Error)
	}

	var sql []string
	var sends []string
	for _, call := range r.tools {
		switch call.ToolSlug {
		case "SQL":
			sql = append(sql, call.Inputs["sql"].(string)+"@"+call.Inputs["id"].(string))
		case "SEND":
			sends = append(sends, call.Inputs["to"].(string)+"|"+call.Inputs["subject"].(string))
		case "APPEND":
			if call.Inputs["id"] != "S1" || len(call.Inputs["values"].([]any)) != 2 {
				t.Errorf("append inputs = %#v", call.Inputs)
			}
		}
	}
	if want := []string{"SELECT * FROM sheet@S1", `SELECT * FROM "Leads"@S1`}; strings.Join(sql, ",") != strings.Join(want, ",") {
		t.Errorf("sql calls = %q, want %q", sql, want)
	}
	if want := "a@x.com|Hi Ann,b@x.com|Hi Bo"; strings.Join(sends, ",") != want {
		t.Errorf("sends = %q, want %q", sends, want)
	}

	// The plan step is told which fields the later steps read.
	var planCall ModelCall
	for _, call := range r.models {
		if strings.HasPrefix(call.Instruction, "Write") {
			planCall = call
		}
	}
	for _, want := range []string{"OUTPUT FORMAT", "first_name, email", "rows"} {
		if !strings.Contains(planCall.Instruction, want) {
			t.Errorf("plan instruction lacks %q:\n%s", want, planCall.Instruction)
		}
	}
	// sheet_id is already known, so it is not asked for again.
	if strings.Contains(planCall.Instruction, "sheet_id") {
		t.Errorf("plan instruction asks for sheet_id again:\n%s", planCall.Instruction)
	}
	if !strings.Contains(planCall.Context, "Today is") || !strings.Contains(planCall.Context, "[ids (ids)]") {
		t.Errorf("plan context = %q", planCall.Context)
	}
}

func TestEmptyItemsSkipPerItemSteps(t *testing.T) {
	r := &recorder{}
	result := Execute(context.Background(), mustGraph(t, leadsGraph), leadsEnv(r, `{"items": []}`))
	if result.Status != RunSucceeded {
		t.Fatalf("status = %s, error = %q", result.Status, result.Error)
	}
	for _, call := range r.tools {
		if call.ToolSlug == "SEND" || call.ToolSlug == "APPEND" {
			t.Errorf("%s ran with nothing to do: %#v", call.ToolSlug, call.Inputs)
		}
	}
}

func TestMissingFieldStillFails(t *testing.T) {
	r := &recorder{}
	result := Execute(context.Background(), mustGraph(t, leadsGraph), leadsEnv(r, `{"note": "no leads"}`))
	if result.Status != RunFailed || !strings.Contains(result.Error, `"email"`) {
		t.Fatalf("status = %s, error = %q", result.Status, result.Error)
	}
}

func TestUnrepairableErrorIsNotRetried(t *testing.T) {
	r := &recorder{}
	env := r.env(func(ToolCall) (any, error) { return nil, errors.New("gmail is not connected") })
	g := mustGraph(t, `{"nodes": [{"id": "t", "kind": "trigger"}, {"id": "a", "kind": "tool", "serverSlug": "gmail", "toolSlug": "SEND"}], "edges": [{"from": "t", "to": "a"}]}`)
	result := Execute(context.Background(), g, env)
	if result.Status != RunFailed || len(r.tools) != 1 || len(r.models) != 0 {
		t.Fatalf("status = %s, tools = %d, models = %d", result.Status, len(r.tools), len(r.models))
	}
}
