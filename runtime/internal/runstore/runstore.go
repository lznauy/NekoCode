package runstore

import (
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"

	"nekocode/protocol"
	"nekocode/runtime/internal/core"
)

// DefaultLimit is the number of recent runs retained in memory.
const DefaultLimit = 100
const DefaultBytes = 8 << 20

type RunStore struct {
	mu    sync.Mutex
	limit int
	runs  map[core.RunID]*runRecord
	order []core.RunID
	last  core.RunID
}

type runRecord struct {
	snapshot      core.RunSnapshot
	metadataBytes int
	revision      string // Empty for live records.
	// Builders are append-only between replacements, so strings already handed
	// to snapshot readers remain immutable. Never copy a non-empty builder.
	output       strings.Builder
	reasoning    strings.Builder
	toolStack    []openTool
	previewSpans []outputSpan
}

// Spans identify only the current model response's deltas in Output.
// System messages between deltas must survive canonical text replacement.
type outputSpan struct{ start, end int }

type openTool struct {
	sessionID string
	index     int
	attemptID string
}

func NewRunStore(limit int) *RunStore {
	if limit <= 0 {
		limit = DefaultLimit
	}
	return &RunStore{
		limit: limit,
		runs:  make(map[core.RunID]*runRecord),
	}
}

// PrepareRun makes an admitted run queryable before attachment preparation and
// its first event. This does not fabricate an event or accept the input text.
func (s *RunStore) PrepareRun(id core.RunID, source core.SourceRef, sessionID string) {
	if id == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	snapshot := &s.record(id, time.Now()).snapshot
	snapshot.Source, snapshot.SessionID = source, sessionID
}

