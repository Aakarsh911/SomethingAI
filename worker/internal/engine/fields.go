package engine

import (
	"bytes"
	"encoding/json"
	"sort"
	"strings"

	"somethingai/worker/internal/graph"
)

// ItemsField is where a model step puts records that later steps act on one
// at a time.
const ItemsField = "items"

// maxFieldDepth bounds how far into nested objects a bare field is searched.
const maxFieldDepth = 3

// parseJSONText reads a JSON object or array out of model text, allowing a
// markdown fence around it. Anything else is not JSON.
func parseJSONText(text string) (any, bool) {
	s := strings.TrimSpace(text)
	if strings.HasPrefix(s, "```") {
		s = strings.TrimPrefix(s, "```")
		if newline := strings.IndexByte(s, '\n'); newline >= 0 {
			s = s[newline+1:]
		}
		s = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), "```"))
	}
	if s == "" || (s[0] != '{' && s[0] != '[') {
		return nil, false
	}
	decoder := json.NewDecoder(bytes.NewReader([]byte(s)))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil || decoder.More() {
		return nil, false
	}
	return value, true
}

// structured returns value with JSON text parsed.
func structured(value any) any {
	if text, ok := value.(string); ok {
		if parsed, ok := parseJSONText(text); ok {
			return parsed
		}
	}
	return value
}

// findField looks for name in value's own keys, then in nested objects
// (breadth first). Arrays are not searched: their elements are separate items.
func findField(value any, name string) (any, bool) {
	level := []map[string]any{}
	if m, ok := structured(value).(map[string]any); ok {
		level = append(level, m)
	}
	for depth := 0; depth < maxFieldDepth && len(level) > 0; depth++ {
		var next []map[string]any
		for _, m := range level {
			if found, ok := m[name]; ok {
				return found, true
			}
		}
		for _, m := range level {
			for _, key := range sortedKeys(m) {
				if nested, ok := structured(m[key]).(map[string]any); ok {
					next = append(next, nested)
				}
			}
		}
		level = next
	}
	return nil, false
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// findItems finds the records a tool step should run once each for: the
// newest list whose records have the field name. An empty "items" list from
// the newest step that has one means there is nothing to do.
func findItems(scope Scope, name string) ([]map[string]any, bool) {
	for _, source := range fieldSources(scope) {
		value := structured(source)
		if list, ok := value.([]any); ok {
			if items, ok := recordsWith(list, name); ok {
				return items, true
			}
			continue
		}
		m, ok := value.(map[string]any)
		if !ok {
			continue
		}
		if list, ok := structured(m[ItemsField]).([]any); ok {
			if len(list) == 0 {
				return nil, true
			}
			if items, ok := recordsWith(list, name); ok {
				return items, true
			}
		}
		for _, key := range sortedKeys(m) {
			if list, ok := structured(m[key]).([]any); ok {
				if items, ok := recordsWith(list, name); ok {
					return items, true
				}
			}
		}
	}
	return nil, false
}

// recordsWith returns list as records if they are objects and any has name.
func recordsWith(list []any, name string) ([]map[string]any, bool) {
	items := make([]map[string]any, 0, len(list))
	has := false
	for _, entry := range list {
		m, ok := structured(entry).(map[string]any)
		if !ok {
			return nil, false
		}
		if _, ok := findField(m, name); ok {
			has = true
		}
		items = append(items, m)
	}
	return items, has
}

// fieldNames lists the bare {{name}} references in value, by first segment.
func fieldNames(value any) []string {
	seen := map[string]bool{}
	var names []string
	var visit func(any)
	visit = func(v any) {
		switch v := v.(type) {
		case string:
			for _, match := range placeholder.FindAllStringSubmatch(v, -1) {
				name := strings.TrimSpace(strings.Split(strings.TrimSpace(match[1]), ".")[0])
				if name == "" || name == "previous" || name == "steps" || seen[name] {
					continue
				}
				if _, alias := aliases[strings.ToLower(strings.TrimSpace(match[1]))]; alias {
					continue
				}
				seen[name] = true
				names = append(names, name)
			}
		case []any:
			for _, entry := range v {
				visit(entry)
			}
		case map[string]any:
			for _, key := range sortedKeys(v) {
				visit(v[key])
			}
		}
	}
	visit(value)
	return names
}

// fieldNeed is a field a later step reads from a model step's output.
type fieldNeed struct {
	Name string
	Step string
}

// downstreamNeeds maps each model step to the bare fields read by the steps
// after it, up to the next model step, which is left to provide its own.
func downstreamNeeds(g *graph.Graph) map[string][]fieldNeed {
	byID := map[string]*graph.Node{}
	for i := range g.Nodes {
		byID[g.Nodes[i].ID] = &g.Nodes[i]
	}
	children := map[string][]string{}
	for _, edge := range g.Edges {
		children[edge.From] = append(children[edge.From], edge.To)
	}

	needs := map[string][]fieldNeed{}
	for _, node := range g.Nodes {
		if node.Kind != graph.KindLLM {
			continue
		}
		seen := map[string]bool{node.ID: true}
		stack := append([]string(nil), children[node.ID]...)
		for len(stack) > 0 {
			id := stack[0]
			stack = stack[1:]
			if seen[id] {
				continue
			}
			seen[id] = true
			child := byID[id]
			if child == nil {
				continue
			}
			var names []string
			switch child.Kind {
			case graph.KindTool:
				names = fieldNames(map[string]any(child.Inputs))
			case graph.KindBranch:
				names = fieldNames(child.Condition)
			}
			for _, name := range names {
				needs[node.ID] = append(needs[node.ID], fieldNeed{Name: name, Step: stepName(child)})
			}
			if child.Kind != graph.KindLLM {
				stack = append(stack, children[id]...)
			}
		}
	}
	return needs
}

func stepName(node *graph.Node) string {
	if node.Label != nil && *node.Label != "" {
		return *node.Label
	}
	return node.ID
}
