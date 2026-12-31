package transcript

import (
	"nekocode/protocol"
	"nekocode/runtime/api"
)

// Tool holds the latest call and result visible on one history page.
type Tool struct {
	Call      *api.SubagentToolCall
	Result    *api.SubagentRecord
	Reasoning string
	Sequence  int
	Number    int // 1-based global tool-call ordinal when known (0 otherwise).
}

// Tools keeps display order separate from lookup. Handoffs are rendered
// in the transcript but never offered as inspectable process calls.
type Tools struct {
	ByID  map[string]Tool
	Order []string
}

func IndexTools(records []api.SubagentRecord, before int, cached map[string]api.SubagentRecord) Tools {
	return IndexToolsFrom(records, before, cached, nil)
}

func IndexToolsFrom(records []api.SubagentRecord, before int, cached map[string]api.SubagentRecord, toolsBefore *int) Tools {
	t := Tools{ByID: make(map[string]Tool)}
	anchored := toolsBefore != nil
	next := 0
	if anchored {
		next = *toolsBefore
	}
	for i := range records {
		record := &records[i]
		sequence := record.Sequence
		if record.ContextOnly {
			// An upper bound until the owning assistant record is loaded.
			sequence = before - 1
		}
		for j := range record.ToolCalls {
			call := &record.ToolCalls[j]
			if call.ID == "" || call.Name == protocol.SubmitResultTool {
				continue
			}
			entry := t.ByID[call.ID]
			if entry.Call == nil {
				t.Order = append(t.Order, call.ID)
				if anchored {
					next++
					entry.Number = next
				}
			}
			entry.Call, entry.Sequence = call, sequence
			if !record.ContextOnly && record.Reasoning != "" {
				entry.Reasoning = record.Reasoning
			}
			t.ByID[call.ID] = entry
		}
		if id := record.ToolCallID; id != "" {
			entry := t.ByID[id]
			entry.Result = record
			t.ByID[id] = entry
		}
	}
	// Even an empty page result supersedes an older file or preview.
	for id := range cached {
		entry := t.ByID[id]
		if entry.Result == nil {
			result := cached[id]
			entry.Result = &result
			t.ByID[id] = entry
		}
	}
	return t
}
