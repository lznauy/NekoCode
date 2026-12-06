package history

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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

func TestColdReplayOrdersEventsByCursor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	data := `{"version":"2.0","sequence":2,"run_id":"saved","type":"run_started"}
{"version":"2.0","sequence":1,"run_id":"saved","type":"input_accepted","payload":{"content":"hello"}}
{"version":"2.0","sequence":3,"run_id":"saved","type":"run_done","payload":{"output":"done"}}
`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	bus := eventbus.NewEventBus()
	defer bus.Close()
	a := New(runstore.NewRunStore(0), bus)
	a.Remember("saved", recording.RecordedRun{Path: path})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	stream, err := a.Replay(ctx, core.EventFilter{RunID: "saved"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []uint64{1, 2, 3} {
		select {
		case event := <-stream:
			if event.Sequence != want {
				t.Fatalf("event sequence %d, want %d", event.Sequence, want)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}

func TestColdReplayRetainsNewestSequenceWindow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	var data strings.Builder
	// An early append with a high sequence still belongs in the newest page.
	for i := 0; i <= 1000; i++ {
		seq := i
		if i == 0 {
			seq = 1001
		}
		fmt.Fprintf(&data, "{\"version\":\"2.0\",\"sequence\":%d,\"run_id\":\"saved\",\"type\":\"run_started\"}\n", seq)
	}
	if err := os.WriteFile(path, []byte(data.String()), 0600); err != nil {
		t.Fatal(err)
	}
	bus := eventbus.NewEventBus()
	defer bus.Close()
	a := New(runstore.NewRunStore(0), bus)
	a.Remember("saved", recording.RecordedRun{Path: path})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	stream, err := a.Replay(ctx, core.EventFilter{RunID: "saved"})
	if err != nil {
		t.Fatal(err)
	}
	for want := uint64(2); want <= 1001; want++ {
		select {
		case event := <-stream:
			if event.Sequence != want {
				t.Fatalf("event sequence %d, want %d", event.Sequence, want)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}
