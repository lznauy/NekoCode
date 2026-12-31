package transcript

import (
	"testing"

	"nekocode/protocol"
	"nekocode/runtime/api"
)

func TestReusedIDStaysWithinExchange(t *testing.T) {
	first := api.SubagentRecord{Sequence: 1, Role: "assistant", Content: "saved", Reasoning: "saved reasoning", ToolCalls: []api.SubagentToolCall{{ID: "id", Name: protocol.SubmitResultTool, Arguments: `{"summary":"saved"}`}}}
	draft := api.SubagentRecord{Sequence: 2, Role: "assistant", Content: "draft", Reasoning: "rejected reasoning", ToolCalls: []api.SubagentToolCall{{ID: "id", Name: protocol.SubmitResultTool, Arguments: `{"summary":"draft"}`}}}
	records := []api.SubagentRecord{first, draft, {Sequence: 3, Role: "user", RuntimeEvent: true}, {Sequence: 4, Role: "tool", ToolCallID: "id", IsError: true, Content: "invalid"}}
	h := ReadHandoffs(records, nil, "completed")
	summary, reasoning := h.LatestSummaryWithReasoning()
	if len(h) != 2 || summary != "saved" || reasoning != "saved reasoning" || h.LatestSummary() != "saved" || h[0].Text != "draft" || h[1].Text != "saved" {
		t.Fatalf("incorrect summary or order: %+v", h)
	}
	if h[0].Rejection == nil || *h[0].Rejection != "invalid" {
		t.Fatal("missing rejection across runtime event")
	}
	if h[1].Rejection != nil {
		t.Fatal("rejection leaked into previous exchange")
	}
	records[1].ToolCalls[0].ID = ""
	records[3].ToolCallID, records[3].IsError = "", false
	if got := ReadHandoffs(records, nil, "partial").LatestSummary(); got != "" {
		t.Fatalf("a reply with no call ID confirmed %q", got)
	}
}

func TestPageBoundaryAndSummaryOrder(t *testing.T) {
	record := api.SubagentRecord{Sequence: 7, Role: "assistant", Content: "last", ToolCalls: []api.SubagentToolCall{
		{Name: protocol.SubmitResultTool, ID: "first", Arguments: `{"summary":"first"}`},
		{Name: protocol.SubmitResultTool, ID: "last", Arguments: `{"summary":"last"}`},
		{Name: protocol.SubmitResultTool, ID: "blank", Arguments: `{"summary":" "}`},
		{Name: protocol.SubmitResultTool, ID: "broken", Arguments: `{`},
	}}
	for seq, want := range map[int]string{8: "first", 9: "last"} {
		h := ReadHandoffs([]api.SubagentRecord{record}, map[string]api.SubagentRecord{"last": {Sequence: seq, Role: "tool", ToolCallID: "last", IsError: true}}, "completed")
		if h.LatestSummary() != want || len(h) != 4 {
			t.Errorf("reply %d: got %+v, want %q and all four calls", seq, h, want)
		}
	}
	later := api.SubagentRecord{Sequence: 8, Role: "assistant", Content: "a different exchange"}
	cached := map[string]api.SubagentRecord{"last": {Sequence: 9, Role: "tool", ToolCallID: "last"}}
	if got := ReadHandoffs([]api.SubagentRecord{record, later}, cached, "partial").LatestSummary(); got != "" {
		t.Fatalf("cached reply crossed an exchange boundary and confirmed %q", got)
	}
}
