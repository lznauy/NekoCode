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
	if snapshot, ok := a.live.Lookup(runID); ok {
		return snapshot, true
	}
	run, ok := a.Record(runID)
	if !ok {
		return core.RunSnapshot{}, false
	}
	temporary := runstore.NewRunStore(1)
	settled := run.Settled()
	if err := run.Walk(context.Background(), temporary.Record); err != nil {
		return core.RunSnapshot{}, false
	}
	snapshot, ok := temporary.Lookup(runID)
	if ok && settled {
		a.live.CacheRestored(snapshot)
	}
	return snapshot, ok
}

// A journal discovered at startup can keep growing in its original process.
// Rank the bounded index by current file recency before listing or eviction.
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
	current := a.live.List(0)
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
	remaining := limit
	for _, id := range newestFirst(archived) {
		if !seen[id] {
			run, ok := a.Lookup(id)
			if !ok {
				continue // Retention may have removed the file after indexing.
			}
			current = append(current, run)
		}
		remaining--
		if remaining == 0 {
			break
		}
	}
	// A background attempt has a public live run ID and an immutable
	// recording ID. List its recording once, preserving earlier attempts and
	// live executions which do not yet have a recording.
	archivedAttempts := make(map[string]core.RunID)
	for _, run := range current {
		if !strings.HasPrefix(string(run.ID), "task_scope_") || len(run.SubAgents) == 0 {
			continue
		}
		task := run.SubAgents[len(run.SubAgents)-1]
		publicID := core.RunID("task_" + task.ID)
		if run.ID != publicID && task.AttemptID != "" {
			archivedAttempts[task.AttemptID] = publicID
		}
	}
	current = slices.DeleteFunc(current, func(run core.RunSnapshot) bool {
		if len(run.SubAgents) == 0 {
			return false
		}
		task := run.SubAgents[len(run.SubAgents)-1]
		return archivedAttempts[task.AttemptID] == run.ID
	})
	sort.SliceStable(current, func(i, j int) bool { return current[i].UpdatedAt.After(current[j].UpdatedAt) })
	if len(current) > limit {
		current = current[:limit]
	}
	return current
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
				if settled {
					a.live.CacheRestored(latest)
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
