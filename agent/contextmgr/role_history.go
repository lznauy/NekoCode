package contextmgr

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"unicode/utf8"

	"nekocode/protocol"
	"nekocode/provider/types"
)

const (
	// Keep projected role history bounded to at most 256 KiB (~64K tokens)
	// and at most 64 recent historical_tool receipts so a role-revision switch
	// on a long transcript does not flood the active context with thousands of
	// ancient tool stubs. Full receipts remain durable in transcript.jsonl and
	// inspectable via context_refs.
	maxRoleHistoryBytes     = 256 << 10
	maxRoleHistoryToolFacts = 64
)

// RoleHistory consumes the canonical transcript in order. It keeps a bounded
// working window, never raw tool output, reasoning, or the previous archive.
type RoleHistory struct {
	limit, size, sequence int
	messages              []types.Message
	toolFactIdx           []int
	batch                 types.MessageActor
	calls                 []types.ToolCall
	callSequence          int
	receipts              map[string]bool
}

func NewRoleHistory(window int) *RoleHistory {
	return &RoleHistory{limit: max(2048, min(window/4, maxRoleHistoryBytes))}
}

// ConversationExcerpt uses the same disclosure rules as a role handoff for
// exact lookups of public dialogue outside the retained working window.
func ConversationExcerpt(msg types.Message, seq int) string {
	h := &RoleHistory{limit: 16 << 10}
	h.sequence = seq - 1
	if err := h.AddForRole(msg, types.RoleIdentity{}); err != nil || len(h.messages) == 0 {
		return ""
	}
	return h.messages[0].Content
}

func (h *RoleHistory) append(msg types.Message) {
	h.appendWithKind(msg, "")
}

func (h *RoleHistory) appendWithKind(msg types.Message, kind string) {
	h.size += len(msg.Content) + 64
	h.messages = append(h.messages, msg)
	if kind == "historical_tool" {
		h.toolFactIdx = append(h.toolFactIdx, len(h.messages)-1)
		for len(h.toolFactIdx) > maxRoleHistoryToolFacts {
			h.removeAt(h.toolFactIdx[0])
		}
	}
	for h.size > h.limit && len(h.messages) > 1 {
		// Evict the oldest historical_tool receipt before dropping public user
		// turns or assistant statements so dialogue survives long tool runs.
		if len(h.toolFactIdx) > 0 {
			h.removeAt(h.toolFactIdx[0])
			continue
		}
		h.removeAt(0)
	}
}

func (h *RoleHistory) removeAt(idx int) {
	if idx < 0 || idx >= len(h.messages) {
		return
	}
	h.size -= len(h.messages[idx].Content) + 64
	h.messages = slices.Delete(h.messages, idx, idx+1)
	out := h.toolFactIdx[:0]
	for _, ti := range h.toolFactIdx {
		if ti == idx {
			continue
		}
		if ti > idx {
			ti--
		}
		out = append(out, ti)
	}
	h.toolFactIdx = out
}

func (h *RoleHistory) clip(value string) string {
	end := min(len(value), h.limit/2)
	if end == len(value) {
		return value
	}
	for end > 0 && !utf8.RuneStart(value[end]) {
		end--
	}
	return value[:end] + " […]"
}

type historyFact struct {
	Kind             string `json:"kind"`
	Role             string `json:"role_id"`
	Run              string `json:"run_id,omitempty"`
	Sequence         int    `json:"sequence"`
	Content          string `json:"content,omitempty"`
	CallID           string `json:"call_id,omitempty"`
	Tool             string `json:"tool,omitempty"`
	Status           string `json:"status,omitempty"`
	ErrorKind        string `json:"error_kind,omitempty"`
	Receipt          string `json:"receipt_id,omitempty"`
	ProcessState     string `json:"process_state,omitempty"`
	TaskHandle       string `json:"task_handle,omitempty"`
	ExitCode         *int   `json:"exit_code,omitempty"`
	SubtaskID        string `json:"subtask_id,omitempty"`
	SubtaskAttempt   int    `json:"subtask_attempt,omitempty"`
	SubtaskStatus    string `json:"subtask_status,omitempty"`
	SubtaskIsolation string `json:"subtask_isolation,omitempty"`
}

func (h *RoleHistory) fact(actor types.MessageActor, f historyFact) {
	f.Role, f.Run = actor.ID, actor.RunID
	data, _ := json.Marshal(struct {
		Fact historyFact `json:"context_data"`
	}{f})
	h.appendWithKind(types.Message{Role: "user", Source: types.MessageSourceRoleHistory, Content: string(data)}, f.Kind)
}

