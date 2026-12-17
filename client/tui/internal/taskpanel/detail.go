package taskpanel

import (
	"sort"

	tea "charm.land/bubbletea/v2"

	"nekocode/client/tui/components"
	"nekocode/client/tui/components/processing"
	controlruntime "nekocode/runtime"
)

type taskPromptFailure struct {
	cause error
	start int
}

// Pages and their result indexes are replaced together on every read.
type taskHistory struct {
	page               controlruntime.SubagentHistoryPage
	loadedCursor       int
	historyRetryBefore int
	cursors            []int
	historyLoaded      bool
	err                string
	committedResults   map[string]controlruntime.SubagentRecord
}

type taskDetail struct {
	taskHistory
	promptErr           *taskPromptFailure
	fullPrompt          *string
	id                  string
	info                controlruntime.SubagentSummary
	request             uint64
	loading             bool
	follow              bool
	newRecords          int
	list                *components.List
	entries             []taskEntry
	tools               map[string]liveTaskTool
	pendingChange       taskFrameChange
	inspector           *components.List
	inspectedEntry      *taskProcessCall
	output              *taskOutputWindow
	outputRequest       uint64
	attempt             *controlruntime.SubagentAttemptSummary
	attempts            controlruntime.SubagentAttemptPage
	attemptRequest      uint64
	attemptsLoading     bool
	attemptsErr         string
	attemptsRetryBefore int
	process             *taskProcessPage
	inspectorFollow     bool
	liveOrder           []string
	newAttempt          bool
	seenTranscriptSeq   int
	showAttempts        bool
	selectedAttemptID   string
	processing          *processing.ProcessingItem
	liveMessage         *taskLiveMessage
	eventSeq            uint64
	framePending        bool
}

type liveTaskTool struct {
	call              controlruntime.SubagentToolCall
	content, duration string
	done, isError     bool
}

func (m *Model) openSelectedTask() tea.Cmd {
	item := m.overlay.selectedItem()
	if item.GroupSize > 0 {
		cmd := m.changeTaskGroup(item.GroupID)
		if item.GroupSize == 1 {
			m.overlay.singleRequest = m.overlay.listRequest
		}
		return cmd
	}
	if item.ID == "" {
		return nil
	}
	return m.openTaskItem(item, item.CurrentAttempt())
}

func (m *Model) openTaskItem(item controlruntime.SubagentSummary, currentAttempt *controlruntime.SubagentAttemptSummary) tea.Cmd {
	s := m.overlay
	restored := false
	if s.detail == nil || !sameTask(s.detail.info, item) {
		s.generation++
		if s.listLoading {
			s.listDirty = true
		}
		s.listLoading = false
		if s.savedDetail != nil && sameTask(s.savedDetail.info, item) {
			restored = true
			s.detail = s.savedDetail
			s.savedDetail = nil
			if s.detail.acceptSummary(item) {
				return tea.Batch(m.selectTaskAttempt(currentAttempt), m.loadTaskAttempts(), taskTick(s.generation), taskAnimationTick(s.generation))
			}
		} else {
			s.detail = &taskDetail{
				id: item.ID, info: item, attempt: currentAttempt,
				taskHistory: newTaskHistory(currentAttempt), follow: true, seenTranscriptSeq: item.TranscriptSeq,
				tools: make(map[string]liveTaskTool), list: components.NewList(),
			}
		}
	}
	m.resizeTasks()
	historyCmd := m.loadTaskHistory(s.detail.currentCursor())
	if restored || historyCmd == nil {
		m.rebuildTaskDetail()
	}
	return tea.Batch(m.subscribeTask(), historyCmd, m.loadTaskAttempts(), taskTick(s.generation), taskAnimationTick(s.generation))
}

// acceptSummary updates the shared snapshot and reports whether following
// the current submission would require a new history. A reader may stay on
// a different attempt until explicitly switching or reopening the detail.
func (d *taskDetail) acceptSummary(item controlruntime.SubagentSummary) bool {
	newAdmission := item.NewAdmissionSince(d.info)
	d.info = item
	current := item.CurrentAttempt()
	if !d.matchesAttempt(current) {
		d.newAttempt = current != nil
		return d.newAttempt || item.AwaitingAttempt()
	}
	d.attempt = current
	d.newAttempt = false
	d.newRecords = max(0, item.TranscriptSeq-d.seenTranscriptSeq)
	return newAdmission
}

