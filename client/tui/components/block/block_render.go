// block_render.go — 块渲染分发。
package block

import (
	"encoding/json"
	"fmt"
	"strings"

	"nekocode/client/tui/styles"
	"nekocode/internal/i18n"
	"nekocode/protocol"

	"github.com/charmbracelet/x/ansi"
)

// RenderTools renders individual tool previews outside the main conversation.
func RenderTools(blocks []ContentBlock, width int, sty *styles.Styles) string {
	return RenderLocalizedTools(blocks, width, sty, i18n.English)
}

func RenderLocalizedTools(blocks []ContentBlock, width int, sty *styles.Styles, language i18n.Language) string {
	return RenderConversationTools(blocks, width, sty, language, false)
}

// Keep inspectors, file-change cards, subtask delivery failures, and Jev verdicts visible.
func (b ContentBlock) compactableActivity() bool {
	if b.Type != BlockTool || b.FullOutput || b.JevNote != "" {
		return false
	}
	if b.ToolName == "shell" || b.ToolName == "process" {
		return true
	}
	if IsSubtaskDeliveryFailure(b.ToolName) || IsIncompleteSubtask(b.ToolName) {
		return false
	}
	return b.IsError
}

func filterCompactBlocks(blocks []ContentBlock) []ContentBlock {
	hasSubtaskSummary := false
	for _, b := range blocks {
		if b.Type == BlockSubtaskSummary {
			hasSubtaskSummary = true
			break
		}
	}
	if !hasSubtaskSummary {
		return blocks
	}
	out := make([]ContentBlock, 0, len(blocks))
	for _, b := range blocks {
		if b.Type == BlockTool && !b.FullOutput && b.JevNote == "" {
			if IsIncompleteSubtask(b.ToolName) || IsFailedSubtask(b.ToolName) {
				continue
			}
			if b.ToolName == "task_batch" && !b.IsError {
				continue
			}
		}
		out = append(out, b)
	}
	return out
}

func ShellCount(n int, language i18n.Language) string {
	if n == 1 {
		return language.Text("1 次调用", "1 call")
	}
	return fmt.Sprintf(language.Text("%d 次调用", "%d calls"), n)
}

// Read only the managed process header. Command output can contain
// arbitrary status-like lines and must never change the summary.
func processHeader(output string) (task, status string) {
	// Skip framework artifact headers and the observation-cap notice so a
	// truncated process wait result still reports its terminal status.
	for range 2 {
		switch {
		case strings.HasPrefix(output, "[Tool output truncated."),
			strings.HasPrefix(output, "[Saved record: "),
			strings.HasPrefix(output, "[Full diff: "),
			strings.HasPrefix(output, "wait_timeout_ms exceeded the observation limit;"):
			_, output, _ = strings.Cut(output, "\n")
		}
	}
	first, rest, _ := strings.Cut(output, "\n")
	task, ok := strings.CutPrefix(first, "task: ")
	if !ok || task == "" {
		return "", ""
	}
	second, _, _ := strings.Cut(rest, "\n")
	status, ok = strings.CutPrefix(second, "status: ")
	if !ok {
		return "", ""
	}
	return task, status
}

type processKey struct{ subID, task string }

func latestProcessStatuses(blocks []ContentBlock) map[processKey]string {
	statuses := make(map[processKey]string)
	for _, call := range blocks {
		if call.Type != BlockTool && call.ToolName != "shell" && call.ToolName != "process" {
			continue
		}
		if call.ToolName == "process" {
			if call.IsError {
				continue
			}
			if call.ToolAction == "stop" {
				first, _, _ := strings.Cut(strings.TrimSpace(call.Content), "\n")
				if rest, ok := strings.CutPrefix(strings.TrimSpace(first), "process "); ok {
					if task, ok := strings.CutSuffix(rest, " stopped"); ok && task != "" {
						statuses[processKey{subID: call.SubID, task: task}] = "stopped"
						continue
					}
				}
			}
			if task, status := processHeader(call.Content); task != "" {
				statuses[processKey{subID: call.SubID, task: task}] = status
			}
			continue
		}
		if call.ToolName == "shell" && call.Done && !call.IsError {
			if task, status := processHeader(call.Content); task != "" {
				key := processKey{subID: call.SubID, task: task}
				if status != "running" || statuses[key] == "" {
					statuses[key] = status
				}
			}
		}
	}
	return statuses
}

