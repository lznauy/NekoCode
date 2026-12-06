package protocol

import (
	"crypto/rand"
	"fmt"
	"strings"
)

const (
	MaxTodoItems        = 64
	TodoCreateTool      = "todo_create"
	TodoUpdateTool      = "todo_update"
	LegacyTodoWriteTool = "todo_write"
)

// StepNumber reads the original position for plans saved before short references existed.
func (item TodoItem) StepNumber(index int) int {
	if item.Step > 0 {
		return item.Step
	}
	return index + 1
}

func IsTodoTool(name string) bool { return name == TodoCreateTool || name == TodoUpdateTool }

// StatusIcon returns the compact marker used in textual checklists.
func (item TodoItem) StatusIcon() string {
	switch item.Status {
	case "in_progress":
		return "▸"
	case "completed":
		return "✓"
	case "blocked":
		return "!"
	case "cancelled":
		return "–"
	default:
		return "·"
	}
}

func TodoActionable(item TodoItem) bool {
	return item.Status != "completed" && item.Status != "blocked" && item.Status != "cancelled"
}

// PatchTodos overlays explicitly named steps without dropping unrelated work.
// New steps omit ID and still require content/status. Settled transitions keep
// ReconcileTodos' requirement for fresh completion/reopening evidence.
func PatchTodos(previous, updates []TodoItem) ([]TodoItem, error) {
	next := append([]TodoItem(nil), previous...)
	byID, byStep := make(map[string]int, len(previous)), make(map[int]int, len(previous))
	for i, item := range previous {
		step := item.StepNumber(i)
		if _, dup := byStep[step]; dup {
			return nil, fmt.Errorf("duplicate saved step number %d", step)
		}
		byID[item.ID], byStep[step] = i, i
	}
	seen := make(map[int]bool, len(updates))
	for _, item := range updates {
		if item.ID == "" && item.Step == 0 {
			next = append(next, item)
			continue
		}
		i, ok := byID[item.ID]
		if item.Step != 0 {
			i, ok = byStep[item.Step]
			if !ok {
				return nil, fmt.Errorf("unknown step %d; use a step number from this plan", item.Step)
			}
		} else if !ok {
			return nil, fmt.Errorf("unknown todo id %q", item.ID)
		}
		prior := previous[i]
		if seen[i] {
			return nil, fmt.Errorf("duplicate update for step %d", prior.StepNumber(i))
		}
		seen[i] = true
		item.ID = prior.ID
		if item.Content == "" {
			item.Content = prior.Content
		}
		if item.Status == "" {
			item.Status = prior.Status
		}
		next[i] = item
	}
	return ReconcileTodos(previous, next)
}

// ReconcileTodos validates one replacement without losing unfinished steps.
func ReconcileTodos(previous, proposed []TodoItem) ([]TodoItem, error) {
	if len(proposed) > MaxTodoItems {
		return nil, fmt.Errorf("at most %d todo items are allowed", MaxTodoItems)
	}
	old := previous
	used := make(map[string]bool, len(proposed))
	contents := make(map[string]string, len(proposed))
	byID := make(map[string]TodoItem, len(old))
	oldContents := make(map[string]string, len(old))
	highestStep := 0
	for i, item := range old {
		item.Step = item.StepNumber(i)
		highestStep = max(highestStep, item.Step)
		if item.ID == "" {
			return nil, fmt.Errorf("saved todo has no ID")
		}
		if _, ok := byID[item.ID]; ok {
			return nil, fmt.Errorf("duplicate saved todo ID %q", item.ID)
		}
		byID[item.ID] = item
		oldContents[item.ID] = item.Content
	}
	next := make([]TodoItem, 0, len(proposed))
	for _, item := range proposed {
		item.Content = strings.TrimSpace(item.Content)
		item.Result = strings.TrimSpace(item.Result)
		item.Reason = strings.TrimSpace(item.Reason)
		if item.Content == "" || len(item.Content) > 4096 || len(item.Result) > 4096 || len(item.Reason) > 2048 {
			return nil, fmt.Errorf("todo content must be nonempty and within limits (content/result 4096, reason 2048 bytes)")
		}
		prior, exists := byID[item.ID]
		if !exists {
			if item.ID != "" {
				return nil, fmt.Errorf("unknown todo id %q; omit id to create a new step", item.ID)
			}
			highestStep++
			item.Step = highestStep
			item.ID = "todo_" + rand.Text()
		} else {
			item.Step = prior.Step
			item.ID = prior.ID
			if prior.Status == item.Status {
				if item.Result == "" {
					item.Result = prior.Result
				}
				if item.Reason == "" {
					item.Reason = prior.Reason
				}
			}
			if (prior.Status == "completed" || prior.Status == "cancelled") && item.Status != prior.Status && item.Reason == "" {
				return nil, fmt.Errorf("reopening step %d requires a reason", item.Step)
			}
		}
		if used[item.ID] {
			return nil, fmt.Errorf("duplicate todo id %q", item.ID)
		}
		// Existing duplicate descriptions remain editable by stable ID, but
		// neither additions nor renames may introduce another duplicate.
		if id, exists := contents[item.Content]; exists && (oldContents[id] != item.Content || oldContents[item.ID] != item.Content) {
			return nil, fmt.Errorf("duplicate todo content %q; update the existing step by number, or give a distinct step a different title; no changes applied", item.Content)
		}
		contents[item.Content] = item.ID
		used[item.ID] = true
		switch item.Status {
		case "pending":
		case "in_progress":
		case "completed":
			if item.Result == "" && (!exists || prior.Status != "completed") {
				return nil, fmt.Errorf("completed step %d requires a brief result", item.Step)
			}
		case "blocked", "cancelled":
			if item.Reason == "" {
				return nil, fmt.Errorf("%s step %d requires a reason", item.Status, item.Step)
			}
		default:
			return nil, fmt.Errorf("invalid todo status %q", item.Status)
		}
		next = append(next, item)
	}
	for _, item := range old {
		if !used[item.ID] && item.Status != "completed" && item.Status != "cancelled" {
			return nil, fmt.Errorf("unfinished todo %s (%s) cannot disappear; retain it or cancel it with a reason", item.ID, item.Content)
		}
	}
	return next, nil
}
