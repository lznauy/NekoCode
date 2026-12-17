package core

import (
	"bytes"
	"encoding/json"
	"fmt"

	"nekocode/agent/mode"
	"nekocode/protocol"
)

type payloadCodec struct {
	decode   func(json.RawMessage) (any, error)
	validate func(Event) error
}

func codec[T any]() payloadCodec {
	return checkedCodec[T](nil)
}

func checkedCodec[T any](check func(T) error) payloadCodec {
	return payloadCodec{
		decode: func(data json.RawMessage) (any, error) {
			var value T
			if err := json.Unmarshal(data, &value); err != nil {
				return nil, err
			}
			return value, nil
		},
		validate: func(event Event) error {
			value, ok := event.Payload.(T)
			if !ok {
				return fmt.Errorf("event %s has invalid payload type %T", event.Type, event.Payload)
			}
			if check != nil {
				return check(value)
			}
			return nil
		},
	}
}

// Payload-free events use ordinary JSON decoding, then reject any non-null value.
var noPayload = payloadCodec{validate: func(event Event) error {
	if event.Payload != nil {
		return fmt.Errorf("event %s does not accept a payload", event.Type)
	}
	return nil
}}

func validateCompaction(value protocol.CompactionEvent) error {
	if !value.Status.Valid() || !value.Trigger.Valid() {
		return fmt.Errorf("invalid compaction event status %q or trigger %q", value.Status, value.Trigger)
	}
	return nil
}

// This table is the single mapping between event kinds and typed payloads.
// Recording replay and transport validation must not maintain separate maps.
var payloadCodecs = map[EventType]payloadCodec{
	EventRunStarted:             noPayload,
	EventAssistantReset:         noPayload,
	EventInteractionModeChanged: codec[mode.ID](),
	EventInputAccepted:          codec[MessagePayload](),
	EventSystemMessage:          codec[MessagePayload](),
	EventAssistantMessage:       codec[MessagePayload](),
	EventAssistantDelta:         codec[DeltaPayload](),
	EventReasoningDelta:         codec[DeltaPayload](),
	EventPhaseChanged:           codec[PhasePayload](),
	EventCompaction:             checkedCodec(validateCompaction),
	EventToolStarted:            codec[ToolPayload](),
	EventToolBlocked:            codec[ToolPayload](),
	EventToolPreview:            codec[ToolPayload](),
	EventToolCompleted:          codec[ToolPayload](),
	EventSubAgentStarted:        codec[SubAgentPayload](),
	EventSubAgentUpdated:        codec[SubAgentPayload](),
	EventSubAgentEnded:          codec[SubAgentPayload](),
	EventSubAgentOutput:         codec[protocol.SubAgentOutput](),
	EventTodosUpdated:           codec[[]protocol.TodoItem](),
	EventInteractionQueue:       codec[InteractionQueuePayload](),
	EventApprovalRequested:      codec[ApprovalView](),
	EventApprovalResolved:       codec[ApprovalView](),
	EventQuestionRequested:      codec[QuestionView](),
	EventQuestionResolved:       codec[QuestionView](),
	EventRunSummary:             codec[protocol.RunSummary](),
	EventRunDone:                codec[RunResult](),
	EventRunFailed:              codec[RunResult](),
	EventRunCancelled:           codec[RunResult](),
	EventSessionChanged:         codec[SessionPayload](),
	EventConnectorStatus:        codec[ConnectorStatusPayload](),
	EventMetricsUpdated:         codec[protocol.Metrics](),
	EventContextUpdated:         codec[protocol.ContextSnapshot](),
}

// ValidateEventPayload rejects malformed known payloads without including their
// possibly sensitive contents in errors. Unknown event kinds remain extensible.
func ValidateEventPayload(event Event) error {
	if codec, known := payloadCodecs[event.Type]; known {
		return codec.validate(event)
	}
	return nil
}

// DecodeEventPayload restores a typed payload. Missing payloads remain nil;
// known payload-bearing events preserve their typed zero value for JSON null.
func DecodeEventPayload(typ EventType, data json.RawMessage) (any, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, nil
	}
	var value any
	var err error
	if codec := payloadCodecs[typ]; codec.decode != nil {
		value, err = codec.decode(data)
	} else {
		err = json.Unmarshal(data, &value)
	}
	if err != nil {
		return nil, fmt.Errorf("decode %s payload: %w", typ, err)
	}
	if err := ValidateEventPayload(Event{Type: typ, Payload: value}); err != nil {
		return nil, err
	}
	return value, nil
}
