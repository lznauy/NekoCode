package headless

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	modelbudget "nekocode/agent/budget"
	"nekocode/agent/mode"
	"nekocode/internal/cleanup"
	"nekocode/internal/version"
	"nekocode/protocol"
	rt "nekocode/runtime"
)

// resolveWithinCWD anchors an image block's path at the headless working
// directory and refuses anything that escapes it. Hosts (e.g. wecom-bot)
// drop downloads inside the per-chat workspace, so this keeps the file a
// workspace citizen — readable by image tools, impossible to use as a
// arbitrary-file exfiltration handle into the model's context.
func resolveWithinCWD(base, path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("image path is empty")
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(base, path)
	}
	path = filepath.Clean(path)
	rel, err := filepath.Rel(base, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", errors.New("image path escapes the working directory")
	}
	// Lexical containment can be bypassed by a symlink pointing outside the
	// base. Resolve the real paths when the file exists and re-check — a
	// missing file is fine, the later read just fails harmlessly. The base
	// is resolved too, so a symlinked working directory does not falsely
	// reject or accept its own children.
	if resolvedBase, err := filepath.EvalSymlinks(base); err == nil {
		base = resolvedBase
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		rel, err := filepath.Rel(base, resolved)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			return "", errors.New("image path escapes the working directory")
		}
	}
	return path, nil
}

type turn struct {
	init                      map[string]any
	input                     userInput
	runID                     rt.RunID
	cancel                    context.CancelFunc
	started                   time.Time
	messageID, kind, lastText string
	text                      strings.Builder
	committedText             strings.Builder
	committedIDs              []string
	tools                     map[toolKey]*toolState
	wireIDs                   map[string]bool
	metrics                   *rt.MetricsSnapshot
	summary                   *rt.RunSummary
	denials                   []map[string]any
}

type pendingRequest struct {
	runID                    rt.RunID
	kind, id                 string
	approval                 *rt.ApprovalView
	taskID, attemptID, label string
}

type server struct {
	runTokenLimit      int64
	callBudget         *modelbudget.Budget
	backend            Backend
	conn               *transport     // nil in one-shot mode
	final              map[string]any // one-shot result
	options            Options
	cwd, sessionID     string
	active             *turn
	pendingTurns       map[rt.RunID]*turn // admitted inputs awaiting their first runtime event
	queue              []userInput
	queueBytes         int
	pending            map[string]pendingRequest
	seen               map[string]bool
	eof, initialized   bool
	shuttingDown       bool
	cancelInteractions bool
}

// Serve owns and closes both streams on return, including cancellation. Their
// Close methods must unblock pending Read/Write calls. The backend is borrowed
// exclusively for this connection and remains owned by the caller.
func Serve(ctx context.Context, in io.ReadCloser, out io.WriteCloser, backend Backend, cwd string, options Options) (err error) {
	if in == nil || out == nil {
		return errors.New("headless: nil stream")
	}
	if backend == nil {
		cleanup.Close(in)
		cleanup.Close(out)
		return errors.New("headless: nil backend")
	}
	ctx, cancel := context.WithCancel(ctx)
	s := &server{backend: backend, options: options, cwd: cwd, pending: make(map[string]pendingRequest), seen: make(map[string]bool)}
	s.conn = newTransport(ctx, in, out)
	defer func() {
		cancel()
		cleanup.Close(in)
		cleanup.Close(out)
		s.conn.wg.Wait()
	}()
	err = s.runSession(ctx)
	if err != nil {
		// This is a connection failure, not a successful turn settlement.
		fields := errorFields(err)
		fields["subtype"], fields["fatal"] = "error", true
		_ = s.send("system", fields)
	}
	flushCtx, stopFlush := context.WithTimeout(ctx, 2*time.Second)
	defer stopFlush()
	return errors.Join(err, s.conn.flush(flushCtx))
}

// Both modes share session binding, event handling and run cleanup. Only
// streaming clients have a transport or a queue of control requests.
func (s *server) runSession(ctx context.Context) (err error) {
	backend, options := s.backend, s.options
	ctx, cancel := context.WithCancel(ctx)
	defer func() {
		for id, pending := range s.pending {
			s.deny(context.Background(), pending)
			delete(s.pending, id)
		}
		cancel()
		if s.active != nil {
			s.active.cancel()
			_ = backend.CancelRun(context.Background(), s.active.runID)
			_ = backend.WaitRun(context.Background(), s.active.runID)
		}
		for id, turn := range s.pendingTurns {
			turn.cancel()
			_ = backend.CancelRun(context.Background(), id)
			_ = backend.WaitRun(context.Background(), id)
		}
	}()
	replaced := false
	if options.Resume != "" {
		err = backend.ResumeSession(options.Resume)
		var failure *protocol.SessionError
		if options.NewIfMissing && errors.As(err, &failure) && failure.Code == protocol.SessionNotFound {
			_, err = backend.NewSession()
			replaced = err == nil
		}
	} else {
		_, err = backend.NewSession()
	}
	if err == nil {
		s.sessionID = backend.CurrentSessionID()
		if s.sessionID == "" || options.Resume != "" && !replaced && s.sessionID != options.Resume || replaced && s.sessionID == options.Resume {
			err = errors.New("backend did not bind the requested session")
		}
	}
	if err == nil && options.Resume != "" && s.conn != nil {
		fields := map[string]any{"subtype": "session_bound"}
		if replaced {
			fields["replaced_session_id"] = options.Resume
			fields["reason"] = protocol.SessionNotFound
		}
		err = s.send("system", fields)
	}
	if err != nil {
		return err
	}
	return s.serve(ctx)
}

