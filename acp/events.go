package acp

import (
	"encoding/json"
	"fmt"
	"strings"

	controlruntime "nekocode/runtime"
)

// ACP text chunks are append-only. Speculative deltas cannot be forwarded:
// retries may reset them, and ACP has no corresponding retraction operation.
// Canonical messages preserve tool preambles; the terminal result covers
// runners that return text without emitting canonical message events.
type turnUpdates struct {
	lastMessage string
	activeCalls map[[2]string]liveCall
	nextCall    int
}

type liveCall struct {
	id      string
	started bool
}

// ACP IDs identify invocations, while a provider call ID only identifies a
// tool within its model batch. Keep the association until the invocation ends.
func (t *turnUpdates) projectToolIdentity(event *controlruntime.Event) error {
	var raw, owner string
	switch p := event.Payload.(type) {
	case controlruntime.ToolPayload:
		raw, owner = p.CallID, p.SubAgentID
	case controlruntime.ApprovalView:
		if event.Type != controlruntime.EventApprovalRequested {
			return nil
		}
		raw, owner = p.CallID, p.SubAgentID
	default:
		return nil
	}
	if raw == "" {
		return fmt.Errorf("runtime %s is missing its tool call ID", event.Type)
	}
	key := [2]string{owner, raw}
	call, open := t.activeCalls[key]
	switch event.Type {
	case controlruntime.EventToolStarted, controlruntime.EventToolBlocked:
		if call.started {
			return fmt.Errorf("tool call %q is already active for task %q", raw, owner)
		}
		call.started = true
	case controlruntime.EventApprovalRequested:
		// A standalone runtime approval can be the first event for a call.
	default:
		if !open {
			return fmt.Errorf("tool call %q has no active invocation for task %q", raw, owner)
		}
	}
	if !open {
		t.nextCall++
		call.id = fmt.Sprintf("live:%s:%d", event.RunID, t.nextCall)
		if t.activeCalls == nil {
			t.activeCalls = make(map[[2]string]liveCall)
		}
	}
	t.activeCalls[key] = call
	switch p := event.Payload.(type) {
	case controlruntime.ToolPayload:
		p.CallID = call.id
		event.Payload = p
	case controlruntime.ApprovalView:
		p.CallID = call.id
		event.Payload = p
	}
	if event.Type == controlruntime.EventToolCompleted || event.Type == controlruntime.EventToolBlocked {
		delete(t.activeCalls, key)
	}
	return nil
}

func (t *turnUpdates) update(event controlruntime.Event) ([]map[string]any, bool) {
	switch event.Type {
	case controlruntime.EventAssistantDelta, controlruntime.EventAssistantReset:
		return nil, false
	case controlruntime.EventAssistantMessage:
		payload, ok := event.Payload.(controlruntime.MessagePayload)
		if !ok {
			return nil, false
		}
		t.lastMessage = payload.Content
		return assistantText(payload.Content)
	case controlruntime.EventRunDone, controlruntime.EventRunFailed:
		result, ok := event.Payload.(controlruntime.RunResult)
		if !ok || (event.Type == controlruntime.EventRunFailed && result.StopReason != "call_budget") || result.Output == t.lastMessage {
			return nil, false
		}
		return assistantText(result.Output)
	default:
		return eventUpdate(event)
	}
}

func textChunk(kind, text string) map[string]any {
	return map[string]any{"sessionUpdate": kind, "content": map[string]any{"type": "text", "text": text}}
}

func assistantText(text string) ([]map[string]any, bool) {
	if text == "" {
		return nil, false
	}
	return []map[string]any{textChunk("agent_message_chunk", text)}, true
}

