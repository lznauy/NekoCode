package recording

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	stdfs "io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"nekocode/internal/cleanup"
	"nekocode/internal/fs"
	logger "nekocode/internal/logging"
	"nekocode/runtime/internal/core"
)

type EventRecorder struct {
	mu            sync.Mutex
	baseDir       string
	sessionID     string
	provisionalID string
	runs          map[core.RunID]*runRecording
	writeErr      error
	lastPrune     time.Time
}

type runRecording struct {
	listing              listingAccumulator
	writeErr             error
	dir                  string
	provisional          bool
	lock                 *os.File
	events               *os.File
	lastMetrics          time.Time
	latestMetricTime     time.Time
	latestMetricSequence uint64
	pendingMetrics       core.Event
	hasPendingMetrics    bool
	pendingDelta         core.Event
	pendingDeltaBuf      strings.Builder
	hasPendingDelta      bool
}

const maxCoalescedDeltaBytes = 8 << 10

type recordedEvent struct {
	SessionID   string          `json:"session_id,omitempty"`
	Version     string          `json:"version,omitempty"`
	ID          string          `json:"id"`
	Sequence    uint64          `json:"sequence,omitempty"`
	RunID       core.RunID      `json:"run_id,omitempty"`
	Type        core.EventType  `json:"type"`
	Source      core.SourceRef  `json:"source"`
	Time        time.Time       `json:"time"`
	PayloadType string          `json:"payload_type,omitempty"`
	Payload     json.RawMessage `json:"payload,omitempty"`
}

// runsSubdir is where a session's recorded batches live, relative to the
// session directory. Keeping them inside the session makes one conversation's
// data self-contained: deleting the session deletes its recordings, and the
// session id is part of the path instead of being inferred from a directory
// name.
const runsSubdir = "runs"

// DefaultBaseDir returns the directory that holds every session, including its
// recorded batches at <session>/runs/.
func DefaultBaseDir() string {
	return fs.NekocodeDataDir("sessions")
}

// NewEventRecorder writes registered runs under <sessionsRoot>/<session>/runs/.
// Direct Record callers without a known session use a provisional timestamp;
// runtime registers each run explicitly before allowing its first event.
func NewEventRecorder(sessionsRoot string) (*EventRecorder, error) {
	if strings.TrimSpace(sessionsRoot) == "" {
		return nil, fmt.Errorf("runtime: empty event recorder base dir")
	}
	if err := os.MkdirAll(sessionsRoot, 0o700); err != nil {
		return nil, err
	}
	pruneEmptyBatches(sessionsRoot)

	sessionID := time.Now().UTC().Format("20060102T150405.000000000Z")
	sessionID = strings.NewReplacer(":", "", ".", "-").Replace(sessionID)
	return &EventRecorder{
		baseDir:       sessionsRoot,
		sessionID:     sessionID,
		provisionalID: sessionID,
		runs:          make(map[core.RunID]*runRecording),
	}, nil
}

// BindSession sets the default for direct Record callers and binds any
// provisional runs. Runtime uses BeginRun/BindRunSession instead, so changing
// the default never redirects events belonging to an already registered run.
func (r *EventRecorder) BindSession(sessionID string) error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := fs.ValidateSessionID(sessionID); err != nil {
		return err
	}
	for id, run := range r.runs {
		if err := r.bindRunLocked(id, run, sessionID); err != nil {
			r.rememberErrorLocked(run, err)
			return err
		}
	}
	if err := os.MkdirAll(filepath.Join(r.baseDir, sessionID, runsSubdir), 0o700); err != nil {
		return err
	}
	r.sessionID = sessionID
	return nil
}

// BeginRun fixes this run's destination before any of its events can arrive.
// An empty session is provisional until BindRunSession supplies its identity.
func (r *EventRecorder) BeginRun(id core.RunID, sessionID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.beginRunLocked(id, sessionID)
}

