// Package sheets works around Composio's GOOGLESHEETS_EXECUTE_SQL, whose SQL
// engine gets NULL and negation wrong: "status IS NULL" returns every row,
// "status != 'x'" returns none, and a misspelt column yields zero rows rather
// than an error. Its own rows are unreliable too: it drops rows, and its _row
// is one less than the sheet row its UPDATE writes to. Reads are therefore run
// locally in SQLite over the tab's values, fetched with GOOGLESHEETS_BATCH_GET,
// where _row is the real sheet row. An UPDATE is applied locally too, then
// each changed cell is written back by address with GOOGLESHEETS_VALUES_UPDATE.
// A write that matches nothing is reported as a failure.
package sheets

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"somethingai/worker/internal/composio"

	_ "modernc.org/sqlite"
)

// ToolSlug is the tool this package fronts.
const ToolSlug = "GOOGLESHEETS_EXECUTE_SQL"

// Tools this package calls besides ToolSlug.
const (
	batchGet      = "GOOGLESHEETS_BATCH_GET"
	valuesUpdate  = "GOOGLESHEETS_VALUES_UPDATE"
	getSheetNames = "GOOGLESHEETS_GET_SHEET_NAMES"
)

// Exec calls a Google Sheets tool with the given arguments.
type Exec func(ctx context.Context, tool string, args map[string]any) (any, error)

var (
	readStatement   = regexp.MustCompile(`(?is)^\s*(SELECT|WITH)\b`)
	updateStatement = regexp.MustCompile(`(?is)^\s*UPDATE\b`)
	writeStatement  = regexp.MustCompile(`(?is)^\s*DELETE\b`)
	// A table after FROM, JOIN, UPDATE or INTO, quoted or bare.
	tableRef = regexp.MustCompile(`(?i)\b(?:FROM|JOIN|UPDATE|INTO)\s+(?:"((?:[^"]|"")+)"|` + "`([^`]+)`" + `|\[([^\]]+)\]|([A-Za-z_][A-Za-z0-9_]*))`)
)

// Execute runs one GOOGLESHEETS_EXECUTE_SQL call.
func Execute(ctx context.Context, exec Exec, args map[string]any) (any, error) {
	query, _ := args["sql"].(string)
	switch {
	case readStatement.MatchString(query):
		return selectLocally(ctx, exec, args, query)
	case updateStatement.MatchString(query):
		return updateLocally(ctx, exec, args, query)
	case writeStatement.MatchString(query):
		return writeChecked(ctx, exec, args, query)
	default:
		return exec(ctx, ToolSlug, args)
	}
}

// sheetTable is one tab's rows, keyed by column name, with _row the sheet row.
type sheetTable struct {
	name    string // as the statement names it
	tab     string // the real tab
	sheetID any
	columns []column
	rows    []map[string]any
	url     any
}

type column struct {
	Name  string
	Type  string
	Index int // sheet column, 0 for A; -1 for _row
}

// fetch reads every row of a tab, resolving a near-miss tab name.
func fetch(ctx context.Context, exec Exec, args map[string]any, table string) (*sheetTable, error) {
	values, url, err := readTab(ctx, exec, args, table)
	tab := table
	if err != nil {
		var rejected *composio.ToolError
		if !errors.As(err, &rejected) {
			return nil, err
		}
		tabs, namesErr := tabNames(ctx, exec, args)
		if namesErr != nil {
			return nil, err
		}
		tab = closestTab(table, tabs)
		if tab == "" {
			return nil, &composio.ToolError{Err: fmt.Errorf("%s: no such table: %s. The spreadsheet's tables are %s; quote names with spaces.", ToolSlug, quote(table), quoteAll(tabs))}
		}
		if values, url, err = readTab(ctx, exec, args, tab); err != nil {
			return nil, err
		}
	}

	t := &sheetTable{name: table, tab: tab, sheetID: args["spreadsheet_id"], url: url}
	t.columns = append(t.columns, column{Name: "_row", Type: "INTEGER", Index: -1})
	if len(values) == 0 {
		return t, nil
	}
	seen := map[string]int{"_row": 1}
	for i, header := range values[0] {
		name := snake(fmt.Sprint(header))
		if name == "" {
			name = "column_" + strings.ToLower(columnLetter(i))
		}
		if seen[name]++; seen[name] > 1 {
			name = fmt.Sprintf("%s_%d", name, seen[name])
		}
		t.columns = append(t.columns, column{Name: name, Index: i})
	}
	for i, cells := range values[1:] {
		row := map[string]any{"_row": int64(i + 2)}
		blank := true
		for _, c := range t.columns[1:] {
			var cell any
			if c.Index < len(cells) && cells[c.Index] != "" {
				cell = cells[c.Index]
				blank = false
			}
			row[c.Name] = cell
		}
		// Fully blank rows are gaps, not records.
		if !blank {
			t.rows = append(t.rows, row)
		}
	}
	return t, nil
}

