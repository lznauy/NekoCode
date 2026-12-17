package runstore

import (
	"fmt"
	"testing"
	"time"

	"nekocode/runtime/internal/core"
)

func TestSettledBackgroundRunsReleaseHistoryCache(t *testing.T) {
	for _, prefix := range []string{"task_", "task_scope_"} {
		t.Run(prefix, func(t *testing.T) {
			store := NewRunStore(2)
			for i := range 5 {
				id := fmt.Sprint(i)
				run := core.RunID(prefix + id)
				event := core.Event{RunID: run, Type: core.EventSubAgentEnded, Time: time.Now(), Payload: core.SubAgentPayload{ID: id, AttemptID: "attempt", Status: "completed"}}
				store.Record(event)
			}
			got := store.LiveEntries()
			if len(got) != 2 {
				t.Fatalf("completed worker cache: %+v", got)
			}
			for _, id := range []string{"3", "4"} {
				run, ok := store.Lookup(core.RunID(prefix + id))
				if !ok || run.Status != core.RunDone || run.FinishedAt == nil {
					t.Fatalf("worker %s: %+v", id, run)
				}
			}
		})
	}
}

func TestResumedBackgroundRunTracksLatestAttempt(t *testing.T) {
	store := NewRunStore(1)
	now := time.Now()
	emit := func(kind core.EventType, attempt, status string, want core.RunStatus) {
		t.Helper()
		now = now.Add(time.Second)
		store.Record(core.Event{RunID: "task_worker", Type: kind, Time: now, Payload: core.SubAgentPayload{ID: "worker", SessionID: "session", AttemptID: attempt, Status: status}})
		got, ok := store.Lookup("task_worker")
		if !ok || got.Status != want || (got.FinishedAt == nil) != (want == core.RunRunning) || got.SessionID != "session" {
			t.Fatalf("after %s (%s): %+v", status, attempt, got)
		}
	}
	emit(core.EventSubAgentEnded, "first", "failed", core.RunFailed)
	emit(core.EventSubAgentStarted, "", "queued", core.RunRunning)
	emit(core.EventSubAgentEnded, "first", "failed", core.RunRunning)
	emit(core.EventSubAgentEnded, "second", "interrupted", core.RunCancelled)
}

func TestResumedBackgroundRunDoesNotReuseInterruptedTool(t *testing.T) {
	store := NewRunStore(1)
	now := time.Now()
	emit := func(kind core.EventType, payload any) {
		now = now.Add(time.Second)
		store.Record(core.Event{RunID: "task_worker", Type: kind, Payload: payload, Time: now})
	}
	first := core.SubAgentPayload{ID: "worker", AttemptID: "first", Status: "running"}
	emit(core.EventSubAgentStarted, first)
	call := core.ToolPayload{SubAgentID: "worker", ToolName: "read", CallID: "call", AttemptID: "first"}
	emit(core.EventToolStarted, call)
	first.Status = "interrupted"
	emit(core.EventSubAgentEnded, first)
	interruptedAt := now

	second := core.SubAgentPayload{ID: "worker", AttemptID: "second", Status: "running"}
	emit(core.EventSubAgentStarted, second)
	// A completion can be the first available event for a resumed tool call.
	call.AttemptID, call.Output = "second", "result"
	emit(core.EventToolCompleted, call)
	second.Status = "completed"
	emit(core.EventSubAgentEnded, second)
	run, ok := store.Lookup("task_worker")
	if !ok || run.Status != core.RunDone || len(run.Tools) != 2 {
		t.Fatalf("resumed run = %+v", run)
	}
	old, resumed := run.Tools[0], run.Tools[1]
	if old.Status != core.ToolInterrupted || old.FinishedAt == nil || !old.FinishedAt.Equal(interruptedAt) ||
		resumed.Status != core.ToolDone || resumed.Output != "result" {
		t.Fatalf("tools across attempts = %+v", run.Tools)
	}
}

