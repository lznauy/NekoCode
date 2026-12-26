package taskpanel

import (
	"strings"
	"testing"

	controlruntime "nekocode/runtime"
)

type queuedPromptRuntime struct {
	taskFakeRuntime
	prompt string
}

func (r *queuedPromptRuntime) BackgroundTaskPrompt(string, string) (string, error) {
	return r.prompt, nil
}

func TestTaskPromptPreservesUserTextThatLooksLikeControllerGuidance(t *testing.T) {
	for _, body := range []string{
		"inspect docs\n[Read-only inspection] For literal example. Reconcile counts when reporting totals.",
		"[Current delegated task]\nkeep this literal heading",
	} {
		m := openedTaskModel(t)
		openTestDetail(m)
		d := m.overlay.detail
		d.fullPrompt = new(body)
		m.rebuildTaskDetail()
		if len(d.entries) == 0 || !strings.Contains(taskScrolledContent(d), strings.Split(body, "\n")[0]) || !strings.Contains(taskScrolledContent(d), "literal") {
			t.Errorf("task text was altered: %q", taskScrolledContent(d))
		}
	}
}

func TestQueuedTaskDetailLoadsFullPromptBeforeExecution(t *testing.T) {
	for _, resumed := range []bool{false, true} {
		t.Run(map[bool]string{false: "new", true: "resume"}[resumed], func(t *testing.T) {
			m := openedTaskModel(t)
			runtime := &queuedPromptRuntime{prompt: "FULL_PROMPT_START\n" + strings.Repeat("long instruction\n", 100) + "FULL_PROMPT_END"}
			m.Runtime = runtime
			item := controlruntime.SubagentSummary{ID: "queued", Profile: "executor", Status: "queued", Prompt: "short preview", Recorded: resumed}
			if resumed {
				item.LatestAttempt = &controlruntime.SubagentAttemptSummary{ID: "old-attempt", Seq: 1, Status: "completed", Prompt: "old instruction"}
			}
			m.overlay.listPage.Items = []controlruntime.SubagentSummary{item}
			m.overlay.selected = item.ID
			m.openSelectedTask()
			d := m.overlay.detail
			if d.attempt != nil || d.detailStatus() != "queued" {
				t.Fatal("pending task displayed previous attempt")
			}
			command := m.loadTaskHistory(0)
			if command == nil {
				t.Fatal("queued prompt was not requested")
			}
			if resumed {
				request := d.request
				m.Update(taskEventMsg{generation: m.overlay.generation, request: m.overlay.streamRequest, id: d.id, ok: true, event: controlruntime.Event{Type: controlruntime.EventSubAgentStarted, Payload: controlruntime.SubAgentPayload{ID: d.id, AttemptID: "old-attempt", AttemptSeq: 1, Status: "running", Prompt: "old instruction"}}})
				if d.attempt != nil || d.request != request {
					t.Fatal("replayed old start replaced the queued prompt request")
				}
			}
			m.Update(command())
			s := m.overlay
			m.Update(taskListMsg{generation: s.generation, request: s.listRequest, page: controlruntime.SubagentPage{SessionID: s.sessionID, Items: []controlruntime.SubagentSummary{item}, Total: 1}})
			if d.attempt != nil || d.detailStatus() != "queued" {
				t.Fatal("list polling restored the previous completed attempt")
			}
			view := m.View(90, 24)
			// The full content must be in the scrollable detail, beyond list-preview limits.
			if d.fullPrompt == nil || *d.fullPrompt != runtime.prompt || !strings.Contains(taskScrolledContent(d), "FULL_PROMPT_END") {
				t.Fatalf("full queued prompt missing: %s", view)
			}
			oldRequest := d.request
			m.Update(taskEventMsg{generation: s.generation, request: s.streamRequest, id: d.id, ok: true, event: controlruntime.Event{Type: controlruntime.EventSubAgentStarted, Payload: controlruntime.SubAgentPayload{ID: d.id, AttemptID: "new-attempt", AttemptSeq: 2, Status: "running", Prompt: "current instruction"}}})
			if d.attempt == nil || d.attempt.ID != "new-attempt" || d.detailStatus() != "running" {
				t.Fatal("queued task did not enter its new execution")
			}
			m.Update(taskPromptMsg{generation: s.generation, request: oldRequest, id: d.id, prompt: "stale queued response"})
			if d.fullPrompt != nil && *d.fullPrompt == "stale queued response" {
				t.Fatal("late queued response overwrote running task")
			}

		})
	}
}