func (s *server) serve(ctx context.Context) error {
	filter := rt.EventFilter{Reliable: true}
	var reads <-chan readResult
	var writeFailed <-chan struct{}
	if s.conn != nil {
		reads, writeFailed = s.conn.reads, s.conn.writeFailed
	} else {
		// Do not queue or serialize output that has no one-shot consumer.
		filter.Types = []rt.EventType{
			rt.EventRunStarted, rt.EventRunSummary, rt.EventMetricsUpdated,
			rt.EventApprovalRequested, rt.EventApprovalResolved, rt.EventQuestionRequested, rt.EventQuestionResolved,
			rt.EventSessionChanged, rt.EventRunDone, rt.EventRunFailed, rt.EventRunCancelled,
		}
	}
	events, err := s.backend.Events(ctx, filter)
	if err != nil {
		return err
	}
	if events == nil {
		return errors.New("runtime event stream unavailable")
	}
	if s.options.Prompt != "" {
		s.queue = append(s.queue, userInput{id: uuid.NewString(), text: s.options.Prompt})
		s.queueBytes = s.queue[0].queuedBytes()
		s.eof = true
		reads = nil
	}
	for {
		if s.active == nil && len(s.pendingTurns) == 0 && len(s.queue) != 0 {
			input := s.queue[0]
			s.queue[0] = userInput{}
			s.queue = s.queue[1:]
			s.queueBytes -= input.queuedBytes()
			if err := s.start(ctx, input); err != nil {
				return err
			}
			if s.active == nil && len(s.pendingTurns) == 0 {
				continue
			}
		}
		if (s.eof || s.shuttingDown) && s.active == nil && len(s.pendingTurns) == 0 && len(s.queue) == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-writeFailed:
			return s.conn.writeErr
		case incoming := <-reads:
			if errors.Is(incoming.err, io.EOF) {
				s.eof = true
				reads = nil
				if err := s.rejectPending(ctx); err != nil {
					return err
				}
				continue
			}
			if incoming.err != nil {
				return incoming.err
			}
			if err := s.receive(ctx, incoming.frame); err != nil {
				return err
			}
		case event, ok := <-events:
			if !ok {
				return errors.New("reliable runtime event stream closed (overflow or backend shutdown)")
			}
			if turn := s.pendingTurns[event.RunID]; turn != nil && (event.Type == rt.EventRunStarted || event.IsRunTerminal()) {
				if s.active != nil {
					return errors.New("runtime started overlapping foreground turns")
				}
				delete(s.pendingTurns, event.RunID)
				s.active = turn
				if err := s.sendTurn("system", turn.init); err != nil {
					return err
				}
			}
			if s.active == nil || event.RunID != s.active.runID {
				if err := s.backgroundInteraction(ctx, event); err != nil {
					return err
				}
				continue
			}
			if err := s.event(ctx, event); err != nil {
				return err
			}
		}
	}
}

