package taskpanel

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"nekocode/client/tui/components"
	"nekocode/client/tui/styles"
	controlruntime "nekocode/runtime"
)

func TestTaskListCrossPageSelection(t *testing.T) {
	for _, tt := range []struct {
		name   string
		input  tea.Msg
		upward bool
	}{
		{"up", tea.KeyPressMsg{Code: tea.KeyUp}, true},
		{"pgup", tea.KeyPressMsg{Code: tea.KeyPgUp}, true},
		{"wheel-up", tea.MouseWheelMsg{Button: tea.MouseWheelUp}, true},
		{"down", tea.KeyPressMsg{Code: tea.KeyDown}, false},
		{"pgdown", tea.KeyPressMsg{Code: tea.KeyPgDown}, false},
		{"wheel-down", tea.MouseWheelMsg{Button: tea.MouseWheelDown}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := openedTaskModel(t)
			s := m.overlay
			s.listOffset, s.appliedOffset = 1000, 1000
			s.listPage.HasMore, s.listPage.NextOffset = true, 2000
			s.listPage.Items = []controlruntime.SubagentSummary{{ID: "current"}}
			s.selected = "current"
			cmd := testNavigation(m, tt.input)
			if cmd == nil {
				t.Fatal("adjacent page was not requested")
			}
			wantOffset, wantSelected := 2000, "first"
			if tt.upward {
				wantOffset, wantSelected = 0, "last"
			}
			if s.listOffset != wantOffset {
				t.Fatalf("requested offset=%d, want %d", s.listOffset, wantOffset)
			}
			page := controlruntime.SubagentPage{SessionID: "parent", Total: 3000, HasMore: true, NextOffset: wantOffset + 1000, Items: []controlruntime.SubagentSummary{{ID: "first"}, {ID: "last"}}}
			m.Update(taskListMsg{generation: s.generation, request: s.listRequest, page: page})
			if s.selected != wantSelected {
				t.Fatalf("selected=%s, want %s", s.selected, wantSelected)
			}
		})
	}
}

func TestTaskListNewQuerySelectsFirstItem(t *testing.T) {
	m := openedTaskModel(t)
	s := m.overlay
	s.appliedOffset = 1000
	s.appliedFilter.query = "old query"
	s.query = "new query"
	s.listOffset = 0
	s.selected = "old-result"
	s.listPage.Items = []controlruntime.SubagentSummary{{ID: "old-result"}}
	m.loadTasks()
	page := controlruntime.SubagentPage{SessionID: "parent", Items: []controlruntime.SubagentSummary{{ID: "first"}, {ID: "last"}}}
	m.Update(taskListMsg{generation: s.generation, request: s.listRequest, page: page})
	if s.selected != "first" {
		t.Fatalf("new query selected=%s, want first", s.selected)
	}
}

func TestTaskListRecoversAfterOtherWindowRemovesPages(t *testing.T) {
	m := openedTaskModel(t)
	s := m.overlay
	s.listOffset, s.appliedOffset = 3000, 3000
	page := controlruntime.SubagentPage{SessionID: "parent", Total: 1001, NextOffset: 1001}
	_, cmd := m.Update(taskListMsg{generation: s.generation, request: s.listRequest, page: page})
	if cmd == nil || !s.listLoading || s.listOffset != 1000 {
		t.Fatalf("expired page did not reload last available page: offset=%d loading=%v", s.listOffset, s.listLoading)
	}
}

func TestTaskReopenSelectsLatestAttempt(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	first := &controlruntime.SubagentAttemptSummary{ID: "first", Seq: 1, Status: "completed", TranscriptStart: 1, TranscriptEnd: 4}
	d.attempt = cloneTaskAttempt(first)
	d.info.LatestAttempt = cloneTaskAttempt(first)
	d.eventSeq = 100
	m.Key(tea.KeyPressMsg{Code: tea.KeyEscape})
	latest := &controlruntime.SubagentAttemptSummary{ID: "second", Seq: 2, Status: "running", Prompt: "continue", TranscriptStart: 5, TranscriptEnd: 5}
	for i := range m.overlay.listPage.Items {
		if m.overlay.listPage.Items[i].ID == d.id {
			m.overlay.listPage.Items[i].LatestAttempt = latest
			m.overlay.listPage.Items[i].TranscriptSeq = 5
			m.overlay.listPage.Items[i].Status = "running"
		}
	}
	cmd := m.openSelectedTask()
	if cmd == nil || d.attempt.ID != latest.ID || d.process != nil || d.eventSeq != 0 || len(d.page.Records) != 0 || !d.follow {
		t.Fatalf("reopening reused old attempt state: attempt=%+v", d.attempt)
	}
}

