package taskpanel

import (
	"encoding/json"
	"slices"

	"nekocode/client/tui/components/processing"
	"nekocode/client/tui/internal/transcript"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
)

func taskProcessingText(records []controlruntime.SubagentRecord, live *taskLiveMessage) (output, thinking string) {
	for _, record := range records {
		if record.ContextOnly || record.Role != "assistant" {
			continue
		}
		if text := processing.DisplayText(record.Content); text != "" {
			output = text
		}
		if text := processing.DisplayText(record.Reasoning); text != "" {
			thinking = text
		}
	}
	if live != nil {
		// Compact task details have no separate intermediate messages. Keep
		// the last output during tool-only turns and the next stream's reset.
		if text := processing.DisplayText(live.text.String()); text != "" {
			output = text
		}
		if text := processing.DisplayText(live.reasoning.String()); text != "" {
			thinking = text
		}
	}
	return
}

func taskProcessingTodos(indexed transcript.Tools) ([]controlruntime.TodoItem, string) {
	for _, id := range slices.Backward(indexed.Order) {
		tool := indexed.ByID[id]
		if tool.Result == nil || tool.Result.IsError {
			continue
		}
		if protocol.IsTodoTool(tool.Call.Name) {
			// A partial update reports totals but only lists changed steps.
			return nil, tool.Result.Content
		}
		if tool.Call.Name == protocol.LegacyTodoWriteTool {
			var args struct {
				Todos []controlruntime.TodoItem `json:"todos"`
			}
			if json.Unmarshal([]byte(tool.Call.Arguments), &args) == nil && args.Todos != nil {
				return args.Todos, ""
			}
		}
	}
	return nil, ""
}

// processingToolCalls supplies the same ordered calls to the status card and
// the activity list. Persisted arguments take precedence over live previews.
func (d *taskDetail) processingToolCalls(indexed transcript.Tools) []controlruntime.SubagentToolCall {
	calls := make([]controlruntime.SubagentToolCall, 0, len(indexed.Order)+len(d.liveOrder))
	for _, id := range indexed.Order {
		calls = append(calls, *indexed.ByID[id].Call)
	}
	for _, id := range d.liveOrder {
		if id == "" || indexed.ByID[id].Call != nil {
			continue
		}
		if live, ok := d.tools[id]; ok && live.call.Name != protocol.SubmitResultTool {
			calls = append(calls, live.call)
		}
	}
	return calls
}
