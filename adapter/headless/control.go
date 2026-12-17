package headless

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	modelbudget "nekocode/agent/budget"
	"nekocode/protocol"
	rt "nekocode/runtime"
)

func errorFields(err error) map[string]any {
	fields := map[string]any{"error": err.Error()}
	var sessionErr *protocol.SessionError
	var runtimeErr *rt.ProtocolError
	switch {
	case errors.As(err, &sessionErr):
		fields["error_code"] = sessionErr.Code
	case errors.As(err, &runtimeErr):
		fields["error_code"] = runtimeErr.Code
	}
	return fields
}

func (s *server) respond(id string, body any, err error) error {
	response := map[string]any{"subtype": "success", "request_id": id, "response": body}
	if err != nil {
		response = errorFields(err)
		response["subtype"], response["request_id"] = "error", id
	}
	envelope := map[string]any{"type": "control_response", "response": response}
	data, marshalErr := json.Marshal(envelope)
	if marshalErr != nil || len(data) >= maxFrameSize {
		return s.conn.send(map[string]any{"type": "control_response", "response": map[string]any{
			"subtype": "error", "request_id": id,
			"error": "response exceeds frame limit or cannot be encoded; request a smaller page",
		}})
	}
	return s.conn.sendEncoded(data)
}

func (s *server) control(ctx context.Context, f frame) error {
	if f.RequestID == "" {
		return errors.New("control_request requires request_id")
	}
	var request struct {
		Subtype      string `json:"subtype"`
		CancelQueued bool   `json:"cancel_queued"`
	}
	if json.Unmarshal(f.Request, &request) != nil {
		return s.respond(f.RequestID, nil, errors.New("invalid control request"))
	}
	switch request.Subtype {
	case "initialize":
		if err := s.initialize(f.Request); err != nil {
			return s.respond(f.RequestID, nil, err)
		}
		info := s.metadata(ctx)
		return s.respond(f.RequestID, map[string]any{"protocol_version": ProtocolVersion, "capabilities": info["capabilities"], "server": info}, nil)
	case "interrupt":
		cancelled := []string{}
		result, err := s.cancelCurrentTurn(ctx, request.CancelQueued)
		if err != nil {
			return s.respond(f.RequestID, nil, err)
		}
		if result.RunID != "" {
			if err := s.rejectRunPending(ctx, result.RunID); err != nil {
				return err
			}
		}
		if request.CancelQueued {
			cancelled, err = s.cancelQueuedTurns(ctx)
			if err != nil {
				return s.respond(f.RequestID, nil, err)
			}
		}
		queued := make([]string, 0, len(s.pendingTurns)+len(s.queue))
		for _, turn := range s.pendingTurns {
			queued = append(queued, turn.input.id)
		}
		for _, input := range s.queue {
			queued = append(queued, input.id)
		}
		return s.respond(f.RequestID, map[string]any{"queued_message_uuids": queued, "cancelled_message_uuids": cancelled}, nil)
	default:
		return s.manage(ctx, f, request.Subtype)
	}
}

// Validate the entire request before publishing any limits. A rejected
// initialize can be corrected and retried on the same connection.
func (s *server) initialize(request json.RawMessage) error {
	if s.initialized || len(s.seen) != 0 || s.active != nil || len(s.pendingTurns) != 0 || len(s.queue) != 0 {
		return errors.New("initialize must occur once, before user messages")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(request, &fields); err != nil {
		return errors.New("invalid control request")
	}
	// Consuming the known fields also defines the exact, case-sensitive allowlist.
	take := func(key string) json.RawMessage {
		raw := fields[key]
		delete(fields, key)
		return raw
	}
	delete(fields, "subtype")
	if raw := take("protocol_version"); raw != nil {
		var version string
		if json.Unmarshal(raw, &version) != nil || version != ProtocolVersion {
			return fmt.Errorf("unsupported protocol_version; expected %s", ProtocolVersion)
		}
	}
	sharing, calls := take("parallel_step_sharing"), take("model_call_budget")
	run, external := take("run_token_limit"), take("external_token_limit")
	for key := range fields {
		return fmt.Errorf("unsupported initialize option %q", key)
	}

	var shareSteps bool
	if sharing != nil {
		if string(sharing) == "null" || json.Unmarshal(sharing, &shareSteps) != nil {
			return errors.New("parallel_step_sharing must be a boolean")
		}
		if shareSteps && calls == nil {
			return errors.New("parallel_step_sharing requires model_call_budget")
		}
	}
	var runTokens, externalTokens int64
	if run != nil && (json.Unmarshal(run, &runTokens) != nil || runTokens < 1) {
		return errors.New("run_token_limit requires a positive integer")
	}
	if external != nil && (calls == nil || json.Unmarshal(external, &externalTokens) != nil || externalTokens < 1) {
		return errors.New("external_token_limit requires a positive integer and model_call_budget")
	}
	if calls != nil {
		var limit int
		if json.Unmarshal(calls, &limit) != nil {
			return errors.New("model_call_budget must be an integer")
		}
		budget, err := modelbudget.NewWithLimits(limit, shareSteps, externalTokens)
		if err != nil {
			return err
		}
		s.callBudget = budget
	}
	s.runTokenLimit, s.initialized = runTokens, true
	return nil
}