func TestTaskDelayedLatestSummaryRespectsPausedReading(t *testing.T) {
	for _, paused := range []bool{false, true} {
		m := openedTaskModel(t)
		openTestDetail(m)
		d := m.overlay.detail
		first := &controlruntime.SubagentAttemptSummary{ID: "first", Seq: 1, Status: "completed", TranscriptStart: 1, TranscriptEnd: 4}
		d.attempt, d.info.LatestAttempt = cloneTaskAttempt(first), cloneTaskAttempt(first)
		d.follow = !paused
		page := taskTestPage()
		page.Items[0].LatestAttempt = &controlruntime.SubagentAttemptSummary{ID: "second", Seq: 2, Status: "running", TranscriptStart: 5, TranscriptEnd: 5}
		page.Items[0].TranscriptSeq = 5
		m.Update(taskListMsg{generation: m.overlay.generation, request: m.overlay.listRequest, page: page})
		want := "second"
		if paused {
			want = "first"
		}
		if d.attempt.ID != want {
			t.Fatalf("paused=%v: selected %s, want %s", paused, d.attempt.ID, want)
		}
		if paused && !d.newAttempt {
			t.Fatal("paused reader lost new attempt notification")
		}
	}
}

type taskScrollFixture struct{}

func (taskScrollFixture) Render(int) string {
	return strings.Repeat("scroll row\n", 199) + "scroll row"
}

func (taskScrollFixture) Height(int) int { return 200 }

func TestTaskDetailScrollInteractionMatchesMain(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	d.list.SetItems(taskScrollFixture{})
	d.list.SetSize(70, 12)
	d.list.ScrollToBottom()
	sty := styles.DefaultStyles()
	main := components.NewMessages(70, 12, &sty)
	main.SetItems(taskScrollFixture{})
	main.SetSize(70, 12)
	main.Processing = true
	main.SetRenderingSuspended(false)
	main.GotoBottom()
	main.Render()
	inputs := []tea.Msg{
		tea.MouseWheelMsg{Button: tea.MouseWheelUp},
		tea.KeyPressMsg{Code: tea.KeyPgUp},
		tea.KeyPressMsg{Code: tea.KeyUp},
		tea.KeyPressMsg{Code: tea.KeyDown},
		tea.KeyPressMsg{Code: tea.KeyPgDown},
		tea.MouseWheelMsg{Button: tea.MouseWheelDown},
		tea.KeyPressMsg{Code: tea.KeyPgDown},
	}
	for _, input := range inputs {
		main.Update(input)
		testNavigation(m, input)
		if got, want := d.list.ScrollY(), main.ScrollY(); got != want {
			t.Fatalf("%T %v: task scroll=%d, main=%d", input, input, got, want)
		}
		if d.follow != main.Follow {
			t.Fatalf("%v: task follow=%v, main=%v", input, d.follow, main.Follow)
		}
	}
}

func TestTaskEndReturnsImmediatelyWithoutWaitingForHistory(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	d.list.SetItems(taskScrollFixture{})
	d.list.SetSize(70, 12)
	d.list.ScrollToTop()
	d.follow = false
	m.Key(tea.KeyPressMsg{Code: tea.KeyEnd})
	if !d.list.AtBottom() || !d.follow {
		t.Fatal("End waited for history I/O before returning to bottom")
	}
}

func seedTaskOlderPage(m *Model) {
	d := m.overlay.detail
	d.cursors = []int{0, 3}
	d.loadedCursor = 3
	d.fullPrompt = new(strings.Repeat("old page content ", 200))
	d.page = controlruntime.SubagentHistoryPage{Before: 1, End: 2, Total: 4, Records: []controlruntime.SubagentRecord{
		{Sequence: 1, Role: "user", Content: strings.Repeat("old page content ", 200)},
		{Sequence: 2, Role: "assistant", Content: "older response"},
	}}
	d.follow = false
	m.rebuildTaskDetail()
}

