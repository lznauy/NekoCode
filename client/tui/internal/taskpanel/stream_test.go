package taskpanel

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	controlruntime "nekocode/runtime"
)

type replayTaskRuntime struct {
	taskFakeRuntime
	filter controlruntime.EventFilter
	output controlruntime.Event
}

func (r *replayTaskRuntime) ReplayEvents(_ context.Context, filter controlruntime.EventFilter) (<-chan controlruntime.Event, error) {
	r.filter = filter
	ch := make(chan controlruntime.Event, 1)
	ch <- r.output
	close(ch)
	return ch, nil
}

func TestTaskReconnectReplaysAfterLastOutput(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	sendTaskOutput(m, 10, controlruntime.SubAgentOutput{ID: d.id, MessageSeq: 5, Kind: "text_delta", Text: "before "})
	rt := &replayTaskRuntime{output: controlruntime.Event{Sequence: 11, Type: controlruntime.EventSubAgentOutput, Payload: controlruntime.SubAgentOutput{ID: d.id, MessageSeq: 5, Kind: "text_delta", Text: "after"}}}
	m.Runtime = rt
	subscribed := m.subscribeTask()()
	_, listen := m.Update(subscribed)
	if listen == nil || rt.filter.After != 10 || rt.filter.SubAgentID != d.id {
		t.Fatal("reconnect did not replay from the last output")
	}
	m.Update(listen())
	if d.liveMessage.text.String() != "before after" {
		t.Fatal("reconnect lost or duplicated live text")
	}
}

// Apply the history/subscription commands returned by an attempt switch. Frame
// timers and the next live receive are left to the normal event loop.
func applyAttemptCommands(t *testing.T, m *Model, cmd tea.Cmd) {
	t.Helper()
	if cmd == nil {
		return
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, child := range batch {
			applyAttemptCommands(t, m, child)
		}
		return
	}
	_, next := m.Update(msg)
	if subscribed, ok := msg.(taskSubscribedMsg); ok && subscribed.err == nil && next != nil {
		m.Update(next())
	}
}

func TestAttemptSwitchReplaysPendingLiveContent(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	current := &controlruntime.SubagentAttemptSummary{ID: "current", Seq: 2, Status: "running", TranscriptStart: 1, TranscriptEnd: 4}
	old := &controlruntime.SubagentAttemptSummary{ID: "old", Seq: 1, Status: "completed", TranscriptStart: 1, TranscriptEnd: 1}
	d.attempt = cloneTaskAttempt(current)
	d.info.LatestAttempt = cloneTaskAttempt(current)
	prefix := controlruntime.SubAgentOutput{ID: d.id, AttemptID: current.ID, MessageSeq: 5, Kind: "text_delta", Text: "prefix "}
	m.Runtime = &replayTaskRuntime{output: controlruntime.Event{Sequence: 10, Type: controlruntime.EventSubAgentOutput, Payload: prefix}}
	sendTaskOutput(m, 10, prefix)
	previousRequest := m.overlay.streamRequest
	applyAttemptCommands(t, m, m.selectTaskAttempt(old))
	applyAttemptCommands(t, m, m.selectTaskAttempt(current))
	sendTaskOutput(m, 11, controlruntime.SubAgentOutput{ID: d.id, AttemptID: current.ID, MessageSeq: 5, Kind: "text_delta", Text: "suffix"})
	if d.liveMessage == nil || d.liveMessage.text.String() != "prefix suffix" {
		t.Fatal("switching attempts lost pending live content")
	}
	m.Update(taskEventMsg{generation: m.overlay.generation, request: previousRequest, id: d.id, ok: true, event: controlruntime.Event{Sequence: 12, Type: controlruntime.EventSubAgentOutput, Payload: controlruntime.SubAgentOutput{ID: d.id, AttemptID: current.ID, MessageSeq: 5, Kind: "text_delta", Text: " stale subscription"}}})
	if d.liveMessage.text.String() != "prefix suffix" {
		t.Fatal("old subscription polluted replayed content")
	}
}

