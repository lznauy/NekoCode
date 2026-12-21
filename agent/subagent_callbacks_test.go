package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"nekocode/agent/policy"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/session"
	tools "nekocode/tools"
	"nekocode/tools/core"
	tasktool "nekocode/tools/task"
	"nekocode/tools/taskbridge"
)

func admitTestTasks(t *testing.T, r *toolRunner, calls []core.ToolCallItem, callback RunCallback) (func(), blockedCalls, []core.ToolCallItem) {
	batch := filteredCalls{Allowed: calls, AllowedIdx: make([]int, len(calls)), Blocked: make(blockedCalls)}
	for i := range calls {
		batch.AllowedIdx[i] = i
	}
	cleanup := r.admitTasks(t.Context(), &batch, callback)
	return cleanup, batch.Blocked, batch.Allowed
}

func reservationCount(r *toolRunner) int {
	n := 0
	r.reserved.Range(func(_, _ any) bool {
		n++
		return true
	})
	return n
}

func TestSubagentParallelCallbacksKeepAttemptIdentity(t *testing.T) {
	r := newToolRunner(&Agent{})
	cleanup, _, calls := admitTestTasks(t, r, []core.ToolCallItem{{Name: "task", Args: map[string]any{}}}, func(ev protocol.StepEvent) {
		if ev.Action == protocol.StepActionToolPreview && (ev.SubAgentAttemptID != "attempt" || ev.SubAgentAttemptSeq != 1) {
			t.Error("lost attempt identity")
		}
	})
	defer cleanup()
	cb := calls[0].Hooks.Task
	cb.Callback(protocol.StepEvent{Action: protocol.StepActionSubAgentStart, SubAgentAttemptID: "attempt", SubAgentAttemptSeq: 1})
	var workers sync.WaitGroup
	for range 4 {
		workers.Go(func() {
			for range 100 {
				cb.Callback(protocol.StepEvent{Action: protocol.StepActionToolPreview, SubAgentAttemptID: "attempt", SubAgentAttemptSeq: 1})
			}
		})
	}
	workers.Wait()
}

func TestTaskQueueAdmissionAndCallbacksIntegrate(t *testing.T) {
	for _, limit := range []int{0, 1, 12} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			tool := tasktool.NewTaskTool()
			a := New(t.Context(), Config{Tools: tools.New(tool), MaxConcurrentSubagents: limit})
			r := a.toolRunner
			var completed, started atomic.Int32
			tool.Wire(func(ctx context.Context, spec taskbridge.TaskSpec) (*taskbridge.TaskResult, error) {
				cb, _ := taskbridge.TaskCallbackFromCtx(ctx)
				cb(protocol.StepEvent{Action: protocol.StepActionSubAgentStart})
				return &taskbridge.TaskResult{Content: "done"}, nil
			})
			var calls []core.ToolCallItem

			for i := 0; i < 100; i++ {
				calls = append(calls, core.ToolCallItem{ID: fmt.Sprint(i), Name: "task", Args: map[string]any{"profile": "explore", "prompt": "inspect"}})
			}
			cleanup, denied, kept := admitTestTasks(t, r, calls, func(ev protocol.StepEvent) {
				if ev.SubAgentStatus == "completed" {
					completed.Add(1)
				}
				if ev.Action == protocol.StepActionSubAgentStart && ev.SubAgentStatus == "running" {
					started.Add(1)
				}
			})
			if len(denied) != 0 {
				t.Fatal(denied)
			}
			results := a.deps.toolExecutor.ExecuteBatch(t.Context(), kept)
			cleanup()
			for _, result := range results {
				if result.Error != "" {
					t.Fatalf("admitted task failed: %+v", result)
				}
			}
			if completed.Load() != 100 || started.Load() != 100 || reservationCount(r) != 0 {
				t.Fatalf("incomplete queue cleanup: started=%d completed=%d reserved=%d", started.Load(), completed.Load(), reservationCount(r))
			}
		})
	}
}

func TestHundredQueuedTasksReserveNoExecutionSlots(t *testing.T) {
	r := newToolRunner(&Agent{})
	var calls []core.ToolCallItem

	var queued, interrupted int
	for i := 0; i < 100; i++ {
		calls = append(calls, core.ToolCallItem{ID: fmt.Sprint(i), Name: "task", Args: map[string]any{"profile": "explore"}})
	}
	cleanup, denied, kept := admitTestTasks(t, r, calls, func(ev protocol.StepEvent) {
		if ev.SubAgentStatus == "queued" {
			queued++
		}
		if ev.Action == protocol.StepActionSubAgentEnd && ev.SubAgentStatus == "interrupted" {
			interrupted++
		}
	})
	if len(denied) != 0 || len(kept) != 100 || reservationCount(r) != 100 || queued != 100 {
		t.Fatal("queue rejected tasks or occupied execution slots")
	}
	cleanup()
	cleanup()
	if interrupted != 100 || reservationCount(r) != 0 {
		t.Fatal("queue cancellation leaked identities or duplicated terminal events")
	}
}

