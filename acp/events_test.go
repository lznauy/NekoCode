package acp

import (
	"encoding/json"
	"nekocode/protocol"
	"reflect"
	"testing"

	controlruntime "nekocode/runtime"
)

func TestBlockedUpdateCarriesNonExecutionWithoutInventingReceipt(t *testing.T) {
	decision := protocol.ToolNonExecution{Schema: 1, ID: "decision", Stage: "governance", Outcome: "blocked"}
	updates, ok := eventUpdate(controlruntime.Event{Type: controlruntime.EventToolBlocked, Payload: controlruntime.ToolPayload{CallID: "call", ToolName: "write", NonExecution: decision}})
	if !ok || len(updates) != 2 {
		t.Fatal("blocked event lost")
	}
	meta := updates[1]["_meta"].(map[string]any)
	if meta["nekocode/non_execution"] != decision || meta["nekocode/evidence"] != nil {
		t.Fatal("decision missing or presented as receipt")
	}
}

func TestEventUpdate(t *testing.T) {
	tests := []struct {
		name  string
		event controlruntime.Event
		kinds []string
	}{
		{"system", controlruntime.Event{Type: controlruntime.EventSystemMessage, Payload: controlruntime.MessagePayload{Content: "ready"}}, []string{"agent_message_chunk"}},
		{"speculative text skipped", controlruntime.Event{Type: controlruntime.EventAssistantDelta, Payload: controlruntime.DeltaPayload{Delta: "hi"}}, nil},
		{"thought", controlruntime.Event{Type: controlruntime.EventReasoningDelta, Payload: controlruntime.DeltaPayload{Delta: "hmm"}}, []string{"agent_thought_chunk"}},
		{"tool", controlruntime.Event{ID: "event-1", Type: controlruntime.EventToolStarted, Payload: controlruntime.ToolPayload{CallID: "call-1", ToolName: "read_file", Args: `{"path":"a.go"}`}}, []string{"tool_call"}},
		{"preview", controlruntime.Event{ID: "event-2", Type: controlruntime.EventToolPreview, Payload: controlruntime.ToolPayload{CallID: "call-1", ToolName: "read_file", Preview: "reading"}}, []string{"tool_call_update"}},
		{"plan", controlruntime.Event{Type: controlruntime.EventTodosUpdated, Payload: []controlruntime.TodoItem{{Content: "ship", Status: "completed"}}}, []string{"plan"}},
		{"usage", controlruntime.Event{Type: controlruntime.EventMetricsUpdated, Payload: controlruntime.MetricsSnapshot{ContextTokens: 4200, ContextBudget: 128000}}, []string{"usage_update"}},
		{"usage empty skipped", controlruntime.Event{Type: controlruntime.EventMetricsUpdated, Payload: controlruntime.MetricsSnapshot{}}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			updates, ok := eventUpdate(tt.event)
			if ok != (len(tt.kinds) != 0) || len(updates) != len(tt.kinds) {
				t.Fatalf("updates = %#v, ok = %v", updates, ok)
			}
			for i, update := range updates {
				if update["sessionUpdate"] != tt.kinds[i] {
					t.Fatalf("update[%d] = %#v, want %s", i, update, tt.kinds[i])
				}
			}
		})
	}
}

func TestBlockedToolEmitsToolCall(t *testing.T) {
	event := controlruntime.Event{
		ID:   "event-3",
		Type: controlruntime.EventToolBlocked,
		Payload: controlruntime.ToolPayload{
			CallID: "call-9", ToolName: "shell", Args: `{"command":"rm -rf /"}`, Output: "denied by rule",
		},
	}
	updates, ok := eventUpdate(event)
	if !ok || len(updates) != 2 {
		t.Fatalf("updates = %#v, ok = %v", updates, ok)
	}
	if updates[0]["sessionUpdate"] != "tool_call" || updates[0]["toolCallId"] != "call-9" || updates[0]["status"] != "pending" {
		t.Fatalf("tool_call update = %#v", updates[0])
	}
	if updates[1]["sessionUpdate"] != "tool_call_update" || updates[1]["toolCallId"] != "call-9" || updates[1]["status"] != "failed" {
		t.Fatalf("tool_call_update = %#v", updates[1])
	}
}

