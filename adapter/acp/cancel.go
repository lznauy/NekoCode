package acp

import (
	"context"
	"encoding/json"
)

func (s *server) cancel(ctx context.Context, params json.RawMessage) *wireError {
	var request struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(params, &request); err != nil || request.SessionID == "" {
		return rpcError(-32602, "invalid session/cancel params")
	}
	s.mu.Lock()
	turn := s.active
	if turn == nil || turn.sessionID != request.SessionID {
		s.mu.Unlock()
		return nil
	}
	turn.cancel()
	runID := turn.runID
	s.mu.Unlock()
	if runID == "" {
		return nil
	}
	if err := s.backend.CancelRun(ctx, runID); err != nil {
		return backendError("cancel prompt", err)
	}
	return nil
}
