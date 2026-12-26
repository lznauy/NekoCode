package taskpanel

import (
	"testing"
	"time"

	controlruntime "nekocode/runtime"
)

func TestTaskHistoryDoesNotReloadUnchangedOrEmptyRecords(t *testing.T) {
	for _, empty := range []bool{false, true} {
		m := openedTaskModel(t)
		openTestDetail(m)
		d := m.overlay.detail
		d.info.TranscriptSeq = 0 // summary may lag a newer committed history page
		if empty {
			d.page = controlruntime.SubagentHistoryPage{}
		}
		request := d.request
		for i := 0; i < 3; i++ {
			m.Update(taskTickMsg{generation: m.overlay.generation})
		}
		if d.request != request || d.loading {
			t.Fatal("unchanged history repeatedly enters loading state")
		}
		m.Close()
	}
}

func TestTaskListRefreshUsesEventsAndLowFrequencyFallback(t *testing.T) {
	m := openedTaskModel(t)
	s := m.overlay
	now := time.Now()
	s.listQueriedAt = now
	if m.shouldRefreshTaskList(now.Add(time.Second)) {
		t.Fatal("idle list still polls every tick")
	}
	if !m.shouldRefreshTaskList(now.Add(IdleResyncInterval)) {
		t.Fatal("idle fallback disabled")
	}
	m.Busy = true
	if m.shouldRefreshTaskList(now.Add(time.Second)) || !m.shouldRefreshTaskList(now.Add(ActiveResyncInterval)) {
		t.Fatal("active fallback frequency incorrect")
	}
	m.MarkDirty()
	if m.shouldRefreshTaskList(now.Add(taskPollInterval/2)) || !m.shouldRefreshTaskList(now.Add(taskPollInterval)) {
		t.Fatal("event refresh is not coalesced")
	}
	request := s.listRequest
	m.loadTasks()
	if s.listDirty || s.listRequest != request+1 || m.shouldRefreshTaskList(now.Add(time.Hour)) {
		t.Fatal("refresh issued duplicate in-flight queries")
	}
	m.Close()
	if m.shouldRefreshTaskList(now.Add(time.Hour)) {
		t.Fatal("closed overlay queried task list")
	}
}

func TestTaskLabelPreservesMultibyteIDs(t *testing.T) {
	got := (&Model{}).taskLabel(controlruntime.SubagentSummary{ID: "后台任务一二三四五", Title: "执行"})
	if got != "后台任务一二三四 · 执行" {
		t.Fatalf("label = %q", got)
	}
}