func TestWaitingDependencyResumeShowsPendingPrompt(t *testing.T) {
	m := openedTaskModel(t)
	m.Runtime = &queuedPromptRuntime{prompt: "full pending instruction"}
	s := m.overlay
	item := controlruntime.SubagentSummary{ID: "test-agent", SessionID: s.sessionID, Recorded: true, Status: "waiting_dependencies", Prompt: "pending preview", LatestAttempt: &controlruntime.SubagentAttemptSummary{ID: "old", Seq: 1, Status: "completed", Prompt: "old instruction"}}
	s.listPage.Items = []controlruntime.SubagentSummary{item}
	s.selected = item.ID
	m.openSelectedTask()
	d := s.detail
	if d.attempt != nil || d.detailStatus() != item.Status {
		t.Fatalf("opened old attempt instead of waiting task: %+v", d.attempt)
	}
	m.Update(m.loadTaskHistory(0)())
	if d.fullPrompt == nil || *d.fullPrompt != "full pending instruction" {
		t.Fatalf("pending prompt=%v", d.fullPrompt)
	}
	m.Update(taskListMsg{generation: s.generation, request: s.listRequest, page: controlruntime.SubagentPage{SessionID: s.sessionID, Items: s.listPage.Items, Total: 1}})
	if d.attempt != nil {
		t.Fatal("poll reopened old attempt")
	}
}

func TestRequeuedTaskDropsPreviousResultsAndTools(t *testing.T) {
	for _, reopen := range []bool{false, true} {
		m := openedTaskModel(t)
		openTestDetail(m)
		s, d := m.overlay, m.overlay.detail
		prev := &controlruntime.SubagentAttemptSummary{ID: "previous", Seq: 1, Status: "completed", TranscriptStart: 1, TranscriptEnd: 4}
		d.attempt = prev
		d.info.LatestAttempt = prev
		d.info.Status = "completed"
		d.fullPrompt = new("previous full prompt")
		if reopen {
			processKey(m, "esc")
		}
		item := d.info
		item.Status, item.Prompt = "queued", "new prompt"
		m.Update(taskListMsg{generation: s.generation, request: s.listRequest, page: controlruntime.SubagentPage{SessionID: s.sessionID, Items: []controlruntime.SubagentSummary{item}, Total: 1}})
		if reopen {
			m.openSelectedTask()
		}
		d = s.detail
		if d.attempt != nil || d.fullPrompt != nil || len(d.page.Records) != 0 || len(d.committedResults) != 0 {
			t.Errorf("reopen=%v prompt=%v previous records=%d previous results=%d", reopen, d.fullPrompt, len(d.page.Records), len(d.committedResults))
		}
	}
}

func TestTaskListStartInvalidatesPendingPromptRequest(t *testing.T) {
	m := openedTaskModel(t)
	m.Runtime = &queuedPromptRuntime{prompt: "response from before execution"}
	s := m.overlay
	item := controlruntime.SubagentSummary{ID: "test-agent", SessionID: s.sessionID, Status: "queued"}
	s.listPage.Items = []controlruntime.SubagentSummary{item}
	m.openSelectedTask()
	d := s.detail
	pending := m.loadTaskHistory(0)
	item.Status, item.Recorded, item.TranscriptSeq = "running", true, 4
	item.LatestAttempt = &controlruntime.SubagentAttemptSummary{ID: "first", Seq: 1, Status: "running", TranscriptStart: 1, TranscriptEnd: 4}
	m.Update(taskListMsg{generation: s.generation, request: s.listRequest, page: controlruntime.SubagentPage{SessionID: s.sessionID, Items: []controlruntime.SubagentSummary{item}, Total: 1}})
	m.Update(pending())
	if d.historyLoaded || d.fullPrompt != nil || d.loading {
		t.Fatalf("late queued lookup marked running history as loaded: %v", d.fullPrompt)
	}
}

func TestPausedAttemptSurvivesRequeue(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	s, d := m.overlay, m.overlay.detail
	prev := &controlruntime.SubagentAttemptSummary{ID: "previous", Seq: 1, Status: "completed", TranscriptStart: 1, TranscriptEnd: 4}
	d.attempt, d.info.LatestAttempt, d.info.Status = prev, prev, prev.Status
	d.follow = false
	item := d.info
	item.Status = "waiting_dependencies"
	m.Update(taskListMsg{generation: s.generation, request: s.listRequest, page: controlruntime.SubagentPage{SessionID: s.sessionID, Items: []controlruntime.SubagentSummary{item}, Total: 1}})
	if d.attempt == nil || d.attempt.ID != prev.ID || len(d.page.Records) != 4 || d.follow {
		t.Fatal("requeue moved the reader away from the previous attempt")
	}
}