// readTab returns a tab's values, header row first.
func readTab(ctx context.Context, exec Exec, args map[string]any, tab string) ([][]any, any, error) {
	out, err := exec(ctx, batchGet, map[string]any{
		"spreadsheet_id":       args["spreadsheet_id"],
		"ranges":               []any{a1Tab(tab)},
		"valueRenderOption":    "UNFORMATTED_VALUE",
		"dateTimeRenderOption": "FORMATTED_STRING",
	})
	if err != nil {
		return nil, nil, err
	}
	var body struct {
		DisplayURL  any `json:"display_url"`
		ValueRanges []struct {
			Values [][]any `json:"values"`
		} `json:"valueRanges"`
	}
	if err := decodeInto(out, &body); err != nil {
		return nil, nil, fmt.Errorf("%s: unreadable rows for %q: %w", ToolSlug, tab, err)
	}
	if len(body.ValueRanges) == 0 {
		return nil, body.DisplayURL, nil
	}
	return body.ValueRanges[0].Values, body.DisplayURL, nil
}

// tabNames lists the spreadsheet's tabs.
func tabNames(ctx context.Context, exec Exec, args map[string]any) ([]string, error) {
	out, err := exec(ctx, getSheetNames, map[string]any{"spreadsheet_id": args["spreadsheet_id"]})
	if err != nil {
		return nil, err
	}
	var body struct {
		SheetNames []string `json:"sheet_names"`
	}
	if err := decodeInto(out, &body); err != nil {
		return nil, err
	}
	return body.SheetNames, nil
}

// closestTab returns the one tab whose name matches ignoring case, spaces and
// punctuation, or "".
func closestTab(name string, tabs []string) string {
	found := ""
	for _, tab := range tabs {
		if squash(tab) == squash(name) {
			if found != "" {
				return ""
			}
			found = tab
		}
	}
	return found
}

func squash(s string) string {
	return strings.ReplaceAll(snake(s), "_", "")
}

var nonWord = regexp.MustCompile(`[^a-z0-9]+`)

// snake turns a header into a column name: "Follow-up Sent" is follow_up_sent.
func snake(s string) string {
	return strings.Trim(nonWord.ReplaceAllString(strings.ToLower(s), "_"), "_")
}

func decodeInto(value any, target any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	return decoder.Decode(target)
}

// columnLetter is the A1 letter for a 0-based column.
func columnLetter(i int) string {
	s := ""
	for i++; i > 0; i = (i - 1) / 26 {
		s = string(rune('A'+(i-1)%26)) + s
	}
	return s
}

// a1Tab quotes a tab name for A1 notation.
func a1Tab(tab string) string {
	return "'" + strings.ReplaceAll(tab, "'", "''") + "'"
}

func quoteAll(names []string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = quote(name)
	}
	return strings.Join(quoted, ", ")
}