func (s *RunStore) Record(ev core.Event) {
	if ev.RunID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	rec := s.record(ev.RunID, ev.Time)
	if ev.Time.After(rec.snapshot.UpdatedAt) {
		rec.snapshot.UpdatedAt = ev.Time
	}
	rec.snapshot.EventCount++

	switch ev.Type {
	case core.EventInputAccepted:
		p, ok := ev.Payload.(core.MessagePayload)
		// Only the first accepted submission owns the run origin.
		if !ok || p.Steering || rec.snapshot.InputAccepted {
			break
		}

		rec.snapshot.InputAccepted = true
		if rec.snapshot.StartedAt.IsZero() {
			rec.snapshot.StartedAt = ev.Time
		}
		rec.snapshot.Input = p.Content
		rec.snapshot.Sender = p.Sender
		if p.InteractionMode.ID != "" && rec.snapshot.InteractionMode.ID == "" {
			rec.snapshot.InteractionMode = p.InteractionMode
		}
		if p.Source.Kind != "" {
			rec.snapshot.Source = p.Source
		}
	case core.EventRunStarted:
		if ev.SessionID != "" {
			rec.snapshot.SessionID = ev.SessionID
		}
		if rec.snapshot.StartedAt.IsZero() {
			rec.snapshot.StartedAt = ev.Time
		}
		// The runtime tags this frame with "runtime", which is the transport
		// that emitted it, not who started the run. Only a concrete caller
		// source overrides the later input_accepted payload.
		if !rec.snapshot.InputAccepted && ev.Source.Kind != "" && ev.Source.Kind != "runtime" {
			rec.snapshot.Source = ev.Source
		}
	case core.EventSystemMessage:
		if p, ok := ev.Payload.(core.MessagePayload); ok && p.Content != "" {
			if rec.snapshot.Output != "" {
				rec.appendOutput("\n")
			}
			rec.appendOutput(p.Content)
		}
	case core.EventAssistantDelta:
		if p, ok := ev.Payload.(core.DeltaPayload); ok {
			rec.appendPreview(p.Delta)
		}
	case core.EventAssistantMessage:
		if p, ok := ev.Payload.(core.MessagePayload); ok {
			rec.completeMessage(p.Content)
		}
	case core.EventAssistantReset:
		rec.completeMessage("")
	case core.EventReasoningDelta:
		if p, ok := ev.Payload.(core.DeltaPayload); ok {
			rec.reasoning.WriteString(p.Delta)
			rec.snapshot.Reasoning = rec.reasoning.String()
		}
	case core.EventTodosUpdated:
		if p, ok := ev.Payload.([]protocol.TodoItem); ok {
			rec.snapshot.Todos = append([]protocol.TodoItem(nil), p...)
		}
	case core.EventSubAgentStarted, core.EventSubAgentEnded, core.EventSubAgentUpdated:
		if p, ok := ev.Payload.(core.SubAgentPayload); ok {
			if p.SessionID == "" {
				p.SessionID = ev.SessionID
			}
			rec.applySubAgent(p, ev.Type, ev.Time)
			if ev.RunID == core.RunID("task_"+p.ID) || strings.HasPrefix(string(ev.RunID), "task_scope_") {
				rec.updateBackgroundRun(p, ev.Type, ev.Time)
			}
		}
	case core.EventPhaseChanged:
		if p, ok := ev.Payload.(core.PhasePayload); ok {
			rec.snapshot.Phase = p.Phase
		}
	case core.EventContextUpdated:
		// Live context composition is observation-only; it must not mutate the
		// run snapshot that replay and session restore depend on.
	case core.EventToolStarted:
		if p, ok := ev.Payload.(core.ToolPayload); ok && p.CallID != "" {
			if p.SubAgentID == "" {
				rec.previewSpans = nil
			}
			rec.startTool(p, ev.SessionID, ev.Time)
		}
	case core.EventToolPreview:
		if p, ok := ev.Payload.(core.ToolPayload); ok && p.CallID != "" {
			rec.applyToolPreview(p, ev.SessionID)
		}
	case core.EventToolCompleted, core.EventToolBlocked:
		if p, ok := ev.Payload.(core.ToolPayload); ok && p.CallID != "" {
			if p.SubAgentID == "" {
				rec.previewSpans = nil
			}
			status := core.ToolDone
			if ev.Type == core.EventToolBlocked || p.IsError {
				status = core.ToolBlocked
			}
			rec.finishTool(p, ev.SessionID, status, ev.Time)
		}
	case core.EventApprovalRequested, core.EventApprovalResolved:
		if p, ok := ev.Payload.(core.ApprovalView); ok {
			if p.SessionID == "" {
				p.SessionID = ev.SessionID
			}
			rec.upsertApproval(p)
		}
	case core.EventQuestionRequested, core.EventQuestionResolved:
		if p, ok := ev.Payload.(core.QuestionView); ok {
			if p.SessionID == "" {
				p.SessionID = ev.SessionID
			}
			rec.upsertQuestion(p)
		}
	case core.EventRunDone:
		if p, ok := ev.Payload.(core.RunResult); ok {
			rec.snapshot.EvidenceIncomplete = p.EvidenceIncomplete
			if p.Output != "" {
				rec.replaceOutput(p.Output)
			}
		}
		rec.finish(core.RunDone, ev.Time, "")
	case core.EventRunFailed:
		if p, ok := ev.Payload.(core.RunResult); ok {
			rec.snapshot.EvidenceIncomplete = p.EvidenceIncomplete
			if p.Output != "" {
				rec.replaceOutput(p.Output)
			}
			rec.snapshot.Error = p.Error
		}
		rec.finish(core.RunFailed, ev.Time, "")
	case core.EventRunCancelled:
		if p, ok := ev.Payload.(core.RunResult); ok {
			rec.snapshot.EvidenceIncomplete = p.EvidenceIncomplete
			rec.snapshot.Error = p.Error
		}
		rec.finish(core.RunCancelled, ev.Time, "")
	}
	switch ev.Type {
	case core.EventSubAgentStarted, core.EventSubAgentUpdated,
		core.EventApprovalRequested, core.EventApprovalResolved,
		core.EventQuestionRequested, core.EventQuestionResolved:
		rec.refreshSubagentWaits(ev.Time)
		if ev.Type == core.EventApprovalRequested || ev.Type == core.EventApprovalResolved || ev.Type == core.EventQuestionRequested || ev.Type == core.EventQuestionResolved ||
			strings.HasPrefix(string(ev.RunID), "task_") {
			rec.refreshParentWaits()
		}
	}

	switch ev.Type {
	case core.EventTodosUpdated, core.EventSubAgentStarted, core.EventSubAgentEnded, core.EventSubAgentUpdated,
		core.EventApprovalRequested, core.EventApprovalResolved, core.EventQuestionRequested, core.EventQuestionResolved:
		rec.metadataBytes = snapshotMetadataBytes(rec.snapshot)
	}
	if ev.IsRunTerminal() || ev.Type == core.EventSubAgentEnded && rec.snapshot.FinishedAt != nil {
		s.evictBytesLocked(true)
	}

}