func TestRepeatedRejectedResumeEndsActivePlaceholder(t *testing.T) {
	store := NewRunStore(0)
	for range 2 {
		store.Record(core.Event{RunID: "run", Type: core.EventSubAgentStarted, Payload: core.SubAgentPayload{ID: "saved", SessionID: "parent", Status: "queued"}, Time: time.Now()})
		store.Record(core.Event{RunID: "run", Type: core.EventSubAgentEnded, Payload: core.SubAgentPayload{ID: "saved", Status: "not_started"}, Time: time.Now()})
	}
	for _, agent := range store.Subagents("parent", nil) {
		if agent.Active || agent.Status != "not_started" {
			t.Fatalf("rejected resume left a queued task: %+v", agent)
		}
	}
}

func TestQueuedTasksStayQueuedAcrossWaitEventsAndEndWithParent(t *testing.T) {
	store := NewRunStore(0)
	store.Record(core.Event{RunID: "run", Type: core.EventSubAgentStarted, Payload: core.SubAgentPayload{ID: "queued", SessionID: "parent", Status: "queued"}, Time: time.Now()})
	store.Record(core.Event{RunID: "run", Type: core.EventApprovalRequested, Payload: core.ApprovalView{ID: "main-approval", Status: core.ApprovalPending}, Time: time.Now()})
	agents := store.Subagents("parent", nil)
	if len(agents) != 1 || agents[0].Status != "queued" {
		t.Fatalf("queue became running: %+v", agents)
	}
	store.Record(core.Event{RunID: "run", Type: core.EventRunCancelled, Time: time.Now()})
	agents = store.Subagents("parent", nil)
	if agents[0].Active || agents[0].Status != "interrupted" {
		t.Fatalf("cancel left queued task live: %+v", agents)
	}
}

func TestAttemptsBindQueuedPlaceholderAndIgnoreLateOldEvents(t *testing.T) {
	store := NewRunStore(0)
	now := time.Now()
	emit := func(kind core.EventType, payload core.SubAgentPayload) {
		store.Record(core.Event{RunID: "run", Type: kind, Payload: payload, Time: now})
	}
	emit(core.EventSubAgentStarted, core.SubAgentPayload{ID: "child", SessionID: "parent", Status: "queued"})
	emit(core.EventSubAgentStarted, core.SubAgentPayload{ID: "child", SessionID: "parent", AttemptID: "first", AttemptSeq: 1, Status: "running"})
	emit(core.EventSubAgentEnded, core.SubAgentPayload{ID: "child", AttemptID: "first", AttemptSeq: 1, Status: "completed"})
	emit(core.EventSubAgentStarted, core.SubAgentPayload{ID: "child", SessionID: "parent", Status: "queued"})
	emit(core.EventSubAgentStarted, core.SubAgentPayload{ID: "child", SessionID: "parent", AttemptID: "second", AttemptSeq: 2, Status: "running"})
	emit(core.EventSubAgentEnded, core.SubAgentPayload{ID: "child", AttemptID: "first", AttemptSeq: 1, Status: "failed"})
	emit(core.EventSubAgentUpdated, core.SubAgentPayload{ID: "child", AttemptID: "second", AttemptSeq: 2, Status: "running", Phase: "testing"})
	agents := store.Subagents("parent", nil)
	if len(agents) != 2 {
		t.Fatalf("queued placeholders were not bound: %+v", agents)
	}
	for _, agent := range agents {
		switch agent.AttemptID {
		case "first":
			if agent.Status != "failed" {
				t.Fatalf("late old end applied to wrong state: %+v", agent)
			}
		case "second":
			if agent.Status != "running" || agent.Phase != "testing" {
				t.Fatalf("new attempt polluted: %+v", agent)
			}
		default:
			t.Fatalf("unexpected phantom attempt: %+v", agent)
		}
	}
}

