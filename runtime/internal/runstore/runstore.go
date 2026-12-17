package runstore

import (
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"

	"nekocode/runtime/internal/core"
)

// DefaultLimit is the number of recent runs retained in memory.
const DefaultLimit = 100
const DefaultBytes = 8 << 20

type RunStore struct {
	mu    sync.Mutex
	limit int
	runs  map[core.RunID]*runRecord
	order []core.RunID
	last  core.RunID
}

type runRecord struct {
	snapshot    core.RunSnapshot
	cachedBytes int    // Zero until the next eviction pass.
	revision    string // Empty for live records.
	// Builders are append-only between replacements, so strings already handed
	// to snapshot readers remain immutable. Never copy a non-empty builder.
	output       strings.Builder
	reasoning    strings.Builder
	toolStack    []openTool
	previewSpans []outputSpan
}

// Spans identify only the current model response's deltas in Output.
// System messages between deltas must survive canonical text replacement.
type outputSpan struct{ start, end int }

type openTool struct {
	sessionID string
	index     int
	attemptID string
}

func NewRunStore(limit int) *RunStore {
	if limit <= 0 {
		limit = DefaultLimit
	}
	return &RunStore{
		limit: limit,
		runs:  make(map[core.RunID]*runRecord),
	}
}

// PrepareRun makes an admitted run queryable before attachment preparation and
// its first event. This does not fabricate an event or accept the input text.
func (s *RunStore) PrepareRun(id core.RunID, source core.SourceRef, sessionID string) {
	if id == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	snapshot := &s.record(id, time.Now()).snapshot
	snapshot.Source, snapshot.SessionID = source, sessionID
}

// Lookup includes cached archive rows. An empty ID selects the latest live run.
func (s *RunStore) Lookup(id core.RunID) (core.RunSnapshot, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id == "" {
		id = s.last
	}
	rec, ok := s.runs[id]
	if !ok {
		return core.RunSnapshot{}, false
	}
	return core.CloneSnapshot(rec.snapshot), true
}

// ProjectRevision accepts live records and cached records for this exact
// journal. The projection runs under the lock and must return detached data.
// Only use local, read-only projections here, never host callbacks.
func ProjectRevision[T any](s *RunStore, id core.RunID, revision string, project func(core.RunSnapshot) T) (T, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id == "" {
		id = s.last
	}
	rec := s.runs[id]
	if rec == nil || rec.revision != "" && rec.revision != revision {
		var zero T
		return zero, false
	}
	return project(rec.snapshot), true
}

// LiveEntries excludes cached archive rows, which must be ranked by the
// current journal even when an older snapshot of the same ID is in memory.
func (s *RunStore) LiveEntries() []core.RunListEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries := make([]core.RunListEntry, 0, len(s.runs))
	for _, run := range s.runs {
		if run.revision == "" {
			entries = append(entries, run.snapshot.ListEntry())
		}
	}
	return entries
}

func (s *RunStore) record(id core.RunID, at time.Time) *runRecord {
	s.last = id
	rec := s.runs[id]
	if rec == nil {
		rec = &runRecord{snapshot: core.RunSnapshot{
			ID:        id,
			Status:    core.RunRunning,
			StartedAt: at,
			UpdatedAt: at,
		}}
		s.runs[id] = rec
		s.order = append(s.order, id)
		s.evictBytesLocked(true)
	}
	// This record is about to change. Invalidate even a newly measured
	// record so eviction accounts for the first event as well.
	rec.revision = ""
	rec.cachedBytes = 0
	return rec
}

// Defer sizing structured controls until the store has to enforce its
// budgets. Phase and text updates can be much more frequent than eviction.
func (r *runRecord) size() int {
	if r.cachedBytes == 0 {
		r.cachedBytes = snapshotBytes(r.snapshot)
	}
	return r.cachedBytes
}

func terminal(status core.RunStatus) bool {
	return status == core.RunDone || status == core.RunFailed || status == core.RunCancelled
}