// Background runs publish subagent lifecycle events; they have no foreground
// run_done frame. Only the current attempt controls their enclosing snapshot.
func (r *runRecord) updateBackgroundRun(p core.SubAgentPayload, kind core.EventType, at time.Time) {
	latest := r.snapshot.SubAgents[len(r.snapshot.SubAgents)-1]
	if latest.SessionID != "" {
		r.snapshot.SessionID = latest.SessionID
	}
	// A delayed end can settle its own tools after a newer execution starts.
	if kind == core.EventSubAgentEnded && (!sameTaskSession(latest.SessionID, p.SessionID) ||
		(p.AttemptID != "" && p.AttemptID != latest.AttemptID)) {
		r.interruptTools(at, p.SessionID, p.AttemptID)
		return
	}
	if latest.Active {
		if r.snapshot.FinishedAt != nil {
			r.snapshot.Status, r.snapshot.StartedAt, r.snapshot.FinishedAt = core.RunRunning, latest.StartedAt, nil
		}
		return
	}
	if kind != core.EventSubAgentEnded || p.AttemptID != latest.AttemptID || p.ID != latest.ID {
		return
	}
	switch p.Status {
	case "completed", "partial":
		r.finish(core.RunDone, at, latest.SessionID)
	case "interrupted", "not_started":
		r.finish(core.RunCancelled, at, latest.SessionID)
	case "failed", "blocked":
		r.finish(core.RunFailed, at, latest.SessionID)
	}
}

func (r *runRecord) appendPreview(delta string) {
	if delta == "" {
		return
	}
	start := len(r.snapshot.Output)
	r.appendOutput(delta)
	n := len(r.previewSpans)
	if n > 0 && r.previewSpans[n-1].end == start {
		r.previewSpans[n-1].end = len(r.snapshot.Output)
	} else {
		r.previewSpans = append(r.previewSpans, outputSpan{start, len(r.snapshot.Output)})
	}
}

func (r *runRecord) replaceOutput(content string) {
	// Canonical strings are immutable and can be shared with the event history.
	// Drop preview storage; a later append seeds a fresh builder on demand.
	r.output.Reset()
	r.snapshot.Output = content
}

func (r *runRecord) appendOutput(content string) {
	if content == "" {
		return
	}
	if r.output.Len() == 0 && r.snapshot.Output != "" {
		r.output.WriteString(r.snapshot.Output)
	}
	r.output.WriteString(content)
	r.snapshot.Output = r.output.String()
}

func (r *runRecord) completeMessage(content string) {
	if len(r.previewSpans) == 0 {
		r.appendOutput(content)
		return
	}
	var output strings.Builder
	cursor := 0
	for i, span := range r.previewSpans {
		output.WriteString(r.snapshot.Output[cursor:span.start])
		if i == 0 {
			output.WriteString(content)
		}
		cursor = span.end
	}
	output.WriteString(r.snapshot.Output[cursor:])
	r.replaceOutput(output.String())
	r.previewSpans = nil
}

func (s *RunStore) Current() (core.RunSnapshot, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.last == "" {
		return core.RunSnapshot{}, false
	}
	return s.lookupLocked(s.last)
}

func (s *RunStore) Lookup(id core.RunID) (core.RunSnapshot, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lookupLocked(id)
}

// LookupRevision accepts live records and snapshots of this exact journal.
func (s *RunStore) LookupRevision(id core.RunID, revision string) (core.RunSnapshot, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := s.runs[id]
	if rec == nil || rec.revision != "" && rec.revision != revision {
		return core.RunSnapshot{}, false
	}
	return s.lookupLocked(id)
}

// LiveEntries excludes cached archive rows, which must be ranked by the
// current journal even when an older snapshot of the same ID is in memory.
func (s *RunStore) LiveEntries() []core.RunListEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries := make([]core.RunListEntry, 0, len(s.runs))
	for _, run := range s.runs {
		if run.revision == "" {
			entries = append(entries, run.snapshot.ListEntry())
		}
	}
	return entries
}