func TestSubagentsTrackIndependentWaitsAndKeepParentWaiting(t *testing.T) {
	store := NewRunStore(0)
	now := time.Now()
	emit := func(kind core.EventType, payload any) {
		store.Record(core.Event{RunID: "run", Type: kind, Payload: payload, Time: now})
	}
	for _, id := range []string{"a", "b"} {
		emit(core.EventSubAgentStarted, core.SubAgentPayload{ID: id, SessionID: "parent", Profile: "explore"})
	}
	emit(core.EventApprovalRequested, core.ApprovalView{ID: "approve-a", SubAgentID: "a", Status: core.ApprovalPending})
	emit(core.EventQuestionRequested, core.QuestionView{ID: "ask-b", SubAgentID: "b", Status: core.QuestionPending})
	check := func(a, b string, parent core.RunStatus) {
		t.Helper()
		snapshot, _ := store.Lookup("run")
		if snapshot.Status != parent || snapshot.SubAgents[0].Status != a || snapshot.SubAgents[1].Status != b {
			t.Fatalf("parent=%s agents=%+v", snapshot.Status, snapshot.SubAgents)
		}
	}
	check("waiting_approval", "waiting_question", core.RunWaitingApproval)
	emit(core.EventApprovalResolved, core.ApprovalView{ID: "approve-a", SubAgentID: "a", Status: core.ApprovalApproved})
	check("running", "waiting_question", core.RunWaitingQuestion)
	// A phase update cannot erase an outstanding question.
	emit(core.EventSubAgentUpdated, core.SubAgentPayload{ID: "b", Status: "running", Phase: "Waiting"})
	check("running", "waiting_question", core.RunWaitingQuestion)
	emit(core.EventQuestionResolved, core.QuestionView{ID: "ask-b", SubAgentID: "b", Status: core.QuestionAnswered})
	check("running", "running", core.RunRunning)
	emit(core.EventSubAgentEnded, core.SubAgentPayload{ID: "a", Status: "completed"})
	emit(core.EventSubAgentUpdated, core.SubAgentPayload{ID: "a", Status: "running", Phase: "late"})
	check("completed", "running", core.RunRunning)
	if agents := store.Subagents("other", nil); len(agents) != 0 {
		t.Fatal("cross-session task leak")
	}
}

func TestParentEndInterruptsUnfinishedChildren(t *testing.T) {
	store := NewRunStore(0)
	store.Record(core.Event{RunID: "run", Type: core.EventSubAgentStarted, Payload: core.SubAgentPayload{ID: "child", SessionID: "parent"}, Time: time.Now()})
	store.Record(core.Event{RunID: "run", Type: core.EventRunCancelled, Time: time.Now()})
	agents := store.Subagents("parent", nil)
	if len(agents) != 1 || agents[0].Active || agents[0].Status != "interrupted" {
		t.Fatalf("orphan live task: %+v", agents)
	}
}

func TestLateWaitRequestDoesNotReopenCompletedRun(t *testing.T) {
	for _, kind := range []core.EventType{core.EventApprovalRequested, core.EventQuestionRequested} {
		store := NewRunStore(0)
		store.Record(core.Event{RunID: "run", Type: core.EventRunDone, Time: time.Now()})
		var payload any = core.ApprovalView{ID: "late", Status: core.ApprovalPending}
		if kind == core.EventQuestionRequested {
			payload = core.QuestionView{ID: "late", Status: core.QuestionPending}
		}
		store.Record(core.Event{RunID: "run", Type: kind, Payload: payload, Time: time.Now()})
		snapshot, _ := store.Lookup("run")
		if snapshot.Status != core.RunDone {
			t.Fatalf("%s reopened completed run: %s", kind, snapshot.Status)
		}
	}
}

