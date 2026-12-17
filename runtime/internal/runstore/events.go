package runstore

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"nekocode/protocol"
	"nekocode/runtime/internal/core"
)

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

	// Observation-only events such as context updates advance the count and
	// timestamp without changing the replayable conversation.
	switch ev.Type {
	case core.EventInputAccepted:
		rec.acceptInput(ev)
	case core.EventRunStarted:
		rec.startRun(ev)
	case core.EventRunSummary:
		if p, ok := ev.Payload.(protocol.RunSummary); ok {
			rec.snapshot.Delivery = p.Delivery
		}
	case core.EventSystemMessage, core.EventAssistantMessage:
		rec.recordMessage(ev)
	case core.EventAssistantDelta, core.EventReasoningDelta:
		rec.recordDelta(ev)
	case core.EventAssistantReset:
		rec.completeMessage("")
	case core.EventTodosUpdated:
		if p, ok := ev.Payload.([]protocol.TodoItem); ok {
			rec.snapshot.Todos = append([]protocol.TodoItem(nil), p...)
		}
	case core.EventSubAgentStarted, core.EventSubAgentEnded, core.EventSubAgentUpdated:
		rec.recordSubagent(ev)
	case core.EventPhaseChanged:
		if p, ok := ev.Payload.(core.PhasePayload); ok {
			rec.snapshot.Phase = p.Phase
		}
	case core.EventToolStarted, core.EventToolPreview, core.EventToolCompleted, core.EventToolBlocked:
		rec.recordTool(ev)
	case core.EventApprovalRequested, core.EventApprovalResolved:
		if p, ok := ev.Payload.(core.ApprovalView); ok {
			p.SessionID = cmp.Or(p.SessionID, ev.SessionID)
			rec.upsertApproval(p)
			rec.refreshWaits(p.SubAgentID, ev.Time)
		}
	case core.EventQuestionRequested, core.EventQuestionResolved:
		if p, ok := ev.Payload.(core.QuestionView); ok {
			p.SessionID = cmp.Or(p.SessionID, ev.SessionID)
			rec.upsertQuestion(p)
			rec.refreshWaits(p.SubAgentID, ev.Time)
		}
	case core.EventRunDone, core.EventRunFailed, core.EventRunCancelled:
		rec.recordTerminal(ev)
	}
	if ev.IsRunTerminal() || ev.Type == core.EventSubAgentEnded && rec.snapshot.FinishedAt != nil {
		s.evictBytesLocked(true)
	}
}

func (r *runRecord) acceptInput(ev core.Event) {
	p, ok := ev.Payload.(core.MessagePayload)
	// Only the first accepted submission owns the run origin.
	if !ok || p.Steering || r.snapshot.InputAccepted {
		return
	}

	r.snapshot.InputAccepted = true
	if r.snapshot.StartedAt.IsZero() {
		r.snapshot.StartedAt = ev.Time
	}
	r.snapshot.Input = p.Content
	r.snapshot.Sender = p.Sender
	if p.InteractionMode.ID != "" && r.snapshot.InteractionMode.ID == "" {
		r.snapshot.InteractionMode = p.InteractionMode
	}
	if p.Source.Kind != "" {
		r.snapshot.Source = p.Source
	}
}

func (r *runRecord) startRun(ev core.Event) {
	if ev.SessionID != "" {
		r.snapshot.SessionID = ev.SessionID
	}
	if r.snapshot.StartedAt.IsZero() {
		r.snapshot.StartedAt = ev.Time
	}
	// The runtime tags this frame with "runtime", which is the transport
	// that emitted it, not who started the run. Only a concrete caller
	// source overrides the later input_accepted payload.
	if !r.snapshot.InputAccepted && ev.Source.Kind != "" && ev.Source.Kind != "runtime" {
		r.snapshot.Source = ev.Source
	}
}

func (r *runRecord) recordMessage(ev core.Event) {
	p, ok := ev.Payload.(core.MessagePayload)
	if !ok {
		return
	}
	if ev.Type == core.EventAssistantMessage {
		r.completeMessage(p.Content)
		return
	}
	if p.Content != "" {
		if r.snapshot.Output != "" {
			appendText(&r.snapshot.Output, &r.output, "\n")
		}
		appendText(&r.snapshot.Output, &r.output, p.Content)
	}
}