// Count launches once and keep only the last observation of each process
// within this group. A process observed as finished in a later group (e.g.
// after an intervening file edit) is no longer shown as running here.
func toolActivitySummary(blocks []ContentBlock, latest map[processKey]string, width int, sty *styles.Styles, language i18n.Language) (string, int) {
	var n, commands, processObs, denied, nonzero, failed, running, observationErrors int
	var otherErrors bool
	processes := make(map[string]string)
	for _, call := range blocks {
		if !call.compactableActivity() || call.SubID != blocks[0].SubID {
			break
		}
		n++
		switch call.ToolName {
		case "process":
			processObs++
			if call.IsError {
				if call.IsDenied() {
					denied++
				} else {
					observationErrors++
				}
				continue
			}
			if call.ToolAction != "stop" {
				if task, status := processHeader(call.Content); task != "" {
					processes[task] = status
				}
			}
		case "shell":
			commands++
			if call.IsError {
				switch {
				case call.IsDenied():
					denied++
				case call.ShellFailure == ShellNonzero:
					nonzero++
				default:
					failed++
				}
			} else if !call.Done {
				running++
			} else if task, status := processHeader(call.Content); task != "" && status == "running" {
				processes[task] = status
			}
		default:
			otherErrors = true
			if call.IsDenied() {
				denied++
			} else {
				failed++
			}
		}
	}
	for task, status := range processes {
		switch status {
		case "running":
			if cur := latest[processKey{subID: blocks[0].SubID, task: task}]; cur == "" || cur == "running" {
				running++
			}
		case "failed":
			nonzero++
		case "killed", "timeout":
			failed++
		}
	}
	bullet, rail := styles.BulletForBlock(blocks[0].SubID, blocks[0].SubColor, sty.Teal)
	if bullet == styles.ToolStart {
		bullet = styles.ToolSummary
	}
	var summary string
	switch {
	case otherErrors:
		name := language.Text("工具", "Tools")
		summary = toolIndent + rail.Render(bullet) + " " + sty.Blue.Bold(true).Render(name)
		if commands > 0 {
			summary += fmt.Sprintf(" · Shell %d", commands)
		} else if processObs > 0 {
			summary += fmt.Sprintf(" · Process %d", processObs)
		}
	case commands > 0:
		summary = toolIndent + rail.Render(bullet) + " " + sty.Blue.Bold(true).Render("Shell") + " · " + ShellCount(commands, language)
	default:
		count := fmt.Sprintf(language.Text("%d 次观察", "%d observations"), processObs)
		if processObs == 1 {
			count = language.Text("1 次观察", "1 observation")
		}
		summary = toolIndent + rail.Render(bullet) + " " + sty.Blue.Bold(true).Render("Process") + " · " + count
	}
	if denied > 0 {
		summary += " · " + sty.Red.Render(fmt.Sprintf(language.Text("%d 拒绝", "%d denied"), denied))
	}
	if nonzero > 0 {
		label := language.Text("%d 非零退出", "%d nonzero exits")
		if nonzero == 1 && language != i18n.Chinese {
			label = "%d nonzero exit"
		}
		summary += " · " + sty.Yellow.Render(fmt.Sprintf(label, nonzero))
	}
	if failed > 0 {
		summary += " · " + sty.Red.Render(fmt.Sprintf(language.Text("%d 失败", "%d failed"), failed))
	}
	if running > 0 {
		summary += " · " + sty.Teal.Render(fmt.Sprintf(language.Text("%d 执行中", "%d running"), running))
	}
	if observationErrors > 0 {
		label := language.Text("%d 观察失败", "%d observation errors")
		if observationErrors == 1 && language != i18n.Chinese {
			label = "%d observation error"
		}
		summary += " · " + sty.Red.Render(fmt.Sprintf(label, observationErrors))
	}
	return ansi.Truncate(summary, max(1, width), "…"), n
}

func renderSubtaskSummary(b ContentBlock, width int, sty *styles.Styles, language i18n.Language) string {
	bullet, railStyle := styles.BulletForBlock(b.SubID, b.SubColor, sty.Teal)
	title := language.Text("子任务", "Subtasks")
	header := toolIndent + railStyle.Render(bullet) + " " + sty.Blue.Bold(true).Render(title)
	if counts := renderColoredTaskCounts(b.Content, sty, language); counts != "" {
		header += " " + counts
	}
	header = ansi.Truncate(header, max(1, width), "…")
	hintW := max(1, width-ansi.StringWidth(toolIndent+styles.ToolResult+" "))
	hint := sty.Muted.Render(ansi.Truncate(language.Text("Ctrl+G 查看任务记录", "Ctrl+G to view task history"), hintW, "…"))
	return header + "\n" + renderToolBody(hint, railStyle)
}