func (r *EventRecorder) beginRunLocked(id core.RunID, sessionID string) error {
	if id == "" {
		return fmt.Errorf("runtime: empty recorded run id")
	}
	if _, ok := r.runs[id]; ok {
		return nil
	}
	provisional := sessionID == "" || sessionID == r.provisionalID
	if sessionID == "" {
		sessionID = r.provisionalID + "_" + safePathPart(string(id))
	}
	if err := fs.ValidateSessionID(sessionID); err != nil {
		return err
	}
	dir := filepath.Join(r.baseDir, sessionID, runsSubdir, safePathPart(string(id)))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	lock, acquired, err := lockRun(dir)
	if err != nil {
		return err
	}
	if !acquired {
		return fmt.Errorf("runtime: recorded run is active: %s", id)
	}
	if _, err := os.Lstat(filepath.Join(dir, "events.jsonl")); !os.IsNotExist(err) {
		_ = lock.Close()
		if err != nil {
			return err
		}
		return fmt.Errorf("runtime: recorded run identity collision: %s", id)
	}
	r.runs[id] = &runRecording{dir: dir, provisional: provisional, lock: lock}
	return nil
}

// BindRunSession only moves a provisional run; a known session is immutable.
func (r *EventRecorder) BindRunSession(id core.RunID, sessionID string) (err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	defer func() { r.rememberErrorLocked(r.runs[id], err) }()
	if err := fs.ValidateSessionID(sessionID); err != nil {
		return err
	}
	return r.bindRunLocked(id, r.runs[id], sessionID)
}

func (r *EventRecorder) bindRunLocked(id core.RunID, run *runRecording, sessionID string) error {
	if run == nil || !run.provisional {
		return nil
	}
	target := filepath.Join(r.baseDir, sessionID, runsSubdir, safePathPart(string(id)))
	if run.dir == target {
		run.provisional = false
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		if err != nil {
			return err
		}
		return fmt.Errorf("runtime: recorded run identity collision: %s", id)
	}
	// Close before renaming for platforms that disallow moving open files.
	if err := r.closeEventsLocked(run); err != nil {
		return err
	}
	if err := os.Rename(run.dir, target); err != nil {
		return err
	}
	oldRuns := filepath.Dir(run.dir)
	run.dir, run.provisional = target, false
	_ = os.Remove(oldRuns)
	_ = os.Remove(filepath.Dir(oldRuns))
	return nil
}

// EndRun releases any remaining handles and forgets the settled run.
func (r *EventRecorder) EndRun(id core.RunID) {
	r.mu.Lock()
	if run := r.runs[id]; run != nil {
		_ = r.closeEventsLocked(run)
		if run.lock != nil {
			r.rememberErrorLocked(run, run.lock.Close())
			run.lock = nil
		}
		delete(r.runs, id)
	}
	prune := !r.lastPrune.IsZero() && time.Since(r.lastPrune) >= time.Minute
	if prune {
		r.lastPrune = time.Now()
	}
	r.mu.Unlock()
	if prune {
		if err := PruneRecordedRuns(r.baseDir, RetentionAge, RetentionBytes); err != nil {
			logger.Log("runtime: prune recorded runs: %v", err)
		}
	}
}

// StartRetention enables periodic cleanup after startup restore has finished.
// Until then, EndRun must not delete files still queued for restore.
func (r *EventRecorder) StartRetention() {
	r.mu.Lock()
	r.lastPrune = time.Now()
	r.mu.Unlock()
}

// runNumber parses the numeric part of a run_<N> directory name.
func runNumber(name string) (uint64, bool) {
	if !strings.HasPrefix(name, "run_") {
		return 0, false
	}
	number, _, _ := strings.Cut(strings.TrimPrefix(name, "run_"), "_")
	n, err := strconv.ParseUint(number, 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

func (r *EventRecorder) SessionID() string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sessionID
}

func (r *EventRecorder) RunDir(runID core.RunID) string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if run := r.runs[runID]; run != nil {
		return run.dir
	}
	return filepath.Join(r.baseDir, r.sessionID, runsSubdir, safePathPart(string(runID)))
}

func (r *EventRecorder) Close() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, run := range r.runs {
		_ = r.closeEventsLocked(run)
		if run.lock != nil {
			r.rememberErrorLocked(run, run.lock.Close())
			run.lock = nil
		}
		delete(r.runs, id)
	}
	return r.writeErr
}