func TestTaskEndThenScrollUpKeepsHistoryCursor(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	seedTaskOlderPage(m)
	d := m.overlay.detail
	cmd := m.Key(tea.KeyPressMsg{Code: tea.KeyEnd})
	m.Key(tea.KeyPressMsg{Code: tea.KeyUp})
	index, line := d.list.ViewportAnchor()
	applyAttemptCommands(t, m, cmd)
	gotIndex, gotLine := d.list.ViewportAnchor()
	if d.follow || d.page.End != 2 || len(d.cursors) != 2 || d.loadedCursor != 3 || index != gotIndex || line != gotLine {
		t.Fatalf("late End reply disturbed paused reader: follow=%v end=%d cursors=%v loaded=%d", d.follow, d.page.End, d.cursors, d.loadedCursor)
	}
}

func TestTaskPagingOlderStartsAtTop(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	d.follow = false
	d.fullPrompt = new(strings.Repeat("older page ", 300))
	older := controlruntime.SubagentHistoryPage{Before: 1, End: 2, Total: 4, Records: []controlruntime.SubagentRecord{
		{Sequence: 1, Role: "user", Content: *d.fullPrompt},
		{Sequence: 2, Role: "assistant", Content: "older response"},
	}}
	m.Update(taskHistoryMsg{generation: m.overlay.generation, request: d.request, id: d.id, before: 3, page: older})
	if d.list.ScrollY() != 0 || d.follow {
		t.Fatalf("older page opened away from top: scroll=%d follow=%v", d.list.ScrollY(), d.follow)
	}
}

func TestTaskPagingBackToNewestResumesFollow(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	seedTaskOlderPage(m)
	d := m.overlay.detail
	d.list.ScrollToBottom()
	cmd := m.Key(tea.KeyPressMsg{Code: tea.KeyDown})
	if cmd == nil {
		t.Fatal("newer page was not requested")
	}
	m.Update(cmd())
	if !d.follow || !d.list.AtBottom() || len(d.cursors) != 1 || d.loadedCursor != 0 {
		t.Fatalf("newest page did not resume follow: follow=%v bottom=%v cursors=%v loaded=%d", d.follow, d.list.AtBottom(), d.cursors, d.loadedCursor)
	}
}

func TestTaskNewerPageReplyRespectsContinuedReading(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	seedTaskOlderPage(m)
	d := m.overlay.detail
	d.list.ScrollToBottom()
	cmd := m.Key(tea.KeyPressMsg{Code: tea.KeyDown})
	m.Key(tea.KeyPressMsg{Code: tea.KeyUp})
	index, line := d.list.ViewportAnchor()
	m.Update(cmd())
	gotIndex, gotLine := d.list.ViewportAnchor()
	if d.follow || d.loadedCursor != 3 || d.page.End != 2 || len(d.cursors) != 2 || index != gotIndex || line != gotLine {
		t.Fatalf("newer page reply interrupted reading: follow=%v loaded=%d end=%d", d.follow, d.loadedCursor, d.page.End)
	}
}

func TestTaskOlderPageReplyRespectsContinuedReading(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	d.follow = false
	d.fullPrompt = new(strings.Repeat("current page ", 300))
	d.page = controlruntime.SubagentHistoryPage{Before: 3, End: 4, Total: 4, HasMore: true, Records: []controlruntime.SubagentRecord{
		{Sequence: 3, Role: "assistant", Content: strings.Repeat("current page ", 300)},
		{Sequence: 4, Role: "assistant", Content: "current response"},
	}}
	m.rebuildTaskDetail()
	d.list.ScrollToTop()
	cmd := m.Key(tea.KeyPressMsg{Code: tea.KeyUp})
	m.Key(tea.KeyPressMsg{Code: tea.KeyDown})
	index, line := d.list.ViewportAnchor()
	reply := cmd().(taskHistoryMsg)
	reply.page = controlruntime.SubagentHistoryPage{Before: 1, End: 2, Total: 4, Records: []controlruntime.SubagentRecord{{Sequence: 1, Role: "user", Content: "older prompt"}, {Sequence: 2, Role: "assistant", Content: "older response"}}}
	m.Update(reply)
	gotIndex, gotLine := d.list.ViewportAnchor()
	if d.loadedCursor != 0 || d.page.End != 4 || index != gotIndex || line != gotLine {
		t.Fatalf("older page reply interrupted reading: loaded=%d end=%d", d.loadedCursor, d.page.End)
	}
}