func snapshotBytes(v core.RunSnapshot) int {
	n := len(v.ID) + len(v.SessionID) + len(v.Input) + len(v.Output) + len(v.Reasoning) + len(v.Error) + len(v.Phase) +
		len(v.Source.Kind) + len(v.Source.ID) + len(v.Sender.ID) + len(v.Sender.Username) + len(v.Sender.Display) + 512
	for _, tool := range v.Tools {
		n += len(tool.Args) + len(tool.Preview) + len(tool.Output) + len(tool.Name) + len(tool.CallID) + len(tool.SubAgentID) + 256
	}
	for _, todo := range v.Todos {
		n += 64 + len(todo.ID) + len(todo.Content) + len(todo.Status) + len(todo.Result) + len(todo.Reason)
	}
	for _, agent := range v.SubAgents {
		n += 128 + len(agent.ID) + len(agent.Profile) + len(agent.Status) + len(agent.Phase) + len(agent.Prompt) +
			len(agent.SessionID) + len(agent.AttemptID) + len(agent.Summary.StopReason)
		for _, skill := range agent.Skills {
			n += 16 + len(skill)
		}
	}
	if len(v.Approvals) > 0 {
		data, _ := json.Marshal(v.Approvals)
		n += len(data)
	}
	if len(v.Questions) > 0 {
		data, _ := json.Marshal(v.Questions)
		n += len(data)
	}
	return n
}

// Restored records have a journal. Discard them before live records, which
// may have no other copy. Keep the current run and pending interactions.
func (s *RunStore) evictBytesLocked(allowLive bool) {
	total := 0
	for _, rec := range s.runs {
		total += rec.size()
	}
	for _, restoredOnly := range [...]bool{true, false} {
		if !restoredOnly && !allowLive || total <= DefaultBytes && len(s.runs) <= s.limit {
			return
		}
		s.order = slices.DeleteFunc(s.order, func(id core.RunID) bool {
			if total <= DefaultBytes && len(s.runs) <= s.limit {
				return false
			}
			rec := s.runs[id]
			if restoredOnly && rec.revision == "" {
				return false
			}
			if rec.revision == "" {
				if id == s.last || !terminal(rec.snapshot.Status) || slices.ContainsFunc(rec.snapshot.SubAgents, func(agent core.SubAgentView) bool { return agent.Active }) {
					return false
				}
			}
			total -= rec.size()
			delete(s.runs, id)
			return true
		})
	}
}

// CacheRestored preserves the current run identity and applies both cache
// budgets. Oversized historical details are returned to callers but not kept.
func (s *RunStore) CacheRestored(snapshot core.RunSnapshot, revision string) {
	if revision == "" || !terminal(snapshot.Status) {
		return // An interrupted archived run is not a live run in this process.
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.runs[snapshot.ID]
	if old != nil && (old.revision == "" || old.revision == revision) {
		return
	}
	size := snapshotBytes(snapshot)
	if size > DefaultBytes {
		return
	}
	s.runs[snapshot.ID] = &runRecord{snapshot: core.CloneSnapshot(snapshot), cachedBytes: size, revision: revision}
	if old == nil {
		s.order = append(s.order, snapshot.ID)
	}
	s.evictBytesLocked(false)
}

// Subagents copies only task metadata, never parent tool output or model text.
func (s *RunStore) Subagents(sessionID string, includePendingBackground func(string) bool) []core.SubAgentView {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []core.SubAgentView
	for _, id := range s.order {
		for _, agent := range s.runs[id].snapshot.SubAgents {
			if agent.SessionID != sessionID {
				continue
			}
			// Only the scheduler knows whether this background queue receipt still
			// exists. Foreground waits have their own run ID and no such receipt.
			if agent.AttemptID == "" && id == core.TaskRunID(agent.ID) && includePendingBackground != nil && !includePendingBackground(agent.ID) {
				continue
			}
			agent.Skills = append([]string(nil), agent.Skills...)
			agent.FinishedAt = core.CloneTime(agent.FinishedAt)
			out = append(out, agent)
		}
	}
	return out
}