func TestDelayedToolResultDoesNotFinishResumedAttemptCall(t *testing.T) {
	store := NewRunStore(1)
	emit := func(kind core.EventType, attempt, body string) {
		store.Record(core.Event{RunID: "task_child", Type: kind, Time: time.Now(), Payload: core.ToolPayload{
			SubAgentID: "child", ToolName: "read", CallID: "call", AttemptID: attempt, Preview: body, Output: body,
		}})
	}
	emit(core.EventToolStarted, "first", "")
	emit(core.EventToolStarted, "second", "")
	emit(core.EventToolPreview, "first", "old preview")
	emit(core.EventToolCompleted, "first", "old result")
	emit(core.EventToolCompleted, "second", "new result")
	run, _ := store.Lookup("task_child")
	if len(run.Tools) != 2 || run.Tools[0].Preview != "old preview" || run.Tools[0].Output != "old result" || run.Tools[1].Output != "new result" {
		t.Fatalf("callbacks combined two attempts: %+v", run.Tools)
	}
}

func TestBackgroundAttemptsStayWithOwningSession(t *testing.T) {
	store := NewRunStore(1)
	emit := func(session, attempt, status string, kind core.EventType) {
		store.Record(core.Event{RunID: "task_worker", SessionID: session, Time: time.Now(), Type: kind,
			Payload: core.SubAgentPayload{ID: "worker", AttemptID: attempt, Status: status}})
	}
	emit("first", "", "queued", core.EventSubAgentStarted)
	emit("second", "", "queued", core.EventSubAgentStarted)
	emit("first", "attempt", "running", core.EventSubAgentStarted)
	emit("second", "attempt", "running", core.EventSubAgentStarted)
	tool := func(session string, kind core.EventType, output string) {
		store.Record(core.Event{RunID: "task_worker", SessionID: session, Time: time.Now(), Type: kind,
			Payload: core.ToolPayload{SubAgentID: "worker", AttemptID: "attempt", CallID: "call", ToolName: "read", Output: output}})
	}
	tool("first", core.EventToolStarted, "")
	tool("second", core.EventToolStarted, "")
	tool("first", core.EventToolCompleted, "first output")
	tool("first", core.EventToolStarted, "")
	emit("second", "attempt", "completed", core.EventSubAgentEnded)
	if first := store.Subagents("first", nil); len(first) != 1 || !first[0].Active {
		t.Fatalf("finishing the second session interrupted the first: %+v", first)
	}
	store.Record(core.Event{RunID: "other", Time: time.Now(), Type: core.EventRunDone})
	tool("first", core.EventToolCompleted, "later output")
	tool("first", core.EventToolStarted, "")
	emit("first", "attempt", "failed", core.EventSubAgentEnded)
	run, _ := store.Lookup("task_worker")
	if len(run.Tools) != 4 || run.Tools[3].Status != core.ToolInterrupted || run.Tools[0].Output != "first output" || run.Tools[1].Status != core.ToolInterrupted || run.Tools[2].Output != "later output" {
		t.Errorf("tool results crossed sessions: %+v", run.Tools)
	}
	for session, status := range map[string]string{"first": "failed", "second": "completed"} {
		views := store.Subagents(session, nil)
		if len(views) != 1 || views[0].Status != status || views[0].AttemptID != "attempt" {
			t.Errorf("session %s: %+v", session, views)
		}
	}
	if run.SessionID != "second" || run.Status != core.RunDone {
		t.Fatalf("late event changed current run: %+v", run)
	}
}

func TestLateAttemptEndInterruptsOnlyItsPendingTools(t *testing.T) {
	store := NewRunStore(0)
	emit := func(kind core.EventType, p any) {
		store.Record(core.Event{RunID: "task_child", SessionID: "session", Type: kind, Time: time.Now(), Payload: p})
	}
	for _, attempt := range []string{"first", "second"} {
		emit(core.EventSubAgentStarted, core.SubAgentPayload{ID: "child", AttemptID: attempt, Status: "running"})
		emit(core.EventToolStarted, core.ToolPayload{SubAgentID: "child", AttemptID: attempt, CallID: "call", ToolName: "read"})
	}
	emit(core.EventSubAgentEnded, core.SubAgentPayload{ID: "child", AttemptID: "first", Status: "interrupted"})
	run, _ := store.Lookup("task_child")
	if run.Status != core.RunRunning || run.Tools[0].Status != core.ToolInterrupted || run.Tools[1].Status != core.ToolRunning {
		t.Fatalf("late end: run=%v tools=%+v", run.Status, run.Tools)
	}
}

