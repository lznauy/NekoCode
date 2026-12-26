package taskpanel

import (
	"slices"
	"sort"

	tea "charm.land/bubbletea/v2"

	"nekocode/protocol"
	controlruntime "nekocode/runtime"
)

func newTaskHistory(attempt *controlruntime.SubagentAttemptSummary) taskHistory {
	cursor := taskAttemptCursor(attempt)
	return taskHistory{cursors: []int{cursor}, loadedCursor: cursor}
}

func (d *taskDetail) currentCursor() int {
	if len(d.cursors) == 0 {
		return 0
	}
	if len(d.cursors) == 1 && d.isLatestAttempt() {
		return taskAttemptCursor(d.attempt)
	}
	return d.cursors[len(d.cursors)-1]
}

func (m *Model) refreshTaskHistoryAndAttempts() tea.Cmd {
	d := m.overlay.detail
	cursor := d.currentCursor()
	if d.err != "" {
		cursor = d.historyRetryBefore
	}
	return tea.Batch(m.loadTaskHistory(cursor), m.loadTaskAttempts())
}

func taskAttemptCursor(attempt *controlruntime.SubagentAttemptSummary) int {
	if attempt == nil {
		return 0
	}
	return attempt.TranscriptEnd + 1
}

func cloneTaskAttempt(attempt *controlruntime.SubagentAttemptSummary) *controlruntime.SubagentAttemptSummary {
	if attempt == nil {
		return nil
	}
	copy := *attempt
	return &copy
}

// Invalidate queued and historical replies before switching attempts.
func (d *taskDetail) resetHistoryRequest() {
	d.request++
	d.fullPrompt = nil
	d.loading = false
	d.promptErr = nil
	d.taskHistory = newTaskHistory(d.attempt)
	if d.process != nil {
		d.process.overview = nil
	}
}

func (d *taskDetail) isLatestAttempt() bool {
	return d.matchesAttempt(d.info.CurrentAttempt())
}

func (d *taskDetail) matchesAttempt(current *controlruntime.SubagentAttemptSummary) bool {
	if current == nil || d.attempt == nil {
		return current == d.attempt
	}
	return current.ID == d.attempt.ID
}

func (d *taskDetail) atLatestTail() bool {
	return d.isLatestAttempt() && len(d.cursors) <= 1
}

func (d *taskDetail) acceptsAttempt(id string) bool {
	if d.attempt == nil {
		return id == ""
	}
	return id != "" && id == d.attempt.ID
}

func (d *taskDetail) active() bool {
	return protocol.TaskActive(d.detailStatus())
}

func (d *taskDetail) detailStatus() string {
	if d.attempt != nil {
		return d.attempt.Status
	}
	return d.info.Status
}

func (d *taskDetail) historyHasMore() bool {
	if !d.page.HasMore {
		return false
	}
	return d.attempt == nil || d.page.Before > d.attempt.TranscriptStart
}

func (m *Model) loadTaskAttempts() tea.Cmd {
	return m.loadTaskAttemptsBefore(0)
}

func (m *Model) loadTaskAttemptsBefore(before int) tea.Cmd {
	s, d := m.overlay, m.overlay.detail
	if d == nil || !d.info.Recorded {
		return nil
	}
	reader, ok := m.Runtime.(controlruntime.SubagentAttemptReader)
	if !ok {
		return nil
	}
	d.attemptRequest++
	d.attemptsLoading = true
	d.attemptsErr = ""
	generation, request, parent, id := s.generation, d.attemptRequest, m.taskParentSession(), d.id
	return func() tea.Msg {
		page, err := reader.SubagentAttempts(parent, id, before, 100)
		return taskAttemptsMsg{generation: generation, request: request, id: id, before: before, page: page, err: err}
	}
}