func TestPausedFirstHistoryDoesNotDuplicateLivePreview(t *testing.T) {
	for _, nextMessage := range []bool{false, true} {
		m := openedTaskModel(t)
		m.openSelectedTask()
		d := m.overlay.detail
		sendTaskOutput(m, 1, controlruntime.SubAgentOutput{ID: d.id, MessageSeq: 5, Kind: "message", Text: "complete response"})
		m.Update(taskFrameMsg{generation: m.overlay.generation, request: m.overlay.streamRequest, id: d.id})
		d.follow = false
		if nextMessage {
			sendTaskOutput(m, 2, controlruntime.SubAgentOutput{ID: d.id, MessageSeq: 6, Kind: "text_delta", Text: "pending next message"})
		}
		page := taskTestHistory()
		page.End, page.Total = 5, 5
		page.Records = append(page.Records, controlruntime.SubagentRecord{Sequence: 5, Role: "assistant", Content: "complete response"})
		m.Update(taskHistoryMsg{generation: m.overlay.generation, request: d.request, id: d.id, page: page})
		if d.liveMessage != nil && d.liveMessage.sequence == 5 {
			t.Fatal("committed response retained a matching live message")
		}
		if nextMessage && (d.liveMessage == nil || d.liveMessage.sequence != 6) {
			t.Fatal("newer buffered response lost during commitment")
		}
		d.follow = true
		m.rebuildTaskDetail()
		want := "complete response"
		if nextMessage {
			want = "pending next message"
		}
		if d.processing.OutputText() != want || strings.Count(taskScrolledContent(d), want) != 1 {
			t.Fatalf("expected one copy of %q, got %s", want, taskScrolledContent(d))
		}
	}
}

func sendTaskOutput(m *Model, sequence uint64, output controlruntime.SubAgentOutput) {
	m.Update(taskEventMsg{generation: m.overlay.generation, request: m.overlay.streamRequest, id: m.overlay.detail.id, ok: true, event: controlruntime.Event{Sequence: sequence, Type: controlruntime.EventSubAgentOutput, Payload: output}})
}

func TestTaskStreamCoalescesAndReconcilesCommittedMessage(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	m.rebuildTaskDetail()
	oldItem := d.entries[0].item
	for i := 1; i <= 100; i++ {
		sendTaskOutput(m, uint64(i), controlruntime.SubAgentOutput{ID: d.id, MessageSeq: 5, Kind: "text_delta", Text: "x"})
	}
	if !d.framePending || d.liveMessage == nil || d.liveMessage.text.Len() != 100 {
		t.Fatal("stream did not collect deltas")
	}
	if m.scheduleTaskFrame() != nil {
		t.Fatal("a frame was scheduled per token")
	}
	if len(d.entries) != 2 || d.processing.OutputText() == strings.Repeat("x", 100) {
		t.Fatal("stream rendered before the coalesced frame")
	}
	sendTaskOutput(m, 101, controlruntime.SubAgentOutput{ID: d.id, MessageSeq: 5, Kind: "message", Text: "finished response", Reasoning: "verified evidence"})
	m.Update(taskFrameMsg{generation: m.overlay.generation, request: m.overlay.streamRequest, id: d.id})
	if d.framePending || d.entries[0].item != oldItem {
		t.Fatal("frame discarded unchanged message items")
	}
	liveItem := d.processing
	if liveItem.OutputText() != "finished response" || liveItem.ThinkingText() != "verified evidence" {
		t.Fatal("live response was not rendered")
	}
	page := taskTestHistory()
	page.End, page.Total = 5, 5
	page.Records = append(page.Records, controlruntime.SubagentRecord{Role: "assistant", Sequence: 5, Content: "finished response", Reasoning: "verified evidence"})
	m.Update(taskHistoryMsg{generation: m.overlay.generation, request: d.request, id: d.id, page: page})
	if d.processing != liveItem || d.liveMessage != nil || strings.Count(taskScrolledContent(d), "finished response") != 1 {
		t.Fatal("committed message duplicated or lost its processing card")
	}
	sendTaskOutput(m, 102, controlruntime.SubAgentOutput{ID: d.id, MessageSeq: 5, Kind: "text_delta", Text: "stale replay"})
	if d.liveMessage != nil {
		t.Fatal("committed stream was replayed")
	}
}