// selectLocally loads the tabs a read names into SQLite and runs it there.
func selectLocally(ctx context.Context, exec Exec, args map[string]any, query string) (any, error) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	// One connection, or each would get its own empty in-memory database.
	db.SetMaxOpenConns(1)

	var tables []*sheetTable
	for _, name := range tableNames(query) {
		t, err := fetch(ctx, exec, args, name)
		if err != nil {
			return nil, err
		}
		if err := load(ctx, db, t); err != nil {
			return nil, err
		}
		tables = append(tables, t)
	}
	if len(tables) == 0 {
		return exec(ctx, ToolSlug, args)
	}

	if unknown := unknownQuoted(query, tables); len(unknown) > 0 {
		return nil, &composio.ToolError{Err: fmt.Errorf("%s: no such column: %s. %s", ToolSlug, strings.Join(unknown, ", "), describe(tables))}
	}

	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, &composio.ToolError{Err: fmt.Errorf("%s: %v. %s", ToolSlug, err, describe(tables))}
	}
	defer rows.Close()

	names, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var data []any
	for rows.Next() {
		values := make([]any, len(names))
		pointers := make([]any, len(names))
		for i := range values {
			pointers[i] = &values[i]
		}
		if err := rows.Scan(pointers...); err != nil {
			return nil, err
		}
		record := make(map[string]any, len(names))
		for i, name := range names {
			if b, ok := values[i].([]byte); ok {
				values[i] = string(b)
			}
			record[name] = values[i]
		}
		data = append(data, record)
	}
	if err := rows.Err(); err != nil {
		return nil, &composio.ToolError{Err: fmt.Errorf("%s: %v. %s", ToolSlug, err, describe(tables))}
	}
	if data == nil {
		data = []any{}
	}

	schema := make([]any, len(names))
	for i, name := range names {
		schema[i] = map[string]any{"name": name}
	}
	return map[string]any{
		"successful":    true,
		"operation":     "SELECT",
		"message":       fmt.Sprintf("Retrieved %d rows", len(data)),
		"data":          data,
		"table_schema":  schema,
		"affected_rows": len(data),
		"display_url":   tables[0].url,
	}, nil
}

// updateLocally applies an UPDATE in SQLite, where CASE, subqueries and NULL
// work, then writes each changed row back with a plain one-row UPDATE.
func updateLocally(ctx context.Context, exec Exec, args map[string]any, query string) (any, error) {
	names := tableNames(query)
	if len(names) == 0 {
		return writeChecked(ctx, exec, args, query)
	}

	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	var tables []*sheetTable
	for _, name := range names {
		t, err := fetch(ctx, exec, args, name)
		if err != nil {
			return nil, err
		}
		if err := load(ctx, db, t); err != nil {
			return nil, err
		}
		tables = append(tables, t)
	}
	target := tables[0]
	if !target.has("_row") {
		return writeChecked(ctx, exec, args, query)
	}
	if unknown := unknownQuoted(query, tables); len(unknown) > 0 {
		return nil, &composio.ToolError{Err: fmt.Errorf("%s: no such column: %s. %s", ToolSlug, strings.Join(unknown, ", "), describe(tables))}
	}

	before, err := snapshot(ctx, db, target)
	if err != nil {
		return nil, err
	}
	result, err := db.ExecContext(ctx, query)
	if err != nil {
		return nil, &composio.ToolError{Err: fmt.Errorf("%s: %v. %s", ToolSlug, err, describe(tables))}
	}
	if matched, _ := result.RowsAffected(); matched == 0 {
		return nil, &composio.ToolError{Err: fmt.Errorf(
			"%s: the UPDATE matched no rows, so nothing changed. Check its WHERE clause. %s", ToolSlug, describe(tables),
		)}
	}
	after, err := snapshot(ctx, db, target)
	if err != nil {
		return nil, err
	}

	updated := 0
	for _, row := range after.order {
		// One write per run of adjacent changed cells.
		var runs [][]column
		last := -2
		for _, c := range target.columns {
			if c.Index < 0 || fmt.Sprint(before.rows[row][c.Name]) == fmt.Sprint(after.rows[row][c.Name]) {
				continue
			}
			if c.Index != last+1 || len(runs) == 0 {
				runs = append(runs, nil)
			}
			runs[len(runs)-1] = append(runs[len(runs)-1], c)
			last = c.Index
		}
		if len(runs) == 0 {
			continue
		}
		for _, cells := range runs {
			values := make([]any, len(cells))
			for i, c := range cells {
				values[i] = after.rows[row][c.Name]
				if values[i] == nil {
					values[i] = ""
				}
			}
			cellRange := fmt.Sprintf("%s!%s%d:%s%d", a1Tab(target.tab), columnLetter(cells[0].Index), row, columnLetter(cells[len(cells)-1].Index), row)
			// RAW, so text from a lead is never run as a formula.
			if _, err := exec(ctx, valuesUpdate, map[string]any{
				"spreadsheet_id":     target.sheetID,
				"range":              cellRange,
				"values":             []any{values},
				"value_input_option": "RAW",
			}); err != nil {
				return nil, fmt.Errorf("updated %d row(s), then row %d failed: %w", updated, row, err)
			}
		}
		updated++
	}

	return map[string]any{
		"successful":    true,
		"operation":     "UPDATE",
		"message":       fmt.Sprintf("%d row(s) updated", updated),
		"affected_rows": updated,
		"display_url":   target.url,
	}, nil
}