func (s *server) start(ctx context.Context, input userInput) error {
	if s.backend.CurrentSessionID() != s.sessionID {
		return errors.New("backend session changed outside stream-json")
	}
	t := &turn{input: input, started: time.Now(), tools: make(map[toolKey]*toolState), wireIDs: make(map[string]bool)}
	// sendTurn decorates the admission frames with the input identity. Even
	// if writing a rejection fails, this provisional turn owns no runtime run.
	s.active = t
	defer func() { s.active = nil }()
	turnCtx, cancel := context.WithCancel(s.budgetContext(ctx))
	t.cancel = cancel
	// Snapshot configuration before starting the runner, then publish init with
	// the allocated ID before consuming any of its buffered events.
	init := s.initFields(ctx)
	if init != nil && mode.OneShot(input.text) {
		init["one_shot_mode"] = mode.Plan
	}
	reject := func(err error) error {
		cancel()
		if sendErr := s.sendTurn("system", init); sendErr != nil {
			return sendErr
		}
		return s.result(rt.RunResult{Error: err.Error()}, "error_during_execution")
	}
	inputImages := make([]rt.ImageAttachment, 0, len(input.images))
	for _, image := range input.images {
		path, err := resolveWithinCWD(s.cwd, image.Path)
		if err != nil {
			// Surface as a turn error so the host learns the frame was
			// rejected instead of silently dropping the image.
			return reject(err)
		}
		inputImages = append(inputImages, rt.ImageAttachment{Label: image.Label, Path: path})
	}
	submission := rt.Input{Source: rt.SourceRef{Kind: "headless", ID: input.id}, Text: input.text, Images: inputImages}
	if s.options.schema != nil {
		submission.ModelPromptSuffix = s.options.schema.instruction
	}
	id, err := s.backend.StartRun(turnCtx, submission)
	if err == nil && id == "" {
		err = errors.New("runtime did not return a run ID")
	}
	if err != nil {
		return reject(err)
	}
	// StartRun may accept an input into the runtime queue. Acceptance is not
	// execution: only its RunStarted (or preparation failure) selects active.
	t.runID = id
	t.init = init
	if s.pendingTurns == nil {
		s.pendingTurns = make(map[rt.RunID]*turn)
	}
	s.pendingTurns[id] = t
	return nil
}

func (s *server) initFields(ctx context.Context) map[string]any {
	if s.conn == nil {
		return nil
	}
	info := s.metadata(ctx)
	return map[string]any{
		"subtype": "init", "protocol_version": ProtocolVersion,
		"nekocode_version": version.Version, "cwd": s.cwd,
		"model": s.backend.CurrentModel().Model, "permissionMode": s.backend.PermissionMode(),
		"capabilities": info["capabilities"], "server": info,
	}
}

func (s *server) send(kind string, fields map[string]any) error {
	fields["type"] = kind
	fields["uuid"] = uuid.NewString()
	fields["session_id"] = s.sessionID
	if s.conn != nil {
		return s.conn.send(fields)
	}
	// Apply the same encoded size limit to the terminal record as in
	// streaming mode. Keep the typed fields for local command and schema handling.
	data, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	if err := checkFrameSize(data); err != nil {
		return err
	}
	s.final = fields
	return nil
}

// sendTurn tags a frame with the identity of the turn it describes. Connection
// and input-lifecycle frames must use send instead: attributing a queued or
// rejected input to the running turn would misroute host correlation, whose
// documented key for those frames is accepted_uuid/rejected_uuid.
func (s *server) sendTurn(kind string, fields map[string]any) error {
	if s.conn == nil && kind != "result" {
		return nil
	}
	if s.active != nil {
		if _, ok := fields["user_message_uuid"]; !ok {
			fields["user_message_uuid"] = s.active.input.id
		}
		if s.active.runID != "" {
			fields["run_id"] = string(s.active.runID)
		}
	}
	return s.send(kind, fields)
}

func (s *server) result(result rt.RunResult, subtype string) error {
	fields := map[string]any{
		"result":      result.Output,
		"duration_ms": time.Since(s.active.started).Milliseconds(),
	}
	if result.EvidenceIncomplete {
		fields["nekocode_evidence_incomplete"] = true
	}
	reason := "completed"
	if subtype == "error_cancelled" {
		reason = "cancelled"
	} else if subtype != "success" {
		reason = "execution_error"
	}
	if s.active.summary != nil {
		fields["step_count"] = s.active.summary.StepCount
		if d := s.active.summary.Delivery; d.Finalized {
			fields["delivery"] = d
		}
		if todos := s.active.summary.Todos; todos != (protocol.TodoSummary{}) {
			fields["todos"] = todos
		}
		if u := s.active.summary.TokenBudget; u.Limit > 0 {
			fields["token_budget"] = u
		}
		if subtype == "success" {
			reason = s.active.summary.StopReason
		}
	}
	if subtype == "error_during_execution" && (result.StopReason == "token_limit" || result.StopReason == "call_budget" || result.StopReason == "incomplete") {
		reason = result.StopReason
		if result.ExecutionBudget != nil {
			fields["execution_budget"] = result.ExecutionBudget
		}
	}
	fields["stop_reason"] = reason
	switch reason {
	case "token_limit":
		subtype = "error_token_limit"
	case "call_budget":
		subtype = "error_call_budget"
	case "incomplete":
		subtype = "error_incomplete"
	case "step_limit":
		subtype = "error_step_limit"
	case "cancelled":
		subtype = "error_cancelled"
	case "execution_error":
		subtype = "error_during_execution"
	}
	fields["subtype"], fields["is_error"] = subtype, subtype != "success"
	if s.active.denials == nil {
		s.active.denials = []map[string]any{}
	}
	fields["permission_denials"] = s.active.denials
	if result.Error != "" {
		fields["errors"] = []string{result.Error}
	}
	// Expose the runtime's own units and scope, without fabricating prices or
	// claiming Anthropic cache accounting semantics.
	if s.active.metrics != nil {
		fields["nekocode_usage"] = s.active.metrics
	}
	return s.sendTurn("result", fields)
}