func TestResumeCallbackRejectsDuplicateAndPreservesStateOnFailure(t *testing.T) {
	for _, started := range []bool{false, true} {
		r := newToolRunner(&Agent{})
		var events []protocol.StepEvent
		cleanup, denied, calls := admitTestTasks(t, r, []core.ToolCallItem{
			{Name: "task", Args: map[string]any{"resume_id": "saved", "profile": "explore"}},
			{Name: "task", Args: map[string]any{"resume_id": "saved", "profile": "explore"}},
		}, func(ev protocol.StepEvent) { events = append(events, ev) })
		if len(calls) != 1 || denied[1].Error == "" || reservationCount(r) != 1 || len(events) != 1 || events[0].SubAgentStatus != "queued" {
			t.Fatal("duplicate resume reserved twice")
		}
		cb := calls[0].Hooks.Task
		events = nil
		if cb.ID != "saved" {
			t.Fatal("resume identity changed")
		}
		if started {
			if err := cb.Begin(t.Context()); err != nil {
				t.Fatal(err)
			}
			cb.Callback(protocol.StepEvent{Action: protocol.StepActionSubAgentStart})
		}
		cb.Callback(protocol.StepEvent{Action: protocol.StepActionSubAgentEnd, SubAgentStatus: "failed"})
		cleanup()
		if reservationCount(r) != 0 {
			t.Fatal("resume leaked reservation")
		}
		want := 1
		if started {
			want = 2
		}
		if len(events) != want {
			t.Fatalf("started=%v events=%+v", started, events)
		}
		if !started && events[0].SubAgentStatus != "not_started" {
			t.Fatal("rejected resume changed saved status")
		}
	}
}