func TestTaskStreamPreservesPausedViewportAndRejectsOldAttempt(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	d.attempt = &controlruntime.SubagentAttemptSummary{ID: "current", Seq: 2, Status: "running", TranscriptStart: 1, TranscriptEnd: 4}
	d.info.LatestAttempt = cloneTaskAttempt(d.attempt)
	m.rebuildTaskDetail()
	d.follow = false
	d.list.ScrollToTop()
	index, line := d.list.ViewportAnchor()
	old := d.entries[0].item
	sendTaskOutput(m, 1, controlruntime.SubAgentOutput{ID: d.id, AttemptID: "old", MessageSeq: 5, Kind: "text_delta", Text: "wrong attempt"})
	if d.liveMessage != nil {
		t.Fatal("old attempt entered live text")
	}
	sendTaskOutput(m, 2, controlruntime.SubAgentOutput{ID: d.id, AttemptID: "current", MessageSeq: 5, Kind: "text_delta", Text: "new progress"})
	if d.framePending {
		t.Fatal("paused transcript scheduled an update")
	}
	m.Update(taskTickMsg{generation: m.overlay.generation})
	gotIndex, gotLine := d.list.ViewportAnchor()
	if index != gotIndex || line != gotLine || d.entries[0].item != old {
		t.Fatal("live text disturbed paused reading")
	}
	m.Key(tea.KeyPressMsg{Code: tea.KeyEnd})
	m.Update(taskFrameMsg{generation: m.overlay.generation, request: m.overlay.streamRequest, id: d.id})
	if !d.follow || !d.list.AtBottom() {
		t.Fatal("returning to the end did not resume following")
	}
}

func TestTaskStreamResetReplayAndSizeLimit(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	apply := func(seq uint64, kind, text string) {
		sendTaskOutput(m, seq, controlruntime.SubAgentOutput{ID: d.id, MessageSeq: d.page.Total + 1, Kind: kind, Text: text})
	}
	apply(1, "text_delta", "failed attempt")
	apply(2, "reset", "")
	apply(3, "reasoning_delta", strings.Repeat("思考", taskLiveTextBytes))
	apply(4, "text_delta", "replacement")
	apply(4, "text_delta", "duplicate")
	if d.liveMessage.text.String() != "replacement" || d.liveMessage.reasoning.Len() > taskLiveTextBytes || !utf8.ValidString(d.liveMessage.reasoning.String()) {
		t.Fatal("retry, replay or bounded UTF-8 text was mishandled")
	}
}

func TestPausedLivePreviewSurvivesHistoryRefresh(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	sendTaskOutput(m, 1, controlruntime.SubAgentOutput{ID: d.id, MessageSeq: 5, Kind: "text_delta", Text: "visible progress"})
	m.Update(taskFrameMsg{generation: m.overlay.generation, request: m.overlay.streamRequest, id: d.id})
	preview := d.processing
	d.follow = false
	d.list.ScrollToTop()
	index, line := d.list.ViewportAnchor()
	sendTaskOutput(m, 2, controlruntime.SubAgentOutput{ID: d.id, MessageSeq: 5, Kind: "text_delta", Text: " buffered update"})
	m.Update(taskHistoryMsg{generation: m.overlay.generation, request: d.request, id: d.id, page: taskTestHistory()})
	last := d.processing
	gotIndex, gotLine := d.list.ViewportAnchor()
	if last != preview || last.OutputText() != "visible progress" || gotIndex != index || gotLine != line {
		t.Fatal("paused history refresh removed or changed the displayed live preview")
	}
}