func (r *EventRecorder) Record(ev core.Event) {
	if err := r.RecordError(ev); err != nil {
		logger.Log("runtime: event recorder: %v", err)
	}
}

func (r *EventRecorder) RecordError(ev core.Event) (err error) {
	if r == nil || ev.RunID == "" || ev.Type == core.EventContextUpdated {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	defer func() { r.rememberErrorLocked(r.runs[ev.RunID], err) }()
	if ev.Version != "" && ev.Version != core.ProtocolVersion {
		return fmt.Errorf("unsupported runtime event version %q", ev.Version)
	}
	if ev.Sequence == 0 {
		return fmt.Errorf("recorded event is missing its sequence")
	}

	if err := r.beginRunLocked(ev.RunID, r.sessionID); err != nil {
		return err
	}
	run := r.runs[ev.RunID]
	if ev.IsRunTerminal() && run.writeErr != nil {
		if result, ok := ev.Payload.(core.RunResult); ok {
			result.EvidenceIncomplete = true
			ev.Payload = result
		}
	}
	if ev.Type == core.EventMetricsUpdated {
		// Observers run outside the event-bus lock, so an older sample may
		// arrive after a newer pending sample. Keep the newest by replay time,
		// including when this call crosses the persistence interval.
		if run.latestMetricSequence == 0 || ev.Time.After(run.latestMetricTime) ||
			(ev.Time.Equal(run.latestMetricTime) && ev.Sequence >= run.latestMetricSequence) {
			// Keep the cursor after flush so a delayed sample cannot be written
			// over a newer one. Keep the payload pending until the write succeeds.
			run.latestMetricTime = ev.Time
			run.latestMetricSequence = ev.Sequence
			run.pendingMetrics = ev
			run.hasPendingMetrics = true
		}
		if !run.lastMetrics.IsZero() && time.Since(run.lastMetrics) < time.Second {
			return nil
		}
		if run.hasPendingDelta && run.pendingDelta.Sequence < run.pendingMetrics.Sequence {
			if err := r.flushDeltaLocked(run); err != nil {
				return err
			}
		}
		return r.flushMetricsLocked(run)
	}
	if ev.Type == core.EventReasoningDelta {
		if payload, ok := ev.Payload.(core.DeltaPayload); ok {
			return r.bufferDeltaLocked(run, ev, payload)
		}
	}
	if ev.Type == core.EventAssistantDelta {
		// Flush any buffered reasoning delta so stream transitions stay ordered,
		// without letting streaming text deltas defeat the 1s metrics throttle.
		if err := r.flushDeltaLocked(run); err != nil {
			return err
		}
		return r.writeEventLocked(run, ev)
	}
	// Flush buffered deltas and pending metrics before other events to preserve
	// event ordering and final metrics without letting streaming deltas defeat
	// the metrics throttle.
	if err := r.flushPendingLocked(run); err != nil {
		return err
	}
	return r.writeEventLocked(run, ev)
}

func (r *EventRecorder) bufferDeltaLocked(run *runRecording, ev core.Event, payload core.DeltaPayload) error {
	if run.hasPendingDelta {
		sameStream := run.pendingDelta.Type == ev.Type &&
			run.pendingDelta.Source == ev.Source &&
			run.pendingDelta.SessionID == ev.SessionID
		if !sameStream || run.pendingDeltaBuf.Len()+len(payload.Delta) > maxCoalescedDeltaBytes {
			if err := r.flushDeltaLocked(run); err != nil {
				return err
			}
		}
	}
	if !run.hasPendingDelta {
		run.pendingDelta = ev
		run.pendingDeltaBuf.Reset()
		run.pendingDeltaBuf.WriteString(payload.Delta)
		run.hasPendingDelta = true
	} else {
		run.pendingDeltaBuf.WriteString(payload.Delta)
		if ev.Time.After(run.pendingDelta.Time) {
			run.pendingDelta.Time = ev.Time
		}
	}
	if run.pendingDeltaBuf.Len() >= maxCoalescedDeltaBytes {
		return r.flushDeltaLocked(run)
	}
	return nil
}

func (r *EventRecorder) flushPendingLocked(run *runRecording) error {
	if run.hasPendingDelta && run.hasPendingMetrics {
		if run.pendingMetrics.Sequence < run.pendingDelta.Sequence {
			if err := r.flushMetricsLocked(run); err != nil {
				return err
			}
			return r.flushDeltaLocked(run)
		}
	}
	if err := r.flushDeltaLocked(run); err != nil {
		return err
	}
	return r.flushMetricsLocked(run)
}

func (r *EventRecorder) flushDeltaLocked(run *runRecording) error {
	if !run.hasPendingDelta {
		return nil
	}
	ev := run.pendingDelta
	ev.Payload = core.DeltaPayload{Delta: run.pendingDeltaBuf.String()}
	if err := r.writeEventLocked(run, ev); err != nil {
		return err
	}
	run.pendingDelta = core.Event{}
	run.pendingDeltaBuf.Reset()
	run.hasPendingDelta = false
	return nil
}

func (r *EventRecorder) flushMetricsLocked(run *runRecording) error {
	if !run.hasPendingMetrics {
		return nil
	}
	if err := r.writeEventLocked(run, run.pendingMetrics); err != nil {
		return err
	}
	run.pendingMetrics = core.Event{}
	run.hasPendingMetrics = false
	run.lastMetrics = time.Now()
	return nil
}

func (r *EventRecorder) writeEventLocked(run *runRecording, ev core.Event) error {
	record := recordedEventFrom(ev)
	if record.PayloadType == "marshal_error" {
		return fmt.Errorf("encode %s event payload", ev.Type)
	}
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if run.events == nil {
		run.events, err = os.OpenFile(filepath.Join(run.dir, "events.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return err
		}
	}
	if _, err := run.events.Write(data); err != nil {
		return fmt.Errorf("append event: %w", err)
	}
	run.listing.observe(ev)
	return nil
}

func recordedEventFrom(ev core.Event) recordedEvent {
	payload, payloadType := marshalPayload(ev.Payload)
	return recordedEvent{
		SessionID:   ev.SessionID,
		Version:     core.ProtocolVersion,
		ID:          ev.ID,
		Sequence:    ev.Sequence,
		RunID:       ev.RunID,
		Type:        ev.Type,
		Source:      ev.Source,
		Time:        ev.Time,
		PayloadType: payloadType,
		Payload:     payload,
	}
}

// RecordedRun locates a journal. Sequence is local to its originating runtime.
type RecordedRun struct {
	Path        string
	Sequence    uint64
	Modified    time.Time
	cleanupPath string
	listing     *listingCache
}

func InspectRun(path string) RecordedRun {
	var modified time.Time
	if info, err := os.Stat(path); err == nil {
		modified = info.ModTime()
	}
	return recordedRun(path, modified)
}

func recordedRun(path string, modified time.Time) RecordedRun {
	seq, _ := runNumber(filepath.Base(filepath.Dir(path)))
	return RecordedRun{Path: path, Sequence: seq, Modified: modified, listing: &listingCache{}}
}

func (r RecordedRun) Before(other RecordedRun) bool {
	if !r.Modified.Equal(other.Modified) {
		return r.Modified.Before(other.Modified)
	}
	if r.Sequence != other.Sequence {
		return r.Sequence < other.Sequence
	}
	return r.Path < other.Path
}

type journalFile struct {
	path string
	info os.FileInfo
}

// Match regular journals relative to the literal recordings root.
func journalFiles(sessionsRoot string) ([]journalFile, error) {
	root, err := os.OpenRoot(sessionsRoot)
	if os.IsNotExist(err) {
		return nil, nil // The recorder creates the root on first use.
	}
	if err != nil {
		return nil, err
	}
	defer cleanup.Close(root)
	// Glob would enumerate every session's contents to match the literal
	// "runs", including every file in the shared workspace lock directory.
	tree := root.FS()
	sessions, err := stdfs.ReadDir(tree, ".")
	if err != nil {
		return nil, err
	}
	var journals []journalFile
	for _, session := range sessions {
		if !session.IsDir() || fs.ValidateSessionID(session.Name()) != nil {
			continue
		}
		dir := session.Name() + "/" + runsSubdir
		runs, err := stdfs.ReadDir(tree, dir)
		if err != nil {
			continue // A session may have no recordings or disappear during the scan.
		}
		for _, run := range runs {
			if !run.IsDir() {
				continue
			}
			name := filepath.Join(filepath.FromSlash(dir), run.Name(), "events.jsonl")
			if info, err := root.Lstat(name); err == nil && info.Mode().IsRegular() {
				journals = append(journals, journalFile{filepath.Join(sessionsRoot, name), info})
			}
		}
	}
	return journals, nil
}

// ScanRecordedRuns returns recent runs oldest first. Only duplicate run
// directories need inspection to identify historical split journals.
func ScanRecordedRuns(sessionsRoot string, runLimit int) ([]RecordedRun, error) {
	if strings.TrimSpace(sessionsRoot) == "" {
		return nil, fmt.Errorf("runtime: empty event recorder base dir")
	}
	matches, err := journalFiles(sessionsRoot)
	if err != nil {
		return nil, err
	}
	groups := make(map[string][]RecordedRun)
	for _, file := range matches {
		id := filepath.Base(filepath.Dir(file.path))
		groups[id] = append(groups[id], recordedRun(file.path, file.info.ModTime()))
	}
	runs := make([]RecordedRun, 0, len(matches))
	for id, journals := range groups {
		journals = joinCleanupJournal(id, journals)
		// The startup index has one slot per ID. An unbounded scan also
		// exposes distinct physical journals for inspection.
		if runLimit > 0 && len(journals) > 1 {
			sort.Slice(journals, func(i, j int) bool { return journals[j].Before(journals[i]) })
			selected := journals[0]
			// Legacy run IDs could collide across sessions. Validate only these
			// duplicates before dropping the other recovery candidates.
			for _, candidate := range journals {
				matched := false
				_, err := candidate.walk(context.Background(), RetentionBytes, walkRecordedEventFile, func(ev core.Event) {
					matched = matched || string(ev.RunID) == id
				})
				if err == nil && matched {
					selected = candidate
					break
				}
			}
			runs = append(runs, selected)
		} else {
			runs = append(runs, journals...)
		}
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].Before(runs[j]) })
	if runLimit > 0 && len(runs) > runLimit {
		runs = runs[len(runs)-runLimit:]
	}
	return runs, nil
}

