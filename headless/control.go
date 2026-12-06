package headless

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"nekocode/protocol"
	rt "nekocode/runtime"
	"nekocode/util/modelbudget"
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
		if s.initialized || len(s.seen) != 0 || s.active != nil || len(s.queue) != 0 {
			return s.respond(f.RequestID, nil, errors.New("initialize must occur once, before user messages"))
		}
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(f.Request, &fields)
		if raw, ok := fields["protocol_version"]; ok {
			var version string
			if json.Unmarshal(raw, &version) != nil || version != ProtocolVersion {
				return s.respond(f.RequestID, nil, fmt.Errorf("unsupported protocol_version; expected %s", ProtocolVersion))
			}
		}
		for key := range fields {
			switch key {
			case "subtype", "protocol_version", "parallel_step_sharing", "model_call_budget", "external_token_limit":
			default:
				return s.respond(f.RequestID, nil, fmt.Errorf("unsupported initialize option %q", key))
			}
		}
		shareSteps := false
		if raw, ok := fields["parallel_step_sharing"]; ok {
			if string(raw) == "null" || json.Unmarshal(raw, &shareSteps) != nil {
				return s.respond(f.RequestID, nil, errors.New("parallel_step_sharing must be a boolean"))
			}
			if shareSteps && fields["model_call_budget"] == nil {
				return s.respond(f.RequestID, nil, errors.New("parallel_step_sharing requires model_call_budget"))
			}
		}
		var externalTokens int64
		if raw, ok := fields["external_token_limit"]; ok {
			if fields["model_call_budget"] == nil || json.Unmarshal(raw, &externalTokens) != nil || externalTokens < 1 {
				return s.respond(f.RequestID, nil, errors.New("external_token_limit requires a positive integer and model_call_budget"))
			}
		}
		if raw, ok := fields["model_call_budget"]; ok {
			var limit int
			if json.Unmarshal(raw, &limit) != nil {
				return s.respond(f.RequestID, nil, errors.New("model_call_budget must be an integer"))
			}
			budget, err := modelbudget.NewWithLimits(limit, shareSteps, externalTokens)
			if err != nil {
				return s.respond(f.RequestID, nil, err)
			}
			s.callBudget = budget
		}
		s.initialized = true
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
			var err error
			cancelled, err = s.cancelQueuedTurns(ctx)
			if err != nil {
				return s.respond(f.RequestID, nil, err)
			}
		}
		queued := []string{}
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