func TestReplayedBackgroundStartKeepsFinishedAttempt(t *testing.T) {
	store := NewRunStore(0)
	start := core.Event{RunID: "task_child", SessionID: "parent", Type: core.EventSubAgentStarted,
		Time: time.Now(), Payload: core.SubAgentPayload{ID: "child", AttemptID: "one", Status: "running"}}
	end := start
	end.Time = start.Time.Add(time.Second)
	end.Type = core.EventSubAgentEnded
	end.Payload = core.SubAgentPayload{ID: "child", AttemptID: "one", Status: "completed"}
	store.Record(start)
	store.Record(end)
	store.Record(start)
	snapshot, _ := store.Lookup(start.RunID)
	if snapshot.Status != core.RunDone || len(snapshot.SubAgents) != 1 || snapshot.SubAgents[0].Active ||
		snapshot.SubAgents[0].FinishedAt == nil || !snapshot.SubAgents[0].FinishedAt.Equal(end.Time) {
		t.Fatalf("replayed start reopened finished attempt: %+v", snapshot)
	}
	start.Time = end.Time.Add(time.Second)
	start.Payload = core.SubAgentPayload{ID: "child", AttemptID: "two", Status: "running"}
	store.Record(start)
	snapshot, _ = store.Lookup(start.RunID)
	if snapshot.Status != core.RunRunning || len(snapshot.SubAgents) != 2 || !snapshot.SubAgents[1].Active {
		t.Fatalf("new attempt failed to start: %+v", snapshot)
	}
}

func TestQueuedSubagentTracksActualAttemptStart(t *testing.T) {
	for _, attempt := range []core.SubAgentPayload{
		{Status: "running", AttemptID: "first", AttemptSeq: 1},
		{Status: "running"}, // Runners without an attempt ID still publish a start.
	} {
		store := NewRunStore(0)
		queued := time.Unix(100, 0)
		started := queued.Add(time.Minute)
		emit := func(at time.Time, payload core.SubAgentPayload) {
			payload.ID, payload.SessionID = "child", "parent"
			store.Record(core.Event{RunID: "run", Type: core.EventSubAgentStarted, Time: at, Payload: payload})
		}
		emit(queued, core.SubAgentPayload{Status: "queued"})
		emit(started, attempt)
		emit(started.Add(time.Second), attempt)
		agents := store.Subagents("parent", nil)
		if len(agents) != 1 || !agents[0].StartedAt.Equal(started) {
			t.Errorf("attempt %q after queue and repeated start = %+v, want start %v", attempt.AttemptID, agents, started)
		}
	}
}

func TestSessionScopedWaitsForSameBackgroundTask(t *testing.T) {
	s := NewRunStore(1)
	emit := func(session string, kind core.EventType, payload any) {
		s.Record(core.Event{RunID: "task_worker", SessionID: session, Time: time.Now(), Type: kind, Payload: payload})
	}
	for _, session := range []string{"a", "b"} {
		emit(session, core.EventSubAgentStarted, core.SubAgentPayload{ID: "worker", AttemptID: "attempt", Status: "running"})
	}
	emit("a", core.EventApprovalRequested, core.ApprovalView{ID: "approve", SubAgentID: "worker", Status: core.ApprovalPending})
	emit("b", core.EventQuestionRequested, core.QuestionView{ID: "ask", SubAgentID: "worker", Status: core.QuestionPending})
	check := func(a, b string, parent core.RunStatus) {
		t.Helper()
		run, _ := s.Lookup("task_worker")
		if run.SubAgents[0].Status != a || run.SubAgents[1].Status != b || run.Status != parent {
			t.Errorf("waits: %s/%s, parent %s; want %s/%s, parent %s", run.SubAgents[0].Status, run.SubAgents[1].Status, run.Status, a, b, parent)
		}
	}
	check("waiting_approval", "waiting_question", core.RunWaitingQuestion)
	emit("b", core.EventQuestionResolved, core.QuestionView{ID: "ask", SubAgentID: "worker", Status: core.QuestionAnswered})
	check("waiting_approval", "running", core.RunRunning)
}

