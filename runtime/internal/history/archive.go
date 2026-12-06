// Package history joins live run snapshots with the bounded archive of recorded runs.
package history

import (
	"context"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/eventbus"
	"nekocode/runtime/internal/recording"
	"nekocode/runtime/internal/runstore"
)

type Archive struct {
	mu            sync.RWMutex
	index         map[core.RunID]recording.RecordedRun
	live          *runstore.RunStore
	events        *eventbus.EventBus
	startupLatest core.RunID
}

func New(live *runstore.RunStore, events *eventbus.EventBus) *Archive {
	return &Archive{index: make(map[core.RunID]recording.RecordedRun), live: live, events: events}
}

func (a *Archive) Record(id core.RunID) (recording.RecordedRun, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	run, ok := a.index[id]
	return run, ok
}

func (a *Archive) Remember(id core.RunID, record recording.RecordedRun) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.index[id] = record
	if len(a.index) <= runstore.DefaultLimit {
		return
	}
	ids := newestFirst(a.index)
	delete(a.index, ids[len(ids)-1])
}

// RestoreIndex registers disk paths without decoding journals and returns the run number to reserve.
func (a *Archive) RestoreIndex(runs []recording.RecordedRun) uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	clear(a.index)
	var maxID uint64
	for _, run := range runs {
		a.index[core.RunID(filepath.Base(filepath.Dir(run.Path)))] = run
		maxID = max(maxID, run.Sequence)
	}
	return maxID
}

// Current keeps the local runtime's current identity. Before its first run,
// the latest retainable journal can still be written by another window.
func (a *Archive) Current() (core.RunSnapshot, bool) {
	if snapshot, ok := a.live.Current(); ok {
		return snapshot, true
	}
	a.mu.RLock()
	id := a.startupLatest
	a.mu.RUnlock()
	if id == "" {
		return core.RunSnapshot{}, false
	}
	return a.Lookup(id)
}

func (a *Archive) Lookup(runID core.RunID) (core.RunSnapshot, bool) {
	if runID == "" {
		return a.Current()
	}
	if snapshot, ok := a.live.LookupRevision(runID, ""); ok {
		return snapshot, true
	}
	run, ok := a.Record(runID)
	if !ok {
		return core.RunSnapshot{}, false
	}
	revision := run.Revision()
	if revision != "" {
		if snapshot, ok := a.live.LookupRevision(runID, revision); ok {
			return snapshot, true
		}
	}
	temporary := runstore.NewRunStore(1)
	settled := run.Settled()
	if err := run.WalkOrdered(context.Background(), temporary.Record); err != nil {
		return core.RunSnapshot{}, false
	}
	snapshot, ok := temporary.Lookup(runID)
	if ok && settled && revision != "" && revision == run.Revision() {
		a.live.CacheRestored(snapshot, revision)
	}
	return snapshot, ok
}

// A journal discovered at startup can keep growing in its original process.
// Rank the bounded index by current file recency before eviction.
func newestFirst(index map[core.RunID]recording.RecordedRun) []core.RunID {
	ids := make([]core.RunID, 0, len(index))
	for id, run := range index {
		run.Modified = run.ModifiedTime()
		index[id] = run
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return index[ids[j]].Before(index[ids[i]]) })
	return ids
}

func (a *Archive) List(limit int) []core.RunSnapshot {
	// Archive cache insertion order is not run chronology. Apply the caller's
	// limit only after merging and sorting, so an old lookup cannot hide a
	// newer live run that has no archive file yet.
	current := a.live.LiveEntries()
	if limit <= 0 {
		limit = runstore.DefaultLimit
	}
	a.mu.RLock()
	archived := maps.Clone(a.index)
	a.mu.RUnlock()
	seen := make(map[core.RunID]bool, len(current))
	for _, run := range current {
		seen[run.ID] = true
	}
	for id, record := range archived {
		if !seen[id] {
			if entry, ok := record.ListEntry(id); ok {
				current = append(current, entry)
			}
		}
	}
	archivedAttempts := make(map[core.TaskAttempt]core.RunID)
	for _, run := range current {
		if strings.HasPrefix(string(run.ID), "task_scope_") && run.ID != core.RunID("task_"+run.Task.TaskID) && run.Task.AttemptID != "" {
			archivedAttempts[run.Task] = run.ID
		}
	}
	// Old journals can still grow in another window without supplying any
	// event timestamps. Refresh their filesystem fallback once per listing.
	for _, run := range current {
		if record, ok := archived[run.ID]; ok && run.UpdatedAt.IsZero() {
			record.Modified = record.ModifiedTime()
			archived[run.ID] = record
		}
	}
	activityTime := func(run core.RunListEntry) time.Time {
		if run.UpdatedAt.IsZero() {
			return archived[run.ID].Modified
		}
		return run.UpdatedAt
	}
	slices.SortFunc(current, func(a, b core.RunListEntry) int {
		if order := activityTime(b).Compare(activityTime(a)); order != 0 {
			return order
		}
		// Older journals can lack event timestamps. Break ties using their
		// recorded file recency before falling back to the live run IDs.
		left, right := archived[a.ID], archived[b.ID]
		if left.Before(right) {
			return 1
		}
		if right.Before(left) {
			return -1
		}
		return strings.Compare(string(b.ID), string(a.ID))
	})
	out := make([]core.RunSnapshot, 0, min(len(current), limit))
	// A header can be readable even when a later payload is damaged. Hide
	// the public ID only after its matching journal yields a full snapshot.
	readable := make(map[core.RunID]bool)
	for _, entry := range current {
		archivedID := archivedAttempts[entry.Task]
		if archivedID != "" && entry.ID == core.RunID("task_"+entry.Task.TaskID) {
			if _, checked := readable[archivedID]; !checked {
				_, readable[archivedID] = a.Lookup(archivedID)
			}
			if readable[archivedID] {
				continue
			}
		}
		if ok, checked := readable[entry.ID]; checked && !ok {
			continue
		}
		snapshot, ok := a.Lookup(entry.ID)
		if entry.ID == archivedID {
			readable[entry.ID] = ok
		}
		if ok {
			out = append(out, snapshot)
			if len(out) == limit {
				break
			}
		}
	}
	return out
}

func (a *Archive) Warm(runs []recording.RecordedRun) error {
	// Warm the most recent retainable run. An oversized journal would
	// otherwise delay startup only to be pruned as soon as startup finishes.
	var restoreErr error
	for i := len(runs) - 1; i >= 0; i-- {
		projected := runstore.NewRunStore(1)
		history := eventbus.NewEventBus()
		var through uint64
		settled := runs[i].Settled()
		revision := runs[i].Revision()
		restored, err := runs[i].Restore(func(ev core.Event) {
			projected.Record(ev)
			through = max(through, ev.Sequence)
			history.ImportHistory([]core.Event{ev}, 0)
		})
		if err != nil {
			restoreErr = errors.Join(restoreErr, err)
			continue
		}
		if restored {
			a.events.ImportHistory(history.History(core.EventFilter{}), through)
			if latest, ok := projected.Current(); ok {
				a.Remember(latest.ID, runs[i])
				if settled && revision != "" && revision == runs[i].Revision() {
					a.live.CacheRestored(latest, revision)
				}
				a.mu.Lock()
				a.startupLatest = latest.ID
				a.mu.Unlock()
			}
			break
		}
	}

	return restoreErr
}