func (r *runRecord) recordDelta(ev core.Event) {
	p, ok := ev.Payload.(core.DeltaPayload)
	if !ok || p.Delta == "" {
		return
	}
	if ev.Type == core.EventReasoningDelta {
		appendText(&r.snapshot.Reasoning, &r.reasoning, p.Delta)
		return
	}
	start := len(r.snapshot.Output)
	appendText(&r.snapshot.Output, &r.output, p.Delta)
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

// Share the first immutable chunk. The first append after a restore or a
// canonical replacement must seed the builder with the existing snapshot.
func appendText(text *string, buf *strings.Builder, chunk string) {
	if *text == "" {
		*text = chunk
		return
	}
	if chunk == "" {
		return
	}
	if buf.Len() == 0 {
		buf.Grow(len(*text) + len(chunk))
		buf.WriteString(*text)
	}
	buf.WriteString(chunk)
	*text = buf.String()
}

func (r *runRecord) completeMessage(content string) {
	if len(r.previewSpans) == 0 {
		appendText(&r.snapshot.Output, &r.output, content)
		return
	}
	spans := r.previewSpans
	r.previewSpans = nil
	// In the usual case the preview is the whole response. Share the
	// immutable message instead of copying the entire answer a second time.
	if len(spans) == 1 && spans[0].start == 0 && spans[0].end == len(r.snapshot.Output) {
		r.replaceOutput(content)
		return
	}
	var output strings.Builder
	cursor := 0
	for i, span := range spans {
		output.WriteString(r.snapshot.Output[cursor:span.start])
		if i == 0 {
			output.WriteString(content)
		}
		cursor = span.end
	}
	output.WriteString(r.snapshot.Output[cursor:])
	r.replaceOutput(output.String())
}

func (r *runRecord) recordTool(ev core.Event) {
	p, ok := ev.Payload.(core.ToolPayload)
	if !ok || p.CallID == "" {
		return
	}
	if ev.Type == core.EventToolPreview {
		if i := r.findOpenTool(p, ev.SessionID); i >= 0 {
			r.snapshot.Tools[r.toolStack[i].index].Preview = p.Preview
		}
		return
	}
	if p.SubAgentID == "" {
		r.previewSpans = nil
	}
	if ev.Type == core.EventToolStarted {
		tool := r.appendTool(p, ev.Time)
		tool.Status = core.ToolRunning
		r.toolStack = append(r.toolStack, openTool{sessionID: ev.SessionID, index: len(r.snapshot.Tools) - 1, attemptID: p.AttemptID})
		return
	}
	tool := r.resultTool(p, ev.SessionID, ev.Time)
	tool.Status = core.ToolDone
	if ev.Type == core.EventToolBlocked || p.IsError {
		tool.Status = core.ToolBlocked
	}
	tool.Output, tool.IsError = p.Output, p.IsError
	at := ev.Time
	tool.FinishedAt = &at
}

func (r *runRecord) appendTool(p core.ToolPayload, at time.Time) *core.ToolView {
	r.snapshot.Tools = append(r.snapshot.Tools, core.ToolView{
		CallID: p.CallID, Name: p.ToolName, Args: p.DisplayArguments(), Preview: p.Preview,
		StartedAt: at, SubAgentID: p.SubAgentID, SubAgentColor: p.SubAgentColor,
	})
	return &r.snapshot.Tools[len(r.snapshot.Tools)-1]
}

func (r *runRecord) resultTool(p core.ToolPayload, sessionID string, at time.Time) *core.ToolView {
	idx := r.findOpenTool(p, sessionID)
	if idx < 0 {
		// A partial journal may contain only the result. Never register
		// that completed call as open, even temporarily.
		return r.appendTool(p, at)
	}
	tool := &r.snapshot.Tools[r.toolStack[idx].index]
	r.toolStack = slices.Delete(r.toolStack, idx, idx+1)
	if args := p.DisplayArguments(); args != "" {
		tool.Args = args
	}
	return tool
}

// findOpenTool returns a stack position, preferring an exact attempt match.
func (r *runRecord) findOpenTool(p core.ToolPayload, sessionID string) int {
	legacy := -1
	for i := len(r.toolStack) - 1; i >= 0; i-- {
		entry := r.toolStack[i]
		tool := r.snapshot.Tools[entry.index]
		if tool.SubAgentID != p.SubAgentID || tool.CallID != p.CallID || !sameTaskSession(entry.sessionID, sessionID) {
			continue
		}
		if p.AttemptID == "" || entry.attemptID == p.AttemptID {
			return i
		}
		if legacy == -1 && entry.attemptID == "" {
			legacy = i
		}
	}
	return legacy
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

func (r *runRecord) recordTerminal(ev core.Event) {
	status := core.RunDone
	switch ev.Type {
	case core.EventRunFailed:
		status = core.RunFailed
	case core.EventRunCancelled:
		status = core.RunCancelled
	}
	if p, ok := ev.Payload.(core.RunResult); ok {
		r.snapshot.EvidenceIncomplete = p.EvidenceIncomplete
		if status != core.RunCancelled && p.Output != "" {
			r.replaceOutput(p.Output)
		}
		if status != core.RunDone {
			r.snapshot.Error = p.Error
		}
	}
	r.finish(status, ev.Time, "")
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