func (s *RunStore) List(limit int) []core.RunSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 || limit > len(s.order) {
		limit = len(s.order)
	}
	out := make([]core.RunSnapshot, 0, limit)
	for i := len(s.order) - 1; i >= 0 && len(out) < limit; i-- {
		if snapshot, ok := s.lookupLocked(s.order[i]); ok {
			out = append(out, snapshot)
		}
	}
	return out
}

func (s *RunStore) record(id core.RunID, at time.Time) *runRecord {
	if rec, ok := s.runs[id]; ok {
		s.last = id
		rec.revision = ""
		return rec
	}
	rec := &runRecord{
		snapshot: core.RunSnapshot{
			ID:        id,
			Status:    core.RunRunning,
			StartedAt: at,
			UpdatedAt: at,
		},
	}
	s.runs[id] = rec
	s.order = append(s.order, id)
	s.last = id
	s.evictBytesLocked(true)
	return rec
}

func (s *RunStore) lookupLocked(id core.RunID) (core.RunSnapshot, bool) {
	if id == "" {
		id = s.last
	}
	rec, ok := s.runs[id]
	if !ok {
		return core.RunSnapshot{}, false
	}
	return copyRunSnapshot(rec.snapshot), true
}

func (r *runRecord) startTool(p core.ToolPayload, sessionID string, at time.Time) {
	tool := core.ToolView{
		CallID:        p.CallID,
		Name:          p.ToolName,
		Args:          p.DisplayArguments(),
		Preview:       p.Preview,
		Status:        core.ToolRunning,
		StartedAt:     at,
		SubAgentID:    p.SubAgentID,
		SubAgentColor: p.SubAgentColor,
	}
	r.snapshot.Tools = append(r.snapshot.Tools, tool)
	r.toolStack = append(r.toolStack, openTool{sessionID: sessionID, index: len(r.snapshot.Tools) - 1, attemptID: p.AttemptID})
}

func (r *runRecord) applyToolPreview(p core.ToolPayload, sessionID string) {
	idx := r.findOpenTool(p, sessionID)
	if idx >= 0 {
		r.snapshot.Tools[idx].Preview = p.Preview
	}
}

func (r *runRecord) finishTool(p core.ToolPayload, sessionID string, status core.ToolStatus, at time.Time) {
	idx := r.findOpenTool(p, sessionID)
	if idx < 0 {
		r.startTool(p, sessionID, at)
		idx = len(r.snapshot.Tools) - 1
	}
	if args := p.DisplayArguments(); args != "" {
		r.snapshot.Tools[idx].Args = args
	}
	r.snapshot.Tools[idx].Output = p.Output
	r.snapshot.Tools[idx].IsError = p.IsError
	r.snapshot.Tools[idx].Status = status
	r.snapshot.Tools[idx].FinishedAt = &at
	r.removeToolStack(idx)
}

func (r *runRecord) findOpenTool(p core.ToolPayload, sessionID string) int {
	legacy := -1
	for i := len(r.toolStack) - 1; i >= 0; i-- {
		entry := r.toolStack[i]
		tool := r.snapshot.Tools[entry.index]
		if tool.SubAgentID != p.SubAgentID || tool.CallID != p.CallID || !sameTaskSession(entry.sessionID, sessionID) {
			continue
		}
		if p.AttemptID == "" || entry.attemptID == p.AttemptID {
			return entry.index
		}
		if legacy == -1 && entry.attemptID == "" {
			legacy = entry.index
		}
	}
	return legacy
}

// Older event journals may omit session IDs. Use them when both sides have one.
func sameTaskSession(a, b string) bool {
	return a == "" || b == "" || a == b
}