// rowsByNumber is a tab's cells keyed by _row.
type rowsByNumber struct {
	order []int64
	rows  map[int64]map[string]any
}

func snapshot(ctx context.Context, db *sql.DB, t *sheetTable) (*rowsByNumber, error) {
	rows, err := db.QueryContext(ctx, fmt.Sprintf("SELECT * FROM %s ORDER BY _row", quote(t.name)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := &rowsByNumber{rows: map[int64]map[string]any{}}
	for rows.Next() {
		values := make([]any, len(names))
		pointers := make([]any, len(names))
		for i := range values {
			pointers[i] = &values[i]
		}
		if err := rows.Scan(pointers...); err != nil {
			return nil, err
		}
		record := map[string]any{}
		var number int64
		for i, name := range names {
			if b, ok := values[i].([]byte); ok {
				values[i] = string(b)
			}
			record[name] = values[i]
			if name == "_row" {
				number, _ = values[i].(int64)
			}
		}
		out.order = append(out.order, number)
		out.rows[number] = record
	}
	return out, rows.Err()
}

func (t *sheetTable) has(name string) bool {
	for _, c := range t.columns {
		if c.Name == name {
			return true
		}
	}
	return false
}

// load creates t in db and fills it.
func load(ctx context.Context, db *sql.DB, t *sheetTable) error {
	columns := t.columns
	if len(columns) == 0 {
		columns = []column{{Name: "_row", Type: "INTEGER"}}
	}
	defs := make([]string, len(columns))
	marks := make([]string, len(columns))
	for i, c := range columns {
		defs[i] = quote(c.Name) + " " + sqliteType(c.Type)
		marks[i] = "?"
	}
	if _, err := db.ExecContext(ctx, fmt.Sprintf("CREATE TABLE %s (%s)", quote(t.name), strings.Join(defs, ", "))); err != nil {
		return fmt.Errorf("%s: load %q: %w", ToolSlug, t.name, err)
	}

	insert := fmt.Sprintf("INSERT INTO %s VALUES (%s)", quote(t.name), strings.Join(marks, ", "))
	for _, row := range t.rows {
		values := make([]any, len(columns))
		for i, c := range columns {
			values[i] = sqliteValue(row[c.Name])
		}
		if _, err := db.ExecContext(ctx, insert, values...); err != nil {
			return fmt.Errorf("%s: load %q: %w", ToolSlug, t.name, err)
		}
	}
	return nil
}

// writeChecked runs an UPDATE or DELETE and fails it if it changed nothing,
// which is how the tool reports a misspelt column.
func writeChecked(ctx context.Context, exec Exec, args map[string]any, query string) (any, error) {
	out, err := exec(ctx, ToolSlug, args)
	if err != nil {
		return nil, err
	}
	body, _ := out.(map[string]any)
	if affected, ok := number(body["affected_rows"]); !ok || affected > 0 {
		return out, nil
	}

	hint := ""
	if names := tableNames(query); len(names) > 0 {
		if t, err := fetch(ctx, exec, args, names[0]); err == nil {
			hint = " " + describe([]*sheetTable{t})
		}
	}
	return nil, &composio.ToolError{Err: fmt.Errorf(
		"%s: the statement matched no rows, so nothing changed. Check its WHERE clause and column names.%s", ToolSlug, hint,
	)}
}

// quotedName matches a single-quoted string or a double-quoted name, and the
// word before it.
var quotedName = regexp.MustCompile(`'(?:[^']|'')*'|(\w+)?\s*"((?:[^"]|"")+)"`)

// unknownQuoted lists double-quoted names that are not a column, table or
// alias. SQLite would read them as strings and quietly match nothing.
func unknownQuoted(query string, tables []*sheetTable) []string {
	known := map[string]bool{}
	for _, t := range tables {
		known[strings.ToLower(t.name)] = true
		for _, c := range t.columns {
			known[strings.ToLower(c.Name)] = true
		}
	}
	matches := quotedName.FindAllStringSubmatch(query, -1)
	for _, m := range matches {
		if m[2] != "" && strings.EqualFold(m[1], "AS") {
			known[strings.ToLower(strings.ReplaceAll(m[2], `""`, `"`))] = true
		}
	}
	var unknown []string
	for _, m := range matches {
		name := strings.ReplaceAll(m[2], `""`, `"`)
		if name != "" && !known[strings.ToLower(name)] {
			unknown = append(unknown, quote(name))
		}
	}
	return unknown
}

// describe lists each tab's columns for an error the model can act on.
func describe(tables []*sheetTable) string {
	var parts []string
	for _, t := range tables {
		names := make([]string, len(t.columns))
		for i, c := range t.columns {
			names[i] = c.Name
		}
		parts = append(parts, fmt.Sprintf("Table %s has columns: %s.", quote(t.name), strings.Join(names, ", ")))
	}
	return strings.Join(parts, " ") + " Column names are lower snake_case; _row is the row number in the sheet."
}

// tableNames lists the distinct tables a statement names, in order.
func tableNames(query string) []string {
	seen := map[string]bool{}
	var names []string
	for _, match := range tableRef.FindAllStringSubmatch(query, -1) {
		name := ""
		for _, group := range match[1:] {
			if group != "" {
				name = strings.ReplaceAll(group, `""`, `"`)
				break
			}
		}
		// A subquery's "FROM (" or a keyword is not a table.
		if name == "" || seen[strings.ToLower(name)] || isKeyword(name) {
			continue
		}
		seen[strings.ToLower(name)] = true
		names = append(names, name)
	}
	return names
}

func isKeyword(name string) bool {
	switch strings.ToUpper(name) {
	case "SELECT", "WHERE", "LATERAL", "UNNEST":
		return true
	}
	return false
}

func quote(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func sqliteType(t string) string {
	switch strings.ToUpper(t) {
	case "INTEGER", "INT", "BIGINT":
		return "INTEGER"
	case "REAL", "FLOAT", "DOUBLE", "NUMERIC", "NUMBER", "DECIMAL":
		return "REAL"
	case "TEXT", "STRING", "VARCHAR":
		return "TEXT"
	}
	return ""
}

// sqliteValue converts a decoded JSON cell for SQLite.
func sqliteValue(value any) any {
	switch v := value.(type) {
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return i
		}
		if f, err := v.Float64(); err == nil {
			return f
		}
		return v.String()
	case bool, string, nil, int64, float64:
		return v
	case int:
		return int64(v)
	default:
		raw, _ := json.Marshal(v)
		return string(raw)
	}
}

func number(value any) (float64, bool) {
	switch v := value.(type) {
	case json.Number:
		f, err := v.Float64()
		return f, err == nil
	case float64:
		return v, true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	}
	return 0, false
}
