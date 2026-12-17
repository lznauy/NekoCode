package agent

import (
	"encoding/json"
	"fmt"
	"strings"

	"nekocode/agent/mode"
	"nekocode/agent/policy"
	"nekocode/protocol"
)

func (a *Agent) goalRun() bool {
	return a.loopRunner.options.ReviewGoal != nil || protocol.IsGoalContinuation(a.getCtx())
}

// Goal runs and coordinated work keep their delivery contracts.
func (a *Agent) advisoryTodos() bool {
	ctx := a.getCtx()
	m, _ := mode.FromContext(ctx)
	return m.Strategy != mode.Delegated && !protocol.CoordinationFromContext(ctx).Notification && !a.goalRun()
}

// Read the ID and items together. A notification may only report or
// prompt for its own plan, even during a forced closeout.
func (a *Agent) checklistSnapshot(includeUntouched bool) (protocol.TodoPlan, bool) {
	c := protocol.CoordinationFromContext(a.getCtx())
	if !c.Notification && !includeUntouched && !a.run.todoTouched && a.run.todoUpdateError == "" {
		return protocol.TodoPlan{}, false
	}
	plan, actionable := a.deps.ctxMgr.ActivePlanSnapshot()
	if c.Notification && (c.GroupID == "" || c.GroupID != plan.ID) {
		return protocol.TodoPlan{}, false
	}
	return plan, actionable
}

func (a *Agent) todoSummary() protocol.TodoSummary {
	summary := protocol.TodoSummary{SyncFailed: a.run.todoUpdateError != ""}
	plan, _ := a.checklistSnapshot(false)
	for _, item := range plan.Items {
		switch item.Status {
		case "pending", "in_progress":
			summary.Open++
		case "blocked":
			summary.Blocked++
		case "cancelled":
			summary.Cancelled++
		}
	}
	return summary
}

// Bound both sync and unfinished-plan corrections between progress updates.
const maxChecklistCorrections = 2

// Use one scoped snapshot for both the delivery decision and the final
// report. Forced delivery can show an untouched plan, but cannot reopen it.
func (r *turnRunner) reviewChecklist(goal GoalDecision, forced bool) (protocol.TodoPlan, *policy.Hint) {
	a := r.agent
	advisory := a.run.todoUpdateError == "" && a.advisoryTodos()
	if !forced && advisory {
		return protocol.TodoPlan{}, nil
	}
	plan, actionable := a.checklistSnapshot(forced)
	if advisory || !a.checklistPending(plan, actionable && !goal.Handoff()) {
		return plan, nil
	}
	if forced || a.run.deliveryOnly {
		a.run.partialCloseout = true
		return plan, nil
	}
	return plan, a.run.checklistCorrection(plan)
}

func (a *Agent) checklistPending(plan protocol.TodoPlan, actionable bool) bool {
	ctx := a.getCtx()
	if ctx.Err() != nil {
		return false
	}
	c := protocol.CoordinationFromContext(ctx)
	if a.run.todoUpdateError != "" {
		// A failed transaction needs reconciliation even before a plan exists.
		if c.Notification && !a.goalRun() && plan.ID != "" {
			complete := len(plan.Items) > 0 && protocol.CountCompleted(plan.Items) == len(plan.Items)
			return !complete && !a.planBusy(c, plan.ID)
		}
		return true
	}
	return actionable && (c.Notification || a.run.todoTouched) && !a.planBusy(c, plan.ID)
}

// Honor the wait instruction already issued with this notice. Work submitted
// later in the turn needs a live check, or accepted task IDs on older hosts.
func (a *Agent) planBusy(c protocol.Coordination, id string) bool {
	if c.GroupID == id && c.HasPending() {
		return true
	}
	host, _ := protocol.BackgroundSubmitterFromContext(a.getCtx())
	if activity, ok := host.(protocol.BackgroundPlanStatus); ok {
		return activity.PendingBackgroundPlan(id) > 0
	}
	return len(a.run.dispatches(id)) > 0
}

// A successful sync and newly completed steps reset independent budgets.
func (s *runState) checklistCorrection(plan protocol.TodoPlan) *policy.Hint {
	checks := &s.todoUpdateChecks
	if s.todoUpdateError == "" {
		progress := s.plan(plan.ID)
		if completed := protocol.CountCompleted(plan.Items); completed > progress.completed {
			progress.completed, progress.checks = completed, 0
		}
		checks = &progress.checks
	}
	if *checks >= maxChecklistCorrections {
		s.partialCloseout = true
		return nil
	}
	*checks++
	if s.todoUpdateError != "" {
		return &policy.Hint{Type: "todo_sync", Severity: "critical", Content: "[todo_sync] 上次待办操作 未成功：" + s.todoUpdateError + "。按该错误修正后重试。更新当前计划的一项只需用 todo_update 在 updates 中提交返回的 step 编号、status 及所需的 result 或 reason。无法修复时说明哪项未同步及原因。"}
	}
	var remaining []string
	for _, item := range plan.Items {
		if protocol.TodoActionable(item) {
			remaining = append(remaining, protocol.SubagentTextPreview(item.Content, 256))
		}
		if len(remaining) == 12 {
			break
		}
	}
	return &policy.Hint{Type: "todo_completion", Severity: "critical", Content: "[todo_completion] 当前步骤结束不代表用户需求完成。仍有待办：" + strings.Join(remaining, "；") + "。按原需求继续缺失工作，用 todo_update 如实记录进展或受阻原因。已交付的工作无需重复。"}
}

// Blocked/cancelled steps remain visible in a legitimate partial closeout.
func (r *turnRunner) todoDispositionSummary(answer string, plan protocol.TodoPlan, includeOpen bool) string {
	if (len(plan.Items) == 0 && r.agent.run.todoUpdateError == "") || json.Valid([]byte(answer)) {
		return ""
	}
	a := r.agent
	syncNotice := ""
	if a.run.todoUpdateError != "" {
		syncNotice = "\n\n清单同步失败：" + a.run.todoUpdateError + "。本次报告不能视为清单已完成。"
		includeOpen = true
	}
	var lines []string
	for _, item := range plan.Items {
		label := ""
		switch item.Status {
		case "pending", "in_progress":
			if includeOpen || a.run.partialCloseout {
				label = "未完成"
			}
		case "blocked":
			label = "受阻"
		case "cancelled":
			label = "已取消"
		}
		if label != "" {
			detail := label
			if item.Reason != "" {
				detail += "：" + protocol.SubagentTextPreview(item.Reason, 256)
			}
			lines = append(lines, fmt.Sprintf("- %s（%s）", protocol.SubagentTextPreview(item.Content, 256), detail))
		}
		if len(lines) == 12 {
			break
		}
	}
	if len(lines) == 0 {
		return syncNotice
	}
	return syncNotice + "\n\n待办未完成事项：\n" + strings.Join(lines, "\n")
}
