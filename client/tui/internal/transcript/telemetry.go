package transcript

import (
	"nekocode/client/tui/components/message"
	controlruntime "nekocode/runtime"
)

func WithTurnTelemetry(history []message.ChatMessage, telemetry *controlruntime.MetricsSnapshot) []message.ChatMessage {
	if telemetry == nil {
		return history
	}
	for i := len(history) - 1; i >= 0; i-- {
		// An empty latest turn must not donate its usage to an older answer.
		if history[i].Role == "user" {
			break
		}
		if history[i].Role == "assistant" {
			history[i].Telemetry = telemetry
			return history
		}
	}
	return append(history, message.ChatMessage{Role: "telemetry", Telemetry: telemetry})
}