func (d *taskDetail) attemptList() []controlruntime.SubagentAttemptSummary {
	attempts := append([]controlruntime.SubagentAttemptSummary(nil), d.attempts.Attempts...)
	appendUnique := func(candidate *controlruntime.SubagentAttemptSummary) {
		if candidate == nil {
			return
		}
		for i, attempt := range attempts {
			if attempt.ID == candidate.ID {
				// The task list and the archive page are loaded independently.
				if attempt.EndedAt.IsZero() && candidate.TranscriptEnd >= attempt.TranscriptEnd &&
					(!candidate.EndedAt.IsZero() || candidate.TranscriptEnd > attempt.TranscriptEnd) {
					attempts[i] = *candidate
				}
				return
			}
		}
		attempts = append(attempts, *candidate)
	}
	appendUnique(d.info.LatestAttempt)
	appendUnique(d.attempt)
	sort.Slice(attempts, func(i, j int) bool { return attempts[i].Seq < attempts[j].Seq })
	return attempts
}

func (d *taskDetail) attemptDisplayList() []controlruntime.SubagentAttemptSummary {
	attempts := d.attemptList()
	for left, right := 0, len(attempts)-1; left < right; left, right = left+1, right-1 {
		attempts[left], attempts[right] = attempts[right], attempts[left]
	}
	return attempts
}

func (d *taskDetail) selectedAttemptIndex(attempts []controlruntime.SubagentAttemptSummary) int {
	for i, attempt := range attempts {
		if attempt.ID == d.selectedAttemptID {
			return i
		}
	}
	return 0
}

func (m *Model) toggleTaskAttempts() tea.Cmd {
	d := m.overlay.detail
	if d == nil {
		return nil
	}
	d.showAttempts = !d.showAttempts
	if !d.showAttempts {
		return nil
	}
	d.selectedAttemptID = ""
	if d.attempt != nil {
		d.selectedAttemptID = d.attempt.ID
	} else if attempts := d.attemptDisplayList(); len(attempts) > 0 {
		d.selectedAttemptID = attempts[0].ID
	}
	if len(d.attempts.Attempts) == 0 {
		return m.loadTaskAttempts()
	}
	return nil
}

func (m *Model) selectTaskAttempt(attempt *controlruntime.SubagentAttemptSummary) tea.Cmd {
	d := m.overlay.detail
	d.attempt = cloneTaskAttempt(attempt)
	d.resetHistoryRequest()
	d.showAttempts = false
	d.process = nil
	d.inspector = nil
	d.inspectedEntry = nil
	d.output = nil
	d.newAttempt = false
	d.follow = true
	d.newRecords = 0
	d.seenTranscriptSeq = d.info.TranscriptSeq
	if attempt != nil {
		d.seenTranscriptSeq = attempt.TranscriptEnd
	}
	d.pendingChange = frameClean
	d.tools = make(map[string]liveTaskTool)
	d.liveMessage = nil
	d.eventSeq = 0
	d.liveOrder = nil
	d.entries = nil
	d.list.SetItems()
	if attempt == nil {
		m.rebuildTaskDetail()
	}
	// The previous subscription may have discarded this attempt's deltas while
	// another attempt was selected. Rebuild its live state from replay as well
	// as loading the committed transcript, and reject the old stream's replies.
	return tea.Batch(m.subscribeTask(), m.loadTaskHistory(d.currentCursor()))
}

func (m *Model) stepTaskAttempt(delta int) tea.Cmd {
	d := m.overlay.detail
	if d == nil {
		return nil
	}
	if d.attempt == nil {
		if d.info.LatestAttempt == nil {
			return nil
		}
		// A new submission follows all saved attempts. A legacy detail
		// without a selected execution precedes the first known attempt.
		previous := d.info.AwaitingAttempt()
		if (previous && delta < 0) || (!previous && delta > 0) {
			return m.selectTaskAttempt(d.info.LatestAttempt)
		}
		return nil
	}
	attempts := d.attemptList()
	index := -1
	for i := range attempts {
		if attempts[i].ID == d.attempt.ID {
			index = i
			break
		}
	}
	if index < 0 {
		return nil
	}
	target := index + delta
	if target < 0 {
		if d.attempts.HasMore && !d.attemptsLoading {
			return m.loadTaskAttemptsBefore(d.attempts.Before)
		}
		return nil
	}
	if target >= len(attempts) {
		if d.info.AwaitingAttempt() {
			return m.selectTaskAttempt(nil)
		}
		return nil
	}
	return m.selectTaskAttempt(&attempts[target])
}
