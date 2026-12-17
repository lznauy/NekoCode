package agent

import (
	"encoding/json"
	"strings"
	"unicode/utf8"
)

func (a *Agent) deliveryText(text string) string {
	if a.run.recovery.format != JSONAnswer {
		return text
	}
	normalized := unwrapJSON(text)
	if normalized != text && a.stream.ResetText != nil {
		a.stream.discardText()
		a.stream.emitText(normalized)
	}
	return normalized
}

// DeliveryOptions lets Go hosts express intent without synthesizing user text.
// Zero values preserve the model response and start a normal turn. JSONAnswer only unwraps
// an already valid JSON payload. It never fabricates or repairs an answer.
type DeliveryOptions struct {
	Format   AnswerFormat
	Recovery RecoveryMode
}
type AnswerFormat string

const (
	JSONAnswer     AnswerFormat = "json"
	VerbatimAnswer AnswerFormat = "verbatim"
)

func unwrapJSON(text string) string {
	trimmed := strings.TrimSpace(text)
	header, body, ok := strings.Cut(trimmed, "\n")
	if !ok {
		return text
	}
	var payload string
	switch header = strings.TrimSpace(header); {
	case header == ".":
		// Some providers emit a placeholder line before the final container.
		payload = strings.TrimSpace(body)
		if !strings.HasPrefix(payload, "[") && !strings.HasPrefix(payload, "{") {
			return text
		}
	case (header == "```" || strings.EqualFold(header, "```json")) && strings.HasSuffix(body, "\n```"):
		payload = strings.TrimSpace(strings.TrimSuffix(body, "\n```"))
	default:
		return text
	}
	if !utf8.ValidString(payload) || !json.Valid([]byte(payload)) {
		return text
	}
	return payload
}