func TestSubagentCallbackLifecycle(t *testing.T) {
	for _, mode := range []string{"resolved", "legacy", "validation_error"} {
		t.Run(mode, func(t *testing.T) {
			r := newToolRunner(&Agent{})
			var events []protocol.StepEvent
			cleanup, denied, calls := admitTestTasks(t, r, []core.ToolCallItem{{
				Name: "task", Args: map[string]any{"profile": "reviewer"},
			}}, func(ev protocol.StepEvent) { events = append(events, ev) })
			if len(denied) != 0 || len(calls) != 1 || len(events) != 1 || events[0].SubAgentStatus != "queued" {
				t.Fatal("expected a reservation without premature start", denied, events)
			}
			delegated := calls[0].Hooks.Task
			events = nil
			if err := delegated.Begin(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := delegated.Begin(t.Context()); err == nil {
				t.Fatal("duplicate admission succeeded")
			}
			cb := delegated.Callback
			wantProfile := "reviewer"
			if mode == "resolved" {
				wantProfile = "demo/reviewer"
				start := protocol.StepEvent{Action: protocol.StepActionSubAgentStart, SubAgentProfile: wantProfile, SubAgentAttemptID: "attempt-1", SubAgentAttemptSeq: 3}
				cb(start)
				cb(start) // Duplicate starts must not replace the running record.
			}
			if mode != "validation_error" {
				cb(protocol.StepEvent{Action: protocol.StepActionExecuteTool, ToolName: "read"})
			}
			cleanup()
			wantCount := 3
			if mode == "validation_error" {
				wantCount = 2
			}
			if len(events) != wantCount || events[0].Action != protocol.StepActionSubAgentStart || events[len(events)-1].Action != protocol.StepActionSubAgentEnd {
				t.Fatalf("unpaired lifecycle: %+v", events)
			}
			if events[0].SubAgentProfile != wantProfile || events[0].SubAgentID == "" {
				t.Fatalf("incorrect start metadata: %+v", events[0])
			}
			if delegated.ID != events[0].SubAgentID {
				t.Fatal("delegated interaction identity differs from event identity")
			}
			for _, ev := range events {
				if ev.SubAgentID != events[0].SubAgentID {
					t.Fatal("subagent ID changed")
				}
				if mode == "resolved" && (ev.SubAgentAttemptID != "attempt-1" || ev.SubAgentAttemptSeq != 3) {
					t.Fatalf("attempt identity changed across callbacks: %+v", ev)
				}
			}
		})
	}
}

func TestSubagentEndReleasesIdentityBeforeBatchCleanup(t *testing.T) {
	r := newToolRunner(&Agent{})
	var events []protocol.StepEvent
	cleanup, _, calls := admitTestTasks(t, r, []core.ToolCallItem{
		{Name: "task", Args: map[string]any{"profile": "explore", "prompt": "first"}},
		{Name: "task", Args: map[string]any{"profile": "coder", "prompt": "second"}},
	}, func(ev protocol.StepEvent) { events = append(events, ev) })
	first := calls[0].Hooks.Task
	for _, call := range calls {
		if err := call.Hooks.Task.Begin(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	events = nil
	first.Callback(protocol.StepEvent{Action: protocol.StepActionSubAgentEnd, SubAgentStatus: "completed"})
	if reservationCount(r) != 1 {
		t.Fatalf("finished task held its identity: %d", reservationCount(r))
	}
	if len(events) != 2 || events[1].SubAgentStatus != "completed" || events[0].SubAgentPrompt != "first" {
		t.Fatalf("bad lifecycle: %+v", events)
	}
	cleanup()
	if reservationCount(r) != 0 || len(events) != 4 {
		t.Fatalf("cleanup duplicated lifecycle: reserved=%d events=%+v", reservationCount(r), events)
	}
}

func TestInvalidTaskDoesNotLeakCallbackIntoSession(t *testing.T) {
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"missing profile", map[string]any{"prompt": "inspect"}},
		{"missing prompt", map[string]any{"profile": "explore"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestAgent()
			calls := []core.ToolCallItem{{ID: "invalid", Name: "task", Args: tc.args}}
			cleanup, _, prepared := admitTestTasks(t, a.toolRunner, calls, nil)
			defer cleanup()
			tool := tasktool.NewTaskTool()
			tool.Wire(func(context.Context, taskbridge.TaskSpec) (*taskbridge.TaskResult, error) {
				t.Fatal("invalid task reached runner")
				return nil, nil
			})
			_, err := tool.Execute(prepared[0].Hooks.WithContext(t.Context()), prepared[0].Args)
			if err == nil || !strings.Contains(err.Error(), strings.TrimPrefix(tc.name, "missing ")) {
				t.Fatalf("validation error = %v", err)
			}
			a.toolRunner.recordToolResults(calls, nil, []core.ToolCallResult{{ID: "invalid", Name: "task", Error: err.Error()}})
			if _, err := json.Marshal(&session.Snapshot{Ledger: a.deps.gov.Snapshot()}); err != nil {
				t.Fatalf("failed task made session unpersistable: %v", err)
			}
			if _, exists := calls[0].Args["_sub_callback"]; exists {
				t.Fatal("runtime callback leaked into original arguments")
			}
		})
	}
}

func TestFinishedTaskRejectsLateCallbacksAndAdmission(t *testing.T) {
	r := newToolRunner(&Agent{})
	var events []protocol.StepEvent
	cleanup, _, calls := admitTestTasks(t, r, []core.ToolCallItem{{Name: "task"}}, func(ev protocol.StepEvent) { events = append(events, ev) })
	cleanup()
	cb := calls[0].Hooks.Task
	cb.Callback(protocol.StepEvent{Action: protocol.StepActionToolPreview})
	if err := cb.Begin(t.Context()); err == nil || reservationCount(r) != 0 || len(events) != 2 || events[1].SubAgentStatus != "interrupted" {
		t.Fatalf("late admission err=%v reserved=%d events=%d", err, reservationCount(r), len(events))
	}
}

func TestDuplicateStartCannotReplaceAttempt(t *testing.T) {
	r := newToolRunner(&Agent{})
	var end protocol.StepEvent
	cleanup, _, calls := admitTestTasks(t, r, []core.ToolCallItem{{Name: "task"}}, func(ev protocol.StepEvent) {
		if ev.Action == protocol.StepActionSubAgentEnd {
			end = ev
		}
	})
	cb := calls[0].Hooks.Task
	if err := cb.Begin(t.Context()); err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"first", "other"} {
		cb.Callback(protocol.StepEvent{Action: protocol.StepActionSubAgentStart, SubAgentAttemptID: id, SubAgentAttemptSeq: i + 1})
	}
	cleanup()
	if end.SubAgentAttemptID != "first" || end.SubAgentAttemptSeq != 1 {
		t.Fatalf("ended attempt %q seq %d", end.SubAgentAttemptID, end.SubAgentAttemptSeq)
	}
}