func TestQueuedTaskStartsFollowingItsFirstAttempt(t *testing.T) {
	for _, viaEvent := range []bool{false, true} {
		m := openedTaskModel(t)
		m.overlay.listPage.Items = []controlruntime.SubagentSummary{{ID: "queued", Status: "queued", Prompt: "inspect", QueueReason: "capacity", Phase: "waiting"}}
		m.overlay.selected = "queued"
		m.openSelectedTask()
		d := m.overlay.detail
		if viaEvent {
			m.Update(taskEventMsg{generation: m.overlay.generation, request: m.overlay.streamRequest, id: d.id, ok: true, event: controlruntime.Event{Type: controlruntime.EventSubAgentStarted, Payload: controlruntime.SubAgentPayload{ID: d.id, AttemptID: "first", AttemptSeq: 1}}})
		} else {
			item := controlruntime.SubagentSummary{ID: d.id, Recorded: true, Status: "running", Prompt: "inspect", LatestAttempt: &controlruntime.SubagentAttemptSummary{ID: "first", Seq: 1, Status: "running", Prompt: "inspect", TranscriptStart: 1, TranscriptEnd: 1}}
			m.Update(taskListMsg{generation: m.overlay.generation, request: m.overlay.listRequest, page: controlruntime.SubagentPage{SessionID: "parent", Items: []controlruntime.SubagentSummary{item}}})
		}
		if d.attempt == nil || d.attempt.ID != "first" || !d.isLatestAttempt() || d.newAttempt {
			t.Fatalf("queued task did not adopt first execution (event=%v)", viaEvent)
		}
		if d.info.Status != "running" || d.detailStatus() != "running" || d.promptText() != "inspect" || d.info.QueueReason != "" || d.info.Phase != "" {
			t.Fatalf("inconsistent start event=%v: status=%q prompt=%q phase=%q reason=%q", viaEvent, d.detailStatus(), d.promptText(), d.info.Phase, d.info.QueueReason)
		}
		sendTaskOutput(m, 1, controlruntime.SubAgentOutput{ID: d.id, AttemptID: "first", MessageSeq: 2, Kind: "text_delta", Text: "working"})
		if d.liveMessage == nil {
			t.Fatal("first execution's live text was ignored")
		}
	}
}

func TestTaskStreamingFitsTerminalSizes(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	sendTaskOutput(m, 1, controlruntime.SubAgentOutput{ID: d.id, MessageSeq: 5, Kind: "message", Text: strings.Repeat("实时输出，检查接口。\n", 20), Reasoning: "思考：核对测试证据。"})
	for _, size := range [][2]int{{20, 6}, {40, 16}, {80, 24}, {160, 40}} {
		m.width, m.height = size[0], size[1]
		m.rebuildTaskDetail()
		view := m.View(size[0], size[1])
		lines := strings.Split(view, "\n")
		if len(lines) > size[1] {
			t.Fatalf("stream overflows height at %v", size)
		}
		for _, line := range lines {
			if ansi.StringWidth(line) > size[0] {
				t.Fatalf("stream overflows width at %v", size)
			}
		}
	}
}

func TestTaskReconnectKeepsLifecycleWatermark(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	sendTaskOutput(m, 10, controlruntime.SubAgentOutput{ID: d.id, MessageSeq: 5, Kind: "message", Text: "current"})
	m.Update(taskEventMsg{generation: m.overlay.generation, request: m.overlay.streamRequest, id: d.id, ok: true, event: controlruntime.Event{Sequence: 11, Type: controlruntime.EventSubAgentUpdated, Payload: controlruntime.SubAgentPayload{ID: d.id, Status: "running", Phase: "current phase"}}})
	// Output, tool events and lifecycle events share a single replay cursor.
	sendTaskOutput(m, 11, controlruntime.SubAgentOutput{ID: d.id, MessageSeq: 5, Kind: "text_delta", Text: "duplicate"})
	m.Update(taskEventMsg{generation: m.overlay.generation, request: m.overlay.streamRequest, id: d.id, ok: true, event: controlruntime.Event{
		Sequence: 10, Type: controlruntime.EventToolStarted, Payload: controlruntime.ToolPayload{CallID: "stale", ToolName: "read"},
	}})
	if _, found := d.tools["stale"]; found || d.liveMessage == nil || d.liveMessage.text.String() != "current" {
		t.Fatal("replayed events changed the current output or tool list")
	}
	rt := &replayTaskRuntime{}
	m.Runtime = rt
	m.subscribeTask()()
	if rt.filter.After != 11 {
		t.Fatalf("reconnect replays already seen lifecycle: after=%d", rt.filter.After)
	}
}

func TestTaskReplayDoesNotRewindSnapshotStatus(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	d.info.Status, d.info.Phase, d.info.UpdatedAt = "completed", "latest phase", time.Now()
	m.Update(taskEventMsg{generation: m.overlay.generation, request: m.overlay.streamRequest, id: d.id, ok: true, event: controlruntime.Event{Sequence: 1, Time: d.info.UpdatedAt.Add(-time.Second), Type: controlruntime.EventSubAgentStarted, Payload: controlruntime.SubAgentPayload{ID: d.id, Status: "running", Phase: "old phase"}}})
	if d.info.Status != "completed" || d.info.Phase != "latest phase" {
		t.Fatal("historical replay rewound the snapshot")
	}
}