func TestTaskCompactSwitchThenScrollKeepsHistoryCursor(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	seedTaskOlderPage(m)
	d := m.overlay.detail
	d.fullPrompt = new(strings.Repeat("delegated prompt ", 300))
	processKey(m, "p")
	processKey(m, "p")
	cmd := processKey(m, "end")
	m.Key(tea.KeyPressMsg{Code: tea.KeyUp})
	index, line := d.list.ViewportAnchor()
	applyAttemptCommands(t, m, cmd)
	gotIndex, gotLine := d.list.ViewportAnchor()
	if d.follow || d.process != nil || d.loadedCursor != 3 || len(d.cursors) != 2 || d.page.End != 2 || index != gotIndex || line != gotLine {
		t.Fatalf("compact switch lost paused history cursor: follow=%v cursor=%d cursors=%v end=%d", d.follow, d.loadedCursor, d.cursors, d.page.End)
	}
}

func TestTaskPausedResizeClampsViewportAtContentEnd(t *testing.T) {
	for _, inspector := range []bool{false, true} {
		t.Run(fmt.Sprint(inspector), func(t *testing.T) {
			m := openedTaskModel(t)
			openTestDetail(m)
			d := m.overlay.detail
			d.follow = false
			d.list.SetItems(taskScrollFixture{})
			d.list.SetSize(70, 12)
			d.list.ScrollToBottom()
			list := d.list
			if inspector {
				d.inspector = components.NewList(taskScrollFixture{})
				list = d.inspector
				list.SetSize(70, 12)
				list.ScrollToBottom()
			}
			m.Resize(100, 60)
			maxOffset := max(0, list.TotalContentHeight()-list.Height())
			if list.ScrollY() > maxOffset {
				t.Fatalf("resize left blank rows: offset=%d max=%d height=%d", list.ScrollY(), maxOffset, list.Height())
			}
			if d.follow {
				t.Fatal("resize unexpectedly enabled follow")
			}
		})
	}
}

func TestTaskLegacyHistoryCanPageBothDirections(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	d.fullPrompt = new("")
	d.page.Before, d.page.HasMore = 3, true
	d.page.Records = d.page.Records[2:]
	m.rebuildTaskDetail()
	d.list.ScrollToTop()
	load := processKey(m, "up")
	if load == nil {
		t.Fatal("missing older request")
	}
	reply := load().(taskHistoryMsg)
	reply.page = controlruntime.SubagentHistoryPage{Before: 1, End: 2, Total: 4, Records: taskTestHistory().Records[:2]}
	m.Update(reply)
	if d.atLatestTail() || d.currentCursor() != 3 {
		t.Fatalf("older page reported as latest: cursors=%v", d.cursors)
	}
	d.list.ScrollToBottom()
	load = processKey(m, "down")
	if load == nil {
		t.Fatal("missing return to latest")
	}
	reply = load().(taskHistoryMsg)
	if reply.before != 0 {
		t.Fatalf("latest cursor=%d", reply.before)
	}
	m.Update(reply)
	if !d.atLatestTail() || !d.follow {
		t.Fatal("did not resume following latest history")
	}
}

func TestTaskAttemptPickerKeepsOldestVisible(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	for seq := 1; seq <= 30; seq++ {
		d.attempts.Attempts = append(d.attempts.Attempts, controlruntime.SubagentAttemptSummary{ID: fmt.Sprint(seq), Seq: seq})
	}
	processKey(m, "/")
	processKey(m, "end")
	d.attemptsErr = "temporary page failure"
	for _, height := range []int{12, 20} {
		view := m.View(85, height)
		if !strings.Contains(view, "第 1 轮") || !strings.Contains(view, "temporary page failure") {
			t.Fatalf("height %d hid selected attempt or retry message", height)
		}
	}
}

func TestTaskAttemptPickerKeepsSelectionAcrossRefresh(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	d.attempts.Attempts = []controlruntime.SubagentAttemptSummary{{ID: "one", Seq: 1}, {ID: "two", Seq: 2}}
	processKey(m, "/")
	processKey(m, "down")
	page := d.attempts
	page.Attempts = append(page.Attempts, controlruntime.SubagentAttemptSummary{ID: "three", Seq: 3})
	m.Update(taskAttemptsMsg{generation: m.overlay.generation, request: d.attemptRequest, id: d.id, page: page})
	processKey(m, "enter")
	if d.attempt.ID != "one" {
		t.Fatalf("refresh changed selected attempt to %q", d.attempt.ID)
	}
}