func TestMixedBatchKeepsCallPositionsAfterTaskAdmission(t *testing.T) {
	a := newTestAgent()
	a.deps.toolRegistry.Register(tasktool.NewTaskTool())
	a.deps.toolRegistry.Register(&todoReminderTool{})
	testutil.Check(t, a.deps.gov.Register(policy.Hook{Name: "deny-first", Point: policy.PreToolUse, Run: func(_ context.Context, s policy.State) (*policy.Result, error) {
		if s.Facts().Tool.Name == "blocked" {
			return &policy.Result{Decision: &policy.Decision{Action: policy.Reject, Reason: "blocked by fixture"}}, nil
		}
		return nil, nil
	}}))
	busy := a.toolRunner.reserveTask(map[string]any{"resume_id": "busy"}, nil)
	if busy == nil {
		t.Fatal("failed to reserve")
	}
	defer busy.Finish("interrupted")
	calls := []core.ToolCallItem{
		{ID: "first", Name: "blocked"},
		{ID: "before", Name: "inspect"},
		{ID: "duplicate", Name: "task", Args: map[string]any{"resume_id": "busy"}},
		{ID: "after", Name: "inspect"},
	}
	blocked := map[string]string{}
	filtered, results, _ := a.toolRunner.dispatchToolCalls(t.Context(), calls, func(ev protocol.StepEvent) {
		if ev.Action == protocol.StepActionToolBlocked {
			blocked[ev.CallID] = ev.NonExecution.ID
		}
	})
	if len(filtered.AllowedIdx) != 2 || filtered.AllowedIdx[0] != 1 || filtered.AllowedIdx[1] != 3 {
		t.Fatal(filtered.AllowedIdx)
	}
	for i, stage := range []string{"governance", "", "task_admission", ""} {
		result := results[i]
		if result.ID != calls[i].ID || result.NonExecution.Stage != stage || (stage != "" && (blocked[result.ID] == "" || result.NonExecution.ID != blocked[result.ID])) {
			t.Fatalf("result %d id=%s stage=%s", i, result.ID, result.NonExecution.Stage)
		}
	}
}

func TestTaskFinishRacingAdmissionReleasesReservation(t *testing.T) {
	r := newToolRunner(&Agent{})
	for range 100 {
		task := r.reserveTask(map[string]any{"resume_id": "same"}, nil)
		if task == nil {
			t.Fatal("previous attempt retained reservation")
		}
		var wg sync.WaitGroup
		wg.Go(func() { _ = task.Begin(t.Context()) })
		wg.Go(func() { task.Finish("interrupted") })
		wg.Wait()
		if reservationCount(r) != 0 {
			t.Fatal("finished attempt still holds its identity")
		}
	}
}

func TestTaskObservationSurvivesDeliveryAndTranscript(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	a := newTestAgent()
	tool := tasktool.NewTaskTool()
	a.deps.toolRegistry.Register(tool)
	tool.Wire(func(ctx context.Context, _ taskbridge.TaskSpec) (*taskbridge.TaskResult, error) {
		notify, _ := taskbridge.TaskCallbackFromCtx(ctx)
		notify(protocol.StepEvent{Action: protocol.StepActionSubAgentStart, SubAgentAttemptID: "second", SubAgentAttemptSeq: 2})
		return &taskbridge.TaskResult{ID: taskbridge.TaskIDFromCtx(ctx), Status: taskbridge.TaskStatusPartial, Content: "progress"}, nil
	})
	call := core.ToolCallItem{ID: "parent-call", Name: "task", Args: map[string]any{"resume_id": "child", "prompt": "continue", "profile": "explore"}}
	var event protocol.StepEvent
	a.toolRunner.executeAndFeedback([]core.ToolCallItem{call}, "", func(ev protocol.StepEvent) {
		if ev.Action == protocol.StepActionExecuteTool {
			event = ev
		}
	})
	want := protocol.TaskObservation{ID: "child", AttemptID: "second", AttemptSeq: 2, Status: "partial"}
	if event.Evidence.Task != want || event.SubAgentID != "" || event.IsError || len(event.Evidence.Executions) != 1 {
		t.Fatalf("wrong parent call evidence: %+v", event)
	}
	_, tail, _ := a.deps.ctxMgr.TranscriptTail()
	if len(tail) == 0 {
		t.Fatal("missing tool transcript")
	}
	cwd := t.TempDir()
	store := session.New(cwd)
	snapshot := store.Current()
	snapshot.Transcript = tail
	testutil.Check(t, store.Save(snapshot))
	loaded, err := session.New(cwd).Load(snapshot.ID)
	testutil.Check(t, err)
	if len(loaded.Transcript) != len(tail) {
		t.Fatal("saved tool transcript lost messages")
	}
	msg := loaded.Transcript[len(tail)-1]
	if msg.ToolEvidence.Task != want || msg.Content != "[Subagent returned a partial result]\n[Subagent ID: child]\nprogress" || msg.ToolCallID != call.ID {
		t.Fatalf("wrong saved result: %+v", msg)
	}
}

func TestUnadmittedNewTaskDoesNotRecordPhantomSubtaskID(t *testing.T) {
	r := newToolRunner(&Agent{})
	task := r.reserveTask(map[string]any{"prompt": "missing profile"}, nil)
	if task == nil {
		t.Fatal("expected reservation")
	}
	obs := task.Finish("failed")
	if obs.ID != "" || obs.Status != "not_started" {
		t.Fatalf("unadmitted new task recorded phantom subtask ID: %+v", obs)
	}
}
