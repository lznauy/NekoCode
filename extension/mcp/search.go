package mcp

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Index only argument names at discovery time. Defaults and examples may
// contain arbitrary values and should not affect discovery.
func indexSearchParameters(tools []toolDef) []toolDef {
	for i := range tools {
		var schema struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if json.Unmarshal(tools[i].InputSchema, &schema) != nil {
			continue
		}
		var names strings.Builder
		for name := range schema.Properties {
			names.WriteByte(' ')
			names.WriteString(strings.ToLower(name))
		}
		tools[i].searchParameters = names.String()
	}
	return tools
}

// SearchCapabilities uses the same captured identity and liveness rules as list and inspect.
func (m *Manager) SearchCapabilities(query string) string {
	return m.CaptureTools().SearchCapabilities(query)
}

func (s *ToolSnapshot) SearchCapabilities(query string) string {
	const maxMatches = 12
	const more = "More results: narrow the query or omit it for the full catalog."
	query = strings.ToLower(strings.TrimSpace(query))
	terms := strings.Fields(query)
	qualified := strings.HasPrefix(query, "mcp__")
	var exact, keywords, parameters []*capturedTool
	var hits strings.Builder
	var unique *capturedTool
	count := 0
	var previous *server
	var active bool
	for i := range s.tools {
		tool := &s.tools[i]
		if tool.server != previous {
			previous, active = tool.server, s.active(tool.server)
		}
		if !active {
			continue
		}
		if strings.EqualFold(query, tool.definition.Name) || (qualified && strings.EqualFold(query, s.manager.targetName(tool.server.name, tool.definition.Name))) {
			exact = append(exact, tool)
			if len(exact) > maxMatches {
				break
			}
			continue
		}
		// One extra hit lets the renderer report truncation. Keep looking for
		// exact names even after the keyword portion of the page is full.
		if len(keywords) <= maxMatches {
			text := strings.ToLower(tool.server.name + " " + tool.definition.Name + " " + tool.definition.Description)
			if containsTerms(text, "", terms) {
				keywords = append(keywords, tool)
			} else if len(parameters) <= maxMatches && tool.definition.searchParameters != "" && containsTerms(text, tool.definition.searchParameters, terms) {
				parameters = append(parameters, tool)
			}
		}
	}
	for _, tool := range slices.Concat(exact, keywords, parameters) {
		line := fmt.Sprintf("%s: %s\n", tool.server.name, toolLine(*tool.definition))
		if count == maxMatches || hits.Len()+len(line)+len(more) > 8192 {
			unique = nil
			hits.WriteString(more)
			break
		}
		hits.WriteString(line)
		count++
		unique = tool
	}
	if hits.Len() == 0 {
		return "No matching ready tools. Try fewer keywords or omit query to list available servers."
	}
	// A single small schema fits in discovery and avoids a second inspect call.
	if count == 1 && unique != nil {
		schema := unique.definition.InputSchema
		if len(schema) != 0 && schema[0] == '{' && hits.Len()+len(schema)+len("Input schema: ") <= 8192 {
			hits.WriteString("Input schema: ")
			hits.Write(schema)
		}
	}
	return strings.TrimSpace(hits.String())
}

func containsTerms(text, parameters string, terms []string) bool {
	for _, term := range terms {
		if !strings.Contains(text, term) && !strings.Contains(parameters, term) {
			return false
		}
	}
	return len(terms) > 0
}
