package contextmgr

import (
	"fmt"
	"maps"
	"sort"
	"strings"

	"nekocode/protocol"
	"nekocode/protocol/todo"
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
		requireResult := !update.OptionalResult
		if update.Patch {
			next, err = todo.PatchWithOptions(previous, update.Items, requireResult)
		} else {
			next, err = todo.ReconcileWithOptions(previous, update.Items, requireResult)
		}
	}
	if err == nil && sequential && !update.SelectOnly {
		err = todo.CheckSequentialProgress(previous, next)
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

// Saved-plan references let a new turn resume a prior demand explicitly;
// they never authorize automatically continuing an unrelated plan.
func (c *contextContent) todoContext() string {
	var b strings.Builder
	if c.TodoGroup != "" && len(c.TodoItems) > 0 {
		fmt.Fprintf(&b, "Active plan_id: %s\n", c.TodoGroup)
	}
	if c.SequentialPlans[c.TodoGroup] {
		b.WriteString("Sequential plan. Complete consecutive steps in order. Do not skip open steps.\n")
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
			b.WriteString("\nSaved unfinished plans (activate only when resuming that request):")
		}
		fmt.Fprintf(&b, "\n- plan_id=%s: %d unfinished", group, pending)
		for _, item := range items {
			if item.Status != "completed" && item.Status != "cancelled" {
				fmt.Fprintf(&b, "; next: %s", protocol.SubagentTextPreview(item.Content, 128))
				if pending > 1 {
					fmt.Fprintf(&b, " (+%d more)", pending-1)
				}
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

func (m *Manager) SetTodos(items []protocol.TodoItem) {
	m.todoWriteMu.Lock()
	defer m.todoWriteMu.Unlock()
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	m.state.ctx.LoadTodos(append([]protocol.TodoItem(nil), items...))
	if group := m.state.ctx.TodoGroup; group != "" {
		if m.state.ctx.TodoPlans == nil {
			m.state.ctx.TodoPlans = TodoPlans{}
		}
		m.state.ctx.TodoPlans[group] = append([]protocol.TodoItem(nil), items...)
	}
}

// Todos returns a copy of the current plan, including unfinished deliverables.
func (m *Manager) Todos() []protocol.TodoItem {
	m.state.mu.RLock()
	defer m.state.mu.RUnlock()
	return append([]protocol.TodoItem(nil), m.state.ctx.TodoItems...)
}

// ActivePlanStatus reads the group and readiness together without copying steps.
func (m *Manager) ActivePlanStatus() (group string, actionable bool) {
	m.state.mu.RLock()
	defer m.state.mu.RUnlock()
	return m.state.ctx.TodoGroup, m.state.ctx.HasActionableTasks()
}

// ActivePlanSnapshot reads plan identity, steps and ordering under one lock.
func (m *Manager) ActivePlanSnapshot() (protocol.TodoPlan, bool) {
	m.state.mu.RLock()
	defer m.state.mu.RUnlock()
	c := m.state.ctx
	return protocol.TodoPlan{ID: c.TodoGroup, Sequential: c.SequentialPlans[c.TodoGroup], Items: append([]protocol.TodoItem(nil), c.TodoItems...)}, c.HasActionableTasks()
}

// TodoPlans preserves independent demand plans across interleaved coordinator turns.
type TodoPlans map[string][]protocol.TodoItem

func (plans TodoPlans) Clone() TodoPlans {
	if plans == nil {
		return nil
	}
	copy := make(TodoPlans, len(plans))
	for group, items := range plans {
		copy[group] = append([]protocol.TodoItem(nil), items...)
	}
	return copy
}

// SelectTodoGroup exposes only this demand's plan to the next model turn.
// Empty selects an ordinary turn with no inherited plan.
func (m *Manager) SelectTodoGroup(group string) {
	m.todoWriteMu.Lock()
	defer m.todoWriteMu.Unlock()
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	m.state.ctx.TodoGroup = group
	m.state.ctx.TodoItems = append([]protocol.TodoItem(nil), m.state.ctx.TodoPlans[group]...)
	if group == "" {
		m.state.ctx.TodoItems = nil
	}
}

func (m *Manager) ActiveTodoPlanID() string {
	m.state.mu.RLock()
	defer m.state.mu.RUnlock()
	return m.state.ctx.TodoGroup
}