// pruneEmptyBatches removes empty recordings directories left behind by
// interrupted writes. It only ever looks at <session>/runs/, never the session
// itself: a session directory is owned by the session store, and an empty one
// may simply be a session that has not written its snapshot yet.
func pruneEmptyBatches(sessionsRoot string) {
	sessions, err := os.ReadDir(sessionsRoot)
	if err != nil {
		return
	}
	for _, session := range sessions {
		if !session.IsDir() || fs.ValidateSessionID(session.Name()) != nil {
			continue
		}
		dir := filepath.Join(sessionsRoot, session.Name(), runsSubdir)
		entries, err := os.ReadDir(dir)
		if err == nil && len(entries) == 0 {
			_ = os.Remove(dir)
		}
	}
}

// WalkRecordedEventFile decodes one event at a time for bounded startup and
// on-demand run recovery. It does not retain the stream's delta payloads.
func WalkRecordedEventFile(path string, visit func(core.Event)) error {
	return WalkRecordedEventFileContext(context.Background(), path, visit)
}

func WalkRecordedEventFileContext(ctx context.Context, path string, visit func(core.Event)) error {
	_, err := walkRecordedEventFile(ctx, path, 0, visit)
	return err
}

// Restore skips journals that cannot fit in the retention
// budget. It reports whether any event was visited, using the file size at
// open as the read limit even when another process is still appending.
func (r RecordedRun) Restore(visit func(core.Event)) (bool, error) {
	return r.walk(context.Background(), RetentionBytes, walkOrderedEventFile, visit)
}