// clearQueue returns the discarded input IDs in FIFO order for the control ACK.
func (s *server) clearQueue() []string {
	ids := make([]string, 0, len(s.queue))
	for _, input := range s.queue {
		ids = append(ids, input.id)
	}
	s.queue = nil
	s.queueBytes = 0
	return ids
}

// Control frames target this connection even when another frontend shares the runtime.
func (s *server) cancelCurrentTurn(ctx context.Context, cancelQueued bool) (rt.RunCancellation, error) {
	if s.active != nil && s.active.runID != "" {
		return s.backend.CancelRunWithResult(ctx, s.active.runID)
	}
	// Runtime admission can precede delivery of RunStarted to this connection.
	// Select an explicit ID so a later foreground turn cannot be cancelled by mistake.
	reader, ok := s.backend.(interface{ CurrentRun() (rt.RunSnapshot, bool) })
	if !ok {
		if len(s.pendingTurns) > 0 && !cancelQueued {
			return rt.RunCancellation{}, errors.New("turn start not yet observed; retry interrupt after system/init")
		}
		// cancelQueuedTurns addresses admitted inputs by their exact IDs.
		return rt.RunCancellation{}, nil
	}
	run, found := reader.CurrentRun()
	if found && run.ID != "" && run.FinishedAt == nil && (s.pendingTurns[run.ID] != nil ||
		s.ownsCoordinatorRun(run.ID, run.Source)) {
		return s.backend.CancelRunWithResult(ctx, run.ID)
	}
	return rt.RunCancellation{}, nil
}

func (s *server) cancelQueuedTurns(ctx context.Context) ([]string, error) {
	ids := []string{}
	for id, turn := range s.pendingTurns {
		result, err := s.backend.CancelRunWithResult(ctx, id)
		if err != nil {
			return ids, err
		}
		if result.State != rt.CancellationQueued {
			continue
		}
		turn.cancel()
		delete(s.pendingTurns, id)
		ids = append(ids, turn.input.id)
	}
	return append(ids, s.clearQueue()...), nil
}

func (s *server) budgetContext(ctx context.Context) context.Context {
	ctx = modelbudget.WithTokenCeiling(ctx, s.runTokenLimit)
	return modelbudget.WithRole(modelbudget.WithBudget(ctx, s.callBudget), modelbudget.Coordinator, "")
}

func (s *server) receive(ctx context.Context, f frame) error {
	ctx = s.budgetContext(ctx)
	if len(f.UUID) > 256 || len(f.RequestID) > 256 || len(f.Response.RequestID) > 256 || len(f.SessionID) > 256 {
		return s.send("system", map[string]any{"subtype": "error", "error": "IDs must not exceed 256 bytes"})
	}
	switch f.Type {
	case "keep_alive":
		return nil
	case "user":
		if s.shuttingDown {
			return s.send("system", map[string]any{"subtype": "error", "error": "connection is shutting down", "rejected_uuid": f.UUID})
		}
		input, err := f.user()
		if err == nil && f.SessionID != "" && f.SessionID != s.sessionID {
			err = errors.New("user session_id does not match the bound session")
		}
		if err != nil {
			return s.send("system", map[string]any{"subtype": "error", "error": err.Error(), "rejected_uuid": f.UUID})
		}
		if input.id == "" {
			input.id = uuid.NewString()
		}
		if s.seen[input.id] {
			return s.send("system", map[string]any{"subtype": "input_duplicate", "user_message_uuid": input.id})
		}
		size := input.queuedBytes()
		if len(s.queue) >= maxQueuedTurns || s.queueBytes+size > 16<<20 {
			return s.send("system", map[string]any{"subtype": "error", "error": "input queue full", "rejected_uuid": input.id})
		}
		if len(s.seen) >= 10000 {
			return errors.New("connection input ID limit reached; reconnect")
		}
		s.seen[input.id] = true
		s.queue = append(s.queue, input)
		s.queueBytes += size
		return s.send("system", map[string]any{"subtype": "input_queued", "accepted_uuid": input.id})
	case "control_request":
		return s.control(ctx, f)
	case "control_response":
		return s.resolve(ctx, f)
	case "control_cancel_request":
		// Hosts may cancel their own inbound requests. Those are synchronous
		// here; this must never resolve an agent-originated permission request.
		return nil
	default:
		return s.send("system", map[string]any{"subtype": "error", "error": fmt.Sprintf("unsupported frame type %q", f.Type)})
	}
}
