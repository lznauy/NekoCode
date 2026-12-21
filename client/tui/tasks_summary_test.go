package tui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"nekocode/client/tui/components/processing"
	"nekocode/internal/i18n"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
)

func TestTaskDispatchAppearsInActivity(t *testing.T) {
	m := openedTaskModel(t)
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	for _, id := range []string{"first", "second"} {
		m.applyRuntimeToolEvent(controlruntime.Event{Type: controlruntime.EventToolStarted, Payload: controlruntime.ToolPayload{
			CallID: id, ToolName: "task", Args: fmt.Sprintf(`{"profile":"explore","prompt":"inspect %s"}`, id),
		}})
	}
	view := ansi.Strip(m.Messages.Render())
	for _, want := range []string{"工具调用", "task", "explore", "inspect first", "inspect second"} {
		if !strings.Contains(view, want) {
			t.Fatalf("dispatch missing %q: %s", want, view)
		}
	}
	m.applyRuntimeToolEvent(controlruntime.Event{Type: controlruntime.EventToolCompleted, Payload: controlruntime.ToolPayload{
		CallID: "second", ToolName: "task", Output: "full delegated response belongs in task details",
	}})
	blocks := m.Messages.ProcessingBlocks()
	if len(blocks) != 2 || blocks[0].Done || !blocks[1].Done || blocks[1].IsError || blocks[1].Content != "" {
		t.Fatalf("dispatch settled incorrectly: %+v", blocks)
	}
	view = ansi.Strip(m.Messages.Render())
	if !strings.Contains(view, "inspect second") || strings.Contains(view, "full delegated response") {
		t.Fatalf("successful dispatch vanished or expanded its output: %s", view)
	}
}

func TestLiveTaskSummaryUsesAvailableWidth(t *testing.T) {
	m := openedTaskModel(t)
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventSubAgentStarted, Payload: controlruntime.SubAgentPayload{ID: "child", Status: "running"}})
	prompt := strings.Repeat("检查", 85) + " 最后核对结果"
	m.applyRuntimeToolEvent(controlruntime.Event{Type: controlruntime.EventToolStarted, Payload: controlruntime.ToolPayload{
		CallID: "dispatch", ToolName: "task", Args: fmt.Sprintf(`{"profile":"builtin/explore","skills":["check"],"prompt":%q}`, prompt),
	}})
	for _, lang := range []i18n.Language{i18n.Chinese, i18n.English} {
		m.setLanguage(lang)
		m.Messages.UpdateProcessing(func(p *processing.ProcessingItem) {
			p.UseHistorySummary(lang)
			for _, width := range []int{450, 100, 450} {
				view := ansi.Strip(p.Render(width))
				if strings.Count(view, lang.Text("子任务", "Subtasks")) != 1 || !strings.Contains(view, "Ctrl+G") {
					t.Errorf("incorrect subtask label: %s", view)
				}
				if width == 450 && !strings.Contains(view, prompt) {
					t.Errorf("wide card lost task text: %s", view)
				}
				if width == 100 {
					for _, line := range strings.Split(view, "\n") {
						if _, right, ok := strings.Cut(line, "builtin/explore"); ok && !strings.HasSuffix(strings.TrimRight(right, " │"), "…") {
							t.Errorf("narrow task row missing overflow marker: %s", line)
						}
					}
				}
			}
		})
	}
}

func TestHundredTasksProduceOneMainSummary(t *testing.T) {
	m := openedTaskModel(t)
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	for i := 0; i < 100; i++ {
		id := fmt.Sprint(i)
		m.applyRuntimeToolEvent(controlruntime.Event{Type: controlruntime.EventToolStarted, Payload: controlruntime.ToolPayload{CallID: id, ToolName: "task"}})
		status := "queued"
		kind := controlruntime.EventSubAgentStarted
		if i < 60 {
			status, kind = "completed", controlruntime.EventSubAgentEnded
		} else if i < 68 {
			status = "running"
		}
		m.handleRuntimeEvent(controlruntime.Event{Type: kind, Payload: controlruntime.SubAgentPayload{ID: id, Status: status}})
		m.applyRuntimeToolEvent(controlruntime.Event{Type: controlruntime.EventToolCompleted, Payload: controlruntime.ToolPayload{CallID: id, ToolName: "task", Output: "individual task output"}})
	}
	view := ansi.Strip(m.Messages.Render())
	for _, want := range []string{"运行中 8", "排队 32", "完成 60", "Ctrl+G"} {
		if !strings.Contains(view, want) {
			t.Fatalf("missing %q in summary: %s", want, view)
		}
	}
	if len(m.Messages.ProcessingBlocks()) != 100 || strings.Contains(view, "individual task output") {
		t.Fatal("task dispatch activity missing or successful output expanded")
	}
	m.applyRuntimeToolEvent(controlruntime.Event{Type: controlruntime.EventToolCompleted, Payload: controlruntime.ToolPayload{CallID: "failed", ToolName: "task", IsError: true, Output: "task could not start"}})
	if blocks := m.Messages.ProcessingBlocks(); len(blocks) != 101 || !blocks[100].IsError || blocks[100].Content != "task could not start" {
		t.Fatal("actionable task failure was hidden")
	}
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	if m.taskSummary() != "" {
		t.Fatal("summary leaked into next parent run")
	}
}

