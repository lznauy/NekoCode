package backgroundstate

import (
	"fmt"
	"slices"

	"nekocode/protocol"
)

// QueueUpdate keeps the previous receipt intact until the proposal is saved.
func (task *Task) QueueUpdate(text string) error {
	if len(task.PendingUpdates) >= 16 {
		return fmt.Errorf("task update queue is full")
	}
	last := task.UpdateSequence
	if last == ^uint64(0) {
		return fmt.Errorf("task update sequence exhausted")
	}
	task.UpdateSequence = last + 1
	task.PendingUpdates = append(slices.Clip(task.PendingUpdates), text)
	return nil
}

func (task *Task) Updates() []protocol.BackgroundUpdate {
	last := task.UpdateSequence
	first := last - uint64(len(task.PendingUpdates))
	updates := make([]protocol.BackgroundUpdate, len(task.PendingUpdates))
	for i, text := range task.PendingUpdates {
		updates[i] = protocol.BackgroundUpdate{Sequence: first + uint64(i) + 1, Text: text}
	}
	return updates
}

// AcknowledgeUpdates retains updates appended while a worker saved its checkpoint.
func (task *Task) AcknowledgeUpdates(through uint64) {
	first := task.UpdateSequence - uint64(len(task.PendingUpdates))
	if through > first {
		count := min(through, task.UpdateSequence) - first
		task.PendingUpdates = slices.Clone(task.PendingUpdates[count:])
	}
}
