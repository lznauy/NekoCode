package foreground

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"nekocode/logger"
	"nekocode/protocol"
	"nekocode/runtime/api"
	internalconnectors "nekocode/runtime/internal/connectors"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/recording"
	"nekocode/runtime/internal/runstore"
)

type Connector = internalconnectors.Connector
type ConnectorFactory = internalconnectors.ConnectorFactory

// EventHistory returns the currently retained in-memory events. After WaitRun,
// it includes cleanup messages published after the terminal run event.
func (r *Runtime) EventHistory(filter core.EventFilter) []core.Event { return r.events.History(filter) }

func (r *Runtime) Events(ctx context.Context, filter core.EventFilter) (<-chan core.Event, error) {
	return r.events.Subscribe(ctx, filter)
}

// Notify publishes a background system message (no run attached) so
// transports can surface out-of-band outcomes, e.g. an MCP authorization
// flow finishing while the user was away.
func (r *Runtime) Notify(content string) { r.NotifyFrom(core.SourceRef{Kind: "runtime"}, content) }

func (r *Runtime) NotifyFrom(source core.SourceRef, content string) {
	if strings.TrimSpace(content) == "" {
		return
	}
	r.mu.Lock()
	closed := r.closed
	r.mu.Unlock()
	if closed {
		return
	}
	r.events.Publish(core.Event{
		Type:    core.EventSystemMessage,
		Source:  source,
		Payload: core.MessagePayload{Content: content, Source: source},
	})
}

func (r *Runtime) ReplayEvents(ctx context.Context, filter core.EventFilter) (<-chan core.Event, error) {
	if filter.RunID != "" {
		// Keep a journal available until its replay window has been read.
		if err := r.recordingMu.LockContext(ctx); err != nil {
			return nil, err
		}
		defer r.recordingMu.Unlock()
	}
	return r.history.Replay(ctx, filter)
}

func (r *Runtime) RegisterConnector(name string, factory ConnectorFactory) {
	if len(r.connectors.View().Connectors) == 0 {
		r.registerConnectorCommands()
	}
	r.connectors.Register(name, factory)
}

// DeliverConnectorFile sends a local file to the paired chats of the named
// connector. Empty names route to the run's source; * explicitly broadcasts.
// It returns the connector names the file was sent through. It backs the
// deliver_file tool.
func (r *Runtime) DeliverConnectorFile(ctx context.Context, name, path string) ([]string, error) {
	if err := r.ensureOpen(); err != nil {
		return nil, err
	}
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		// Agent lifecycle contexts preserve execution identity, but may rebuild
		// other context values. Resolve the source from this exact active run.
		identity := protocol.ExecutionFromContext(ctx)
		r.mu.Lock()
		var source core.SourceRef
		if identity.RunID != "" && core.RunID(identity.RunID) == r.turn.id && !r.closed && (r.turn.active() || r.turn.status == core.RunCancelled) {
			source = core.RunSourceFromContext(r.turn.execution.ctx)
		}
		r.mu.Unlock()
		name = strings.ToLower(strings.TrimSpace(source.Kind))
		if name == "" || name == "*" {
			return nil, fmt.Errorf("specify a delivery connector; * explicitly broadcasts")
		}
	}
	return r.connectors.DeliverFile(ctx, name, path)
}

func (r *Runtime) Connect(ctx context.Context, name string, args []string) (string, error) {
	if err := r.ensureOpen(); err != nil {
		return "", err
	}
	return r.connectors.Handle(ctx, append([]string{name}, args...))
}

func (r *Runtime) Disconnect(name string) (string, error) {
	if err := r.ensureOpen(); err != nil {
		return "", err
	}
	return r.connectors.Disconnect(name)
}

func (r *Runtime) ConnectView() core.ConnectView {
	return r.connectors.View()
}

// ReportConnectorStatus publishes the only event type connectors may inject.
func (r *Runtime) ReportConnectorStatus(payload core.ConnectorStatusPayload) {
	if payload.Name == "" {
		return
	}
	r.events.Publish(core.Event{
		Type:    core.EventConnectorStatus,
		Source:  core.SourceRef{Kind: payload.Name},
		Payload: payload,
	})
}

// EnableDefaultEventRecording persists run events under the NekoCode data
// directory and restores previously recorded run history.
func (r *Runtime) EnableDefaultEventRecording() error {
	return r.EnableEventRecording(recording.DefaultBaseDir())
}

// BindRecordedSession moves provisional recordings into the real session, or
// selects a new session for future events. A failed bind preserves its source.
func (r *Runtime) BindRecordedSession(sessionID string) {
	if r == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	r.mu.Lock()
	recorder := r.recorder
	runID := r.turn.id
	r.mu.Unlock()
	if recorder == nil {
		return
	}
	if err := recorder.BindSession(sessionID); err != nil {
		recorder.RecordFailure(runID, err)
		logger.Log("runtime: bind recorded session %s: %v", sessionID, err)
	}
}

