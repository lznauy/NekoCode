package contextmgr

import (
	"fmt"
	"maps"
	"sort"
	"strings"

	"nekocode/protocol"
)

// ApplyTodos serializes plan changes through persistence. Observers are notified
// by the caller only after this transaction has succeeded.
func (m *Manager) ApplyTodos(update protocol.TodoUpdate, persist func() error) (protocol.TodoPlan, error) {
	m.todoWriteMu.Lock()
	defer m.todoWriteMu.Unlock()
	m.state.mu.Lock()
	current := m.state.ctx.TodoGroup
	group := update.PlanID
	if group == "" {
		group = current
	}
	if group == "" {
		group = "current"
	}
	oldItems := append([]protocol.TodoItem(nil), m.state.ctx.TodoItems...)
	oldPlans := m.state.ctx.TodoPlans.Clone()
	previous, exists := oldPlans[group]
	if group == current || current == "" && update.PlanID == "" {
		previous = oldItems
	}
	if update.PlanID != "" && !exists && group != current {
		m.state.mu.Unlock()
		if current != "" {
			return protocol.TodoPlan{}, fmt.Errorf("unknown plan_id %q in this session; no changes were applied. Use the exact plan_id returned by task_submit/todo_create, or omit plan_id to update the active plan %q. Never invent plan IDs", group, current)
		}
		return protocol.TodoPlan{}, fmt.Errorf("unknown plan_id %q in this session; no changes were applied. Omit plan_id to start a plan for the current demand, or use an exact saved plan_id returned by todo_create. Never invent plan IDs", group)
	}
	next := append([]protocol.TodoItem(nil), previous...)
	sequential := m.state.ctx.SequentialPlans[group]
	if update.Sequential != nil {
		if len(previous) > 0 && sequential != *update.Sequential {
			m.state.mu.Unlock()
			return protocol.TodoPlan{}, fmt.Errorf("cannot change the ordering of an existing plan (sequential=%t)", sequential)
		}
		sequential = *update.Sequential
	}
	var err error
	if update.SelectOnly {
		for _, item := range previous {
			if item.ID == "" {
				err = fmt.Errorf("saved todo has no ID")
				break
			}
		}
	} else {
		if update.Patch {
			next, err = protocol.PatchTodos(previous, update.Items)
		} else {
			next, err = protocol.ReconcileTodos(previous, update.Items)
		}
	}
	if err == nil && sequential && !update.SelectOnly {
		err = checkSequentialProgress(previous, next)
	}
	if err != nil {
		m.state.mu.Unlock()
		return protocol.TodoPlan{}, err
	}
	oldSequential := m.state.ctx.SequentialPlans
	if sequential && !oldSequential[group] {
		modes := maps.Clone(oldSequential)
		if modes == nil {
			modes = make(map[string]bool)
		}
		modes[group] = true
		m.state.ctx.SequentialPlans = modes
	}
	if m.state.ctx.TodoPlans == nil {
		m.state.ctx.TodoPlans = TodoPlans{}
	}
	m.state.ctx.TodoPlans[group] = append([]protocol.TodoItem(nil), next...)
	m.state.ctx.TodoGroup = group
	m.state.ctx.TodoItems = next
	m.state.mu.Unlock()
	if persist != nil {
		if err = persist(); err != nil {
			m.state.mu.Lock()
			m.state.ctx.TodoGroup = current
			m.state.ctx.TodoItems = oldItems
			m.state.ctx.TodoPlans = oldPlans
			m.state.ctx.SequentialPlans = oldSequential
			m.state.mu.Unlock()
			return protocol.TodoPlan{}, fmt.Errorf("save todo plan: %w", err)
		}
	}
	return protocol.TodoPlan{ID: group, Sequential: sequential, Items: append([]protocol.TodoItem(nil), next...)}, nil
}

// Check against the committed plan so one atomic batch cannot advance through multiple steps.
func checkSequentialProgress(previous, next []protocol.TodoItem) error {
	oldStatus := make(map[string]string, len(previous))
	current := 0
	for i, it := range previous {
		oldStatus[it.ID] = it.Status
		if current == 0 && it.Status != "completed" && it.Status != "cancelled" {
			current = it.StepNumber(i)
		}
	}
	firstOpen := 0
	for i, item := range next {
		step := item.StepNumber(i)
		if firstOpen == 0 && item.Status != "completed" && item.Status != "cancelled" {
			firstOpen = step
		}
		if item.Status == "in_progress" && step != firstOpen {
			return fmt.Errorf("sequential plan: step %d is ahead of current step %d; no changes applied", step, firstOpen)
		}
		// A replay of an already committed completion is safe. Fresh completions
		// must target the head as it stood before this transaction.
		if item.Status == "completed" && oldStatus[item.ID] != "completed" && step != current {
			if current == 0 {
				return fmt.Errorf("reopen a settled step with a reason before completing it")
			}
			return fmt.Errorf("sequential plan: update current step %d first, then submit the next step separately; no changes applied", current)
		}
	}
	return nil
}

// Saved-plan references let a new turn resume a prior demand explicitly;
// they never authorize automatically continuing an unrelated plan.
func (c *contextContent) todoContext() string {
	var b strings.Builder
	if c.TodoGroup != "" && len(c.TodoItems) > 0 {
		fmt.Fprintf(&b, "Active plan_id: %s\n", c.TodoGroup)
	}
	if c.SequentialPlans[c.TodoGroup] {
		b.WriteString("Sequential: complete the current step in its own update before advancing.\n")
	}
	b.WriteString(c.TodoText())
	count := 0
	groups := make([]string, 0, len(c.TodoPlans))
	for group := range c.TodoPlans {
		groups = append(groups, group)
	}
	sort.Strings(groups)
	for _, group := range groups {
		items := c.TodoPlans[group]
		if group == c.TodoGroup {
			continue
		}
		pending := 0
		for _, item := range items {
			if item.Status != "completed" && item.Status != "cancelled" {
				pending++
			}
		}
		if pending == 0 {
			continue
		}
		if count == 0 {
			b.WriteString("\nSaved unfinished plans (activate only to continue the relevant demand using todo_update with plan_id alone):")
		}
		fmt.Fprintf(&b, "\n- plan_id=%s: %d unfinished", group, pending)
		for _, item := range items {
			if item.Status != "completed" && item.Status != "cancelled" {
				fmt.Fprintf(&b, "; %s", protocol.SubagentTextPreview(item.Content, 128))
				break
			}
		}
		count++
		if count == 4 {
			break
		}
	}
	return b.String()
}