func (m *Model) loadTaskHistory(before int) tea.Cmd {
	s, d := m.overlay, m.overlay.detail
	if d == nil {
		return nil
	}
	if !d.info.Recorded && d.attempt != nil {
		return nil
	}
	if !d.info.Recorded || d.attempt == nil && d.info.AwaitingAttempt() {
		reader, ok := m.Runtime.(interface {
			BackgroundTaskPrompt(string, string) (string, error)
		})
		if !ok || d.fullPrompt != nil {
			return nil
		}
		d.request++
		d.loading = true
		generation, request, parent, id := s.generation, d.request, m.taskParentSession(), d.id
		return func() tea.Msg {
			prompt, err := reader.BackgroundTaskPrompt(parent, id)
			return taskPromptMsg{generation: generation, request: request, id: id, prompt: prompt, err: err}
		}
	}
	if before == 0 {
		before = taskAttemptCursor(d.attempt)
	}
	if d.attempt != nil && d.attempt.TranscriptStart > d.attempt.TranscriptEnd {
		d.page = controlruntime.SubagentHistoryPage{SessionID: m.taskParentSession(), SubagentID: d.id}
		d.historyLoaded = true
		m.rebuildTaskDetail()
		return nil
	}
	// Only a navigation away from the overview needs a bookmark. Records
	// and the result index are immutable, only the cursor stack can change.
	if p := d.process; p != nil && p.overview == nil && before != d.currentCursor() {
		overview := d.taskHistory
		p.overview = &overview
		d.cursors = slices.Clone(d.cursors)
	}
	d.request++
	d.loading = true
	if d.process == nil && !d.historyLoaded {
		m.rebuildTaskDetail()
	}
	generation, request, parent, id := s.generation, d.request, m.taskParentSession(), d.id
	following := d.follow
	var viewport *taskHistoryViewport
	if len(d.page.Records) > 0 {
		index, line := d.list.ViewportAnchor()
		viewport = &taskHistoryViewport{index: index, line: line}
	}
	reader := m.Runtime.(controlruntime.SubagentReader)
	promptStart, promptEnd := 1, 0
	if d.attempt != nil {
		promptStart, promptEnd = d.attempt.TranscriptStart, d.attempt.TranscriptEnd
	}
	needPrompt := d.fullPrompt == nil && promptStart > 0
	return func() tea.Msg {
		page, err := reader.SubagentHistory(parent, id, before, 100)
		reply := taskHistoryMsg{generation: generation, request: request, id: id, before: before, page: page, err: err, following: following, viewport: viewport}
		if err == nil && needPrompt && page.Total >= promptStart {
			reply.loadPrompt(reader, parent, promptStart, promptEnd)
		}
		return reply
	}
}

// A resumed attempt can start with interrupted tool outcomes. Follow only
// that prefix and never borrow the next attempt's user message.
func (reply *taskHistoryMsg) loadPrompt(reader controlruntime.SubagentReader, parent string, start, end int) {
	if end <= 0 || end > reply.page.Total {
		end = reply.page.Total
	}
	for sequence := start; sequence <= end; sequence++ {
		find := func(p controlruntime.SubagentHistoryPage) (controlruntime.SubagentRecord, bool) {
			for _, r := range p.Records {
				if r.Sequence == sequence && !r.ContextOnly {
					return r, true
				}
			}
			return controlruntime.SubagentRecord{}, false
		}
		record, found := find(reply.page)
		if !found {
			head, err := reader.SubagentHistory(parent, reply.id, sequence+1, 1)
			if err != nil {
				reply.promptErr = &taskPromptFailure{cause: err}
				return
			}
			record, found = find(head)
		}
		if !found || record.Role != "tool" {
			if found && record.Role == "user" && !record.RuntimeEvent {
				reply.prompt = new(record.Content)
				return
			}
			break
		}
	}
	reply.promptErr = &taskPromptFailure{start: start}
}