func (r *Runtime) beginRecordedRun(runID core.RunID) error {
	r.mu.Lock()
	recorder := r.recorder
	r.mu.Unlock()
	if recorder == nil {
		return nil
	}
	id := recorder.SessionID()
	if r.services.Sessions.CurrentSessionID != nil {
		var err error
		id, err = r.recordingSessionID()
		if err != nil {
			return protocol.MarkEvidenceIncomplete(err)
		}
	}
	return protocol.MarkEvidenceIncomplete(recorder.BeginRun(runID, id))
}

func (r *Runtime) recordingSessionID() (id string, err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("runtime: read recording session: %v", v)
		}
	}()
	return r.services.Sessions.CurrentSessionID(), nil
}

func (r *Runtime) bindRecordedRun(runID core.RunID) {
	r.mu.Lock()
	recorder := r.recorder
	r.mu.Unlock()
	if recorder == nil || r.services.Sessions.CurrentSessionID == nil {
		return
	}
	id, err := r.recordingSessionID()
	if err == nil && id != "" {
		err = recorder.BindRunSession(runID, id)
	}
	if err != nil {
		recorder.RecordFailure(runID, err)
		logger.Log("runtime: bind recorded run %s: %v", runID, err)
	}
}

// Bind before terminal recording, including cancellation and shutdown. The
// recording sink then settles file errors before any consumer sees the result.
func (r *Runtime) publishRunTerminal(ev core.Event) {
	r.bindRecordedRun(ev.RunID)
	r.events.Publish(ev)
}

func (r *Runtime) releaseRecordedRun(runID core.RunID) {
	r.mu.Lock()
	recorder := r.recorder
	r.mu.Unlock()
	if recorder != nil {
		path := filepath.Join(recorder.RunDir(runID), "events.jsonl")
		recorder.EndRun(runID)
		r.history.Remember(runID, recording.InspectRun(path))
	}
}

// EnableEventRecording persists run events under baseDir and restores
// previously recorded run history.
func (r *Runtime) EnableEventRecording(baseDir string) error {
	r.recordingMu.Lock()
	defer r.recordingMu.Unlock()
	r.mu.Lock()
	closed := r.closed
	configured := r.recorder != nil
	r.mu.Unlock()
	if closed {
		return api.NewError(api.ErrorClosed, "enable_event_recording", "closed")
	}
	if configured {
		return nil
	}
	if strings.TrimSpace(baseDir) == "" {
		return fmt.Errorf("runtime: empty event recording directory")
	}
	runs, err := recording.ScanRecordedRuns(baseDir, runstore.DefaultLimit)
	if err != nil {
		return fmt.Errorf("runtime: load recorded events: %w", err)
	}

	// Advance the run sequence synchronously from directory names alone —
	// sub-millisecond, and it must complete before the first new run starts
	// or restored run IDs would collide with fresh ones.
	r.mu.Lock()
	r.nextRun = max(r.nextRun, r.history.RestoreIndex(runs))
	r.mu.Unlock()
	if err := r.history.Warm(runs); err != nil {
		logger.Log("runtime: restore recent run: %v", err)
	}

	recorder, err := recording.NewEventRecorder(baseDir)
	if err != nil {
		return err
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		_ = recorder.Close()
		return api.NewError(api.ErrorClosed, "enable_event_recording", "closed")
	}
	r.recorder = recorder
	r.mu.Unlock()
	r.events.SetRecordingSink(func(ev core.Event) error {
		if strings.HasPrefix(string(ev.RunID), "task_") && !strings.HasPrefix(string(ev.RunID), "task_scope_") {
			id := strings.TrimPrefix(string(ev.RunID), "task_")
			if target, sessionID := r.background.RecordingTarget(id); target != "" {
				ev.RunID, ev.SessionID = target, sessionID
			}
			// Admission-only receipts have no execution archive or resource lease.
			if !strings.HasPrefix(string(ev.RunID), "task_scope_") {
				return nil
			}
		}
		if strings.HasPrefix(string(ev.RunID), "task_scope_") && ev.SessionID != "" {
			if err := recorder.BeginRun(ev.RunID, ev.SessionID); err != nil {
				return err
			}
		}
		pendingCleanup := false
		if ev.IsRunTerminal() {
			r.mu.Lock()
			pendingCleanup = r.turn.id == ev.RunID && r.turn.execution != nil && r.turn.execution.finishSession != nil
			r.mu.Unlock()
		}
		err := recorder.RecordRunEvent(ev, pendingCleanup)
		if err != nil {
			logger.Log("runtime: event recorder: %v", err)
		}
		return err
	})

	go r.pruneRecordedRuns(baseDir)
	return nil
}

func (r *Runtime) pruneRecordedRuns(baseDir string) {
	r.recordingMu.Lock()
	defer r.recordingMu.Unlock()
	r.mu.Lock()
	closed := r.closed
	r.mu.Unlock()
	if closed {
		return
	}
	if err := recording.PruneRecordedRuns(baseDir, recording.RetentionAge, recording.RetentionBytes); err != nil {
		logger.Log("runtime: prune recorded runs: %v", err)
	}
	r.recorder.StartRetention()
}