func walkRecordedEventFile(ctx context.Context, path string, maxBytes int64, visit func(core.Event)) (bool, error) {
	return withJournal(ctx, path, maxBytes, func(f *os.File, size int64) (bool, error) {
		return scanEventLines(ctx, io.NewSectionReader(f, 0, size), func(line []byte, offset int64) (bool, error) {
			ev, err := decodeRecordedLine(path, line, offset)
			if err != nil || ev.RunID == "" {
				return false, err
			}
			visit(ev)
			return true, nil
		})
	})
}

// Pin both the file handle and the byte range while another process appends.
func withJournal(ctx context.Context, path string, maxBytes int64, read func(*os.File, int64) (bool, error)) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	f, err := fs.OpenRegularFile(path)
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return false, err
	}
	if maxBytes > 0 && info.Size() > maxBytes {
		return false, nil
	}
	stop := context.AfterFunc(ctx, func() { _ = f.Close() })
	defer stop()
	return read(f, info.Size())
}

func scanEventLines(ctx context.Context, source io.Reader, visit func([]byte, int64) (bool, error)) (bool, error) {
	reader := bufio.NewReaderSize(source, 64*1024)
	visited := false
	var offset int64
	for {
		line, err := reader.ReadBytes('\n')
		if cancelErr := ctx.Err(); cancelErr != nil {
			return visited, cancelErr
		}
		if err != nil && err != io.EOF {
			return visited, err
		}
		if len(line) == 0 {
			return visited, nil
		}
		ok, err := visit(line, offset)
		if err != nil {
			return visited, err
		}
		visited = visited || ok
		offset += int64(len(line))
	}
}