func TestResumeStoppedBeforeExecutionKeepsItsOwnDetail(t *testing.T) {
	for _, status := range []string{"blocked", "interrupted"} {
		m := openedTaskModel(t)
		m.Runtime = &queuedPromptRuntime{prompt: "current instruction"}
		s := m.overlay
		item := controlruntime.SubagentSummary{ID: "test-agent", SessionID: s.sessionID, Recorded: true, Status: status, BeforeAttempt: true, Prompt: "current preview", Error: "admission stopped", Result: "old result", LatestAttempt: &controlruntime.SubagentAttemptSummary{ID: "old", Seq: 1, Status: "completed", Prompt: "old instruction", Result: "old result"}}
		s.listPage.Items = []controlruntime.SubagentSummary{item}
		s.selected = item.ID
		m.openSelectedTask()
		d := s.detail
		if d.attempt != nil || d.detailStatus() != status {
			t.Fatalf("opened historical attempt for %s: %+v", status, d.attempt)
		}
		m.Update(m.loadTaskHistory(0)())
		content := taskScrolledContent(d)
		if !strings.Contains(content, "current instruction") || !strings.Contains(content, item.Error) || strings.Contains(content, "old result") {
			t.Errorf("stopped resume: %s", content)
		}
		m.selectTaskAttempt(item.LatestAttempt)
		if d.attempt == nil || d.detailStatus() != "completed" {
			t.Fatal("previous attempt missing from history")
		}
	}
}

func TestNavigateBetweenPendingResumeAndPreviousAttempt(t *testing.T) {
	for _, status := range []string{"queued", "waiting_dependencies", "blocked", "interrupted"} {
		m := openedTaskModel(t)
		m.Runtime = &queuedPromptRuntime{prompt: "new instruction"}
		s := m.overlay
		last := &controlruntime.SubagentAttemptSummary{ID: "previous", Seq: 1, Status: "completed", Prompt: "old instruction"}
		item := controlruntime.SubagentSummary{ID: "test-agent", SessionID: s.sessionID, BeforeAttempt: true, Status: status, Recorded: true, LatestAttempt: last}
		s.listPage.Items = []controlruntime.SubagentSummary{item}
		s.selected = item.ID
		m.openSelectedTask()
		d := s.detail
		m.stepTaskAttempt(-1)
		if d.attempt == nil || d.attempt.ID != last.ID {
			t.Errorf("%s: previous key did not select historical execution", status)
			continue
		}
		m.stepTaskAttempt(1)
		if d.attempt != nil || d.detailStatus() != status {
			t.Errorf("%s: next key did not return to current submission", status)
		}
	}
}

func TestPendingResumeDoesNotPollPreviousTranscript(t *testing.T) {
	m := openedTaskModel(t)
	m.Runtime = &queuedPromptRuntime{}
	s := m.overlay
	item := s.listPage.Items[0]
	item.Status, item.Recorded, item.TranscriptSeq = "queued", true, 4
	item.LatestAttempt = &controlruntime.SubagentAttemptSummary{ID: "old", Seq: 1}
	s.listPage.Items[0], s.selected = item, s.selectionKey(item)
	m.openSelectedTask()
	d := s.detail
	m.Update(m.loadTaskHistory(0)())
	request := d.request
	m.Update(taskTickMsg{generation: s.generation})
	if d.loading || d.request != request {
		t.Fatal("previous transcript triggered another scheduler prompt lookup")
	}
}

func TestRetryAfterAdmissionFailureLoadsNewPrompt(t *testing.T) {
	for _, reopen := range []bool{false, true} {
		m := openedTaskModel(t)
		m.Runtime = &queuedPromptRuntime{prompt: "original full instruction"}
		s := m.overlay
		item := s.listPage.Items[0]
		item.Status, item.BeforeAttempt, item.Prompt = "blocked", true, "original preview"
		s.listPage.Items[0], s.selected = item, s.selectionKey(item)
		m.openSelectedTask()
		m.Update(m.loadTaskHistory(0)())
		if reopen {
			processKey(m, "esc")
		}
		item.Status, item.Prompt = "queued", "replacement preview"
		m.Update(taskListMsg{generation: s.generation, request: s.listRequest, page: controlruntime.SubagentPage{SessionID: s.sessionID, Items: []controlruntime.SubagentSummary{item}, Total: 1}})
		if reopen {
			m.openSelectedTask()
		}
		if s.detail.fullPrompt != nil || strings.Contains(taskScrolledContent(s.detail), "original full instruction") {
			t.Errorf("reopen=%v: retry kept rejected submission's prompt", reopen)
		}
	}
}

