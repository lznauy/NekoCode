package core

import "testing"

func TestEveryEventTypeHasOnePayloadContract(t *testing.T) {
	events := []EventType{
		EventRunStarted, EventAssistantReset, EventInteractionModeChanged,
		EventInputAccepted, EventSystemMessage, EventAssistantDelta, EventAssistantMessage,
		EventReasoningDelta, EventPhaseChanged, EventCompaction, EventToolStarted,
		EventToolBlocked, EventToolPreview, EventToolCompleted, EventSubAgentStarted,
		EventSubAgentEnded, EventSubAgentUpdated, EventSubAgentOutput, EventTodosUpdated, EventApprovalRequested,
		EventApprovalResolved, EventInteractionQueue, EventQuestionRequested, EventQuestionResolved, EventRunSummary,
		EventRunDone, EventRunFailed, EventRunCancelled, EventSessionChanged,
		EventConnectorStatus, EventMetricsUpdated, EventContextUpdated,
	}
	for _, eventType := range events {
		if _, ok := payloadCodecs[eventType]; !ok {
			t.Errorf("event %q has no payload codec", eventType)
		}
	}
	if len(payloadCodecs) != len(events) {
		t.Fatalf("payload codec count = %d, want %d", len(payloadCodecs), len(events))
	}
}

func TestTaskRunIdentity(t *testing.T) {
	live, scope := TaskRunID("worker_1"), TaskScopeID("attempt_1")
	if live != "task_worker_1" || scope != "task_scope_attempt_1" {
		t.Fatalf("persisted ID format changed: %q, %q", live, scope)
	}
	for _, tc := range []struct {
		id                RunID
		background, scope bool
		task              string
	}{
		{"", false, false, ""}, {"run_task_1", false, false, ""}, {live, true, false, "worker_1"}, {scope, true, true, ""},
	} {
		task, ok := tc.id.LiveTaskID()
		if tc.id.IsBackground() != tc.background || tc.id.IsTaskScope() != tc.scope || task != tc.task || ok != (tc.task != "") {
			t.Errorf("unexpected classification for %q: background=%t scope=%t task=%q ok=%t", tc.id, tc.id.IsBackground(), tc.id.IsTaskScope(), task, ok)
		}
	}
}

func TestSubAgentStatusDefaults(t *testing.T) {
	for kind, want := range map[EventType]string{EventSubAgentStarted: "running", EventSubAgentUpdated: "running", EventSubAgentEnded: "unknown"} {
		if got := (SubAgentPayload{}).StatusFor(kind); got != want {
			t.Errorf("%s: got %s, want %s", kind, got, want)
		}
		if got := (SubAgentPayload{Status: "blocked"}).StatusFor(kind); got != "blocked" {
			t.Errorf("%s: replaced explicit status with %s", kind, got)
		}
	}
}

func TestPayloadFreeEventsRejectValues(t *testing.T) {
	for _, kind := range []EventType{EventRunStarted, EventAssistantReset} {
		if err := ValidateEventPayload(Event{Type: kind}); err != nil {
			t.Fatal(err)
		}
		if _, err := DecodeEventPayload(kind, []byte("{}")); err == nil {
			t.Fatalf("%s accepted object", kind)
		}
	}
}