func TestToolEvidenceUsesOptionalACPMetadata(t *testing.T) {
	evidence := protocol.ToolEvidence{Schema: 1, Executions: []protocol.ExecutionReceipt{{ID: "physical", Tool: "shell", Status: "error"}}, ReturnedHash: "delivery"}
	payload := controlruntime.ToolPayload{CallID: "call", ToolName: "shell", Output: "failed", IsError: true, Evidence: evidence}
	updates, ok := eventUpdate(controlruntime.Event{Type: controlruntime.EventToolCompleted, Payload: payload})
	if !ok || len(updates) != 1 || updates[0]["status"] != "failed" {
		t.Fatalf("updates=%+v", updates)
	}
	metadata, ok := updates[0]["_meta"].(map[string]any)
	if !ok || !reflect.DeepEqual(metadata["nekocode/evidence"], evidence) {
		t.Fatalf("evidence=%+v", updates)
	}
	// Existing content and rawOutput retain their original types/values.
	if updates[0]["rawOutput"] != "failed" {
		t.Fatal("changed legacy output")
	}
	payload.Evidence = protocol.ToolEvidence{}
	updates, _ = eventUpdate(controlruntime.Event{Type: controlruntime.EventToolCompleted, Payload: payload})
	if _, exists := updates[0]["_meta"]; exists {
		t.Fatal("legacy completion gained metadata")
	}
	payload.Evidence = evidence
	for _, kind := range []controlruntime.EventType{controlruntime.EventToolPreview, controlruntime.EventToolBlocked} {
		updates, _ = eventUpdate(controlruntime.Event{Type: kind, Payload: payload})
		for _, update := range updates {
			if _, exists := update["_meta"]; exists {
				t.Fatal("nonexecution update gained receipt")
			}
		}
	}
}

func TestApprovalsAndUpdatesShareTheirInvocationID(t *testing.T) {
	var turn turnUpdates
	prior := ""
	for i := 0; i < 2; i++ {
		approved := controlruntime.Event{RunID: "r", Type: controlruntime.EventApprovalRequested, Payload: controlruntime.ApprovalView{CallID: "raw", SubAgentID: "worker"}}
		if err := turn.projectToolIdentity(&approved); err != nil {
			t.Fatal(err)
		}
		id := approved.Payload.(controlruntime.ApprovalView).CallID
		if id == "" || id == prior {
			t.Fatal("reused ACP ID", id)
		}
		for _, kind := range []controlruntime.EventType{controlruntime.EventToolStarted, controlruntime.EventToolPreview, controlruntime.EventToolCompleted} {
			update := controlruntime.Event{RunID: "r", Type: kind, Payload: controlruntime.ToolPayload{CallID: "raw", SubAgentID: "worker"}}
			if err := turn.projectToolIdentity(&update); err != nil || update.Payload.(controlruntime.ToolPayload).CallID != id {
				t.Fatalf("%s: %+v %v", kind, update, err)
			}
		}
		prior = id
	}
}

func TestToolCallRawInputPreservesTypes(t *testing.T) {
	const args = `{"path":"main.go","id":9007199254740993}`
	for _, kind := range []controlruntime.EventType{controlruntime.EventToolStarted, controlruntime.EventToolBlocked} {
		for _, tc := range []struct {
			input         json.RawMessage
			summary, want string
		}{
			{json.RawMessage(args), "path=main.go", args},
			{nil, args, args},
			{nil, "path=main.go", `"path=main.go"`},
			{nil, "", "null"},
		} {
			p := controlruntime.ToolPayload{ToolName: "read", CallID: "call", Input: tc.input, Args: tc.summary}
			updates, ok := eventUpdate(controlruntime.Event{Type: kind, Payload: p})
			if !ok || len(updates) == 0 {
				t.Fatal("missing tool call")
			}
			raw, err := json.Marshal(updates[0]["rawInput"])
			if err != nil || string(raw) != tc.want {
				t.Errorf("%s: rawInput = %s, want %s, error %v", kind, raw, tc.want, err)
			}
		}
	}
}