func TestTaskStreamWaitsForInitialHistory(t *testing.T) {
	m := openedTaskModel(t)
	m.openSelectedTask()
	d := m.overlay.detail
	sendTaskOutput(m, 1, controlruntime.SubAgentOutput{ID: d.id, MessageSeq: 5, Kind: "message", Text: "pending live text"})
	if d.framePending {
		t.Fatal("stream scheduled an intermediate frame before initial history")
	}
	m.Update(taskHistoryMsg{generation: m.overlay.generation, request: d.request, id: d.id, page: taskTestHistory()})
	if !strings.Contains(m.View(80, 24), "pending live text") {
		t.Fatal("loading the history snapshot lost newer live text")
	}
}

func TestTaskReopenKeepsCachedDetailStable(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	w, h := m.width, m.height
	before := m.View(w, h)
	m.Key(tea.KeyPressMsg{Code: tea.KeyEscape})
	m.openSelectedTask()
	m.overlay.detail.attemptsLoading = true // Background metadata refresh also keeps the cached view stable.
	if after := m.View(w, h); after != before {
		t.Fatal("reopening cached detail flashed a loading state or cleared its content")
	}
}

func TestTaskDetailIgnoresUpdatesFromAnotherSessionWithSameTaskID(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	event := controlruntime.Event{Sequence: 10, SessionID: "other", Type: controlruntime.EventToolStarted, Payload: controlruntime.ToolPayload{SubAgentID: d.id, CallID: "reading", ToolName: "read"}}
	deliver := func() {
		m.Update(taskEventMsg{generation: m.overlay.generation, request: m.overlay.streamRequest, id: d.id, ok: true, event: event})
	}
	deliver()
	if _, ok := d.tools["reading"]; ok {
		t.Error("foreign session's tool appeared in the selected task")
	}
	event.SessionID = d.info.SessionID
	event.Sequence++
	deliver()
	if _, ok := d.tools["reading"]; !ok {
		t.Error("selected task's tool missing")
	}
}

func TestTaskEndWithoutStatusStaysSettledAcrossViews(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	s, d := m.overlay, m.overlay.detail
	send := func(seq uint64, kind controlruntime.EventType, status string) {
		ev := controlruntime.Event{Sequence: seq, Type: kind, Payload: controlruntime.SubAgentPayload{ID: d.id, Status: status}}

		m.handleTaskEvent(taskEventMsg{generation: s.generation, request: s.streamRequest, id: d.id, ok: true, event: ev})
	}
	send(1, controlruntime.EventSubAgentEnded, "")
	send(2, controlruntime.EventSubAgentUpdated, "running")
	if d.detailStatus() != "unknown" || s.selectedItem().Status != "unknown" {
		t.Fatalf("detail=%q list=%q", d.detailStatus(), s.selectedItem().Status)
	}
}

func TestTaskStatusIgnoresOldAttemptsAndRefreshesLegacyEnd(t *testing.T) {
	attempt := &controlruntime.SubagentAttemptSummary{ID: "current", Seq: 2, Status: "running"}
	d := taskDetail{attempt: attempt, info: controlruntime.SubagentSummary{LatestAttempt: cloneTaskAttempt(attempt), Status: "running", UpdatedAt: time.Now()}}
	ev := controlruntime.Event{Type: controlruntime.EventSubAgentEnded}
	for _, tc := range []struct {
		id      string
		refresh bool
	}{
		{"old", false}, {"", true}, {"current", false},
	} {
		ev.Time = d.info.UpdatedAt.Add(-time.Second)
		if tc.id != "current" {
			ev.Time = time.Time{}
		}
		refresh := d.applyTaskStatus(ev, controlruntime.SubAgentPayload{AttemptID: tc.id, Status: "failed"})
		if refresh != tc.refresh || d.info.Status != "running" || d.attempt.Status != "running" || d.pendingChange != frameClean {
			t.Fatalf("event %q refresh=%t status=%s", tc.id, refresh, d.info.Status)
		}
	}
}