func TestPartialTaskDetailsSurviveEmptyParentResponse(t *testing.T) {
	m := openedTaskModel(t)
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventSubAgentStarted, Payload: controlruntime.SubAgentPayload{ID: "child", Status: "running"}})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventSubAgentEnded, Payload: controlruntime.SubAgentPayload{ID: "child", Status: "partial"}})
	m.applyRuntimeToolEvent(controlruntime.Event{Type: controlruntime.EventToolCompleted, Payload: controlruntime.ToolPayload{
		CallID: "partial", ToolName: "task", IsError: true,
		Evidence: protocol.ToolEvidence{Task: protocol.TaskObservation{ID: "child", Status: "partial"}},
		Output:   "[Subagent returned a partial result]\n[Subagent ID: child]\nstep limit reached\n\nHandoff outcome: blocked\nNext action: resume\n\nVerification coverage: ...",
	}})
	m.handleDone(doneMsg{})
	view := ansi.Strip(m.Messages.Render())
	if !strings.Contains(view, "子任务 未完成 1") || !strings.Contains(view, "Ctrl+G 查看任务记录") {
		t.Fatalf("partial task summary was hidden after completion: %s", view)
	}
	for _, metadata := range []string{"子任务未完成", "step limit reached", "[Subagent", "Handoff outcome:", "Next action:", "Verification coverage:"} {
		if strings.Contains(view, metadata) {
			t.Fatalf("main chat expanded the handoff: %s", view)
		}
	}
}

type taskSnapshotRuntime struct {
	taskFakeRuntime
	snapshot controlruntime.RunSnapshot
}

func (r *taskSnapshotRuntime) LookupRun(controlruntime.RunID) (controlruntime.RunSnapshot, bool) {
	return r.snapshot, true
}

func TestTaskSummaryReconcilesDroppedLifecycleEvents(t *testing.T) {
	r := &taskSnapshotRuntime{snapshot: controlruntime.RunSnapshot{SubAgents: []controlruntime.SubAgentView{{ID: "child", Status: "completed"}}}}
	m, err := newChineseTestModel(r)
	if err != nil {
		t.Fatal(err)
	}
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted, RunID: "parent"})
	// No child lifecycle events arrived, but the terminal run projection is complete.
	m.observeTaskLifecycle(controlruntime.Event{Type: controlruntime.EventRunDone, RunID: "parent"})
	if got := m.taskSummary(); got != "子任务 · 完成 1" {
		t.Fatalf("summary = %q", got)
	}
}

func TestTaskResumeRefreshesOpenListWithoutPolling(t *testing.T) {
	m := openedTaskModel(t)
	s := m.tasks

	cmd := m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventSubAgentStarted, Payload: controlruntime.SubAgentPayload{ID: "test-agent", Status: "running"}})
	if cmd == nil || s.Refresh() != nil {
		t.Fatal("resumed task waits for polling to refresh the open list")
	}
	// A lifecycle change while the query is in flight must cause a follow-up
	// query: the current response may have been captured before the change.
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventSubAgentEnded, Payload: controlruntime.SubAgentPayload{ID: "test-agent", Status: "completed"}})
	_, next := m.handleTaskMessage(cmd())
	if next == nil || s.Refresh() != nil {
		t.Fatal("in-flight response swallowed a newer lifecycle change")
	}
}

func TestTaskListReconcilesWhenLifecycleEventsAreMissing(t *testing.T) {
	for _, kind := range []controlruntime.EventType{
		controlruntime.EventRunDone, controlruntime.EventRunFailed, controlruntime.EventRunCancelled,
		controlruntime.EventSubAgentUpdated,
	} {
		t.Run(string(kind), func(t *testing.T) {
			m := openedTaskModel(t)
			s := m.tasks

			m.taskStates = map[string]protocol.TaskObservation{"test-agent": {Status: "completed"}}

			// The resumed task's Started event was dropped. Status guards may
			// protect the summary, but must not prevent querying the current list.
			cmd := m.handleRuntimeEvent(controlruntime.Event{Type: kind, Payload: controlruntime.SubAgentPayload{ID: "test-agent", Status: "running"}})
			if cmd == nil || s.Refresh() != nil {
				t.Fatal("missing lifecycle event leaves the open list stale")
			}
		})
	}
}