func decodeRecordedLine(path string, line []byte, offset int64) (core.Event, error) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return core.Event{}, nil
	}
	var rec recordedEvent
	if err := json.Unmarshal(line, &rec); err != nil {
		logger.Log("runtime: recorded event %s offset %d unmarshal: %v", path, offset, err)
		return core.Event{}, nil
	}
	if rec.RunID == "" || rec.Type == "" {
		logger.Log("runtime: recorded event %s offset %d missing run ID or event type", path, offset)
		return core.Event{}, nil
	}
	ev, err := rec.Event()
	if err != nil {
		return core.Event{}, fmt.Errorf("recorded event %s offset %d: %w", path, offset, err)
	}
	return ev, nil
}

func (r recordedEvent) Event() (core.Event, error) {
	if r.Version != core.ProtocolVersion {
		return core.Event{}, fmt.Errorf("unsupported runtime event version %q; expected %s", r.Version, core.ProtocolVersion)
	}
	if r.Sequence == 0 {
		return core.Event{}, fmt.Errorf("recorded event is missing its sequence")
	}
	payload, err := core.DecodeEventPayload(r.Type, r.Payload)
	if err != nil {
		return core.Event{}, err
	}
	return core.Event{
		SessionID: r.SessionID,
		Version:   core.ProtocolVersion,
		ID:        r.ID,
		Sequence:  r.Sequence,
		RunID:     r.RunID,
		Type:      r.Type,
		Source:    r.Source,
		Time:      r.Time,
		Payload:   payload,
	}, nil
}

func marshalPayload(payload any) (json.RawMessage, string) {
	if payload == nil {
		return nil, ""
	}
	data, err := json.Marshal(payload)
	if err != nil {
		data, _ = json.Marshal(map[string]string{"error": err.Error()})
		return data, "marshal_error"
	}
	return data, payloadTypeName(payload)
}

func payloadTypeName(payload any) string {
	return strings.Replace(fmt.Sprintf("%T", payload), "core.", "runtime.", 1)
}

// closeEventsLocked preserves close errors for Close's caller. Writes are
// unbuffered; a run owns at most one log descriptor until EndRun or Close.
func (r *EventRecorder) closeEventsLocked(run *runRecording) error {
	flushErr := r.flushPendingLocked(run)
	r.rememberErrorLocked(run, flushErr)
	if run.events == nil {
		return flushErr
	}
	if !run.listing.multipleTasks && run.writeErr == nil && flushErr == nil {
		saveListing(run.dir, journalRevision(run.events), run.listing.RunListEntry)
	}
	err := run.events.Close()
	run.events = nil
	r.rememberErrorLocked(run, err)
	if flushErr != nil {
		return flushErr
	}
	return err
}

