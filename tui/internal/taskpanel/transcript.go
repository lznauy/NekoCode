package taskpanel

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/x/ansi"

	"nekocode/protocol"
	controlruntime "nekocode/runtime"
	"nekocode/tui/components"
	"nekocode/tui/components/block"
	"nekocode/tui/components/message"
	"nekocode/tui/components/processing"
	"nekocode/tui/internal/transcript"
	"nekocode/tui/styles"
)

type taskEntry struct {
	key, role, text string
	item            components.Item
}

func (m *Model) rebuildTaskDetail() {
	d := m.overlay.detail
	if d == nil {
		return
	}
	if d.process != nil {
		m.rebuildTaskProcess()
		return
	}
	sty := styles.DefaultStyles()
	records := d.visibleRecords()
	entries := make([]taskEntry, 0, 5)
	addText := func(key, role, text string) {
		if text == "" {
			return
		}
		// The overview has at most five entries in fixed order.
		if i := len(entries); i < len(d.entries) {
			old := d.entries[i]
			if old.key == key && old.role == role && old.text == text {
				entries = append(entries, old)
				return
			}
		}
		entry := taskEntry{key: key, role: role, text: text}
		switch role {
		case "user":
			entry.item = message.NewUserMessageItem(&sty, text)
		case "system":
			entry.item = message.NewSystemMessageItem(&sty, text)
		case "plain":
			entry.item = message.NewPlainSystemMessageItem(&sty, text)
		case "reasoning":
			entry.item = message.NewReasoningMessageItem(&sty, text)
		default:
			entry.item = message.NewAssistantMessageItem(&sty, text)
		}
		entries = append(entries, entry)
	}
	addText("delegated-prompt", "user", d.promptText())
	if note := SchedulingNote(m.language, d.info.SchedulingNote); note != "" && d.isLatestAttempt() {
		if d.info.Isolation == "shared" {
			note += m.language.Text("；具有写入能力的任务按顺序执行。", "; tasks with write access run in sequence.")
		}
		addText("workspace-note", "system", note)
	}
	var lines []string
	var finalReasoning string
	if !d.active() {
		d.processing = nil
		handoffs := transcript.ReadHandoffs(records, d.committedResults, d.detailStatus())
		summary, reasoning := handoffs.LatestSummaryWithReasoning()
		if summary == "" {
			reasoning = latestSubagentReasoning(records)
		}
		finalReasoning = strings.TrimSpace(components.CleanText(reasoning))
		role, result := m.taskFinalText(d, summary)
		addText("final", role, result)
		if role != "system" && d.attempt != nil && d.attempt.Status == "partial" {
			if reason := m.partialTaskReason(d.attempt.Summary.StopReason); reason != "" {
				lines = append(lines, reason)
			}
		}
	}
	if d.info.Background && d.isLatestAttempt() {
		lines = append(lines, m.backgroundStatusLines(d.info)...)
	}
	addText("background-status", "plain", strings.Join(lines, "\n"))
	addText("reasoning", "reasoning", finalReasoning)
	if d.active() {
		p := m.taskProcessingItem(d, &sty, records, d.indexToolRecords(records))
		entries = append(entries, taskEntry{key: "processing", item: p})
	}
	m.applyTaskEntries(d, entries)
}

func latestSubagentReasoning(records []controlruntime.SubagentRecord) string {
	for i := len(records) - 1; i >= 0; i-- {
		if records[i].Role == "assistant" && !records[i].ContextOnly && strings.TrimSpace(records[i].Reasoning) != "" {
			return records[i].Reasoning
		}
	}
	return ""
}

func (d *taskDetail) promptText() string {
	if d.fullPrompt != nil {
		return *d.fullPrompt
	}
	if d.attempt != nil {
		return d.attempt.Prompt
	}
	return d.info.Prompt
}

func (m *Model) partialTaskReason(reason string) string {
	switch reason {
	case "progress_checkpoint":
		return m.language.Text("近期未取得新证据，已暂停调查", "Investigation paused without recent evidence")
	case "step_limit":
		return m.language.Text("本轮已到步数上限", "Attempt step limit reached")
	case "shared_budget":
		return m.language.Text("共享调用预算已用完", "Shared call budget exhausted")
	case "token_limit":
		return m.language.Text("本轮 Token 预算已用完", "Attempt token budget exhausted")
	case "context_limit":
		return m.language.Text("上下文空间不足", "Context limit reached")
	default:
		return ""
	}
}