func (r *runRecord) applySubAgent(p core.SubAgentPayload, kind core.EventType, at time.Time) {
	p.Prompt = protocol.SubagentTextPreview(p.Prompt, 1024)
	p.Phase = protocol.SubagentTextPreview(p.Phase, 1024)
	started := kind != core.EventSubAgentEnded
	if p.Status == "" {
		if started {
			p.Status = "running"
		} else {
			p.Status = "unknown"
		}
	}
	profile := p.Profile
	match := -1
	// The newest placeholder belongs to the latest queued execution. Older
	// rejected resumes have no attempt ID and must not consume its end event.
	for i := len(r.snapshot.SubAgents) - 1; i >= 0; i-- {
		view := &r.snapshot.SubAgents[i]
		if view.ID != p.ID || !sameTaskSession(view.SessionID, p.SessionID) {
			continue
		}
		if p.AttemptID != "" {
			if view.AttemptID == p.AttemptID {
				match = i
				break
			}
			continue
		}
		// Queue and pre-admission rejection events have no attempt identity.
		// Never let them overwrite an admitted attempt.
		if view.AttemptID != "" || p.Status == "queued" && !view.Active {
			continue
		}
		match = i
		break
	}
	// A worker can fail during setup before publishing its own start frame.
	// Its first identified update or end still belongs to the queued task.
	if match < 0 && p.AttemptID != "" {
		for i := len(r.snapshot.SubAgents) - 1; i >= 0; i-- {
			view := &r.snapshot.SubAgents[i]
			if view.ID == p.ID && sameTaskSession(view.SessionID, p.SessionID) && view.AttemptID == "" && view.Active && view.Status == "queued" {
				match = i
				view.AttemptID, view.AttemptSeq = p.AttemptID, p.AttemptSeq
				break
			}
		}
	}
	if match >= 0 {
		view := &r.snapshot.SubAgents[match]
		// Identified attempts are single executions. A replayed start cannot reopen one.
		if !view.Active && (kind == core.EventSubAgentUpdated || (kind == core.EventSubAgentStarted && p.AttemptID != "")) {
			return
		}
		if view.SessionID == "" {
			view.SessionID = p.SessionID
		}
		if kind == core.EventSubAgentStarted {
			if view.Status == "queued" && p.Status != "queued" {
				view.StartedAt = at
			}
			view.FinishedAt = nil
			view.Summary = protocol.RunSummary{}
			view.Profile = profile
			view.Skills = append([]string(nil), p.Skills...)
			view.Color = p.Color
			view.AttemptID, view.AttemptSeq = p.AttemptID, p.AttemptSeq
		}
		if p.Status != "" {
			view.Status = p.Status
		}
		if p.Phase != "" {
			view.Phase = p.Phase
		}
		if p.Prompt != "" {
			view.Prompt = p.Prompt
		}
		view.UpdatedAt = at
		view.Active = started
		if !started {
			view.FinishedAt = &at
			if p.Summary.StopReason != "" {
				view.Summary = p.Summary
			}
		}
		return
	}
	view := core.SubAgentView{
		Summary: p.Summary, ID: p.ID, Profile: profile, Skills: append([]string(nil), p.Skills...), SessionID: p.SessionID,
		Color: p.Color, Active: started, StartedAt: at,
		Status: p.Status, Phase: p.Phase, Prompt: p.Prompt, UpdatedAt: at,
		AttemptID: p.AttemptID, AttemptSeq: p.AttemptSeq,
	}
	if !started {
		view.FinishedAt = &at
	}
	r.snapshot.SubAgents = append(r.snapshot.SubAgents, view)
}

func (r *runRecord) removeToolStack(idx int) {
	for i := len(r.toolStack) - 1; i >= 0; i-- {
		if r.toolStack[i].index == idx {
			r.toolStack = append(r.toolStack[:i], r.toolStack[i+1:]...)
			return
		}
	}
}

func (r *runRecord) upsertApproval(view core.ApprovalView) {
	view = view.Clone()
	for i := range r.snapshot.Approvals {
		if r.snapshot.Approvals[i].ID == view.ID {
			r.snapshot.Approvals[i] = view
			return
		}
	}
	r.snapshot.Approvals = append(r.snapshot.Approvals, view)
}

func (r *runRecord) upsertQuestion(view core.QuestionView) {
	view = view.Clone()
	for i := range r.snapshot.Questions {
		if r.snapshot.Questions[i].ID == view.ID {
			r.snapshot.Questions[i] = view
			return
		}
	}
	r.snapshot.Questions = append(r.snapshot.Questions, view)
}

func (r *runRecord) finish(status core.RunStatus, at time.Time, sessionID string) {
	r.previewSpans = nil
	r.snapshot.Status = status
	r.snapshot.FinishedAt = &at
	r.interruptTools(at, sessionID, "")
	for i := range r.snapshot.SubAgents {
		agent := &r.snapshot.SubAgents[i]
		if !agent.Active || !sameTaskSession(sessionID, agent.SessionID) {
			continue
		}
		agent.Active = false
		agent.Status = "interrupted"
		agent.FinishedAt = &at
		agent.UpdatedAt = at
	}
}

