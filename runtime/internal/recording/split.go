package recording

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"nekocode/internal/cleanup"
	"nekocode/internal/fs"
	"nekocode/runtime/internal/core"
)

// Older temporary-session runs could write a single restoration diagnostic
// under the recorder's default session after closing their original journal.
func joinCleanupJournal(id string, journals []RecordedRun) []RecordedRun {
	if len(journals) != 2 {
		return journals
	}
	if _, ok := runNumber(id); !ok {
		return journals
	}
	_, suffix, _ := strings.Cut(strings.TrimPrefix(id, "run_"), "_")
	if uuid.Validate(suffix) != nil {
		return journals
	}
	first, firstOK := readCleanupEvent(context.Background(), journals[0].Path)
	second, secondOK := readCleanupEvent(context.Background(), journals[1].Path)
	if firstOK == secondOK {
		return journals
	}
	primary, tail := journals[0], journals[1]
	event := second
	if firstOK {
		primary, tail, event = journals[1], journals[0], first
	}
	if string(event.RunID) != id {
		return journals
	}
	primary.cleanupPath = tail.Path
	if tail.Modified.After(primary.Modified) {
		primary.Modified = tail.Modified
	}
	return []RecordedRun{primary}
}

func readCleanupEvent(ctx context.Context, path string) (core.Event, bool) {
	f, err := fs.OpenRegularFile(path)
	if err != nil {
		return core.Event{}, false
	}
	defer cleanup.Close(f)
	stop := context.AfterFunc(ctx, func() { _ = f.Close() })
	defer stop()
	info, err := f.Stat()
	if err != nil {
		return core.Event{}, false
	}
	decoder := json.NewDecoder(io.LimitReader(f, info.Size()))
	var raw recordedEvent
	if decoder.Decode(&raw) != nil || raw.Type != core.EventSystemMessage || raw.Source.Kind != "runtime" || raw.SessionID != "" {
		return core.Event{}, false
	}
	ev, err := raw.Event()
	if err != nil {
		return core.Event{}, false
	}
	message, ok := ev.Payload.(core.MessagePayload)
	if !ok || message.Role != "system" || (message.Content != "previous session could not be restored; started a fresh session" && !strings.HasPrefix(message.Content, "session restoration reported an error: ")) {
		return core.Event{}, false
	}
	_, err = decoder.Token()
	return ev, err == io.EOF
}

func (r RecordedRun) Settled() bool {
	return JournalSettled(r.Path) && (r.cleanupPath == "" || JournalSettled(r.cleanupPath))
}

func (r RecordedRun) ModifiedTime() time.Time {
	when := InspectRun(r.Path).Modified
	if r.cleanupPath != "" {
		if tail := InspectRun(r.cleanupPath); tail.Modified.After(when) {
			return tail.Modified
		}
	}
	return when
}

func (r RecordedRun) Walk(ctx context.Context, visit func(core.Event)) error {
	_, err := r.walk(ctx, 0, walkRecordedEventFile, visit)
	return err
}

// WalkOrdered projects an archived run in cursor order, including delayed writes.
func (r RecordedRun) WalkOrdered(ctx context.Context, visit func(core.Event)) error {
	_, err := r.walk(ctx, 0, walkOrderedEventFile, visit)
	return err
}

type journalWalker func(context.Context, string, int64, func(core.Event)) (bool, error)

func (r RecordedRun) walk(ctx context.Context, maxBytes int64, walk journalWalker, visit func(core.Event)) (bool, error) {
	if r.cleanupPath == "" {
		return walk(ctx, r.Path, maxBytes, visit)
	}
	if maxBytes > 0 {
		if info, err := os.Stat(r.cleanupPath); err == nil {
			maxBytes -= info.Size()
			if maxBytes <= 0 {
				return false, nil
			}
		}
	}
	id := core.RunID(filepath.Base(filepath.Dir(r.Path)))
	var through uint64
	terminal := false
	read, err := walk(ctx, r.Path, maxBytes, func(ev core.Event) {
		if ev.RunID == id {
			through = max(through, ev.Sequence)
			terminal = terminal || ev.IsRunTerminal()
		}
		visit(ev)
	})
	if err != nil || !terminal {
		return read, err
	}
	if tail, ok := readCleanupEvent(ctx, r.cleanupPath); ok && tail.RunID == id && tail.Sequence > through {
		visit(tail)
	}
	return read, ctx.Err()
}
