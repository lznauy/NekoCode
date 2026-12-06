// block_render.go — 块渲染分发。
package block

import (
	"strings"

	"nekocode/interaction/tui/styles"
	"nekocode/util/i18n"

	"github.com/charmbracelet/x/ansi"
)

// RenderTools 直接渲染工具块列表，每组同名工具可独立折叠。
func RenderTools(blocks []ContentBlock, width int, sty *styles.Styles) string {
	return RenderLocalizedTools(blocks, width, sty, i18n.English)
}

func RenderLocalizedTools(blocks []ContentBlock, width int, sty *styles.Styles, language i18n.Language) string {
	if len(blocks) == 0 {
		return ""
	}
	cardW := width
	if cardW < 20 {
		cardW = 20
	}
	var lines []string
	for _, b := range blocks {
		if !b.FullOutput && b.ToolName == "子任务未完成" {
			b.ToolName = language.Text("子任务未完成", "Subtask incomplete")
			body := strings.TrimPrefix(b.Content, "[Subagent returned a partial result]\n")
			if first, rest, ok := strings.Cut(body, "\n"); ok && strings.HasPrefix(first, "[Subagent ID: ") && strings.HasSuffix(first, "]") {
				body = rest
			}
			summary := strings.Join(strings.Fields(ansi.Strip(TaskReplySummary(body))), " ")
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
	"排队 ", "Queued ", "未完成 ", "Unfinished ", "完成 ", "Done ",
)

// LocalizeTaskCounts formats application-generated counts from live or saved turns.
func LocalizeTaskCounts(counts string, language i18n.Language) string {
	if language == i18n.Chinese {
		return counts
	}
	return englishTaskCounts.Replace(counts)
}
