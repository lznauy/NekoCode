package background

import (
	"context"
	"testing"

	"nekocode/protocol"
)

func TestQueuedEntryOwnsReceiptAndReleasesCallbacksOnce(t *testing.T) {
	releases := 0
	work := protocol.BackgroundWork{
		ID: "child", After: []string{"source"}, Prompt: "review source", ReviewPolicy: "batch",
		Run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
			t.Fatal("cleanup ran the worker")
			return protocol.BackgroundResult{}, nil
		},
		Release: func() { releases++ },
	}
	entry := queuedEntry(work, protocol.TaskRoleScope{}, nil, 0, nil)
	work.After[0] = "replacement"
	if entry.run == nil || entry.release == nil || entry.Status != "waiting_dependencies" {
		t.Fatal("admission lost executable work")
	}
	var pending workReleases
	pending.take(entry)
	pending.take(entry)
	if releases != 0 {
		t.Fatal("release ran while detaching work")
	}
	pending.run()
	if releases != 1 || entry.run != nil || entry.release != nil {
		t.Fatalf("cleanup retained work or released %d times", releases)
	}
	if len(entry.After) != 1 || entry.After[0] != "source" || entry.Prompt != "review source" || entry.ReviewPolicy != "batch" {
		t.Fatalf("lost admitted receipt: %+v", entry.Task)
	}
}