func safePathPart(s string) string {
	if s == "" {
		return "unknown"
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z':
			b.WriteRune(r)
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r)
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-' || r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

// Retention limits apply to individual runs. Active runs are protected by an
// OS file lock, including runs owned by another process.
const (
	RetentionAge   = 30 * 24 * time.Hour
	RetentionBytes = 500 << 20
)

// PruneRecordedRuns removes expired or individually oversized inactive runs.
// It evicts the oldest remaining inactive runs as needed to meet the budget.
func PruneRecordedRuns(sessionsRoot string, maxAge time.Duration, maxBytes int64) error {
	if strings.TrimSpace(sessionsRoot) == "" {
		return fmt.Errorf("runtime: empty event recorder base dir")
	}
	files, err := journalFiles(sessionsRoot)
	if err != nil {
		return err
	}
	type candidate struct {
		path string
		mod  time.Time
		size int64
	}
	var runs []candidate
	var total int64
	for _, file := range files {
		runs = append(runs, candidate{file.path, file.info.ModTime(), file.info.Size()})
		total += file.info.Size()
	}
	sort.Slice(runs, func(i, j int) bool {
		// A run larger than the entire budget cannot fit even after deleting
		// all older history. Handle it before evicting ordinary runs.
		if maxBytes > 0 && (runs[i].size > maxBytes) != (runs[j].size > maxBytes) {
			return runs[i].size > maxBytes
		}
		if runs[i].mod.Equal(runs[j].mod) {
			return runs[i].path < runs[j].path
		}
		return runs[i].mod.Before(runs[j].mod)
	})
	for _, run := range runs {
		expired := maxAge > 0 && time.Since(run.mod) > maxAge
		if !expired && (maxBytes <= 0 || total <= maxBytes) {
			continue
		}
		dir := filepath.Dir(run.path)
		lock, acquired, err := lockRun(dir)
		if os.IsNotExist(err) {
			total -= run.size
			continue
		}
		if err != nil {
			return err
		}
		if !acquired {
			if maxBytes > 0 && run.size > maxBytes {
				total -= run.size // the active writer cannot be pruned this pass
			}
			continue
		}
		// A writer may have finished between the scan and lock acquisition.
		info, err := os.Lstat(run.path)
		if err != nil {
			_ = lock.Close()
			if os.IsNotExist(err) {
				total -= run.size
				continue
			}
			return err
		}
		if !info.Mode().IsRegular() {
			_ = lock.Close()
			total -= run.size
			continue
		}
		total += info.Size() - run.size
		expired = maxAge > 0 && time.Since(info.ModTime()) > maxAge
		if !expired && (maxBytes <= 0 || total <= maxBytes) {
			_ = lock.Close()
			continue
		}
		// IDs are never reused. Once the lock is free, a completed run has no
		// future writer; closing also permits directory removal on Windows.
		_ = lock.Close()
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
		total -= info.Size()
		logger.Log("runtime: pruned recorded run %s", dir)
		_ = os.Remove(filepath.Dir(dir)) // only succeeds if runs/ is empty
	}
	return nil
}

// RecordFailure retains a binding failure discovered by the session owner.
// Runtime registers the run first; errors belong only to that active record.
func (r *EventRecorder) RecordFailure(id core.RunID, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rememberErrorLocked(r.runs[id], err)
}

func (r *EventRecorder) rememberErrorLocked(run *runRecording, err error) {
	if err == nil {
		return
	}
	if r.writeErr == nil {
		r.writeErr = err
	}
	if run != nil && run.writeErr == nil {
		run.writeErr = err
	}
}

// RecordRunEvent is the Runtime recording sink. Registered runs retain their
// first failure until EndRun. Terminal delivery closes the event file. A run
// with pending session cleanup keeps its lease until the final diagnostic.
func (r *EventRecorder) RecordRunEvent(ev core.Event, pendingCleanup bool) error {
	err := r.RecordError(ev)
	if !ev.IsRunTerminal() {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if run := r.runs[ev.RunID]; run != nil {
		_ = r.closeEventsLocked(run)
		if !pendingCleanup && run.lock != nil {
			r.rememberErrorLocked(run, run.lock.Close())
			run.lock = nil
		}
		return run.writeErr
	}
	return err
}
