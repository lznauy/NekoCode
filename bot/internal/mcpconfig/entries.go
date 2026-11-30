// Package mcpconfig reads the shared document format of MCP configuration files.
package mcpconfig

import (
	"encoding/json"
	"fmt"
	"strings"

	"nekocode/util/jsonutil"
)

// Entries checks the field names before Go's case-insensitive struct decoder runs.
func Entries(data []byte) (map[string]json.RawMessage, error) {
	var doc map[string]map[string]json.RawMessage
	if err := jsonutil.Decode(data, &doc, nil); err != nil {
		return nil, err
	}
	servers := doc["mcpServers"]
	if len(doc) != 1 || servers == nil {
		return nil, fmt.Errorf("expected an mcpServers object")
	}
	for name, raw := range servers {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return nil, fmt.Errorf("mcp server %q: %w", name, err)
		}
		if fields == nil {
			return nil, fmt.Errorf("mcp server %q must be an object", name)
		}
		for field := range fields {
			if field != strings.ToLower(field) {
				return nil, fmt.Errorf("mcp server %q: unexpected field %q", name, field)
			}
		}
	}
	return servers, nil
}
