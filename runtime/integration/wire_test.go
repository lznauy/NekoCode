package integration_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/runtime"
)

func TestDecodeEventPayloadPreservesTypedNullForKnownEvents(t *testing.T) {
	for _, eventType := range []runtime.EventType{runtime.EventTodosUpdated, runtime.EventRunDone, runtime.EventMetricsUpdated} {
		t.Run(string(eventType), func(t *testing.T) {
			payload, err := runtime.DecodeEventPayload(eventType, json.RawMessage("null"))
			if err != nil {
				t.Fatal(err)
			}
			switch eventType {
			case runtime.EventTodosUpdated:
				if _, ok := payload.([]protocol.TodoItem); !ok {
					t.Fatalf("payload type = %T, want []protocol.TodoItem", payload)
				}
			case runtime.EventRunDone:
				if _, ok := payload.(runtime.RunResult); !ok {
					t.Fatalf("payload type = %T, want runtime.RunResult", payload)
				}
			case runtime.EventMetricsUpdated:
				if _, ok := payload.(protocol.Metrics); !ok {
					t.Fatalf("payload type = %T, want protocol.Metrics", payload)
				}
			}
		})
	}
	for _, eventType := range []runtime.EventType{runtime.EventRunStarted, runtime.EventAssistantReset, runtime.EventType("future_event")} {
		payload, err := runtime.DecodeEventPayload(eventType, json.RawMessage("null"))
		if err != nil || payload != nil {
			t.Fatalf("%s null payload = %#v, err = %v", eventType, payload, err)
		}
	}
}

func TestToolEvidenceCodecAndLegacyCompatibility(t *testing.T) {
	evidence := protocol.ToolEvidence{Schema: 1, Executions: []protocol.ExecutionReceipt{{ID: "physical", Tool: "shell", Status: "error", Process: protocol.ProcessObservation{State: "exited", ExitCodeKnown: true, ExitCode: 2}}}, ReturnedHash: "delivery"}
	data, err := json.Marshal(runtime.ToolPayload{ToolName: "shell", CallID: "same-call", Evidence: evidence})
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := runtime.DecodeEventPayload(runtime.EventToolCompleted, data)
	if err != nil {
		t.Fatal(err)
	}
	got := decoded.(runtime.ToolPayload)
	if len(got.Evidence.Executions) != 1 || got.Evidence.Executions[0].Process.ExitCode != 2 || got.Evidence.ReturnedHash != "delivery" {
		t.Fatalf("evidence lost: %+v", got)
	}
	// Older consumers ignore the optional field; older producers omit it.
	var legacy struct {
		ToolName string `json:"tool_name"`
		CallID   string `json:"call_id"`
	}
	if err := json.Unmarshal(data, &legacy); err != nil || legacy.CallID != "same-call" {
		t.Fatalf("legacy consumer: %+v %v", legacy, err)
	}
	decoded, err = runtime.DecodeEventPayload(runtime.EventToolCompleted, json.RawMessage(`{"tool_name":"shell","call_id":"old"}`))
	if err != nil || decoded.(runtime.ToolPayload).Evidence.Schema != 0 {
		t.Fatalf("legacy event: %+v %v", decoded, err)
	}
	oldData, _ := json.Marshal(decoded)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(oldData, &fields); err != nil {
		t.Fatal(err)
	}
	if _, exists := fields["evidence"]; exists {
		t.Fatal("empty evidence changed legacy wire shape")
	}
}

func TestSubagentAttemptSummaryAlwaysExportsSummary(t *testing.T) {
	raw, err := json.Marshal(runtime.SubagentAttemptSummary{})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if string(fields["summary"]) != `{"step_count":0,"stop_reason":""}` {
		t.Fatalf("summary differs from generated required type: %s", raw)
	}
}

func TestDisplayMessageJSONUsesProtocolFieldNames(t *testing.T) {
	data, err := json.Marshal(runtime.DisplayMessage{
		Role: "assistant", Content: "done", Reasoning: "checked",
		Blocks: []runtime.DisplayBlock{{
			ToolName: "shell", Args: `{"command":"go test"}`,
			Content: "ok", IsError: true,
		}},
		Images: []runtime.ImageRef{{
			Path: "/tmp/image.png", URL: "https://example.test/image.png",
			Width: 640, Height: 480,
		}},
	})
	if err != nil {
		t.Fatalf("marshal display message: %v", err)
	}
	got := string(data)
	for _, want := range []string{`"role"`, `"content"`, `"reasoning"`, `"blocks"`, `"toolName"`, `"isError"`, `"images"`, `"path"`} {
		if !strings.Contains(got, want) {
			t.Fatalf("display message json missing %s: %s", want, got)
		}
	}
	for _, unwanted := range []string{`"Role"`, `"Content"`, `"Blocks"`, `"ToolName"`, `"IsError"`, `"Images"`, `"Path"`} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("display message json leaked Go field %s: %s", unwanted, got)
		}
	}
}

func TestCompletedMessageAndStructuredToolInput(t *testing.T) {
	r := runtime.New(runtime.RunnerFunc(func(ctx context.Context, input string, host runtime.RunHost) (string, error) {
		host.Text("preview")
		host.Step(protocol.StepEvent{Action: protocol.StepActionThink, Output: "canonical"})
		host.Step(protocol.StepEvent{Action: protocol.StepActionToolStart, CallID: "tool", ToolArgs: "n=3", ToolInput: []byte(`{"n":3}`)})
		return "done", nil
	}), runtime.ServiceGroups{})
	defer testutil.Cleanup(t, r.Close)
	id, err := r.StartRun(context.Background(), runtime.Input{Text: "run"})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.WaitRun(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	events := r.EventHistory(runtime.EventFilter{RunID: id, Types: []runtime.EventType{runtime.EventAssistantMessage, runtime.EventToolStarted}})
	if len(events) != 2 || events[0].Payload.(runtime.MessagePayload).Content != "canonical" || string(events[1].Payload.(runtime.ToolPayload).Input) != `{"n":3}` {
		t.Fatal(events)
	}
}