func TestQueuedBackgroundRunIgnoresPriorAttemptWaits(t *testing.T) {
	for _, kind := range []core.EventType{core.EventApprovalRequested, core.EventQuestionRequested} {
		store := NewRunStore(1)
		emit := func(event core.EventType, payload any) {
			store.Record(core.Event{RunID: "task_worker", SessionID: "session", Time: time.Now(), Type: event, Payload: payload})
		}
		first := core.SubAgentPayload{ID: "worker", AttemptID: "first", AttemptSeq: 1, Status: "running"}
		emit(core.EventSubAgentStarted, first)
		first.Status = "interrupted"
		emit(core.EventSubAgentEnded, first)
		emit(core.EventSubAgentStarted, core.SubAgentPayload{ID: "worker", Status: "queued"})
		if kind == core.EventApprovalRequested {
			emit(kind, core.ApprovalView{ID: "old", SubAgentID: "worker", AttemptID: "first", Status: core.ApprovalPending})
		} else {
			emit(kind, core.QuestionView{ID: "old", SubAgentID: "worker", AttemptID: "first", Status: core.QuestionPending})
		}
		run, _ := store.Lookup("task_worker")
		if run.Status != core.RunRunning {
			t.Errorf("late %s marked queued submission %s", kind, run.Status)
		}
	}
}

func TestDependencyWaitBindsOneAttempt(t *testing.T) {
	s := NewRunStore(0)
	id := core.TaskRunID("worker")
	emit := func(second int64, kind core.EventType, p any) {
		s.Record(core.Event{RunID: id, SessionID: "parent", Type: kind, Time: time.Unix(second, 0), Payload: p})
	}
	check := func(status string, start int64) {
		t.Helper()
		view, _ := s.Lookup(id)
		if len(view.SubAgents) != 1 || view.SubAgents[0].Status != status || !view.SubAgents[0].StartedAt.Equal(time.Unix(start, 0)) {
			t.Errorf("want single %s child started at %d, got %+v", status, start, view.SubAgents)
		}
	}
	emit(1, core.EventSubAgentStarted, core.SubAgentPayload{ID: "worker", Status: "waiting_dependencies"})
	check("waiting_dependencies", 1)
	emit(2, core.EventApprovalRequested, core.ApprovalView{ID: "old", SubAgentID: "worker", AttemptID: "prior", Status: core.ApprovalPending})
	check("waiting_dependencies", 1)
	emit(3, core.EventSubAgentUpdated, core.SubAgentPayload{ID: "worker", Status: "queued"})
	check("queued", 1)
	emit(4, core.EventSubAgentStarted, core.SubAgentPayload{ID: "worker", AttemptID: "fresh", AttemptSeq: 2})
	check("running", 4)
	// Notifications published outside the scheduler lock may reach replay late.
	emit(5, core.EventSubAgentUpdated, core.SubAgentPayload{ID: "worker", Status: "queued"})
	check("running", 4)
	emit(6, core.EventSubAgentEnded, core.SubAgentPayload{ID: "worker", AttemptID: "fresh", AttemptSeq: 2, Status: "completed"})
	check("completed", 4)
	emit(7, core.EventSubAgentUpdated, core.SubAgentPayload{ID: "worker", Status: "queued"})
	check("completed", 4)
	if run, _ := s.Lookup(id); run.Status != core.RunDone {
		t.Errorf("late queue notification reopened %s", run.Status)
	}
}

