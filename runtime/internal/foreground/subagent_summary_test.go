package foreground

import (
	"context"
	"testing"

	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/recording"
	"nekocode/runtime/internal/taskview"
)

func TestSubagentSummaryRecordingKeepsAttemptIdentity(t *testing.T) {
	want := protocol.RunSummary{StepCount: 7, StopReason: "step_limit"}
	rt := New(api.RunnerFunc(func(_ context.Context, _ string, host api.RunHost) (string, error) {
		host.Step(protocol.StepEvent{Action: protocol.StepActionSubAgentStart, SubAgentID: "child", SubAgentAttemptID: "attempt", SubAgentAttemptSeq: 2, SubAgentStatus: "running"})
		host.Step(protocol.StepEvent{Action: protocol.StepActionSubAgentEnd, SubAgentID: "child", SubAgentAttemptID: "attempt", SubAgentAttemptSeq: 2, SubAgentStatus: "partial", Summary: &want})
		host.Step(protocol.StepEvent{Action: protocol.StepActionRunSummary, Summary: &protocol.RunSummary{StepCount: 1, StopReason: "completed"}})
		return "parent done", nil
	}), api.ServiceGroups{})
	defer testutil.Cleanup(t, rt.Close)
	if err := rt.EnableEventRecording(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	id, err := rt.StartRun(t.Context(), core.Input{Text: "inspect"})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.WaitRun(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	snapshot, ok := rt.LookupRun(id)
	if !ok || len(snapshot.SubAgents) != 1 || snapshot.SubAgents[0].Summary != want {
		t.Fatalf("snapshot=%+v", snapshot)
	}
	page, err := taskview.Project(api.SubagentFilter{Limit: 1}, nil, snapshot.SubAgents, nil, nil)
	if err != nil || len(page.Items) != 1 || page.Items[0].LatestAttempt == nil || page.Items[0].LatestAttempt.Summary != want || page.Items[0].LatestAttempt.ID != "attempt" {
		t.Fatalf("attempt page=%+v err=%v", page, err)
	}
	record, _ := rt.history.Record(id)
	path := record.Path
	var child core.SubAgentPayload
	var main protocol.RunSummary
	if err := recording.WalkRecordedEventFile(path, func(event core.Event) {
		if event.Type == core.EventSubAgentEnded {
			child = event.Payload.(core.SubAgentPayload)
		}
		if event.Type == core.EventRunSummary {
			main = event.Payload.(protocol.RunSummary)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if child.ID != "child" || child.AttemptID != "attempt" || child.AttemptSeq != 2 || child.Summary != want {
		t.Fatalf("recorded=%+v", child)
	}
	if main.StopReason != "completed" || main.StepCount != 1 {
		t.Fatalf("parent summary overwritten: %+v", main)
	}
}

func TestNonExecutionSurvivesExistingEventRecordingCodec(t *testing.T) {
	decision := protocol.ToolNonExecution{Schema: 1, ID: "decision", Execution: protocol.ExecutionIdentity{RunID: "run", TaskID: "child", AttemptID: "attempt"}, CallID: "call", Tool: "write", Stage: "governance", Outcome: "blocked", ReasonHash: "hash"}
	rt := New(api.RunnerFunc(func(_ context.Context, _ string, host api.RunHost) (string, error) {
		host.Step(protocol.StepEvent{Action: protocol.StepActionToolBlocked, ToolName: "write", CallID: "call", SubAgentID: "child", SubAgentAttemptID: "attempt", Output: "blocked", NonExecution: decision})
		return "done", nil
	}), api.ServiceGroups{})
	defer testutil.Cleanup(t, rt.Close)
	if err := rt.EnableEventRecording(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	id, err := rt.StartRun(t.Context(), core.Input{Text: "run"})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.WaitRun(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	record, _ := rt.history.Record(id)
	path := record.Path
	var got core.ToolPayload
	if err := recording.WalkRecordedEventFile(path, func(event core.Event) {
		if event.Type == core.EventToolBlocked {
			got = event.Payload.(core.ToolPayload)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if got.NonExecution != decision || got.Evidence.Schema != 0 || got.SubAgentID != "child" || got.AttemptID != "attempt" {
		t.Fatalf("recorded=%+v", got)
	}
}