func renderColoredTaskCounts(counts string, sty *styles.Styles, language i18n.Language) string {
	localized := LocalizeTaskCounts(strings.TrimSpace(counts), language)
	if localized == "" {
		return ""
	}
	parts := strings.Split(localized, " · ")
	sep := sty.Muted.Render(" · ")
	for i, part := range parts {
		switch {
		case strings.HasPrefix(part, "完成 "), strings.HasPrefix(part, "Done "):
			parts[i] = sty.Green.Render(part)
		case strings.HasPrefix(part, "失败 "), strings.HasPrefix(part, "Failed "):
			parts[i] = sty.Red.Render(part)
		case strings.HasPrefix(part, "未完成 "), strings.HasPrefix(part, "Unfinished "),
			strings.HasPrefix(part, "待处理 "), strings.HasPrefix(part, "Waiting "):
			parts[i] = sty.Yellow.Render(part)
		case strings.HasPrefix(part, "运行中 "), strings.HasPrefix(part, "Running "):
			parts[i] = sty.Teal.Render(part)
		default:
			parts[i] = sty.Muted.Render(part)
		}
	}
	return strings.Join(parts, sep)
}

// RenderConversationTools folds shell/process calls and routine tool failures
// into compact summary lines in settled conversation views.
func RenderConversationTools(blocks []ContentBlock, width int, sty *styles.Styles, language i18n.Language, compactShell bool) string {
	if len(blocks) == 0 {
		return ""
	}
	latest := latestProcessStatuses(blocks)
	if compactShell {
		blocks = filterCompactBlocks(blocks)
	}
	if len(blocks) == 0 {
		return ""
	}
	cardW := width
	if cardW < 20 {
		cardW = 20
	}
	var lines []string
	hinted := false
	for len(blocks) > 0 {
		if compactShell && blocks[0].compactableActivity() {
			summary, n := toolActivitySummary(blocks, latest, width, sty, language)
			if !hinted {
				hint := "  Alt+T " + language.Text("查看详情", "view details")
				if ansi.StringWidth(summary+hint) <= width {
					summary += sty.Muted.Render(hint)
					hinted = true
				}
			}
			lines = append(lines, summary)
			blocks = blocks[n:]
			continue
		}
		b := blocks[0]
		blocks = blocks[1:]
		if b.Type == BlockSubtaskSummary {
			lines = append(lines, renderSubtaskSummary(b, cardW, sty, language))
			continue
		}
		if compactShell && b.Type == BlockTool && b.ToolName == "task_batch" && !b.IsError && !b.FullOutput && b.JevNote == "" {
			if counts := batchTaskCounts(b.Content); counts != "" {
				lines = append(lines, renderSubtaskSummary(ContentBlock{
					Type:     BlockSubtaskSummary,
					Content:  counts,
					SubID:    b.SubID,
					SubColor: b.SubColor,
				}, cardW, sty, language))
				continue
			}
		}
		// Only compact the conversation view. Alt+T retains individual calls,
		// and the expanded tool inspector always gets the original output.
		if b.Type == BlockTool && b.ToolName == "task_submit" && b.IsError && !b.FullOutput && b.JevNote == "" {
			count := 1
			for len(blocks) > 0 {
				next := blocks[0]
				if next.Type != BlockTool || next.ToolName != b.ToolName || next.SubID != b.SubID || !next.IsError || next.FullOutput || next.JevNote != "" || next.Content != b.Content {
					break
				}
				count++
				blocks = blocks[1:]
			}
			// Use the same gutter and result rail as every other tool card.
			cause := strings.Join(strings.Fields(ansi.Strip(b.Content)), " ")
			switch {
			case strings.Contains(cause, "/subagents/") && strings.Contains(cause, "/session.json: no such file or directory"):
				cause = language.Text("未找到子任务，请核对 ID", "Task not found. Check the resume ID.")
			case strings.HasPrefix(cause, "required_tools must be an array"):
				cause = language.Text("required_tools 应为数组", "required_tools must be an array of tool names")
			}
			if count > 1 {
				b.ToolName = fmt.Sprintf(language.Text("派发失败 ×%d", "Submission failed ×%d"), count)
				b.ToolArgs = language.Text("Alt+T 查看记录", "Alt+T activity")
				if ansi.StringWidth(b.ToolName+" "+b.ToolArgs)+4 > width {
					b.ToolArgs = "Alt+T"
				}
			}
			b.ToolName = ansi.Truncate(b.ToolName, max(1, width-4), "…")
			b.ToolArgs = strings.Join(strings.Fields(ansi.Strip(b.ToolArgs)), " ")
			if ansi.StringWidth(b.ToolName+" "+b.ToolArgs)+4 > width {
				b.ToolArgs = ansi.Truncate(b.ToolArgs, max(0, width-ansi.StringWidth(b.ToolName)-5), "…")
			}
			b.Content = ansi.Truncate(cause, max(1, width-ansi.StringWidth(toolIndent+styles.ToolResult+" ")), "…")
		}
		switch b.ToolName {
		case "子任务失败":
			b.ToolName = language.Text("子任务失败", "Subtask failed")
			b.ToolArgs = localizeSubtaskLabel(b.ToolArgs, language)
		case "子任务结果交付失败":
			b.ToolName = language.Text("子任务结果交付失败", "Subtask result delivery failed")
			b.ToolArgs = localizeSubtaskLabel(b.ToolArgs, language)
		case "子任务未完成":
			b.ToolName = language.Text("子任务未完成", "Subtask incomplete")
			b.ToolArgs = localizeSubtaskLabel(b.ToolArgs, language)
		}
		if !b.FullOutput && IsIncompleteSubtask(b.ToolName) {
			summary := strings.Join(strings.Fields(ansi.Strip(protocol.TaskReplySummary(b.Content))), " ")
			bodyW := cardW - ansi.StringWidth(toolIndent+styles.ToolResult+" ")
			first, rest, wrapped := strings.Cut(ansi.Hardwrap(summary, bodyW, true), "\n")
			b.Content = first
			if wrapped {
				b.Content += "\n" + ansi.Truncate(strings.ReplaceAll(rest, "\n", ""), bodyW, "…")
			}
		}
		lines = append(lines, renderToolLine(b, cardW, sty, language))
	}
	return strings.Join(lines, "\n\n")
}

