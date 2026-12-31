// Package transcript interprets task history without depending on the TUI model.
package transcript

import (
	"encoding/json"
	"strings"

	"nekocode/protocol"
	"nekocode/runtime/api"
)

// A non-nil rejection is authoritative even if the tool returned no error text.
type Handoff struct {
	Arguments   string
	Text        string
	Reasoning   string
	Rejection   *string
	Unconfirmed bool
}

// Handoffs are local to one page, newest first. Keep repeated call IDs
// separate by matching each receipt inside its own exchange.
type Handoffs []Handoff

func ReadHandoffs(records []api.SubagentRecord, cached map[string]api.SubagentRecord, status string) Handoffs {
	var h Handoffs
	completed := status == "completed" || status == "done"
	replies := make(map[string]*api.SubagentRecord)
	lastExchange := true
	for i := len(records) - 1; i >= 0; i-- {
		record := &records[i]
		if record.Role == "tool" {
			if record.ToolCallID != "" {
				replies[record.ToolCallID] = record
			}
			continue
		}
		if record.Role == "user" && record.RuntimeEvent {
			continue
		}
		for j := len(record.ToolCalls) - 1; j >= 0; j-- {
			call := record.ToolCalls[j]
			if call.Name != protocol.SubmitResultTool {
				continue
			}
			item := Handoff{Arguments: call.Arguments, Text: record.Content, Reasoning: record.Reasoning}
			reply := replies[call.ID]
			// Only the last exchange can continue onto the next page.
			if reply == nil && lastExchange && call.ID != "" {
				if next, ok := cached[call.ID]; ok && next.Sequence == records[len(records)-1].Sequence+1 {
					reply = &next
				}
			}
			if reply != nil && reply.IsError {
				item.Rejection = &reply.Content
			} else if reply == nil && !completed {
				item.Unconfirmed = true
			}
			h = append(h, item)
		}
		clear(replies)
		lastExchange = false
	}
	return h
}

// Completed attempts can supply a full answer without a visible receipt.
// Other attempts need confirmation before a draft can replace the saved result.
func (h Handoffs) LatestSummary() string {
	summary, _ := h.LatestSummaryWithReasoning()
	return summary
}

func (h Handoffs) LatestSummaryWithReasoning() (string, string) {
	for _, item := range h {
		if item.Rejection != nil || item.Unconfirmed {
			continue
		}
		var result struct{ Summary string }
		if json.Unmarshal([]byte(item.Arguments), &result) == nil && strings.TrimSpace(result.Summary) != "" {
			return result.Summary, item.Reasoning
		}
	}
	return "", ""
}