func TestEarlierAttemptArrivingWithoutStartKeepsCurrentTask(t *testing.T) {
	for _, current := range []string{"running", "queued", "completed"} {
		t.Run(current, func(t *testing.T) {
			store := NewRunStore(1)
			id := core.TaskRunID("child")
			emit := func(kind core.EventType, p any) {
				store.Record(core.Event{RunID: id, SessionID: "s", Type: kind, Time: time.Now(), Payload: p})
			}
			startTool := func(attempt string) {
				emit(core.EventToolStarted, core.ToolPayload{SubAgentID: "child", AttemptID: attempt, CallID: "call", ToolName: "read"})
			}
			active := core.SubAgentPayload{ID: "child", AttemptID: "second", AttemptSeq: 2}
			emit(core.EventSubAgentStarted, active)
			startTool(active.AttemptID)
			if current != "running" {
				active.Status = "completed"
				emit(core.EventSubAgentEnded, active)
			}
			if current == "queued" {
				emit(core.EventSubAgentStarted, core.SubAgentPayload{ID: "child", Status: "queued"})
			}
			before, _ := store.Lookup(id)
			old := core.SubAgentPayload{ID: "child", AttemptID: "first", AttemptSeq: 1}
			if current == "queued" {
				emit(core.EventSubAgentUpdated, old)
				emit(core.EventSubAgentStarted, old)
				if got, _ := store.Lookup(id); got.ListEntry().Task != before.ListEntry().Task || len(got.SubAgents) != len(before.SubAgents) {
					t.Fatalf("old start took the resume receipt: %+v", got.SubAgents)
				}
			}
			startTool("first")
			old.Status = "failed"
			emit(core.EventSubAgentEnded, old)
			after, _ := store.Lookup(id)
			if after.Status != before.Status || after.ListEntry().Task != before.ListEntry().Task || after.Tools[0].Status != before.Tools[0].Status || after.Tools[1].Status != core.ToolInterrupted {
				t.Errorf("late end changed %s into %s, task %v, tools %v", current, after.Status, after.ListEntry().Task, after.Tools)
			}
			if len(after.SubAgents) != len(before.SubAgents)+1 || after.SubAgents[0].Status != "failed" || after.SubAgents[len(after.SubAgents)-1].Status != current {
				t.Errorf("attempts after late end: %+v", after.SubAgents)
			}
		})
	}
}

func TestChildEndReleasesOnlyItsOwnWait(t *testing.T) {
	store := NewRunStore(1)
	emit := func(kind core.EventType, p any) {
		store.Record(core.Event{RunID: "run", SessionID: "s", Type: kind, Time: time.Now(), Payload: p})
	}
	child := core.SubAgentPayload{ID: "child", AttemptID: "first", AttemptSeq: 1}
	emit(core.EventSubAgentStarted, child)
	emit(core.EventApprovalRequested, core.ApprovalView{ID: "child-approval", SubAgentID: "child", AttemptID: "first", Status: core.ApprovalPending})
	question := core.QuestionView{ID: "main", Status: core.QuestionPending}
	emit(core.EventQuestionRequested, question)
	check := func(want core.RunStatus) {
		t.Helper()
		if run, _ := store.Lookup("run"); run.Status != want {
			t.Errorf("run = %s, want %s", run.Status, want)
		}
	}
	check(core.RunWaitingApproval)
	child.Status = "interrupted"
	emit(core.EventSubAgentEnded, child)
	check(core.RunWaitingQuestion)
	question.Status = core.QuestionAnswered
	emit(core.EventQuestionResolved, question)
	emit(core.EventSubAgentStarted, core.SubAgentPayload{ID: "child", AttemptID: "second", AttemptSeq: 2})
	emit(core.EventQuestionRequested, core.QuestionView{ID: "late", SubAgentID: "child", AttemptID: "first", Status: core.QuestionPending})
	check(core.RunRunning)
}