var englishTaskCounts = strings.NewReplacer(
	"运行中 ", "Running ", "待处理 ", "Waiting ", "失败 ", "Failed ",
	"排队 ", "Queued ", "未完成 ", "Unfinished ", "完成 ", "Done ", "未知 ", "Unknown ",
)

// LocalizeTaskCounts formats application-generated counts from live or saved turns.
func LocalizeTaskCounts(counts string, language i18n.Language) string {
	if language == i18n.Chinese {
		return counts
	}
	return englishTaskCounts.Replace(counts)
}

func batchTaskCounts(output string) string {
	raw := strings.TrimSpace(output)
	for strings.HasPrefix(raw, "[Saved record: ") || strings.HasPrefix(raw, "[Tool output truncated.") {
		_, rest, ok := strings.Cut(raw, "\n")
		if !ok {
			return ""
		}
		raw = strings.TrimSpace(rest)
	}
	var items []struct {
		Status string `json:"status"`
	}
	if json.Unmarshal([]byte(raw), &items) != nil || len(items) == 0 {
		return ""
	}
	counts := map[string]int{}
	for _, item := range items {
		switch item.Status {
		case "completed":
			counts["完成"]++
		case "failed", "unavailable", "not_started", "denied":
			counts["失败"]++
		case "partial", "interrupted", "cancelled":
			counts["未完成"]++
		default:
			counts["未知"]++
		}
	}
	var parts []string
	for _, label := range []string{"完成", "失败", "未完成", "未知"} {
		if n := counts[label]; n > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", label, n))
		}
	}
	return strings.Join(parts, " · ")
}

func localizeSubtaskLabel(label string, language i18n.Language) string {
	if language == i18n.Chinese || label == "" {
		return label
	}
	parts := strings.Split(label, " · ")
	for i, part := range parts {
		if inner, ok := strings.CutPrefix(part, "第 "); ok {
			if n, ok := strings.CutSuffix(inner, " 轮"); ok && n != "" {
				parts[i] = "Attempt " + n
			}
		}
	}
	return strings.Join(parts, " · ")
}
