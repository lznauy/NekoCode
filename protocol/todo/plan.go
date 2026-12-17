// Package todo defines checklist values and pure plan transitions.
// It has no dependencies on storage, scheduling, or the runtime.
package todo

import (
	"crypto/rand"
	"fmt"
	"strings"
)

const MaxItems = 64

type Item struct {
	Step    int    `json:"step,omitempty"`
	ID      string `json:"id,omitempty"`
	Result  string `json:"result,omitempty"`
	Reason  string `json:"reason,omitempty"`
	Content string `json:"content"`
	Status  string `json:"status"`
}

// StepNumber reads the original position for plans saved before short references existed.
func (item Item) StepNumber(index int) int {
	if item.Step > 0 {
		return item.Step
	}
	return index + 1
}

// StatusIcon returns the compact marker used in textual checklists.
func (item Item) StatusIcon() string {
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

func Actionable(item Item) bool {
	return item.Status != "completed" && item.Status != "blocked" && item.Status != "cancelled"
}

// Patch overlays explicitly named steps without dropping unrelated work.
// New steps omit ID and still require content/status. Settled transitions keep
// Reconcile' requirement for fresh completion/reopening evidence.
func Patch(previous, updates []Item) ([]Item, error) {
	next := append([]Item(nil), previous...)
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
	return Reconcile(previous, next)
}

// Reconcile validates one replacement without losing unfinished steps.
func Reconcile(previous, proposed []Item) ([]Item, error) {
	if len(proposed) > MaxItems {
		return nil, fmt.Errorf("at most %d todo items are allowed", MaxItems)
	}
	old := previous
	used := make(map[string]bool, len(proposed))
	contents := make(map[string]string, len(proposed))
	byID := make(map[string]Item, len(old))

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

	}
	next := make([]Item, 0, len(proposed))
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
		if id, exists := contents[item.Content]; exists && (byID[id].Content != item.Content || byID[item.ID].Content != item.Content) {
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

// CheckSequentialProgress checks against the committed plan so one atomic batch cannot advance through multiple steps.
func CheckSequentialProgress(previous, next []Item) error {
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
			return fmt.Errorf("sequential plan: complete current step %d first, one completion per update; no changes applied", current)
		}
	}
	return nil
}