func (m *Model) handleTaskAttempts(msg taskAttemptsMsg) tea.Cmd {
	s := m.overlay
	d := s.detail
	if !s.open || msg.generation != s.generation || d == nil || msg.id != d.id || msg.request != d.attemptRequest {
		return nil
	}
	d.attemptsLoading = false
	if msg.err != nil {
		d.attemptsErr = msg.err.Error()
		d.attemptsRetryBefore = msg.before
		return nil
	}
	d.attemptsErr = ""
	d.attemptsRetryBefore = 0
	if msg.before > 0 {
		d.attempts.Attempts = append(msg.page.Attempts, d.attempts.Attempts...)
		d.attempts.Before, d.attempts.HasMore, d.attempts.Total = msg.page.Before, msg.page.HasMore, msg.page.Total
	} else {
		// A refresh reads only the newest page. Keep previously loaded
		// history when the two ranges overlap or meet.
		if msg.page.HasMore && d.attempts.Before > 0 && d.attempts.Before < msg.page.Before && msg.page.Before-1 <= d.attempts.End {
			older := d.attempts.Attempts
			cut := sort.Search(len(older), func(i int) bool { return older[i].Seq >= msg.page.Before })
			msg.page.Attempts = append(older[:cut:cut], msg.page.Attempts...)
			msg.page.Before = d.attempts.Before
			msg.page.HasMore = d.attempts.HasMore
		}
		d.attempts = msg.page
	}
	if d.showAttempts {
		if attempts := d.attemptDisplayList(); len(attempts) > 0 {
			d.selectedAttemptID = attempts[d.selectedAttemptIndex(attempts)].ID
		}
	}
	return nil
}

func (m *Model) handleTaskPrompt(msg taskPromptMsg) tea.Cmd {
	s := m.overlay
	d := s.detail
	if !s.open || d == nil || msg.generation != s.generation || msg.request != d.request || msg.id != d.id {
		return nil
	}
	d.loading = false
	if msg.err != nil {
		d.err = msg.err.Error()
		return nil
	}
	d.err = ""
	d.promptErr = nil
	if msg.prompt != "" {
		d.fullPrompt = new(msg.prompt)
	}
	d.historyLoaded = true
	m.rebuildTaskDetail()
	return nil
}

func (m *Model) handleTaskHistory(msg taskHistoryMsg) tea.Cmd {
	s := m.overlay
	d := s.detail
	if !s.open || msg.generation != s.generation || d == nil || msg.id != d.id || msg.request != d.request {
		return nil
	}
	d.loading = false
	d.historyLoaded = true
	if msg.err != nil {
		d.historyRetryBefore = msg.before
		d.err = msg.err.Error()
		return nil
	}
	d.err = ""
	d.historyRetryBefore = 0
	d.promptErr = msg.promptErr
	if msg.prompt != nil {
		d.fullPrompt = msg.prompt
	}
	if d.keepHistoryViewport(msg) {
		d.newRecords = max(d.newRecords, msg.page.Total-d.seenTranscriptSeq)
		return nil
	}
	previousCursor := d.loadedCursor
	movingNewer := d.moveHistoryCursor(msg.before)
	hadPage := len(d.page.Records) > 0
	d.page = msg.page
	if p := d.process; p != nil && p.overview != nil && len(p.overview.cursors) <= 1 && len(d.cursors) <= 1 {
		// End already brought the overview back to an up-to-date tail.
		p.overview = nil
	}
	if d.liveMessage != nil && d.liveMessage.sequence <= msg.page.End {
		d.liveMessage = nil
	}
	if d.isLatestAttempt() {
		if len(d.cursors) <= 1 {
			d.seenTranscriptSeq = max(d.seenTranscriptSeq, msg.page.End)
		}
		d.newRecords = max(0, d.info.TranscriptSeq-d.seenTranscriptSeq)
	} else {
		d.newRecords = 0
	}
	d.reconcileTools()
	if d.process == nil && movingNewer && d.atLatestTail() {
		d.follow = true
	}
	m.rebuildTaskDetail()
	if d.process == nil && hadPage && previousCursor != msg.before {
		if d.follow || movingNewer {
			d.list.ScrollToBottom()
		} else {
			d.list.ScrollToTop()
		}
	}
	if p := d.process; p != nil && p.seekOldest {
		if d.historyHasMore() && !d.loading {
			return tea.Batch(m.refreshTaskInspector(), m.loadTaskHistory(d.page.Before))
		}
		p.seekOldest = false
	}
	return m.refreshTaskInspector()
}

