package recording

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/runstore"
	"nekocode/util/fs"
)

// list.json is a discardable index. The journal remains authoritative.
type diskListing struct {
	core.RunListEntry
	Version  int    `json:"version"`
	Revision string `json:"revision"`
}

type listingAccumulator struct {
	core.RunListEntry
	multipleTasks bool
}

func (a *listingAccumulator) observe(ev core.Event) {
	a.ID = ev.RunID
	if ev.Time.After(a.UpdatedAt) {
		a.UpdatedAt = ev.Time
	}
	if !strings.HasPrefix(string(ev.RunID), "task_") {
		return
	}
	p, ok := ev.Payload.(core.SubAgentPayload)
	if !ok {
		return
	}
	if p.SessionID == "" {
		p.SessionID = ev.SessionID
	}
	task := core.TaskAttempt{SessionID: p.SessionID, TaskID: p.ID, AttemptID: p.AttemptID}
	if a.Task != (core.TaskAttempt{}) && task != a.Task {
		// The latest attempt then depends on ordered lifecycle transitions.
		a.multipleTasks = true
	}
	a.Task = task
}

func saveListing(dir, revision string, entry core.RunListEntry) {
	if revision == "" || entry.ID == "" {
		return
	}
	row := diskListing{RunListEntry: entry, Version: 1, Revision: revision}
	if data, err := json.Marshal(row); err == nil {
		_ = fs.WritePrivateAtomic(filepath.Join(dir, "list.json"), data)
	}
}

// Cache legacy summaries independently of the snapshot byte budget. Check both
// physical files because older cleanup runs can span two sessions.
type listingCache struct {
	mu         sync.Mutex
	main, tail string
	entry      core.RunListEntry
}

func journalRevision(f *os.File) string {
	_, revision := fs.FileRevision(f)
	return revision
}

func inspectListingFile(path string) (string, error) {
	f, err := fs.OpenRegularFile(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return journalRevision(f), nil
}

// Revision identifies all journal contents used to project a snapshot.
// An unavailable revision leaves the snapshot readable but uncached.
func (r RecordedRun) Revision() string {
	main, err := inspectListingFile(r.Path)
	if err != nil || main == "" {
		return ""
	}
	if r.cleanupPath == "" {
		return main
	}
	tail, err := inspectListingFile(r.cleanupPath)
	if err != nil || tail == "" {
		return ""
	}
	return main + "/" + tail
}

func (r RecordedRun) ListEntry(id core.RunID) (core.RunListEntry, bool) {
	cache := r.listing
	if cache == nil {
		cache = &listingCache{}
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	revision, err := inspectListingFile(r.Path)
	if err != nil {
		return core.RunListEntry{}, false
	}
	tail := ""
	if r.cleanupPath != "" {
		// A cleanup fragment can be pruned independently of its primary.
		// Walk still projects the primary when the optional tail is absent.
		tail, _ = inspectListingFile(r.cleanupPath)
	}
	if revision != "" && cache.main == revision && cache.entry.ID == id && cache.tail == tail && (r.cleanupPath == "" || tail != "") {
		return cache.entry, true
	}
	ctx := context.Background()
	var entry core.RunListEntry
	if r.cleanupPath == "" && revision != "" {
		data, err := fs.ReadRegularFile(ctx, filepath.Join(filepath.Dir(r.Path), "list.json"), 64<<10)
		var row diskListing
		if err == nil && json.Unmarshal(data, &row) == nil && row.Version == 1 &&
			row.ID == id && row.Revision == revision {
			entry = row.RunListEntry
		}
	}
	if entry.ID == "" {
		entry, err = r.scanListing(ctx, id)
		if err != nil || entry.ID == "" {
			return core.RunListEntry{}, false
		}
		// Backfill legacy and multi-attempt journals once. Writers never reuse
		// settled IDs. Binding the index to the observed revision also makes
		// a concurrent append or external replacement invalidate this hint.
		if revision != "" && r.cleanupPath == "" && filepath.Base(r.Path) == "events.jsonl" && r.Settled() {
			if after, err := inspectListingFile(r.Path); err == nil && after == revision {
				saveListing(filepath.Dir(r.Path), revision, entry)
			}
		}
	}
	cache.main, cache.tail, cache.entry = revision, tail, entry
	return entry, true
}

func (r RecordedRun) scanListing(ctx context.Context, id core.RunID) (core.RunListEntry, error) {
	var a listingAccumulator
	_, err := r.walk(ctx, 0, walkListingHeaders, func(ev core.Event) {
		if ev.RunID == id {
			a.observe(ev)
		}
	})
	if err != nil || a.ID == "" {
		return core.RunListEntry{}, err
	}
	entry := a.RunListEntry
	if a.multipleTasks {
		// Use the same lifecycle projector as Lookup for older multi-attempt
		// journals. Skip unrelated output, tool arguments and reasoning.
		tasks := runstore.NewRunStore(1)
		err := r.WalkOrdered(ctx, func(ev core.Event) {
			if ev.RunID != id {
				return
			}
			switch ev.Type {
			case core.EventSubAgentStarted, core.EventSubAgentUpdated, core.EventSubAgentEnded,
				core.EventRunDone, core.EventRunCancelled, core.EventRunFailed,
				core.EventQuestionRequested, core.EventQuestionResolved, core.EventApprovalRequested, core.EventApprovalResolved:
				tasks.Record(ev)
			}
		})
		if err != nil {
			return core.RunListEntry{}, err
		}
		if rows := tasks.LiveEntries(); len(rows) == 1 {
			entry.Task = rows[0].Task
		}
	}
	return entry, nil
}

// Legacy journals have no chronology index. Scan event envelopes once without
// materializing tool output or assistant text. Only task lifecycle frames
// contribute payload fields to the listing.
func walkListingHeaders(ctx context.Context, path string, maxBytes int64, visit func(core.Event)) (bool, error) {
	return withJournal(ctx, path, maxBytes, func(f *os.File, size int64) (bool, error) {
		return scanEventLines(ctx, io.NewSectionReader(f, 0, size), func(line []byte, offset int64) (bool, error) {
			var header struct {
				Version  string         `json:"version"`
				Sequence uint64         `json:"sequence"`
				RunID    core.RunID     `json:"run_id"`
				Type     core.EventType `json:"type"`
				Time     time.Time      `json:"time"`
			}
			if err := json.Unmarshal(line, &header); err != nil || header.RunID == "" || header.Type == "" {
				return false, nil
			}
			ev := core.Event{RunID: header.RunID, Type: header.Type, Sequence: header.Sequence, Time: header.Time}
			taskLifecycle := strings.HasPrefix(string(ev.RunID), "task_") &&
				(ev.Type == core.EventSubAgentStarted || ev.Type == core.EventSubAgentUpdated || ev.Type == core.EventSubAgentEnded)
			if taskLifecycle || header.Version != core.ProtocolVersion || header.Sequence == 0 {
				var err error
				ev, err = decodeRecordedLine(path, line, offset)
				if err != nil {
					return false, err
				}
			}
			visit(ev)
			return true, nil
		})
	})
}