func (h *RoleHistory) finishBatch() {
	for _, call := range h.calls {
		if !h.receipts[call.ID] {
			h.fact(h.batch, historyFact{Kind: "historical_tool", Sequence: h.callSequence, Tool: call.Function.Name, CallID: call.ID, Status: "outcome_unknown"})
		}
	}
	h.calls, h.receipts = nil, nil
}

// AddForRole restores native and tool-readable attachments only to their owner.
// An empty owner requests a public excerpt without local file references.
func (h *RoleHistory) AddForRole(m types.Message, owner types.RoleIdentity) error {
	h.sequence++
	if (m.Role == "assistant" || m.Role == "tool") && (m.Actor.ID == "" || m.Actor.Revision == "") {
		return fmt.Errorf("history message %d (%s) is missing a complete role identity", h.sequence, m.Role)
	}
	// Runtime notices may be journaled between parallel tool results.
	// Only a conversation boundary closes that exchange.
	if m.Role != "tool" && (m.Role != "user" || m.IsConversationUser()) {
		h.finishBatch()
	}
	switch m.Role {
	case "user":
		if !m.IsPublicUserInput() {
			return nil
		}
		visible := protocol.VisibleInputText(m.Content)
		user := types.Message{Role: "user", Source: "user", Content: h.clip(visible)}
		if owner.ID != "" && owner == m.Actor.RoleIdentity && (len(m.Images) > 0 || len(m.ToolImagePaths) > 0) {
			// Keep the attachment envelope intact when clipping a long caption.
			if metadata := m.Content[len(visible):]; len(metadata) <= h.limit/2 {
				user.Content += metadata
			} else {
				user.Content = h.clip(m.Content)
			}
			user.Images = slices.Clone(m.Images)
			user.ToolImagePaths = slices.Clone(m.ToolImagePaths)
			user.Actor = m.Actor
		}
		h.append(user)
	case "assistant":
		if content := m.PublicAssistantText(); content != "" {
			h.fact(m.Actor, historyFact{Kind: "historical_assistant_statement", Sequence: h.sequence, Content: h.clip(content), Status: "reported_unverified"})
		}
		h.batch, h.callSequence = m.Actor, h.sequence
		if len(m.ToolCalls) > 0 {
			h.receipts = make(map[string]bool)
			for _, c := range m.ToolCalls {
				// Keep only the correlation fields, never arguments or bodies.
				h.calls = append(h.calls, types.ToolCall{ID: c.ID, Function: types.FunctionCall{Name: c.Function.Name}})
			}
		}
	case "tool":
		if m.Actor.RunID == "" || m.Actor != h.batch || m.ToolCallID == "" || h.receipts[m.ToolCallID] {
			return nil
		}
		for _, call := range h.calls {
			if call.ID != m.ToolCallID {
				continue
			}
			f := historyFact{Kind: "historical_tool", Sequence: h.sequence, Tool: call.Function.Name, CallID: call.ID}
			if n := m.NonExecution; n.Schema == 1 && n.ID != "" && n.CallID == call.ID && n.Execution.RunID == m.Actor.RunID {
				f.Status, f.Receipt = "not_executed", n.ID
				if n.Tool != "" {
					f.Tool = n.Tool
				}
				h.fact(m.Actor, f)
				h.receipts[call.ID] = true
			}
			for _, r := range m.ToolEvidence.Executions {
				if m.ToolEvidence.Schema == 1 && r.ID != "" && r.CallID == call.ID && r.Execution.RunID == m.Actor.RunID {
					entry := f
					entry.Status, entry.ErrorKind, entry.Receipt, entry.Tool = r.Status, r.ErrorKind, r.ID, r.Tool
					entry.ProcessState, entry.TaskHandle = r.Process.State, r.Process.Task
					if r.Process.ExitCodeKnown {
						code := r.Process.ExitCode
						entry.ExitCode = &code
					}
					if entry.Status == "unknown" && r.Process.State == "running" {
						entry.Status = "running"
					}
					if t := m.ToolEvidence.Task; t.ID != "" {
						entry.SubtaskID, entry.SubtaskAttempt, entry.SubtaskStatus, entry.SubtaskIsolation = t.ID, t.AttemptSeq, t.Status, t.Isolation
					}
					h.fact(m.Actor, entry)
					h.receipts[call.ID] = true
				}
			}
			return nil
		}
	}
	return nil
}

