package acp

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"nekocode/internal/secrets"
)

const (
	sideMethod       = "_session/side_question"
	cancelSideMethod = "_session/cancel_side_question"
)

type sideBackend interface {
	PrepareSideQuestion(sessionID, question string) (func(context.Context) (string, error), error)
}

type activeSide struct {
	sessionID, questionID string
	cancel                context.CancelFunc
}

type sideParams struct {
	SessionID  string `json:"sessionId"`
	QuestionID string `json:"questionId"`
	Question   string `json:"question"`
	Text       string `json:"text"`
}

// sessionMu protects the snapshot boundary and side ownership. No model I/O
// runs under it, and this request never enters active or the event stream.
func (s *server) sideQuestion(ctx context.Context, method string, params json.RawMessage, registered func()) (any, *wireError) {
	backend, ok := s.backend.(sideBackend)
	if !ok {
		return nil, rpcError(-32601, "side questions unavailable")
	}
	var p sideParams
	if json.Unmarshal(params, &p) != nil || strings.TrimSpace(p.SessionID) == "" || len(p.QuestionID) > 128 {
		return nil, rpcError(-32602, "invalid side question params")
	}
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	if method == cancelSideMethod {
		if strings.TrimSpace(p.QuestionID) == "" {
			return nil, rpcError(-32602, "questionId required for cancellation")
		}
		match := s.side != nil && s.side.sessionID == p.SessionID && s.side.questionID == p.QuestionID
		if match {
			s.side.cancel()
		}
		return map[string]bool{"cancelled": match}, nil
	}
	if p.Question == "" {
		p.Question = p.Text
	}
	q := strings.TrimSpace(p.Question)
	if q == "" || len(q) > 4096 || s.backend.CurrentSessionID() != p.SessionID {
		return nil, rpcError(-32602, "expected current session and a question of 1–4096 bytes")
	}
	if s.side != nil {
		return nil, rpcError(-32000, "another side question is running")
	}
	if failure := s.ensureSessionConfig(p.SessionID); failure != nil {
		return nil, failure
	}
	ask, err := backend.PrepareSideQuestion(p.SessionID, q)
	if err != nil {
		return nil, rpcError(-32000, "cannot prepare side question: %s", secrets.Redact(err.Error()))
	}
	sideCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	s.side = &activeSide{p.SessionID, p.QuestionID, cancel}
	s.sessionMu.Unlock()
	registered()
	answer, err := ask(sideCtx)
	s.sessionMu.Lock()
	s.side = nil
	if sideCtx.Err() == context.DeadlineExceeded {
		return nil, rpcError(-32000, "side question timed out")
	}
	if sideCtx.Err() != nil || s.backend.CurrentSessionID() != p.SessionID {
		return nil, rpcError(-32800, "side question cancelled")
	}
	if err != nil {
		return nil, rpcError(-32603, "side question failed: %s", secrets.Redact(err.Error()))
	}
	return map[string]string{"answer": secrets.Redact(answer)}, nil
}

// Called with sessionMu held after a possible activation or rollback.
func (s *server) cancelStaleSide() {
	if s.side != nil && s.side.sessionID != s.backend.CurrentSessionID() {
		s.side.cancel()
	}
}
