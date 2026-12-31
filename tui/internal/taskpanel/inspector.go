package taskpanel

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/protocol"
	controlruntime "nekocode/runtime"
	"nekocode/tui/components"
	"nekocode/tui/internal/transcript"
)

func (d *taskDetail) indexToolRecords(records []controlruntime.SubagentRecord) transcript.Tools {
	return transcript.IndexToolsFrom(records, d.page.Before, d.committedResults, d.visibleToolsBefore(records))
}

func (d *taskDetail) visibleToolsBefore(records []controlruntime.SubagentRecord) *int {
	base := d.page.ToolsBefore
	if base == nil {
		if d.historyHasMore() || d.page.Before > 1 {
			return nil
		}
		zero := 0
		base = &zero
	}
	offset := *base
	if len(records) > 0 && len(d.page.Records) > 0 {
		firstSeq := records[0].Sequence
		for i := range d.page.Records {
			r := &d.page.Records[i]
			if r.ContextOnly == records[0].ContextOnly && r.Sequence == firstSeq {
				break
			}
			for j := range r.ToolCalls {
				if r.ToolCalls[j].ID != "" && r.ToolCalls[j].Name != protocol.SubmitResultTool {
					offset++
				}
			}
		}
	}
	return &offset
}

// The overview starts with an empty entry. The activity list can also
// retain a later page's result while the reader browses older calls.
func (c *taskProcessCall) merge(call controlruntime.SubagentToolCall, saved transcript.Tool, live liveTaskTool) {
	c.call = call
	if saved.Sequence > 0 && (c.sequence == 0 || saved.Sequence < c.sequence) {
		c.sequence = saved.Sequence
	}
	if saved.Number > 0 {
		c.number = saved.Number
	}
	if saved.Reasoning != "" {
		c.reasoning = saved.Reasoning
	}
	if live.duration != "" {
		c.duration = live.duration
	}
	if r := saved.Result; r != nil {
		c.done, c.content, c.isError = true, r.Content, r.IsError
		c.outputSequence, c.outputPath, c.outputIncomplete = r.Sequence, r.OutputPath, r.OutputIncomplete
	} else if c.outputSequence == 0 && (live.done || !c.done && live.content != "") {
		// Even an empty completion supersedes a preview.
		c.done, c.content, c.isError = live.done, live.content, live.isError
	}
}

func (m *Model) inspectTaskTool(entry taskProcessCall) tea.Cmd {
	d := m.overlay.detail
	// Include the status-dependent placeholder in the displayed snapshot.
	entry.content = m.taskToolContent(d, entry)
	if d.inspectedEntry != nil && *d.inspectedEntry == entry {
		return nil
	}
	previous := d.inspector
	d.process.follow = false
	d.inspectedEntry = &entry
	m.renderTaskInspector()
	switch {
	case previous == nil:
		d.inspectorFollow = d.inspector.AtBottom()
	case d.inspectorFollow && previous.AtBottom():
		d.inspector.ScrollToBottom()
	default:
		d.inspector.RestoreViewportAnchor(previous.ViewportAnchor())
	}
	if entry.outputPath == "" || entry.outputSequence <= 0 {
		return nil
	}
	if _, ok := m.Runtime.(controlruntime.SubagentOutputReader); !ok {
		return nil
	}
	d.inspectorFollow = false
	d.output = &taskOutputWindow{sequence: entry.outputSequence, offsets: []int64{0}}
	return m.loadTaskOutput(0)
}

func (m *Model) refreshTaskInspector() tea.Cmd {
	d := m.overlay.detail
	if d.inspectedEntry == nil || d.output != nil {
		return nil
	}
	for _, entry := range d.process.calls {
		if entry.call.ID == d.inspectedEntry.call.ID {
			return m.inspectTaskTool(entry)
		}
	}
	return nil
}

func (m *Model) taskInfoText(info controlruntime.SubagentSummary) string {
	fields := []string{"ID " + info.ID}
	if info.GroupID != "" {
		name := components.SingleLine(info.GroupID)
		fields = append(fields, m.language.Text("任务组 ", "Group ")+name)
	}
	if info.BackgroundTokens > 0 {
		fields = append(fields, fmt.Sprintf("%d tok", info.BackgroundTokens))
	}
	if info.PendingInstructions > 0 {
		fields = append(fields, fmt.Sprintf(m.language.Text("%d 条指示待接收", "%d unread instructions"), info.PendingInstructions))
	}
	var review string
	switch info.Delivery {
	case "pending":
		review = m.language.Text("等待验收", "Awaiting review")
	case "claimed":
		review = m.language.Text("验收中", "Reviewing")
	case "delivered":
		review = m.language.Text("结果已送达", "Result delivered")
	case "failed":
		review = m.language.Text("投递失败", "Delivery failed")
	case "stopped":
		review = m.language.Text("验收已停止", "Review stopped")
	}
	if review != "" {
		if info.DeliveryAttempts > 0 {
			review += fmt.Sprintf(m.language.Text("（%d 次）", " (%d attempts)"), info.DeliveryAttempts)
		}
		fields = append(fields, review)
	}
	text := strings.Join(fields, "\n")
	if len(info.After) > 0 {
		text += "\n" + m.language.Text("上游任务 ", "Depends on ") + components.SingleLine(strings.Join(info.After, ", "))
	}
	report := info.CurrentReport()
	if report.Evidence != (protocol.ReportedEvidence{}) {
		text += "\n" + m.language.Text("\n执行者报告\n", "\nWorker report\n") + m.reportedChecks(report.Evidence, " · ")
	}
	if protocol.RepeatedIssues(report.SameIssuesAttempts) {
		text += fmt.Sprintf(m.language.Text("\n连续 %d 轮报告了相同的未解决项，请核对新证据。", "\nSame open issues reported for %d attempts. Check for new evidence."), report.SameIssuesAttempts)
	}
	if report.NextAction != "" {
		text += "\n" + m.language.Text("\n后续建议\n", "\nNext steps\n") + components.CleanText(ansi.Strip(report.NextAction))
	}
	if report.ReportedFileCount > 0 {
		if info.Isolation == "worktree" || info.Isolation == "snapshot" {
			id := strings.Join(strings.Fields(ansi.Strip(info.ID)), " ")
			text += "\n" + m.language.Text("隔离工作区，先审查差异：", "Isolated workspace. Review changes with ") + "/worktree diff " + id
			text += "\n" + m.language.Text("检查主工作区补丁：", "Check patch in main workspace with ") + "/worktree verify " + id
		}
		text += fmt.Sprintf(m.language.Text("\n执行者报告的文件（展示 %d/%d，未核实集成）", "\nWorker-reported files (%d/%d shown, integration unverified)"), len(report.ReportedFiles), report.ReportedFileCount)
		for _, file := range report.ReportedFiles {
			text += "\n  " + strings.Join(strings.Fields(ansi.Strip(file)), " ")
		}
	}
	if info.Delivery == "failed" && info.DeliveryError != "" {
		text += "\n" + components.CleanText(ansi.Strip(info.DeliveryError))
	}
	return text
}
