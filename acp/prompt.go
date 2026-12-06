package acp

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	controlruntime "nekocode/runtime"
)

func (s *server) prompt(ctx context.Context, params json.RawMessage) (response any, failure *wireError) {
	var request promptRequest
	if err := json.Unmarshal(params, &request); err != nil || request.SessionID == "" {
		return nil, rpcError(-32602, "invalid session/prompt params")
	}
	s.sessionMu.Lock()
	if !s.verifySession(request.SessionID) {
		s.sessionMu.Unlock()
		return nil, rpcError(-32602, "unknown session %q", request.SessionID)
	}

	turnCtx, cancelTurn := context.WithCancel(ctx)
	turn := &activeTurn{cancel: cancelTurn}
	if s.hasActiveTurn() {
		s.sessionMu.Unlock()
		cancelTurn()
		return nil, rpcError(-32000, "another prompt is already running")
	}
	s.mu.Lock()
	s.active[request.SessionID] = turn
	s.mu.Unlock()
	var startedRun controlruntime.RunID
	settled := false
	defer func() {
		cancelTurn()
		if startedRun != "" && !settled {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if err := s.cancelAndWait(ctx, startedRun); err != nil {
				s.mu.Lock()
				turn.awaitingSettlement = true
				s.mu.Unlock()
				failure = backendError("settle prompt", errors.Join(err, wireFailure(failure)))
				response = nil
				return
			}
		}
		s.mu.Lock()
		delete(s.active, request.SessionID)
		s.mu.Unlock()
	}()

	eventCtx, cancelEvents := context.WithCancel(ctx)
	defer cancelEvents()
	events, err := s.backend.Events(eventCtx, controlruntime.EventFilter{Reliable: true})
	if err == nil && events == nil {
		err = errors.New("runtime event stream unavailable")
	}
	if err != nil {
		s.sessionMu.Unlock()
		return nil, backendError("subscribe to run", err)
	}
	runID, admissionErr := s.admitPrompt(turnCtx, request)
	if runID == "" {
		s.sessionMu.Unlock()
		if admissionErr != nil {
			return nil, admissionErr
		}
		if errors.Is(turnCtx.Err(), context.DeadlineExceeded) {
			return nil, backendError("start prompt", turnCtx.Err())
		}
		return map[string]any{"stopReason": "cancelled"}, nil
	}
	startedRun = runID
	s.mu.Lock()
	turn.runID = runID
	cancelled := turn.cancelled
	s.mu.Unlock()
	if cancelled {
		cancelCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		err := s.backend.CancelRun(cancelCtx, runID)
		cancel()
		if err != nil {
			s.sessionMu.Unlock()
			return nil, backendError("cancel prompt", err)
		}
	}
	s.sessionMu.Unlock()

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
			if event.RunID != runID {
				continue
			}
			if err := controlruntime.ValidateEventPayload(event); err != nil {
				return nil, backendError("invalid runtime event", err)
			}
			if err := updatesForTurn.projectToolIdentity(&event); err != nil {
				if view, ok := event.Payload.(controlruntime.ApprovalView); ok {
					if err := s.backend.DecideApproval(ctx, view.ID, controlruntime.ApprovalDecision{Cancelled: true}); err != nil {
						return nil, backendError("cancel uncorrelated approval", err)
					}
				}
				if err := s.notifySession(ctx, request.SessionID, textChunk("agent_message_chunk", err.Error())); err != nil {
					return nil, backendError("send session update", err)
				}
				continue
			}
			if updates, ok := updatesForTurn.update(event); ok {
				for _, update := range updates {
					if err := s.notifySession(ctx, request.SessionID, update); err != nil {
						return nil, backendError("send session update", err)
					}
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
					permissionRPCs.Go(func() { s.handlePermission(permissionCtx, request.SessionID, view) })
				}
			case controlruntime.EventApprovalResolved:
				view := event.Payload.(controlruntime.ApprovalView)
				if cancel := pending[view.ID]; cancel != nil {
					cancel()
					delete(pending, view.ID)
				}
			case controlruntime.EventQuestionRequested:
				view, ok := event.Payload.(controlruntime.QuestionView)
				if ok {
					_ = s.backend.AnswerQuestion(ctx, view.ID, controlruntime.QuestionReply{Rejected: true})
				}
			case controlruntime.EventRunDone, controlruntime.EventRunCancelled, controlruntime.EventRunFailed:
				if err := s.backend.WaitRun(ctx, runID); err != nil {
					return nil, backendError("settle prompt", err)
				}
				settled = true
				result, _ := event.Payload.(controlruntime.RunResult)
				if event.Type == controlruntime.EventRunDone {
					if summaryReason == "step_limit" || summaryReason == "call_budget" {
						return terminalPromptResult("max_turn_requests", result), nil
					}
					return terminalPromptResult("end_turn", result), nil
				}
				if event.Type == controlruntime.EventRunCancelled {
					return terminalPromptResult("cancelled", result), nil
				}
				// The runtime only sets call_budget for an isolated admission
				// limit. A simultaneous persistence/runner failure remains an RPC error.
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
		}
	}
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
		if err := s.backend.ResumeSession(request.SessionID); err != nil {
			return "", s.sessionChangeFailure(previous, "activate session", err)
		}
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
	if err := s.applySessionConfig(request.SessionID); err != nil {
		return "", backendError("apply session config", err)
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