func TestQueuedTaskRejectsStaleStartBeforeAdoptingAttempt(t *testing.T) {
	m := openedTaskModel(t)
	now := time.Now()
	s := m.overlay
	s.listPage.Items = []controlruntime.SubagentSummary{{ID: "queued", Status: "queued", Prompt: "current", UpdatedAt: now}}
	s.selected = "queued"
	m.openSelectedTask()
	d := s.detail
	send := func(seq uint64, at time.Time, id string) {
		m.Update(taskEventMsg{generation: s.generation, request: s.streamRequest, id: d.id, ok: true, event: controlruntime.Event{
			Sequence: seq, Time: at, Type: controlruntime.EventSubAgentStarted,
			Payload: controlruntime.SubAgentPayload{ID: d.id, AttemptID: id, AttemptSeq: 1, Status: "running", Prompt: id},
		}})
	}
	send(1, now.Add(-time.Second), "old")
	send(2, now, "duplicate")
	if d.attempt != nil || d.info.LatestAttempt != nil || d.info.Status != "queued" || d.eventSeq != 2 {
		t.Fatalf("stale start changed queued task: attempt=%+v status=%s cursor=%d", d.attempt, d.info.Status, d.eventSeq)
	}
	send(3, now.Add(time.Second), "current")
	if d.attempt == nil || d.attempt.ID != "current" || d.info.Status != "running" {
		t.Fatal("fresh start lost")
	}
}

func TestTaskArchiveInvalidatesPendingSubscription(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	s := m.overlay
	request := s.streamRequest
	s.detail.info.SessionID = "archive"
	if m.subscribeTask() != nil {
		t.Fatal("archive opened a live stream")
	}
	ch := make(chan controlruntime.Event)
	defer close(ch)
	m.Update(taskSubscribedMsg{generation: s.generation, request: request, id: s.detail.id, events: ch})
	m.Update(taskEventMsg{generation: s.generation, request: request, id: s.detail.id, ok: true, event: controlruntime.Event{Sequence: 42}})
	if s.stream != nil || s.detail.eventSeq != 0 || !s.subscribeRetryAt.IsZero() {
		t.Fatal("archive accepted a stale stream or scheduled a retry")
	}
}

func TestTaskEmptyStreamRetriesWithoutLosingCursor(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	s := m.overlay
	d := s.detail
	d.eventSeq = 17
	d.framePending = true
	request := s.streamRequest
	m.Update(taskSubscribedMsg{generation: s.generation, request: request, id: d.id})
	if s.streamCancel != nil || s.subscribeRetryAt.IsZero() || d.framePending || d.eventSeq != 17 {
		t.Fatal("empty stream did not release the subscription and preserve the replay cursor")
	}
	for _, stale := range []uint64{0, request} {
		m.Update(taskEventMsg{generation: s.generation, request: stale, id: d.id, ok: true, event: controlruntime.Event{Sequence: 18}})
	}
	if d.eventSeq != 17 {
		t.Fatal("retired subscription advanced replay cursor")
	}
}

