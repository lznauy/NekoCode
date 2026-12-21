// Package todo defines checklist values and pure plan transitions.
// It has no dependencies on storage, scheduling, or the runtime.
package todo

import (
	"crypto/rand"
	"fmt"
	"strconv"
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
	return PatchWithOptions(previous, updates, true)
}

func PatchWithOptions(previous, updates []Item, requireResult bool) ([]Item, error) {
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
	return ReconcileWithOptions(previous, next, requireResult)
}

// Reconcile validates one replacement without losing unfinished steps.
func Reconcile(previous, proposed []Item) ([]Item, error) {
	return ReconcileWithOptions(previous, proposed, true)
}

func ReconcileWithOptions(previous, proposed []Item, requireResult bool) ([]Item, error) {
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
	var missingResults, missingReasons []string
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
				return nil, fmt.Errorf("reopening step %d requires a reason; no changes applied", item.Step)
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
			if requireResult && item.Result == "" && (!exists || prior.Status != "completed") {
				missingResults = append(missingResults, strconv.Itoa(item.Step))
			}
		case "blocked", "cancelled":
			if item.Reason == "" {
				missingReasons = append(missingReasons, fmt.Sprintf("%d (%s)", item.Step, item.Status))
			}
		default:
			return nil, fmt.Errorf("invalid todo status %q", item.Status)
		}
		next = append(next, item)
	}
	if len(missingResults) > 0 || len(missingReasons) > 0 {
		var parts []string
		if len(missingResults) == 1 {
			parts = append(parts, fmt.Sprintf("completed step %s requires a brief result", missingResults[0]))
		} else if len(missingResults) > 1 {
			parts = append(parts, fmt.Sprintf("completed steps %s require a brief result", strings.Join(missingResults, ", ")))
		}
		if len(missingReasons) == 1 {
			parts = append(parts, fmt.Sprintf("step %s requires a reason", missingReasons[0]))
		} else if len(missingReasons) > 1 {
			parts = append(parts, fmt.Sprintf("steps %s require a reason", strings.Join(missingReasons, ", ")))
		}
		return nil, fmt.Errorf("%s; no changes applied", strings.Join(parts, "; "))
	}
	for _, item := range old {
		if !used[item.ID] && item.Status != "completed" && item.Status != "cancelled" {
			return nil, fmt.Errorf("unfinished todo %s (%s) cannot disappear; retain it or cancel it with a reason", item.ID, item.Content)
		}
	}
	return next, nil
}

// CheckSequentialProgress allows consecutive results in one atomic update.
// Use saved step numbers so reordering a replacement cannot bypass an open step.
func CheckSequentialProgress(previous, next []Item) error {
	oldStatus := make(map[string]string, len(previous))
	for _, item := range previous {
		oldStatus[item.ID] = item.Status
	}
	firstOpen := 0
	for i, item := range next {
		step := item.StepNumber(i)
		if item.Status != "completed" && item.Status != "cancelled" && (firstOpen == 0 || step < firstOpen) {
			firstOpen = step
		}
	}
	for i, item := range next {
		step := item.StepNumber(i)
		if item.Status == "in_progress" && step != firstOpen {
			return fmt.Errorf("sequential plan: step %d is ahead of current step %d; no changes applied", step, firstOpen)
		}
		if item.Status != "completed" || oldStatus[item.ID] == "completed" {
			continue
		}
		if oldStatus[item.ID] == "cancelled" || oldStatus[item.ID] == "" {
			return fmt.Errorf("sequential plan: open step %d before completing it", step)
		}
		if firstOpen != 0 && step > firstOpen {
			return fmt.Errorf("sequential plan: complete current step %d first; no changes applied", firstOpen)
		}
	}
	return nil
}
