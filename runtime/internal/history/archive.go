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

// Current follows the live run, or the most recent retainable journal
// before the first run in this process.
func (a *Archive) Current() (core.RunSnapshot, bool) { return a.Lookup("") }

func (a *Archive) Lookup(runID core.RunID) (core.RunSnapshot, bool) {
	return Project(a, runID, core.CloneSnapshot)
}

// Project reads a live run or an exact revision of its journal. A cold
// journal is replayed even for a compact projection. See runstore.ProjectRevision
// for the ownership requirements on project.
func Project[T any](a *Archive, runID core.RunID, project func(core.RunSnapshot) T) (T, bool) {
	if result, ok := runstore.ProjectRevision(a.live, runID, "", project); ok {
		return result, true
	}
	var zero T
	if runID == "" {
		a.mu.RLock()
		runID = a.startupLatest
		a.mu.RUnlock()
		if runID == "" {
			return zero, false
		}
	}
	run, ok := a.Record(runID)
	if !ok {
		return zero, false
	}
	revision := run.Revision()
	if revision != "" {
		if result, ok := runstore.ProjectRevision(a.live, runID, revision, project); ok {
			return result, true
		}
	}
	temporary := runstore.NewRunStore(1)
	settled := run.Settled()
	if err := run.WalkOrdered(context.Background(), temporary.Record); err != nil {
		return zero, false
	}
	cache := settled && revision != "" && revision == run.Revision()
	return runstore.ProjectRevision(temporary, runID, "", func(snapshot core.RunSnapshot) T {
		if cache {
			a.live.CacheRestored(snapshot, revision)
		}
		return project(snapshot)
	})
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

func (a *Archive) ranked() ([]core.RunListEntry, map[core.TaskAttempt]core.RunID) {
	// Archive cache insertion order is not run chronology. Apply the caller's
	// limit only after merging and sorting, so an old lookup cannot hide a
	// newer live run that has no archive file yet.
	current := a.live.LiveEntries()
	a.mu.RLock()
	var archived map[core.RunID]recording.RecordedRun
	if len(a.index) != 0 {
		archived = maps.Clone(a.index)
	}
	a.mu.RUnlock()
	if len(archived) != 0 {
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
	}
	var archivedAttempts map[core.TaskAttempt]core.RunID
	for i := range current {
		run := &current[i]
		if run.Task.AttemptID != "" && run.ID.IsTaskScope() && run.ID != core.TaskRunID(run.Task.TaskID) {
			if archivedAttempts == nil {
				archivedAttempts = make(map[core.TaskAttempt]core.RunID)
			}
			archivedAttempts[run.Task] = run.ID
		}
		// Old untimed journals may grow in another window. Compute their
		// fallback once for this ranking, without changing the live record.
		if record, ok := archived[run.ID]; ok && run.UpdatedAt.IsZero() {
			record.Modified = record.ModifiedTime()
			archived[run.ID] = record
			run.UpdatedAt = record.Modified
		}
	}
	slices.SortFunc(current, func(a, b core.RunListEntry) int {
		if order := b.UpdatedAt.Compare(a.UpdatedAt); order != 0 {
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
	return current, archivedAttempts
}

func (a *Archive) List(limit int) []core.RunSnapshot {
	rows := Scan(a, limit, core.CloneSnapshot)
	out := make([]core.RunSnapshot, 0, rows.Capacity())
	for row := range rows.All {
		out = append(out, row)
	}
	return out
}

// Scan ranks live runs and journals once. Only project runs under the store
// lock. Each iteration of All yields at most limit readable projections,
// so callers can filter or stop early without holding the lock.
func Scan[T any](a *Archive, limit int, project func(core.RunSnapshot) T) scan[T] {
	if limit <= 0 {
		limit = runstore.DefaultLimit
	}
	entries, attempts := a.ranked()
	return scan[T]{archive: a, entries: entries, attempts: attempts, limit: limit, project: project}
}

type scan[T any] struct {
	archive  *Archive
	entries  []core.RunListEntry
	attempts map[core.TaskAttempt]core.RunID
	limit    int
	project  func(core.RunSnapshot) T
}

// Capacity is an upper bound. Damaged or duplicate records can yield fewer rows.
func (s scan[T]) Capacity() int { return min(s.limit, len(s.entries)) }

func (s scan[T]) All(yield func(T) bool) {
	// A readable header can still have an unreadable payload. Reuse the
	// same result for a public task and its journal, at either rank.
	type result struct {
		row T
		ok  bool
	}
	checked := make(map[core.RunID]result)
	read := func(id core.RunID, attempt core.TaskAttempt) (T, bool) {
		if id != s.attempts[attempt] {
			return Project(s.archive, id, s.project)
		}
		if cached, seen := checked[id]; seen {
			return cached.row, cached.ok
		}
		row, ok := Project(s.archive, id, s.project)
		checked[id] = result{row, ok}
		return row, ok
	}
	n := 0
	for _, entry := range s.entries {
		archiveID := s.attempts[entry.Task]
		if archiveID != "" && entry.ID == core.TaskRunID(entry.Task.TaskID) {
			if _, ok := read(archiveID, entry.Task); ok {
				continue
			}
		}
		if row, ok := read(entry.ID, entry.Task); ok {
			n++
			if !yield(row) || n == s.limit {
				return
			}
		}
	}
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
			if latest, ok := projected.Lookup(""); ok {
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