func (r *runRecord) interruptTools(at time.Time, sessionID, attemptID string) {
	remaining := r.toolStack[:0]
	for _, entry := range r.toolStack {
		if !sameTaskSession(sessionID, entry.sessionID) || (attemptID != "" && attemptID != entry.attemptID) {
			remaining = append(remaining, entry)
			continue
		}
		tool := &r.snapshot.Tools[entry.index]
		tool.Status = core.ToolInterrupted
		tool.FinishedAt = &at
	}
	clear(r.toolStack[len(remaining):])
	r.toolStack = remaining
	if len(remaining) == 0 {
		r.toolStack = nil
	}
}

func copyRunSnapshot(in core.RunSnapshot) core.RunSnapshot {
	out := in
	out.FinishedAt = copyTime(in.FinishedAt)
	out.Tools = append([]core.ToolView(nil), in.Tools...)
	for i := range out.Tools {
		out.Tools[i].FinishedAt = copyTime(in.Tools[i].FinishedAt)
	}
	out.Todos = append([]protocol.TodoItem(nil), in.Todos...)
	out.SubAgents = append([]core.SubAgentView(nil), in.SubAgents...)
	for i := range out.SubAgents {
		out.SubAgents[i].FinishedAt = copyTime(in.SubAgents[i].FinishedAt)
		out.SubAgents[i].Skills = append([]string(nil), in.SubAgents[i].Skills...)
	}
	out.Approvals = make([]core.ApprovalView, len(in.Approvals))
	for i, approval := range in.Approvals {
		out.Approvals[i] = approval.Clone()
	}
	out.Questions = make([]core.QuestionView, len(in.Questions))
	for i, question := range in.Questions {
		out.Questions[i] = question.Clone()
	}
	return out
}

func copyTime(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}

func snapshotBytes(v core.RunSnapshot) int {
	return snapshotTextBytes(v) + snapshotMetadataBytes(v)
}

func snapshotTextBytes(v core.RunSnapshot) int {
	n := len(v.ID) + len(v.SessionID) + len(v.Input) + len(v.Output) + len(v.Reasoning) + len(v.Error) + len(v.Phase) +
		len(v.Source.Kind) + len(v.Source.ID) + len(v.Sender.ID) + len(v.Sender.Username) + len(v.Sender.Display) + 512
	for _, tool := range v.Tools {
		n += len(tool.Args) + len(tool.Preview) + len(tool.Output) + len(tool.Name) + len(tool.CallID) + len(tool.SubAgentID) + 256
	}
	return n
}

// Only metadata-changing events recalculate this estimate; streaming text
// never serializes structured controls or existing large outputs.
func snapshotMetadataBytes(v core.RunSnapshot) int {
	n := 0
	for _, todo := range v.Todos {
		n += 64 + len(todo.ID) + len(todo.Content) + len(todo.Status) + len(todo.Result) + len(todo.Reason)
	}
	for _, agent := range v.SubAgents {
		n += 128 + len(agent.ID) + len(agent.Profile) + len(agent.Status) + len(agent.Phase) + len(agent.Prompt) +
			len(agent.SessionID) + len(agent.AttemptID) + len(agent.Summary.StopReason)
		for _, skill := range agent.Skills {
			n += 16 + len(skill)
		}
	}
	if len(v.Approvals) > 0 {
		data, _ := json.Marshal(v.Approvals)
		n += len(data)
	}
	if len(v.Questions) > 0 {
		data, _ := json.Marshal(v.Questions)
		n += len(data)
	}
	return n
}

// Restored records have a journal. Discard them before live records, which
// may have no other copy. Keep the current run and pending interactions.
func (s *RunStore) evictBytesLocked(allowLive bool) {
	total := 0
	for _, rec := range s.runs {
		total += snapshotTextBytes(rec.snapshot) + rec.metadataBytes
	}
	for _, restoredOnly := range [...]bool{true, false} {
		if !restoredOnly && !allowLive || total <= DefaultBytes && len(s.runs) <= s.limit {
			return
		}
		s.order = slices.DeleteFunc(s.order, func(id core.RunID) bool {
			if total <= DefaultBytes && len(s.runs) <= s.limit {
				return false
			}
			rec := s.runs[id]
			if restoredOnly && rec.revision == "" {
				return false
			}
			if rec.revision == "" {
				terminal := rec.snapshot.Status == core.RunDone || rec.snapshot.Status == core.RunFailed || rec.snapshot.Status == core.RunCancelled
				if id == s.last || !terminal || slices.ContainsFunc(rec.snapshot.SubAgents, func(agent core.SubAgentView) bool { return agent.Active }) {
					return false
				}
			}
			total -= snapshotTextBytes(rec.snapshot) + rec.metadataBytes
			delete(s.runs, id)
			return true
		})
	}
}