// A refresh must not move a reader who scrolled away while it was in flight.
func (d *taskDetail) keepHistoryViewport(msg taskHistoryMsg) bool {
	if d.process != nil || d.follow || len(d.page.Records) == 0 {
		return false
	}
	if msg.viewport != nil {
		index, line := d.list.ViewportAnchor()
		if index != msg.viewport.index || line != msg.viewport.line {
			return true
		}
	}
	tailRefresh := d.attempt != nil && d.isLatestAttempt() && len(d.cursors) == 1 && msg.before >= d.loadedCursor
	return msg.following || (msg.before == d.loadedCursor || tailRefresh) && msg.page.End > d.page.End
}

func (d *taskDetail) moveHistoryCursor(before int) bool {
	previous := d.loadedCursor
	d.loadedCursor = before
	newer := before != previous && (before == 0 || previous != 0 && before > previous)
	switch {
	case before == taskAttemptCursor(d.attempt):
		d.cursors = []int{before}
	case d.attempt != nil && d.isLatestAttempt() && len(d.cursors) == 1 && before > d.cursors[0]:
		d.cursors[0] = before
	default:
		if i := slices.Index(d.cursors, before); i >= 0 {
			d.cursors = d.cursors[:i+1]
		} else {
			d.cursors = append(d.cursors, before)
		}
	}
	if d.process != nil && before != previous {
		d.process.browsingOlder = !newer
	}
	return newer
}

// Records are chronological. Keep the optional call header only when the
// result immediately after it belongs to the selected attempt.
func (d *taskDetail) visibleRecords() []controlruntime.SubagentRecord {
	records := d.page.Records
	if d.attempt == nil {
		return records
	}
	start, end := 0, len(records)
	for start < end && (records[start].ContextOnly || records[start].Sequence < d.attempt.TranscriptStart) {
		start++
	}
	for end > start && records[end-1].Sequence > d.attempt.TranscriptEnd {
		end--
	}
	if start < end && start > 0 && records[start-1].ContextOnly {
		start--
	}
	return records[start:end:end]
}

func (d *taskDetail) reconcileTools() {
	knownCalls := make(map[string]bool)
	results := make(map[string]controlruntime.SubagentRecord)
	for _, record := range d.visibleRecords() {
		if record.ToolCallID != "" {
			results[record.ToolCallID] = record
		}
		for _, call := range record.ToolCalls {
			// Recover calls missed while disconnected, before retiring the live copy.
			if p := d.process; p != nil && !p.browsingOlder && !record.ContextOnly && record.Sequence > p.latestSequence && !knownCalls[call.ID] {
				if _, live := d.tools[call.ID]; !live {
					p.noteCall(call.ID, call.Name)
				}
			}
			knownCalls[call.ID] = true
		}
	}
	// Retain cross-page results only while their calls remain visible or live.
	for id, record := range d.committedResults {
		_, live := d.tools[id]
		if _, current := results[id]; !current && (knownCalls[id] || live) {
			results[id] = record
		}
	}
	d.committedResults = results
	// Older pages cannot tell whether the tail has persisted a live result.
	if len(d.cursors) > 1 {
		return
	}
	for id, tool := range d.tools {
		if _, saved := results[id]; saved || tool.done && !knownCalls[id] {
			delete(d.tools, id)
		}
	}
	d.liveOrder = slices.DeleteFunc(d.liveOrder, func(id string) bool {
		_, live := d.tools[id]
		return !live
	})
}