func eventUpdate(event controlruntime.Event) ([]map[string]any, bool) {
	switch event.Type {
	case controlruntime.EventSystemMessage:
		payload, ok := event.Payload.(controlruntime.MessagePayload)
		if !ok || payload.Content == "" {
			return nil, false
		}
		return assistantText(payload.Content)
	case controlruntime.EventReasoningDelta:
		payload, ok := event.Payload.(controlruntime.DeltaPayload)
		if !ok || payload.Delta == "" {
			return nil, false
		}
		return []map[string]any{textChunk("agent_thought_chunk", payload.Delta)}, true
	case controlruntime.EventToolStarted, controlruntime.EventToolPreview, controlruntime.EventToolCompleted, controlruntime.EventToolBlocked:
		p, ok := event.Payload.(controlruntime.ToolPayload)
		if !ok {
			return nil, false
		}
		if event.Type == controlruntime.EventToolStarted {
			return []map[string]any{toolCall(p.CallID, p.ToolName, p.DisplayArguments(), "pending")}, true
		}
		status, output := "completed", p.Output
		if event.Type == controlruntime.EventToolPreview {
			status, output = "in_progress", p.Preview
		} else if event.Type == controlruntime.EventToolBlocked || p.IsError {
			status = "failed"
		}
		update := toolUpdateByID(p.CallID, status, output)
		if event.Type == controlruntime.EventToolCompleted && p.Evidence.Schema != 0 {
			update["_meta"] = map[string]any{"nekocode/evidence": p.Evidence}
		}
		if p.NonExecution.Schema != 0 {
			update["_meta"] = map[string]any{"nekocode/non_execution": p.NonExecution}
		}
		if event.Type == controlruntime.EventToolBlocked {
			return []map[string]any{toolCall(p.CallID, p.ToolName, p.DisplayArguments(), "pending"), update}, true
		}
		return []map[string]any{update}, true
	case controlruntime.EventTodosUpdated:
		items, ok := event.Payload.([]controlruntime.TodoItem)
		if !ok {
			return nil, false
		}
		entries := make([]map[string]any, 0, len(items))
		for _, item := range items {
			entries = append(entries, map[string]any{
				"content": item.Content, "priority": "medium", "status": planStatus(item.Status),
			})
		}
		return []map[string]any{{"sessionUpdate": "plan", "entries": entries}}, true
	case controlruntime.EventMetricsUpdated:
		metrics, ok := event.Payload.(controlruntime.MetricsSnapshot)
		if !ok {
			return nil, false
		}
		if update := usageUpdate(metrics); update != nil {
			return []map[string]any{update}, true
		}
		return nil, false
	default:
		return nil, false
	}
}

// usageUpdate renders the context occupancy as an ACP usage_update. Empty
// snapshots (no usage yet) yield nil so callers can skip them.
func usageUpdate(metrics controlruntime.MetricsSnapshot) map[string]any {
	if metrics.ContextTokens == 0 && metrics.ContextBudget == 0 {
		return nil
	}
	return map[string]any{
		"sessionUpdate": "usage_update",
		"used":          metrics.ContextTokens,
		"size":          metrics.ContextBudget,
	}
}

func toolCall(callID, name, args, status string) map[string]any {
	title := name
	if title == "" {
		title = "Tool call"
	}
	return map[string]any{"sessionUpdate": "tool_call", "toolCallId": callID, "title": title, "kind": toolKind(name), "status": status, "rawInput": rawValue(args)}
}

func toolUpdateByID(callID, status, output string) map[string]any {
	update := map[string]any{
		"sessionUpdate": "tool_call_update",
		"toolCallId":    callID,
		"status":        status,
	}
	if output != "" {
		update["content"] = []any{map[string]any{
			"type": "content", "content": map[string]any{"type": "text", "text": output},
		}}
		update["rawOutput"] = output
	}
	return update
}

func toolKind(name string) string {
	name = strings.ToLower(name)
	switch {
	case strings.Contains(name, "read"), strings.Contains(name, "list"), strings.Contains(name, "glob"):
		return "read"
	case strings.Contains(name, "write"), strings.Contains(name, "edit"), strings.Contains(name, "patch"):
		return "edit"
	case strings.Contains(name, "delete"), strings.Contains(name, "remove"):
		return "delete"
	case strings.Contains(name, "search"), strings.Contains(name, "grep"):
		return "search"
	case strings.Contains(name, "fetch"), strings.Contains(name, "web"):
		return "fetch"
	case strings.Contains(name, "shell"), strings.Contains(name, "exec"), strings.Contains(name, "bash"):
		return "execute"
	case strings.Contains(name, "think"), strings.Contains(name, "plan"), strings.Contains(name, "todo"):
		return "think"
	default:
		return "other"
	}
}

func rawValue(value string) any {
	if value == "" {
		return nil
	}
	raw := json.RawMessage(value)
	if json.Valid(raw) {
		return raw
	}
	return value
}

func planStatus(status string) string {
	switch status {
	case "completed":
		return "completed"
	case "in_progress":
		return "in_progress"
	default:
		return "pending"
	}
}
