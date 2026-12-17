package taskpanel

import (
	"cmp"
	"strings"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"

	"nekocode/protocol"
	controlruntime "nekocode/runtime"
)

const taskFrameInterval = time.Second / 30
const taskLiveTextBytes = 64 << 10

// Coalesce changes into one frame. Tool and status updates always include
// any text that arrived in the same frame, regardless of arrival order.
type taskFrameChange uint8

const (
	frameClean taskFrameChange = iota
	frameText
	frameDetail
)

type taskFrameMsg struct {
	generation, request uint64
	id                  string
}

type taskLiveMessage struct {
	sequence        int
	text, reasoning strings.Builder
}

// Live text is a bounded preview; full messages come from the transcript.
func appendTaskLiveText(dst *strings.Builder, text string) {
	if dst.Len()+len(text) <= taskLiveTextBytes {
		dst.WriteString(text)
		return
	}
	text = dst.String() + text
	start := len(text) - taskLiveTextBytes
	for start < len(text) && !utf8.RuneStart(text[start]) {
		start++
	}
	dst.Reset()
	dst.WriteString(text[start:])
}

func (d *taskDetail) applyLiveOutput(output controlruntime.SubAgentOutput) {
	if output.ID != d.id || !d.isLatestAttempt() || !d.acceptsAttempt(output.AttemptID) || output.MessageSeq <= d.page.Total || output.MessageSeq < 1 {
		return
	}
	if d.liveMessage != nil && output.MessageSeq < d.liveMessage.sequence {
		return
	}
	if d.liveMessage == nil || d.liveMessage.sequence != output.MessageSeq || output.Kind == "reset" {
		d.liveMessage = &taskLiveMessage{sequence: output.MessageSeq}
	}
	live := d.liveMessage
	switch output.Kind {
	case "text_delta":
		appendTaskLiveText(&live.text, output.Text)
	case "reasoning_delta":
		appendTaskLiveText(&live.reasoning, output.Text)
	case "message":
		live.text.Reset()
		live.reasoning.Reset()
		appendTaskLiveText(&live.text, output.Text)
		appendTaskLiveText(&live.reasoning, output.Reasoning)
	}
	// The activity list displays tools. The overview consumes the buffered
	// text when the reader returns, even if no tool event arrives.
	if d.process == nil {
		d.pendingChange = max(d.pendingChange, frameText)
	}
}

// Both live frames and polling must preserve a paused history viewport.
func (d *taskDetail) needsFrame() bool {
	return d.pendingChange != frameClean && (!d.info.Recorded || d.historyLoaded) &&
		(d.process != nil || d.follow && d.atLatestTail())
}

func (m *Model) flushTaskFrame() tea.Cmd {
	d := m.overlay.detail
	if !d.needsFrame() {
		return nil
	}
	change := d.pendingChange
	d.pendingChange = frameClean
	if change == frameText && d.process == nil && d.processing != nil && d.active() {
		// The running card is always the last overview entry. Its tool
		// list, todos and arguments are unchanged by a text delta.
		d.processing.SetStreamText(taskProcessingText(d.visibleRecords(), d.liveMessage))
		d.list.InvalidateItem(len(d.entries) - 1)
		d.list.ScrollToBottom()
		return nil
	}
	m.rebuildTaskDetail()
	return m.refreshTaskInspector()
}

func (m *Model) scheduleTaskFrame() tea.Cmd {
	s := m.overlay
	d := s.detail
	if d == nil || d.framePending || !d.needsFrame() {
		return nil
	}
	d.framePending = true
	msg := taskFrameMsg{generation: s.generation, request: s.streamRequest, id: d.id}
	return tea.Tick(taskFrameInterval, func(time.Time) tea.Msg { return msg })
}

func (d *taskDetail) applyTaskStatus(ev controlruntime.Event, p controlruntime.SubAgentPayload) bool {
	stale := !ev.Time.IsZero() && !d.info.UpdatedAt.IsZero() && !ev.Time.After(d.info.UpdatedAt)
	ended := ev.Type == controlruntime.EventSubAgentEnded
	if stale {
		return ended && p.AttemptID == ""
	}
	status, ok := EventStatus(d.detailStatus(), ev.Type, p)
	if !ok {
		return false
	}
	if ev.Type == controlruntime.EventSubAgentStarted && p.AttemptID != "" && d.attempt == nil && (!d.info.Recorded || protocol.TaskQueued(d.info.Status)) {
		last := d.info.LatestAttempt
		if last == nil || p.AttemptSeq > last.Seq && p.AttemptID != last.ID {
			d.attempt = &controlruntime.SubagentAttemptSummary{
				ID: p.AttemptID, Seq: p.AttemptSeq, Status: status,
				Prompt: cmp.Or(p.Prompt, d.info.Prompt), StartedAt: ev.Time,
			}
			d.info.StartAttempt(d.attempt)
			d.resetHistoryRequest()
		}
	}
	if !d.acceptsAttempt(p.AttemptID) {
		// Reload unidentified ends without assigning them to the selected attempt.
		return ended && p.AttemptID == ""
	}
	latest := d.isLatestAttempt()
	if d.attempt != nil && d.attempt.Status != status {
		// The attempt can also belong to a previously returned page.
		d.attempt = cloneTaskAttempt(d.attempt)
		d.attempt.Status = status
		if latest {
			d.info.LatestAttempt = d.attempt
		}
	}
	if latest {
		d.info.Status = status
		d.info.Attention = d.info.AttentionReason()
		if p.Phase != "" {
			d.info.Phase = p.Phase
		}
	}
	d.pendingChange = frameDetail
	return ended
}

func (d *taskDetail) applyTaskTool(ev controlruntime.Event, p controlruntime.ToolPayload) {
	if p.CallID == "" || !d.acceptsAttempt(p.AttemptID) {
		return
	}
	tool, exists := d.tools[p.CallID]
	terminal := ev.Type == controlruntime.EventToolCompleted || ev.Type == controlruntime.EventToolBlocked
	if tool.done && !terminal {
		return
	}
	if !exists && len(d.tools) >= 64 {
		return
	}
	if args := p.DisplayArguments(); args != "" {
		tool.call.Arguments = args
	}
	if p.ToolName != "" {
		tool.call.Name = p.ToolName
	}
	tool.call.ID = p.CallID
	// Only the elapsed time is displayed. Leave receipts with the runtime.
	if duration := taskToolDuration(p.Evidence.Executions); duration != "" {
		tool.duration = duration
	}
	if terminal {
		tool.content = p.Output
		tool.isError = p.IsError || ev.Type == controlruntime.EventToolBlocked
		tool.done = true
	} else if ev.Type == controlruntime.EventToolPreview {
		tool.content = p.Preview
	}
	d.tools[p.CallID] = tool
	if !exists {
		d.process.noteCall(p.CallID, tool.call.Name)
		d.liveOrder = append(d.liveOrder, p.CallID)
	}
	d.pendingChange = frameDetail
}

func taskToolDuration(receipts []protocol.ExecutionReceipt) string {
	var first, last int64
	for _, execution := range receipts {
		if execution.StartedAt > 0 && (first == 0 || execution.StartedAt < first) {
			first = execution.StartedAt
		}
		last = max(last, execution.EndedAt)
	}
	if first == 0 || last < first {
		return ""
	}
	return time.Duration(last - first).Round(time.Millisecond).String()
}
