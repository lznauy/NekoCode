package acp

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	controlruntime "nekocode/runtime"
)

// reservePrompt publishes a turn before it waits for sessionMu. A nil turn
// only checks availability, for session changes that already hold sessionMu.
func (s *server) reservePrompt(next *activeTurn) bool {
	s.mu.Lock()
	if turn := s.active; turn != nil && turn.awaitingSettlement {
		// A previous cleanup timed out. Never hold mu across a backend call.
		s.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		err := s.backend.WaitRun(ctx, turn.runID)
		cancel()
		s.mu.Lock()
		if err == nil && s.active == turn {
			s.active = nil
		}
	}
	defer s.mu.Unlock()
	if s.active != nil {
		return false
	}
	s.active = next
	return true
}

func (s *server) prompt(ctx context.Context, params json.RawMessage, registered func()) (response any, failure *wireError) {
	var request promptRequest
	if err := json.Unmarshal(params, &request); err != nil || request.SessionID == "" {
		return nil, rpcError(-32602, "invalid session/prompt params")
	}
	turnCtx, cancelTurn := context.WithCancel(ctx)
	turn := &activeTurn{sessionID: request.SessionID, cancel: cancelTurn}
	if !s.reservePrompt(turn) {
		cancelTurn()
		return nil, rpcError(-32000, "another prompt is already running")
	}
	registered()
	settled := false
	defer func() {
		cancelTurn()
		var err error
		if turn.runID != "" && !settled {
			cleanup, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			err = s.cancelAndWait(cleanup, turn.runID)
			cancel()
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if err != nil {
			turn.awaitingSettlement = true
			failure = backendError("settle prompt", errors.Join(err, wireFailure(failure)))
			response = nil
			return
		}
		s.active = nil
	}()

	// Cancellation must leave the subscription alive for the terminal event.
	eventCtx, cancelEvents := context.WithCancel(ctx)
	defer cancelEvents()
	events, failure := s.beginPrompt(eventCtx, turnCtx, turn, request)
	if failure != nil {
		return nil, failure
	}
	if turn.runID == "" {
		if errors.Is(turnCtx.Err(), context.DeadlineExceeded) {
			return nil, backendError("start prompt", turnCtx.Err())
		}
		return map[string]any{"stopReason": "cancelled"}, nil
	}
	// Permission RPCs belong to individual approvals. A worker can time out
	// while its parent turn continues and emits another approval or a result.
	pending := make(map[string]context.CancelFunc)
	var permissionRPCs sync.WaitGroup
	defer func() {
		for _, cancel := range pending {
			cancel()
		}
		permissionRPCs.Wait()
	}()
	var updatesForTurn turnUpdates
	var summaryReason string
	for {
		select {
		case <-ctx.Done():
			return nil, backendError("prompt", ctx.Err())
		case event, ok := <-events:
			if !ok {
				return nil, rpcError(-32603, "runtime event stream closed")
			}
			if event.RunID != turn.runID {
				continue
			}
			if err := controlruntime.ValidateEventPayload(event); err != nil {
				return nil, backendError("invalid runtime event", err)
			}
			if err := updatesForTurn.projectToolIdentity(&event); err != nil {
				if failure := s.rejectOrphanEvent(ctx, turn.sessionID, event, err); failure != nil {
					return nil, failure
				}
				continue
			}
			for _, update := range updatesForTurn.update(event) {
				if err := s.notifySession(ctx, turn.sessionID, update); err != nil {
					return nil, backendError("send session update", err)
				}
			}
			switch event.Type {
			case controlruntime.EventRunSummary:
				summaryReason = event.Payload.(controlruntime.RunSummary).StopReason
			case controlruntime.EventApprovalRequested:
				view := event.Payload.(controlruntime.ApprovalView)
				if pending[view.ID] == nil && turnCtx.Err() == nil {
					permissionCtx, cancel := context.WithCancel(turnCtx)
					pending[view.ID] = cancel
					permissionRPCs.Go(func() { s.handlePermission(permissionCtx, turn.sessionID, view) })
				}
			case controlruntime.EventApprovalResolved:
				view := event.Payload.(controlruntime.ApprovalView)
				if cancel := pending[view.ID]; cancel != nil {
					cancel()
					delete(pending, view.ID)
				}
			case controlruntime.EventQuestionRequested:
				view := event.Payload.(controlruntime.QuestionView)
				_ = s.backend.AnswerQuestion(ctx, view.ID, controlruntime.QuestionReply{Rejected: true})
			case controlruntime.EventRunDone, controlruntime.EventRunCancelled, controlruntime.EventRunFailed:
				if err := s.backend.WaitRun(ctx, turn.runID); err != nil {
					return nil, backendError("settle prompt", err)
				}
				settled = true
				return promptOutcome(event, summaryReason)
			}
		}
	}
}

// beginPrompt serializes session activation and admission. session/cancel can
// still cancel turnCtx while the backend is starting the run.
func (s *server) beginPrompt(eventCtx, turnCtx context.Context, turn *activeTurn, request promptRequest) (<-chan controlruntime.Event, *wireError) {
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	if turnCtx.Err() != nil {
		return nil, nil
	}
	if !s.verifySession(turn.sessionID) {
		return nil, rpcError(-32602, "unknown session %q", turn.sessionID)
	}
	events, err := s.backend.Events(eventCtx, controlruntime.EventFilter{Reliable: true})
	if err == nil && events == nil {
		err = errors.New("runtime event stream unavailable")
	}
	if err != nil {
		return nil, backendError("subscribe to run", err)
	}
	id, failure := s.admitPrompt(turnCtx, request)
	s.cancelStaleSide()
	if id == "" {
		return nil, failure
	}
	s.mu.Lock()
	turn.runID = id
	cancelled := turnCtx.Err() != nil
	s.mu.Unlock()
	if cancelled {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := s.backend.CancelRun(ctx, id); err != nil {
			return nil, backendError("cancel prompt", err)
		}
	}
	return events, nil
}

func (s *server) rejectOrphanEvent(ctx context.Context, sessionID string, event controlruntime.Event, cause error) *wireError {
	if view, ok := event.Payload.(controlruntime.ApprovalView); ok {
		if err := s.backend.DecideApproval(ctx, view.ID, controlruntime.ApprovalDecision{Cancelled: true}); err != nil {
			return backendError("cancel uncorrelated approval", err)
		}
	}
	if err := s.notifySession(ctx, sessionID, textChunk("agent_message_chunk", cause.Error())); err != nil {
		return backendError("send session update", err)
	}
	return nil
}

func promptOutcome(event controlruntime.Event, summaryReason string) (any, *wireError) {
	result := event.Payload.(controlruntime.RunResult)
	switch event.Type {
	case controlruntime.EventRunCancelled:
		return terminalPromptResult("cancelled", result), nil
	case controlruntime.EventRunDone:
		if summaryReason == "step_limit" || summaryReason == "call_budget" {
			return terminalPromptResult("max_turn_requests", result), nil
		}
		return terminalPromptResult("end_turn", result), nil
	}
	// Only isolated admission limits carry call_budget. A concurrent
	// runner or persistence failure must remain an RPC error.
	if result.StopReason == "call_budget" {
		return terminalPromptResult("max_turn_requests", result), nil
	}
	if result.Error == "" {
		result.Error = "prompt failed"
	}
	failure := rpcError(-32603, "%s", result.Error)
	if result.EvidenceIncomplete {
		failure.Data = map[string]any{"nekocode/evidence_incomplete": true}
	}
	return nil, failure
}

// admitPrompt runs under sessionMu. The previous selection and its transport
// configuration remain authoritative until the runtime admits the input.
func (s *server) admitPrompt(ctx context.Context, request promptRequest) (id controlruntime.RunID, failure *wireError) {
	input, images, failure := promptContent(request.Prompt, request.SessionID)
	if failure != nil {
		return "", failure
	}
	defer func() {
		if id == "" {
			discardPromptImages(images)
		}
	}()
	if ctx.Err() != nil {
		return "", nil
	}
	previous, previousMCP := s.backend.CurrentSessionID(), s.activeMCPSession
	if previous != request.SessionID {
		s.rememberSessionConfig(previous)
		if err := s.backend.ResumeSession(request.SessionID); err != nil {
			return "", s.sessionChangeFailure(previous, "activate session", err)
		}
		s.configPending = true
	}
	defer func() {
		if id != "" {
			return
		}
		if previous == request.SessionID && s.activeMCPSession == previousMCP {
			return
		}
		err := s.restoreSessionBinding(ctx, previous, previousMCP, false)
		if err != nil {
			failure = backendError("roll back prompt admission", errors.Join(wireFailure(failure), err))
		}
	}()
	if failure := s.ensureSessionConfig(request.SessionID); failure != nil {
		return "", failure
	}
	if err := s.activateSessionMCP(ctx, request.SessionID); err != nil {
		if errors.Is(err, context.Canceled) {
			return "", nil
		}
		return "", backendError("activate session MCP servers", err)
	}
	if ctx.Err() != nil {
		return "", nil
	}
	id, err := s.backend.StartRun(ctx, controlruntime.Input{
		Source: controlruntime.SourceRef{Kind: "acp"}, Text: input, Images: images,
	})
	if errors.Is(err, context.Canceled) {
		return "", nil
	}
	if err == nil && id == "" {
		err = errors.New("runtime did not return a run ID")
	}
	if err != nil {
		return "", backendError("start prompt", err)
	}
	return id, nil
}

func terminalPromptResult(reason string, result controlruntime.RunResult) map[string]any {
	response := map[string]any{"stopReason": reason}
	if result.EvidenceIncomplete {
		response["_meta"] = map[string]any{"nekocode/evidence_incomplete": true}
	}
	return response
}

// Cancellation is asynchronous; configuration mutations require lifecycle completion.
func (s *server) cancelAndWait(ctx context.Context, id controlruntime.RunID) error {
	cancelErr := s.backend.CancelRun(ctx, id)
	waitErr := s.backend.WaitRun(ctx, id)
	return errors.Join(cancelErr, waitErr)
}

func wireFailure(err *wireError) error {
	if err == nil {
		return nil
	}
	return errors.New(err.Message)
}
