// block_render.go — 块渲染分发。
package block

import (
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

// Keep inspectors, explicit control actions and permission verdicts visible.
func (b ContentBlock) commandActivity() bool {
	return b.Type == BlockTool && !b.FullOutput && b.JevNote == "" &&
		(b.ToolName == "shell" || b.ToolName == "process" && (b.ToolAction == "wait" || b.ToolAction == "watch"))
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
	if strings.HasPrefix(output, "wait_timeout_ms exceeded the observation limit;") {
		_, output, _ = strings.Cut(output, "\n")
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

// Count launches once and keep only the last observation of each process
// within this group. A wait timeout can leave the process running.
func shellSummary(blocks []ContentBlock, width int, sty *styles.Styles, language i18n.Language) (string, int) {
	var n, commands, denied, nonzero, failed, running, observationErrors int
	processes := make(map[string]string)
	for _, call := range blocks {
		if !call.commandActivity() || call.SubID != blocks[0].SubID {
			break
		}
		n++
		if call.ToolName == "process" {
			if call.IsError {
				observationErrors++
				continue
			}
			if task, status := processHeader(call.Content); task != "" {
				processes[task] = status
			}
			continue
		}
		commands++
		if call.IsError {
			switch call.ShellFailure {
			case ShellDenied:
				denied++
			case ShellNonzero:
				nonzero++
			default:
				failed++
			}
		} else if !call.Done {
			running++
		} else if task, status := processHeader(call.Content); task != "" && status == "running" {
			processes[task] = status
		}
	}
	for _, status := range processes {
		switch status {
		case "running":
			running++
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
	name, count := "Shell", ShellCount(commands, language)
	if commands == 0 {
		name = "Process"
		count = fmt.Sprintf(language.Text("%d 次观察", "%d observations"), n)
		if n == 1 {
			count = language.Text("1 次观察", "1 observation")
		}
	}
	summary := toolIndent + rail.Render(bullet) + " " + sty.Blue.Bold(true).Render(name) + " · " + count
	if denied > 0 {
		summary += sty.Red.Render(fmt.Sprintf(language.Text(" · %d 拒绝", " · %d denied"), denied))
	}
	if nonzero > 0 {
		label := language.Text(" · %d 非零退出", " · %d nonzero exits")
		if nonzero == 1 && language != i18n.Chinese {
			label = " · %d nonzero exit"
		}
		summary += sty.Red.Render(fmt.Sprintf(label, nonzero))
	}
	if failed > 0 {
		summary += sty.Red.Render(fmt.Sprintf(language.Text(" · %d 失败", " · %d failed"), failed))
	}
	if running > 0 {
		summary += sty.Teal.Render(fmt.Sprintf(language.Text(" · %d 执行中", " · %d running"), running))
	}
	if observationErrors > 0 {
		summary += sty.Red.Render(fmt.Sprintf(language.Text(" · %d 观察失败", " · %d observation errors"), observationErrors))
	}
	return ansi.Truncate(summary, max(1, width), "…"), n
}

// RenderConversationTools groups shell calls only in compact conversation views.
func RenderConversationTools(blocks []ContentBlock, width int, sty *styles.Styles, language i18n.Language, compactShell bool) string {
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
		if compactShell && blocks[0].commandActivity() {
			summary, n := shellSummary(blocks, width, sty, language)
			if !hinted {
				hint := "  Alt+T → Enter → p " + language.Text("查看执行过程", "view activity")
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
		case "子任务结果交付失败":
			b.ToolName = language.Text("子任务结果交付失败", "Subtask result delivery failed")
		}
		if !b.FullOutput && b.ToolName == "子任务未完成" {
			b.ToolName = language.Text("子任务未完成", "Subtask incomplete")
			summary := strings.Join(strings.Fields(ansi.Strip(protocol.TaskReplySummary(b.Content))), " ")
			bodyW := cardW - ansi.StringWidth(toolIndent+styles.ToolResult+" ")
			first, rest, wrapped := strings.Cut(ansi.Hardwrap(summary, bodyW, true), "\n")
			b.Content = first
			if wrapped {
				b.Content += "\n" + ansi.Truncate(strings.ReplaceAll(rest, "\n", ""), bodyW, "…")
			}
		}
		if b.Type == BlockSubtaskSummary {
			b.ToolName = language.Text("子任务", "Subtasks")
			b.ToolArgs = LocalizeTaskCounts(b.Content, language)
			b.Content = language.Text("Ctrl+G 查看任务记录", "Ctrl+G to view task history")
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
