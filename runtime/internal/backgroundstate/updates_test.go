package backgroundstate

import (
	"slices"
	"testing"
)

func TestOverlappingCheckpointsRetainLaterUpdates(t *testing.T) {
	task := Task{UpdateSequence: 2, PendingUpdates: []string{"first", "second"}}
	updates := task.Updates()
	if len(updates) != 2 || updates[0].Sequence != 1 || updates[1].Sequence != 2 {
		t.Fatalf("update sequence = %+v", updates)
	}
	if err := task.QueueUpdate("third"); err != nil {
		t.Fatal(err)
	}
	task.AcknowledgeUpdates(2)
	task.AcknowledgeUpdates(1)
	if !slices.Equal(task.PendingUpdates, []string{"third"}) || task.UpdateSequence != 3 {
		t.Fatalf("older acknowledgement changed a newer update: %+v", task)
	}
}