func (m *Model) taskToolContent(d *taskDetail, entry taskProcessCall) string {
	if entry.done || entry.content != "" {
		return entry.content
	}
	if d.active() {
		return m.language.Text("执行中…", "Running…")
	}
	end := d.info.TranscriptSeq
	if d.attempt != nil {
		end = d.attempt.TranscriptEnd
	}
	if entry.sequence >= end {
		return m.language.Text("未记录到工具结果", "No tool result recorded")
	}
	return m.language.Text("结果在后续记录中", "Result appears in later records")
}

func (m *Model) taskToolBlock(d *taskDetail, call controlruntime.SubagentToolCall, saved transcript.Tool) block.ContentBlock {
	var entry taskProcessCall
	entry.merge(call, saved, d.tools[call.ID])
	content := m.taskToolContent(d, entry)
	if entry.outputPath != "" && call.Name != "shell" {
		label := m.language.Text("完整输出", "Full output")
		if entry.outputIncomplete {
			label = m.language.Text("已保存的部分输出", "Saved partial output")
		}
		content += "\n" + label + "：" + entry.outputPath
	}
	tool := transcript.LiveToolBlock(m.language, call.Name, call.ID, call.Arguments)
	tool.Content, tool.Done, tool.IsError = content, entry.done, entry.isError
	return tool
}

func (m *Model) taskFinalText(d *taskDetail, summary string) (string, string) {
	if summary != "" {
		return "assistant", summary
	}
	if d.loading && (d.attempt != nil || !d.info.AwaitingAttempt()) {
		return "assistant", m.language.Text("正在加载完整结果…", "Loading full result…")
	}
	var result, stopReason string
	if d.attempt != nil {
		result = protocol.TaskReplySummary(d.attempt.Result)
		stopReason = d.attempt.Summary.StopReason
	} else if !d.info.AwaitingAttempt() {
		result = protocol.TaskReplySummary(d.info.Result)
	}
	status := d.detailStatus()
	if reason, missing := strings.CutPrefix(result, protocol.UnsubmittedResult); status == "partial" && missing {
		if stopReason == "step_limit" || (stopReason == "" && strings.HasPrefix(reason, "step_limit reached")) {
			return "system", m.language.Text("子任务已达到步数上限，未提交最终回复。", "The subtask reached its step limit without submitting a final reply.")
		}
		return "system", m.language.Text("子任务结束时未提交最终回复。", "The subtask ended without a final reply.")
	}
	if result == "" && d.isLatestAttempt() {
		result = d.info.Error
	}
	if result == "" {
		result = Status(m.language, status) + m.language.Text("，按 Enter 查看本次过程。", ". Press Enter to view activity.")
	}
	return "assistant", result
}

func (m *Model) backgroundStatusLines(info controlruntime.SubagentSummary) []string {
	var lines []string
	report := info.CurrentReport()
	tr := m.language.Text
	e := report.Evidence
	if e.Checks() > 0 {
		e.Gaps, e.Risks, e.Unfinished = 0, 0, 0
		lines = append(lines, m.reportedChecks(e, " · "))
	}
	if n := report.Evidence.Unfinished; n > 0 {
		lines = append(lines, fmt.Sprintf(tr("未完成  %d 项", "Unfinished  %d"), n))
	}
	if info.Delivery == "failed" {
		failure := tr("投递失败", "Delivery failed")
		if msg := components.SingleLine(info.DeliveryError); msg != "" {
			failure += "  " + ansi.Truncate(msg, 72, "…")
		}
		lines = append(lines, failure)
	}
	if next := components.SingleLine(report.NextAction); next != "" {
		lines = append(lines, tr("后续建议  ", "Next steps  ")+ansi.Truncate(next, 72, "…"))
	}
	return lines
}

func (m *Model) taskProcessingItem(d *taskDetail, sty *styles.Styles, records []controlruntime.SubagentRecord, indexed transcript.Tools) *processing.ProcessingItem {
	if d.processing == nil {
		d.processing = processing.NewProcessingItem(sty)
	}
	p := d.processing
	output, thinking := p.OutputText(), p.ThinkingText()
	if d.follow {
		output, thinking = taskProcessingText(records, d.liveMessage)
	}
	p.UseHistorySummary(m.language)
	phase := Status(m.language, d.detailStatus())
	if d.detailStatus() == "running" && d.isLatestAttempt() && d.info.Phase != "" {
		phase = d.info.Phase
	}
	p.SetStatusText(phase)
	toolCalls := d.processingToolCalls(indexed)
	blocks := make([]block.ContentBlock, 0, len(toolCalls))
	for _, call := range toolCalls {
		toolBlock := m.taskToolBlock(d, call, indexed.ByID[call.ID])
		blocks = append(blocks, toolBlock)
	}
	if !slices.Equal(p.Blocks(), blocks) {
		p.SetBlocks(blocks)
	}
	p.SetStreamText(output, thinking)
	p.SetTodos(taskProcessingTodos(indexed))
	p.SetSkill(strings.Join(d.info.Skills, ", "))
	return p
}