func TestTaskAttemptPickerRefreshRetainsLoadedPages(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	apply := func(before, first, last int) {
		page := controlruntime.SubagentAttemptPage{Before: first, End: last, Total: max(last, 205), HasMore: first > 1}
		for seq := first; seq <= last; seq++ {
			page.Attempts = append(page.Attempts, controlruntime.SubagentAttemptSummary{ID: fmt.Sprint(seq), Seq: seq})
		}
		m.Update(taskAttemptsMsg{generation: m.overlay.generation, request: d.attemptRequest, id: d.id, before: before, page: page})
	}
	apply(0, 106, 205)
	apply(106, 6, 105)
	processKey(m, "/")
	processKey(m, "end")
	apply(0, 107, 206)
	if d.selectedAttemptID != "6" || d.attempts.Before != 6 || !d.attempts.HasMore || len(d.attempts.Attempts) != 201 {
		t.Fatalf("after refresh: selected=%s cursor=%d more=%t count=%d", d.selectedAttemptID, d.attempts.Before, d.attempts.HasMore, len(d.attempts.Attempts))
	}
	apply(6, 1, 5)
	processKey(m, "enter")
	if d.attempt == nil || d.attempt.ID != "6" || d.attempts.HasMore {
		t.Fatalf("opening selection after pagination: attempt=%v more=%t", d.attempt, d.attempts.HasMore)
	}
}

func TestTaskAttemptPickerUsesFinishedAttemptWhenPagesDisagree(t *testing.T) {
	for _, finishedInList := range []bool{true, false} {
		m := openedTaskModel(t)
		openTestDetail(m)
		d := m.overlay.detail
		running := controlruntime.SubagentAttemptSummary{ID: "worker-1", Seq: 1, Status: "running", TranscriptEnd: 2}
		done := running
		done.Status, done.Result, done.TranscriptEnd = "completed", "result", 4
		done.EndedAt = done.StartedAt.Add(time.Minute)
		list, archive := running, done
		if finishedInList {
			list, archive = done, running
		}
		d.info.LatestAttempt, d.attempt = &list, &list
		d.attempts.Attempts = []controlruntime.SubagentAttemptSummary{archive}
		processKey(m, "/")
		processKey(m, "enter")
		if d.attempt.Status != "completed" || d.attempt.Result != "result" || d.currentCursor() != 5 {
			t.Fatalf("finished in task list=%t: reopened attempt %+v", finishedInList, d.attempt)
		}
	}
}

func TestTaskSearchMultiRuneInputRespectsLimit(t *testing.T) {
	m := openedTaskModel(t)
	processKey(m, "/")
	prefix := strings.Repeat("界", 255)
	m.Paste(prefix)
	m.Key(tea.KeyPressMsg{Code: '好', Text: "好🙂"})
	if m.overlay.query != prefix+"好" {
		t.Fatalf("query has %d characters after multi-rune input", len([]rune(m.overlay.query)))
	}
}

func TestPendingTaskSearchCannotOpenPreviousResult(t *testing.T) {
	m := openedTaskModel(t)
	s := m.overlay
	processKey(m, "/")
	processKey(m, "z")
	queryRequest := s.listRequest
	if !strings.Contains(m.View(80, 24), "正在加载子任务") {
		t.Fatal("unresolved search presented as empty")
	}
	processKey(m, "enter")
	processKey(m, "enter")
	if s.detail != nil || len(s.listPage.Items) != 0 {
		t.Fatalf("old search result was still actionable while loading %q", s.query)
	}
	m.Update(taskListMsg{generation: s.generation, request: queryRequest, page: controlruntime.SubagentPage{SessionID: s.sessionID, Items: []controlruntime.SubagentSummary{{ID: "z", SessionID: s.sessionID}}, Total: 1}})
	processKey(m, "enter")
	if s.detail == nil || s.detail.id != "z" {
		t.Fatal("new search result could not be opened")
	}
}

