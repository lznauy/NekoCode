package history

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/eventbus"
	"nekocode/runtime/internal/recording"
	"nekocode/runtime/internal/runstore"
)

func TestCancelledReplaySkipsArchiveRead(t *testing.T) {
	bus := eventbus.NewEventBus()
	defer bus.Close()
	archive := New(runstore.NewRunStore(0), bus)
	archive.Remember("archived", recording.RecordedRun{Path: filepath.Join(t.TempDir(), "retired.jsonl")})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := archive.Replay(ctx, core.EventFilter{RunID: "archived"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("replay opened the retired journal after cancellation: %v", err)
	}
}

func TestArchivedReplayUsesPersistedSequence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	data := "{\"version\":\"2.0\",\"sequence\":1,\"id\":\"evt_1\",\"run_id\":\"archived\",\"type\":\"run_started\"}\n{\"version\":\"2.0\",\"sequence\":2,\"id\":\"evt_2\",\"run_id\":\"archived\",\"type\":\"run_done\",\"payload\":{\"output\":\"done\"}}\n"
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	bus := eventbus.NewEventBus()
	archive := New(runstore.NewRunStore(0), bus)
	archive.Remember("archived", recording.RecordedRun{Path: path})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	events, err := archive.Replay(ctx, core.EventFilter{RunID: "archived", After: 1})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case ev, ok := <-events:
		if !ok || ev.Sequence != 2 || ev.ID != "evt_2" {
			t.Fatalf("replayed event=%+v, open=%v", ev, ok)
		}
	case <-ctx.Done():
		t.Fatal("archived event after cursor was silently filtered out")
	}
	if history := bus.History(core.EventFilter{RunID: "archived"}); len(history) != 0 {
		t.Fatal("archive replay populated shared history")
	}
}