func (m *Model) applyTaskEntries(d *taskDetail, entries []taskEntry) {
	anchor, line := d.list.ViewportAnchor()
	anchorKey := ""
	if anchor < len(d.entries) {
		anchorKey = d.entries[anchor].key
	}
	items := make([]components.Item, len(entries))
	for i, entry := range entries {
		switch item := entry.item.(type) {
		case *message.AssistantMessageItem:
			item.SetLanguage(m.language)
		case *message.ReasoningMessageItem:
			item.SetLanguage(m.language)
		}
		items[i] = entry.item
	}
	// Keep cached renders and offsets when the page structure is stable.
	stable := len(entries) >= len(d.entries)
	for i := 0; stable && i < len(d.entries); i++ {
		stable = entries[i].key == d.entries[i].key
	}
	if stable {
		for i, old := range d.entries {
			if old.item != entries[i].item || entries[i].key == "processing" {
				d.list.ReplaceItem(i, entries[i].item)
			}
		}
		d.list.AppendItems(items[len(d.entries):]...)
	} else {
		d.list.SetItems(items...)
	}
	d.entries = entries
	d.list.SetGap(1)
	m.resizeTasks()
	if d.follow {
		d.list.ScrollToBottom()
	} else {
		for i, entry := range entries {
			if entry.key == anchorKey {
				anchor = i
				break
			}
		}
		d.list.RestoreViewportAnchor(anchor, line)
	}
}

func (m *Model) taskResultText(arguments, accompanying string) string {
	var result struct {
		protocol.TaskReport
		VerificationChecks []protocol.TaskReviewCheck `json:"verification_checks"`
	}
	if json.Unmarshal([]byte(arguments), &result) != nil {
		return arguments
	}
	var out strings.Builder
	out.WriteString(result.Summary)
	if accompanying != "" && strings.TrimSpace(accompanying) != strings.TrimSpace(result.Summary) {
		out.WriteString("\n\n" + accompanying)
	}
	if result.Outcome != "" {
		fmt.Fprintf(&out, m.language.Text("\n\n交接状态\n%s", "\n\nHandoff status\n%s"), result.Outcome)
	}
	if result.NextAction != "" {
		fmt.Fprintf(&out, m.language.Text("\n\n下一步\n%s", "\n\nNext step\n%s"), result.NextAction)
	}
	if result.Verification != "" {
		out.WriteString(m.language.Text("\n\n验证\n", "\n\nVerification\n") + result.Verification)
	}
	if result.VerificationChecks != nil {
		result.Checks = result.VerificationChecks
	}
	for _, check := range result.Checks {
		fmt.Fprintf(&out, "\n\n%s · %s", check.Name, check.Status)
		if check.Method != "" {
			fmt.Fprintf(&out, " · %s", check.Method)
		}
		fmt.Fprintf(&out, m.language.Text("\n\n证据：%s", "\n\nEvidence: %s"), check.Evidence)
		if check.Entrypoint != "" {
			fmt.Fprintf(&out, m.language.Text("\n\n入口：%s", "\n\nEntry point: %s"), check.Entrypoint)
		}
		if check.Scope != "" {
			fmt.Fprintf(&out, m.language.Text("\n\n范围：%s", "\n\nScope: %s"), check.Scope)
		}
		for _, limitation := range check.Limitations {
			fmt.Fprintf(&out, m.language.Text("\n\n限制：%s", "\n\nLimitation: %s"), limitation)
		}
	}
	for _, section := range []struct {
		name  string
		items []string
	}{{m.language.Text("验证缺口", "Verification gaps"), result.VerificationGaps}, {m.language.Text("证据", "Evidence"), result.Evidence}, {m.language.Text("执行凭证", "Execution receipts"), result.EvidenceIDs}, {m.language.Text("文件", "Files"), result.Files}, {m.language.Text("未完成", "Unfinished"), result.Unfinished}, {m.language.Text("风险", "Risks"), result.Risks}} {
		if len(section.items) > 0 {
			out.WriteString("\n\n" + section.name)
			for _, item := range section.items {
				out.WriteString("\n- " + item)
			}
		}
	}
	return out.String()
}
