package sheets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"somethingai/worker/internal/composio"
)

// fakeTool serves one spreadsheet's tabs and records every call it gets.
type fakeTool struct {
	sent     []string
	affected int
}

// leads is the "Inbound Leads" tab; row 3 is blank and Tom's row is short.
const leads = `[
	["Full Name", "Status", "Monthly Budget"],
	["Priya Shah", "Processed", 8000],
	["", "", ""],
	["Aisha Patel", "", 10000],
	["Tom Becker"]
]`

func (f *fakeTool) exec(_ context.Context, tool string, args map[string]any) (any, error) {
	switch tool {
	case batchGet:
		tab := args["ranges"].([]any)[0].(string)
		f.sent = append(f.sent, "get "+tab)
		if tab != "'Inbound Leads'" {
			return nil, &composio.ToolError{Err: fmt.Errorf("Unable to parse range: %s", tab)}
		}
		var out any
		decoder := json.NewDecoder(strings.NewReader(`{"valueRanges": [{"values": ` + leads + `}]}`))
		decoder.UseNumber()
		return out, decoder.Decode(&out)
	case getSheetNames:
		f.sent = append(f.sent, "names")
		return map[string]any{"sheet_names": []any{"Inbound Leads", "How to Use"}}, nil
	case valuesUpdate:
		values, _ := json.Marshal(args["values"])
		f.sent = append(f.sent, fmt.Sprintf("write %s %s %s", args["range"], values, args["value_input_option"]))
		return map[string]any{}, nil
	default:
		f.sent = append(f.sent, "sql "+args["sql"].(string))
		return map[string]any{"affected_rows": json.Number(fmt.Sprint(f.affected))}, nil
	}
}

func run(t *testing.T, f *fakeTool, query string) (any, error) {
	t.Helper()
	return Execute(context.Background(), f.exec, map[string]any{"sql": query, "spreadsheet_id": "S"})
}

func sent(t *testing.T, f *fakeTool, want ...string) {
	t.Helper()
	if strings.Join(f.sent, "\n") != strings.Join(want, "\n") {
		t.Errorf("sent:\n%s\nwant:\n%s", strings.Join(f.sent, "\n"), strings.Join(want, "\n"))
	}
}

func TestBlankStatusFilterUsesRealRowNumbers(t *testing.T) {
	f := &fakeTool{}
	out, err := run(t, f, `SELECT _row AS row_number, full_name FROM "Inbound Leads" WHERE status IS NULL OR status = '' LIMIT 50`)
	if err != nil {
		t.Fatal(err)
	}
	data := out.(map[string]any)["data"].([]any)
	if len(data) != 2 || data[0].(map[string]any)["row_number"] != int64(4) || data[1].(map[string]any)["row_number"] != int64(5) {
		t.Fatalf("data = %#v", data)
	}
	sent(t, f, "get 'Inbound Leads'")
}

func TestNumbersCompareAsNumbers(t *testing.T) {
	out, err := run(t, &fakeTool{}, `SELECT full_name FROM "Inbound Leads" WHERE monthly_budget > 9000`)
	if err != nil {
		t.Fatal(err)
	}
	data := out.(map[string]any)["data"].([]any)
	if len(data) != 1 || data[0].(map[string]any)["full_name"] != "Aisha Patel" {
		t.Fatalf("data = %#v", data)
	}
}

func TestUnknownColumnIsRejectedWithColumns(t *testing.T) {
	_, err := run(t, &fakeTool{}, `SELECT "Full Name" FROM "Inbound Leads" WHERE "Full Name" = 'x'`)
	var rejected *composio.ToolError
	if !errors.As(err, &rejected) || !strings.Contains(err.Error(), "_row, full_name, status, monthly_budget") {
		t.Fatalf("err = %v", err)
	}
}

func TestMissingTableIsRejectedWithTabs(t *testing.T) {
	f := &fakeTool{}
	_, err := run(t, f, `SELECT * FROM sheet`)
	var rejected *composio.ToolError
	if !errors.As(err, &rejected) || !strings.Contains(err.Error(), `"Inbound Leads", "How to Use"`) {
		t.Fatalf("err = %v", err)
	}
	sent(t, f, "get 'sheet'", "names")
}

func TestNearMissTableNameResolves(t *testing.T) {
	f := &fakeTool{}
	out, err := run(t, f, `SELECT full_name FROM Inbound_Leads WHERE _row = 2`)
	if err != nil {
		t.Fatal(err)
	}
	if data := out.(map[string]any)["data"].([]any); len(data) != 1 {
		t.Fatalf("data = %#v", data)
	}
	sent(t, f, "get 'Inbound_Leads'", "names", "get 'Inbound Leads'")
}

func TestCaseUpdateIsWrittenByAddress(t *testing.T) {
	f := &fakeTool{}
	out, err := run(t, f, `UPDATE "Inbound Leads" SET status = 'Processed', monthly_budget = CASE _row WHEN 4 THEN 1 WHEN 5 THEN 2 END WHERE _row IN (4, 5)`)
	if err != nil {
		t.Fatal(err)
	}
	sent(t, f,
		"get 'Inbound Leads'",
		`write 'Inbound Leads'!B4:C4 [["Processed",1]] RAW`,
		`write 'Inbound Leads'!B5:C5 [["Processed",2]] RAW`,
	)
	if out.(map[string]any)["affected_rows"] != 2 {
		t.Errorf("out = %#v", out)
	}
}

func TestSeparatedCellsAreWrittenSeparately(t *testing.T) {
	f := &fakeTool{}
	if _, err := run(t, f, `UPDATE "Inbound Leads" SET full_name = 'Priya S', monthly_budget = 1 WHERE _row = 2`); err != nil {
		t.Fatal(err)
	}
	sent(t, f,
		"get 'Inbound Leads'",
		`write 'Inbound Leads'!A2:A2 [["Priya S"]] RAW`,
		`write 'Inbound Leads'!C2:C2 [[1]] RAW`,
	)
}

func TestUpdateMatchingNothingIsRejected(t *testing.T) {
	_, err := run(t, &fakeTool{}, `UPDATE "Inbound Leads" SET status = 'Processed' WHERE full_name = 'Nobody'`)
	var rejected *composio.ToolError
	if !errors.As(err, &rejected) || !strings.Contains(err.Error(), "matched no rows") || !strings.Contains(err.Error(), "_row") {
		t.Fatalf("err = %v", err)
	}
}

func TestDeleteThatChangesNothingIsRejected(t *testing.T) {
	_, err := run(t, &fakeTool{affected: 0}, `DELETE FROM "Inbound Leads" WHERE _row = 8`)
	var rejected *composio.ToolError
	if !errors.As(err, &rejected) || !strings.Contains(err.Error(), "matched no rows") {
		t.Fatalf("err = %v", err)
	}
}

func TestColumnLetters(t *testing.T) {
	for i, want := range map[int]string{0: "A", 25: "Z", 26: "AA", 27: "AB", 701: "ZZ", 702: "AAA"} {
		if got := columnLetter(i); got != want {
			t.Errorf("columnLetter(%d) = %s, want %s", i, got, want)
		}
	}
}
