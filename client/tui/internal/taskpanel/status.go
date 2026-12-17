package taskpanel

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/client/tui/components"
	"nekocode/client/tui/styles"
	"nekocode/internal/i18n"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
)

// Only a start can reopen a settled task. Late phase updates may still
// trigger a list refresh, but must not revive it in the summary or detail.
func EventStatus(previous string, kind controlruntime.EventType, p controlruntime.SubAgentPayload) (string, bool) {
	if kind == controlruntime.EventSubAgentUpdated && previous != "" && !protocol.TaskActive(previous) {
		return previous, false
	}
	return p.StatusFor(kind), true
}

func BoardStatusStyle(row controlruntime.SubagentSummary) lipgloss.Style {
	color := statusColor(row.Status)
	if row.Delivery == "failed" || row.Attention == "check_failed" || row.Attention == "delivery_failed" {
		color = lipgloss.Color(styles.Red)
	} else if row.Delivery == "stopped" || row.AwaitingInteraction() || protocol.TaskReviewOpen(row.Delivery) {
		color = lipgloss.Color(styles.Yellow)
	}
	return lipgloss.NewStyle().Foreground(color)
}

func BoardStatus(lang i18n.Language, row controlruntime.SubagentSummary) string {
	tr := lang.Text
	switch {
	case row.AwaitingInteraction() && row.GroupSize > 0:
		return tr("◆ 等待确认", "◆ Needs input")
	case row.Delivery == "failed" && !protocol.TaskActive(row.Status):
		return tr("× 投递失败", "× Delivery failed")
	case row.Delivery == "stopped":
		return tr("■ 已停投", "■ Delivery stopped")
	case row.Status == "completed" && protocol.TaskReviewOpen(row.Delivery):
		return tr("◷ 整理结果", "◷ Finalizing")
	case row.Attention == "check_failed":
		return tr("× 检查失败", "× Check failed")
	case row.Attention == "delivery_failed":
		return tr("× 投递失败", "× Delivery failed")
	case row.Status == "completed":
		return tr("✓ 已完成", "✓ Completed")
	case protocol.TaskQueued(row.Status):
		return tr("○ 等待中", "○ Waiting")
	case row.Status == "cancelled" || row.Status == "canceled":
		return tr("− 已取消", "− Canceled")
	case row.Status == "blocked" || row.Status == "unavailable":
		return tr("× 失败", "× Failed")
	}
	return components.SingleLine(Status(lang, row.Status))
}

func Status(lang i18n.Language, status string) string {
	switch status {
	case "running":
		return lang.Text("● 运行中", "● Running")
	case "waiting_approval":
		return lang.Text("! 等待审批", "! Awaiting approval")
	case "waiting_question":
		return lang.Text("? 等待回答", "? Awaiting answer")
	case "completed":
		return lang.Text("✓ 完成", "✓ Completed")
	case "partial":
		return lang.Text("◐ 部分完成", "◐ Partially completed")
	case "failed":
		return lang.Text("× 失败", "× Failed")
	case "interrupted":
		return lang.Text("■ 已中断", "■ Interrupted")
	case "unavailable":
		return lang.Text("× 记录不可用", "× Record unavailable")
	case "unknown":
		return lang.Text("· 已结束", "· Ended")
	case "queued":
		return lang.Text("◷ 排队", "◷ Queued")
	case "waiting_dependencies":
		return lang.Text("◷ 等待上游", "◷ Awaiting dependencies")
	case "blocked":
		return lang.Text("■ 上游未成功", "■ Blocked by dependency")
	case "not_started":
		return lang.Text("■ 未启动", "■ Not started")
	}
	return fmt.Sprintf("· %s", status)
}

func CanObserve(rt Runtime) bool {
	if _, ok := rt.(controlruntime.SubagentReader); !ok {
		return false
	}
	if availability, ok := rt.(interface{ SubagentObservationAvailable() bool }); ok {
		return availability.SubagentObservationAvailable()
	}
	return true
}

func Name(lang i18n.Language, info controlruntime.SubagentSummary) string {
	name := strings.Join(strings.Fields(ansi.Strip(info.Title)), " ")
	if name == "" {
		name = info.Profile
	}
	if name == "" {
		name = lang.Text("子任务", "Subtasks")
	}
	return name
}