func TestPreviousAttemptDoesNotDisplayCurrentSubmissionError(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	d.info.Status, d.info.BeforeAttempt, d.info.Error = "blocked", true, "later submission rejected"
	d.info.LatestAttempt = &controlruntime.SubagentAttemptSummary{ID: "old", Seq: 1, Status: "completed", TranscriptStart: 1}
	m.selectTaskAttempt(d.info.LatestAttempt)
	if content := taskScrolledContent(d); strings.Contains(content, d.info.Error) || !strings.Contains(content, Status(m.language, "completed")) {
		t.Fatalf("previous execution result: %s", content)
	}
}

func TestAttemptPanelCountsWholeArchive(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	d.showAttempts = true
	d.attempts = controlruntime.SubagentAttemptPage{Attempts: []controlruntime.SubagentAttemptSummary{{ID: "last", Seq: 105}}, Total: 105, HasMore: true}
	if view := m.View(90, 24); !strings.Contains(view, "105 个已保存轮次") {
		t.Fatalf("total for paged attempt list is missing: %s", view)
	}
}

func TestFirstCheckpointReplacesQueuePromptWithExecutedInstruction(t *testing.T) {
	for _, streamFirst := range []bool{false, true} {
		m := openedTaskModel(t)
		m.Runtime = &queuedPromptRuntime{prompt: "original request before dependency context"}
		s := m.overlay
		item := s.listPage.Items[0]
		item.Status, item.BeforeAttempt, item.Recorded, item.TranscriptSeq = "queued", true, false, 0
		s.listPage.Items[0], s.selected = item, s.selectionKey(item)
		m.openSelectedTask()
		m.Update(m.loadTaskHistory(0)())
		d := s.detail
		if streamFirst {
			m.Update(taskEventMsg{generation: s.generation, request: s.streamRequest, id: d.id, ok: true, event: controlruntime.Event{Type: controlruntime.EventSubAgentStarted, Payload: controlruntime.SubAgentPayload{ID: d.id, AttemptID: "first", AttemptSeq: 1, Status: "running", Prompt: item.Prompt}}})
		}
		item.Status, item.BeforeAttempt, item.Recorded, item.TranscriptSeq = "running", false, true, 4
		item.LatestAttempt = &controlruntime.SubagentAttemptSummary{ID: "first", Seq: 1, Status: "running", TranscriptStart: 1, TranscriptEnd: 4}
		m.Update(taskListMsg{generation: s.generation, request: s.listRequest, page: controlruntime.SubagentPage{SessionID: s.sessionID, Items: []controlruntime.SubagentSummary{item}, Total: 1}})
		m.Update(m.loadTaskHistory(0)())
		if want := taskTestHistory().Records[0].Content; d.fullPrompt == nil || *d.fullPrompt != want {
			t.Errorf("streamFirst=%v: got %v, want recorded instruction %q", streamFirst, d.fullPrompt, want)
		}
	}
}

func TestTaskHistoryScopesCommittedToolResultsToAttempt(t *testing.T) {
	m := openedTaskModel(t)
	s := m.overlay
	m.openSelectedTask()
	d := s.detail
	call := controlruntime.SubagentToolCall{ID: "call-1", Name: "read"}
	d.attempt = &controlruntime.SubagentAttemptSummary{ID: "second", Seq: 2, Status: "running", TranscriptStart: 3, TranscriptEnd: 4}
	d.info.LatestAttempt = cloneTaskAttempt(d.attempt)
	d.tools[call.ID] = liveTaskTool{call: call, content: "current preview"}
	page := controlruntime.SubagentHistoryPage{Before: 1, End: 4, Total: 4, Records: []controlruntime.SubagentRecord{
		{Sequence: 1, Role: "assistant", ToolCalls: []controlruntime.SubagentToolCall{call}},
		{Sequence: 2, Role: "tool", ToolCallID: call.ID, Content: "previous result"},
		{Sequence: 3, Role: "user", Content: "new instruction"},
		{Sequence: 4, Role: "assistant", ToolCalls: []controlruntime.SubagentToolCall{call}},
	}}
	m.Update(taskHistoryMsg{generation: s.generation, request: d.request, id: d.id, before: 5, page: page})
	openProcessTool(t, m, call.ID)
	if result := d.inspectedEntry; result.content != "current preview" {
		t.Fatalf("tool in second attempt has wrong output: %q", result.content)
	}
}