// CacheRestored preserves the current run identity and applies both cache
// budgets. Oversized historical details are returned to callers but not kept.
func (s *RunStore) CacheRestored(snapshot core.RunSnapshot, revision string) {
	if revision == "" || snapshot.Status != core.RunDone && snapshot.Status != core.RunFailed && snapshot.Status != core.RunCancelled {
		return // An interrupted archived run is not a live run in this process.
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.runs[snapshot.ID]
	if old != nil && (old.revision == "" || old.revision == revision) {
		return
	}
	size := snapshotBytes(snapshot)
	if size > DefaultBytes {
		return
	}
	s.runs[snapshot.ID] = &runRecord{snapshot: copyRunSnapshot(snapshot), metadataBytes: size - snapshotTextBytes(snapshot), revision: revision}
	if old == nil {
		s.order = append(s.order, snapshot.ID)
	}
	s.evictBytesLocked(false)
}

// Subagents copies only task metadata, never parent tool output or model text.
func (s *RunStore) Subagents(sessionID string, includePendingBackground func(string) bool) []core.SubAgentView {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []core.SubAgentView
	for _, id := range s.order {
		for _, agent := range s.runs[id].snapshot.SubAgents {
			if agent.SessionID != sessionID {
				continue
			}
			// Only the scheduler knows whether this background queue receipt still
			// exists. Foreground waits have their own run ID and no such receipt.
			if agent.AttemptID == "" && id == core.RunID("task_"+agent.ID) && includePendingBackground != nil && !includePendingBackground(agent.ID) {
				continue
			}
			agent.Skills = append([]string(nil), agent.Skills...)
			agent.FinishedAt = copyTime(agent.FinishedAt)
			out = append(out, agent)
		}
	}
	return out
}

func (r *runRecord) refreshSubagentWaits(at time.Time) {
	for i := range r.snapshot.SubAgents {
		agent := &r.snapshot.SubAgents[i]
		if !agent.Active || agent.Status == "queued" {
			continue
		}
		status := "running"
		for _, approval := range r.snapshot.Approvals {
			if approval.SubAgentID == agent.ID && sameTaskSession(approval.SessionID, agent.SessionID) &&
				(approval.AttemptID == "" || approval.AttemptID == agent.AttemptID) && approval.Status == core.ApprovalPending {
				status = "waiting_approval"
				break
			}
		}
		if status == "running" {
			for _, question := range r.snapshot.Questions {
				if question.SubAgentID == agent.ID && sameTaskSession(question.SessionID, agent.SessionID) &&
					(question.AttemptID == "" || question.AttemptID == agent.AttemptID) && question.Status == core.QuestionPending {
					status = "waiting_question"
					break
				}
			}
		}
		if status != agent.Status {
			agent.Status = status
			agent.UpdatedAt = at
		}
	}
}

func (r *runRecord) refreshParentWaits() {
	if r.snapshot.Status == core.RunDone || r.snapshot.Status == core.RunFailed || r.snapshot.Status == core.RunCancelled {
		return
	}
	agents := r.snapshot.SubAgents
	matchesAttempt := func(id string) bool {
		return id == "" || len(agents) == 0 || !strings.HasPrefix(string(r.snapshot.ID), "task_") || id == agents[len(agents)-1].AttemptID
	}
	for _, approval := range r.snapshot.Approvals {
		if approval.Status == core.ApprovalPending && sameTaskSession(approval.SessionID, r.snapshot.SessionID) && matchesAttempt(approval.AttemptID) {
			r.snapshot.Status = core.RunWaitingApproval
			return
		}
	}
	for _, question := range r.snapshot.Questions {
		if question.Status == core.QuestionPending && sameTaskSession(question.SessionID, r.snapshot.SessionID) && matchesAttempt(question.AttemptID) {
			r.snapshot.Status = core.RunWaitingQuestion
			return
		}
	}
	r.snapshot.Status = core.RunRunning
}