func TestTaskLateListCannotUndoLiveTransition(t *testing.T) {
	for _, tc := range []struct {
		name, from, to string
		kind           controlruntime.EventType
		previous       *controlruntime.SubagentAttemptSummary
	}{
		{"first start", "queued", "running", controlruntime.EventSubAgentStarted, nil},
		{"resume", "waiting_dependencies", "running", controlruntime.EventSubAgentStarted, &controlruntime.SubagentAttemptSummary{ID: "old", Seq: 1, Status: "completed"}},
		{"user decision", "running", "waiting_question", controlruntime.EventSubAgentUpdated, &controlruntime.SubagentAttemptSummary{ID: "now", Seq: 2, Status: "running"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := openedTaskModel(t)
			s := m.overlay
			row := controlruntime.SubagentSummary{ID: s.selected, SessionID: s.sessionID, Status: tc.from, Recorded: tc.previous != nil, LatestAttempt: tc.previous}
			s.listPage.Items = []controlruntime.SubagentSummary{row}
			m.openSelectedTask()
			d := s.detail
			m.loadTasks()
			late := taskListMsg{generation: s.generation, request: s.listRequest, page: controlruntime.SubagentPage{SessionID: s.sessionID, Items: []controlruntime.SubagentSummary{row}, Total: 1}}
			m.handleTaskEvent(taskEventMsg{generation: s.generation, request: s.streamRequest, id: d.id, ok: true, event: controlruntime.Event{
				Sequence: 1, Type: tc.kind, Payload: controlruntime.SubAgentPayload{ID: d.id, AttemptID: "now", AttemptSeq: 2, Status: tc.to},
			}})
			sendTaskOutput(m, 2, controlruntime.SubAgentOutput{ID: d.id, AttemptID: "now", MessageSeq: 5, Kind: "message", Text: "fresh"})
			m.handleTaskList(late)
			for _, item := range []controlruntime.SubagentSummary{d.info, s.selectedItem()} {
				current := item.CurrentAttempt()
				if item.Status != tc.to || current == nil || current.ID != "now" || current.Status != tc.to {
					t.Errorf("late list restored %q, attempt %+v", item.Status, current)
				}
			}
			if d.detailStatus() != tc.to || !d.isLatestAttempt() || d.liveMessage == nil || d.liveMessage.text.String() != "fresh" {
				t.Fatalf("live detail lost after old poll: status=%s", d.detailStatus())
			}
			if tc.previous != nil && tc.previous.Status == tc.to {
				t.Error("event mutated the reader's snapshot")
			}
			// A genuinely later submission can still queue a new attempt.
			m.loadTasks()
			next := d.info
			next.Status, next.BeforeAttempt, next.Prompt = "queued", true, "next assignment"
			m.handleTaskList(taskListMsg{generation: s.generation, request: s.listRequest, page: controlruntime.SubagentPage{SessionID: s.sessionID, Items: []controlruntime.SubagentSummary{next}, Total: 1}})
			if d.attempt != nil || d.liveMessage != nil || d.info.Prompt != next.Prompt {
				t.Error("a new admission did not replace the previous execution")
			}
		})
	}
}

func TestActivityBuffersTextAndCoalescesToolFrames(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	s, d := m.overlay, m.overlay.detail
	processKey(m, "enter")
	processKey(m, "up")
	selected := d.process.selected
	sendTaskOutput(m, 1, controlruntime.SubAgentOutput{ID: d.id, MessageSeq: 5, Kind: "text_delta", Text: "reply in progress"})
	if d.framePending || d.pendingChange != frameClean {
		t.Error("text-only event requested a tool list rebuild")
	}
	before := len(d.process.calls)
	for _, preview := range []string{"first", "latest"} {
		m.Update(taskEventMsg{generation: s.generation, request: s.streamRequest, id: d.id, ok: true, event: controlruntime.Event{
			Type: controlruntime.EventToolPreview, Payload: controlruntime.ToolPayload{CallID: "preview", ToolName: "shell", Preview: preview},
		}})
	}
	if !d.framePending || len(d.process.calls) != before {
		t.Fatal("tool previews were not coalesced")
	}
	m.Update(taskFrameMsg{generation: s.generation, request: s.streamRequest, id: d.id})
	if d.process.selected != selected || len(d.process.calls) != before+1 || d.process.calls[before].content != "latest" {
		t.Fatal("coalescing lost the selection or latest tool preview")
	}
	processKey(m, "esc")
	if d.processing.OutputText() != "reply in progress" {
		t.Fatal("activity discarded buffered text")
	}
}

func TestTaskFrameKeepsTextAndToolsInEitherOrder(t *testing.T) {
	for _, textFirst := range []bool{true, false} {
		m := openedTaskModel(t)
		openTestDetail(m)
		s, d := m.overlay, m.overlay.detail
		text := func() {
			sendTaskOutput(m, 0, controlruntime.SubAgentOutput{ID: d.id, MessageSeq: 5, Kind: "message", Text: "updating"})
		}
		if textFirst {
			text()
		}
		m.Update(taskEventMsg{generation: s.generation, request: s.streamRequest, id: d.id, ok: true, event: controlruntime.Event{
			Type: controlruntime.EventToolCompleted, Payload: controlruntime.ToolPayload{CallID: "added", ToolName: "read", Output: "final"},
		}})
		if !textFirst {
			text()
		}
		m.Update(taskFrameMsg{generation: s.generation, request: s.streamRequest, id: d.id})
		blocks := d.processing.Blocks()
		last := blocks[len(blocks)-1]
		if d.processing.OutputText() != "updating" || last.CallID != "added" || !last.Done || last.Content != "final" {
			t.Fatalf("mixed frame lost a change (text first=%v)", textFirst)
		}
	}
}