func (m *Manager) RoleState() (types.MessageActor, bool) {
	m.state.mu.RLock()
	defer m.state.mu.RUnlock()
	return m.state.actor, m.state.mixedRoles
}

// RoleHistoryWindow reports the projection budget and whether there is any
// history to reproject, without cloning the old working context.
func (m *Manager) RoleHistoryWindow() (int, bool) {
	s := m.state
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.contextWindow, s.transcriptBase > 0 || len(s.transcript) > 0 || len(s.ctx.Messages) > 0 || s.ctx.Archive != ""
}

// NeedsHistoryRepair checks a restored context, including journal records
// recovered past the manifest watermark, before native tool replay.
func (m *Manager) NeedsHistoryRepair(role types.RoleIdentity) bool {
	m.state.mu.RLock()
	defer m.state.mu.RUnlock()
	return NeedsHistoryRepair(m.state.ctx.Messages, role)
}

// NeedsHistoryRepair also accepts the working messages of an unselected session.
func NeedsHistoryRepair(messages []types.Message, role types.RoleIdentity) bool {
	for _, msg := range messages {
		if msg.Actor.RoleIdentity != role && (msg.Actor.ID != "" || msg.Role == "assistant" || msg.Role == "tool") {
			return true
		}
	}
	seen := map[string]bool{}
	for i := len(messages) - 1; i >= 0; i-- {
		msg := messages[i]
		switch msg.Role {
		case "tool":
			seen[msg.ToolCallID] = true
		case "assistant":
			for _, c := range msg.ToolCalls {
				if !seen[c.ID] {
					return true
				}
			}
			return false
		case "user":
			if msg.IsConversationUser() {
				return false
			}
		}
	}
	return false
}

// RoleTodoState is the private plan saved for an inactive role revision.
// Only the active plan is used to build a model request.
type RoleTodoState struct {
	Owner           types.RoleIdentity  `json:"owner"`
	Group           string              `json:"group,omitempty"`
	Items           []protocol.TodoItem `json:"items,omitempty"`
	SequentialPlans map[string]bool     `json:"sequential_plans,omitempty"`
	Plans           TodoPlans           `json:"plans,omitempty"`
}

type RoleTodos []RoleTodoState

func (r RoleTodos) Clone() RoleTodos {
	out := slices.Clone(r)
	for i := range out {
		out[i].Items = slices.Clone(out[i].Items)
		out[i].SequentialPlans = maps.Clone(out[i].SequentialPlans)
		out[i].Plans = out[i].Plans.Clone()
	}
	return out
}

func (s *managerState) switchTodoOwner(owner types.RoleIdentity) {
	old := RoleTodoState{Owner: s.actor.RoleIdentity, Items: s.ctx.TodoItems, Group: s.ctx.TodoGroup, Plans: s.ctx.TodoPlans, SequentialPlans: s.ctx.SequentialPlans}
	var next RoleTodoState
	for i, saved := range s.roleTodos {
		if saved.Owner == owner {
			next = saved
			s.roleTodos = slices.Delete(s.roleTodos, i, i+1)
			break
		}
	}
	if len(old.Items) != 0 || old.Group != "" || len(old.Plans) != 0 {
		s.roleTodos = append(s.roleTodos, old)
	}
	s.ctx.SequentialPlans = next.SequentialPlans
	s.ctx.TodoItems, s.ctx.TodoGroup, s.ctx.TodoPlans = next.Items, next.Group, next.Plans
}

// SetRole changes the working projection only. Raw transcript positions,
// pagination and pending saves continue to refer to the original records.
func (m *Manager) SetRole(actor types.MessageActor, history *RoleHistory) {
	m.todoWriteMu.Lock()
	defer m.todoWriteMu.Unlock()
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	if actor.RoleIdentity != m.state.actor.RoleIdentity {
		m.state.switchTodoOwner(actor.RoleIdentity)
	}
	m.state.actor = actor
	if history == nil {
		return
	}
	history.finishBatch()
	m.state.ctx.Messages = history.messages
	m.state.ctx.Archive, m.state.ctx.Hints = "", ""
	m.state.ctx.Memory = m.hostMemory
	m.state.mixedRoles = true
	m.state.prefix.MarkRoleSwitch()
	m.resetRuntimeContextLocked()
	m.state.tracker.RecordPrompt(m.totalTokenEstimate())
	m.state.revision++
}