func TestTaskSummaryTracksDependencyWaitThroughCompletion(t *testing.T) {
	m := openedTaskModel(t)
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	update := func(kind controlruntime.EventType, status, want string) {
		t.Helper()
		m.observeTaskLifecycle(controlruntime.Event{Type: kind, Payload: controlruntime.SubAgentPayload{ID: "child", Status: status}})
		if got := m.taskCountText(); got != want {
			t.Errorf("%s %s: got %q, want %q", kind, status, got, want)
		}
	}
	update(controlruntime.EventSubAgentStarted, "waiting_dependencies", "排队 1")
	update(controlruntime.EventSubAgentUpdated, "running", "运行中 1")
	update(controlruntime.EventSubAgentUpdated, "waiting_question", "运行中 1 · 待处理 1")
	update(controlruntime.EventSubAgentEnded, "completed", "完成 1")
	update(controlruntime.EventSubAgentUpdated, "waiting_dependencies", "完成 1")
	update(controlruntime.EventSubAgentStarted, "waiting_dependencies", "排队 1")
}

func TestWorkerEventsForwardOnlyInteractions(t *testing.T) {
	m := openedTaskModel(t)
	m.taskStates = map[string]protocol.TaskObservation{"child": {Status: "completed"}}
	for _, tc := range []struct {
		kind             controlruntime.EventType
		forward, refresh bool
	}{
		{controlruntime.EventSubAgentStarted, false, true},
		{controlruntime.EventSubAgentUpdated, false, true},
		{controlruntime.EventSubAgentEnded, false, true},
		{controlruntime.EventApprovalRequested, true, true},
		{controlruntime.EventApprovalResolved, true, true},
		{controlruntime.EventQuestionRequested, true, true},
		{controlruntime.EventQuestionResolved, true, true},
		{controlruntime.EventRunDone, false, false},
	} {
		m.board.dirty = false
		got := m.observeTaskLifecycle(controlruntime.Event{RunID: "task_child", Type: tc.kind, Payload: controlruntime.SubAgentPayload{ID: "child", Status: "running"}})
		cmd := m.tasks.Refresh()
		if cmd != nil {
			m.handleTaskMessage(cmd())
		}
		if got != tc.forward || !m.board.dirty || (cmd != nil) != tc.refresh || m.taskStates["child"].Status != "completed" {
			t.Errorf("%s: forward=%t board=%t list=%t summary=%v", tc.kind, got, m.board.dirty, (cmd != nil), m.taskStates)
		}
	}
}

func TestTaskSummaryResumesWithoutReplayingOldTerminals(t *testing.T) {
	m := openedTaskModel(t)
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	send := func(kind controlruntime.EventType, attempt string, seq int, status, want string) {
		t.Helper()
		m.observeTaskLifecycle(controlruntime.Event{Type: kind, Payload: controlruntime.SubAgentPayload{
			ID: "child", AttemptID: attempt, AttemptSeq: seq, Status: status,
		}})
		if got := m.taskCountText(); got != want {
			t.Fatalf("%s %s: got %q, want %q", attempt, status, got, want)
		}
	}
	send(controlruntime.EventSubAgentEnded, "a", 1, "partial", "未完成 1")
	send(controlruntime.EventSubAgentStarted, "", 0, "queued", "排队 1")
	send(controlruntime.EventSubAgentEnded, "a", 1, "partial", "排队 1")
	send(controlruntime.EventSubAgentStarted, "b", 2, "running", "运行中 1")
	send(controlruntime.EventSubAgentEnded, "a", 1, "partial", "运行中 1")
	// A dropped end is recoverable from the parent tool's evidence alone.
	m.applyRuntimeToolEvent(controlruntime.Event{Type: controlruntime.EventToolCompleted, Payload: controlruntime.ToolPayload{
		ToolName: "task", CallID: "resume", Output: "[Subagent returned a partial result]\n[Subagent ID: other]\nexample",
		Evidence: protocol.ToolEvidence{Task: protocol.TaskObservation{ID: "child", AttemptID: "b", AttemptSeq: 2, Status: "completed"}},
	}})
	if got := m.Messages.ProcessingBlocks(); len(got) != 0 {
		t.Fatalf("example in successful output became an error: %+v", got)
	}
	send(controlruntime.EventSubAgentEnded, "a", 1, "failed", "完成 1")
	send(controlruntime.EventSubAgentStarted, "b", 2, "running", "完成 1")
}