func TestTaskTailCatchesUpWhenArchiveAdvancesBeforeList(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	s, d := m.overlay, m.overlay.detail
	attempt := controlruntime.SubagentAttemptSummary{ID: "first", Seq: 1, Status: "running", TranscriptStart: 1, TranscriptEnd: 4}
	d.attempt, d.info.LatestAttempt = cloneTaskAttempt(&attempt), cloneTaskAttempt(&attempt)
	d.cursors = []int{5}
	page := taskTestHistory()
	page.Total = 6 // The history reader already sees two records beyond its exclusive cursor.
	m.Update(taskHistoryMsg{generation: s.generation, request: d.request, id: d.id, before: 5, page: page})
	attempt.TranscriptEnd = 6
	info := d.info
	info.LatestAttempt, info.TranscriptSeq = &attempt, 6
	m.Update(taskListMsg{generation: s.generation, request: s.listRequest, page: controlruntime.SubagentPage{SessionID: s.sessionID, Items: []controlruntime.SubagentSummary{info}, Total: 1}})
	m.Update(taskTickMsg{generation: s.generation})
	if !d.loading || d.seenTranscriptSeq > d.page.End {
		t.Fatalf("reader did not catch up: loading=%v seen=%d last visible=%d", d.loading, d.seenTranscriptSeq, d.page.End)
	}
}

func TestTaskScopeChangeDoesNotSelectEndOfNewList(t *testing.T) {
	m := openedTaskModel(t)
	s := m.overlay
	s.listOffset, s.appliedOffset = ListPageSize, ListPageSize
	if cmd := m.taskListKey("a"); cmd == nil {
		t.Fatal("all-session list not requested")
	}
	page := controlruntime.SubagentPage{Total: 2, Items: []controlruntime.SubagentSummary{
		{SessionID: "first", ID: "task"}, {SessionID: "last", ID: "task"},
	}}
	m.Update(taskListMsg{generation: s.generation, request: s.listRequest, page: page})
	if s.selectedIndex() != 0 || s.selectedItem().SessionID != "first" {
		t.Fatalf("selected %q on new scope", s.selected)
	}
}

func TestTaskPageKeysUseVisibleRowsAndStopAtLoadedBoundary(t *testing.T) {
	m := openedTaskModel(t)
	s := m.overlay
	m.width, m.height = 64, 10
	s.listPage.Items = nil
	for i := range 13 {
		s.listPage.Items = append(s.listPage.Items, controlruntime.SubagentSummary{ID: fmt.Sprint(i), Title: fmt.Sprintf("item%02d", i), Status: "running"})
	}
	s.selected = s.listPage.Items[0].ID
	s.listPage.Total, s.listPage.HasMore, s.listPage.NextOffset = 14, true, 13
	visible := strings.Count(m.View(m.width, m.height), "item")
	if visible < 2 || visible >= 10 {
		t.Fatalf("expected a short page, got %d rows", visible)
	}
	m.moveTaskSelection("pgdown")
	if s.selectedIndex() != visible {
		t.Fatalf("moved to %d with %d visible rows", s.selectedIndex(), visible)
	}
	m.moveTaskSelection("pgup")
	if s.selectedIndex() != 0 {
		t.Fatalf("returned to %d", s.selectedIndex())
	}
	s.selected = s.listPage.Items[11].ID
	if cmd := m.moveTaskSelection("pgdown"); cmd != nil || s.selectedIndex() != 12 {
		t.Fatal("skipped final loaded task")
	}
	if cmd := m.moveTaskSelection("pgdown"); cmd == nil || s.listOffset != 13 {
		t.Fatal("next page not requested")
	}
}

func TestTaskRepeatedUpCannotSkipAnUnloadedPage(t *testing.T) {
	m := openedTaskModel(t)
	s := m.overlay
	s.listOffset, s.appliedOffset = 2*ListPageSize, 2*ListPageSize
	s.selected = s.selectionKey(s.listPage.Items[0])
	if m.moveTaskSelection("up") == nil {
		t.Fatal("previous page not requested")
	}
	first := s.listRequest
	if m.moveTaskSelection("up") != nil || s.listRequest != first || s.listOffset != ListPageSize {
		t.Fatalf("skipped a pending page, offset=%d", s.listOffset)
	}
}

func testNavigation(m *Model, msg tea.Msg) tea.Cmd {
	if mouse, ok := msg.(tea.MouseMsg); ok {
		if mouse.Mouse().Button == tea.MouseWheelUp {
			return m.Wheel(tea.KeyPressMsg{Code: tea.KeyUp}, -3)
		}
		return m.Wheel(tea.KeyPressMsg{Code: tea.KeyDown}, 3)
	}
	return m.Key(msg.(tea.KeyPressMsg))
}
