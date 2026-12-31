package contextmgr

import (
	"fmt"
	"slices"
	"strings"

	"nekocode/agent/contextmgr/internal/prefix"
	"nekocode/agent/contextmgr/token"
	"nekocode/provider/reasoning"
	"nekocode/provider/types"
)

// ModelRequest describes one complete provider request projection.
type ModelRequest struct {
	// RecordNotice is a transient observation placed before the current question.
	RecordNotice string
	// HandoffOnly skips threshold-based compaction of a fitting final report.
	// An oversized report can still compact with ordinary work budget.
	HandoffOnly bool
	// HandoffCorrection projects only the supplied correction messages. The full
	// transcript and its prompt-size calibration belong to the ordinary request.
	HandoffCorrection bool
	TaskReferences    TaskReferences
	Tools             []types.ToolDef
	PolicyHints       string
	// ExtraMessages are transient request-only instructions, e.g. synthesis
	// prompts and delegated workflows. They are included in the final budget.
	ExtraMessages []types.Message
	// OutputTokens is the provider's configured maximum completion length.
	// Zero uses a bounded fallback for providers without this metadata.
	OutputTokens int
}

// Build assembles the persisted context without mutating it:
//
//	Layer 0  system prompt + skill list (immutable within a session)
//	Layer 1  long-term memory
//	Layer 2  compaction archive
//	Layer 3  working history (append-only between pressure checkpoints)
//
// Dynamic runtime state is represented by tagged user messages already
// appended to Layer 3 by BuildRequest.
func (m *Manager) Build() []types.Message {
	m.state.mu.RLock()
	defer m.state.mu.RUnlock()
	raw, _, _ := m.buildLocked(ModelRequest{})
	out := make([]types.Message, 0, len(raw))
	for _, msg := range raw {
		if msg.Source == types.MessageSourceCompaction {
			continue
		}
		msg.Source = ""
		out = append(out, msg)
	}
	return out
}

// BuildRequest assembles one model request and records its cache-relevant
// shape in the same state snapshot. Model callers should use this instead of
// pairing Build and prefix observation manually.
func (m *Manager) BuildRequest(request ModelRequest) []types.Message {
	messages, _, _, _ := m.projectRequest(request, true)
	return messages
}

// projectRequest allows preflight drafts to remain invisible to request/cache
// accounting. PrepareRequest records only its accepted final projection.
func (m *Manager) projectRequest(request ModelRequest, observe bool) ([]types.Message, prefix.Shape, int, error) {
	var runtimePrompt string
	if !request.HandoffCorrection {
		runtimePrompt = m.renderRuntimeEnvironment()
	}
	// A runtime callback or compaction may change the tools. Share this
	// encoding only between the fingerprint and budget of this projection.
	encoded, toolCost, err := token.EstimateTools(request.Tools)
	if err != nil {
		return nil, prefix.Shape{}, 0, err
	}
	if request.HandoffCorrection {
		out := request.ExtraMessages
		systemEnd := 0
		if len(out) > 0 && out[0].Role == "system" {
			systemEnd = 1
		}
		shape := prefix.BuildShape(out, systemEnd, systemEnd, encoded)
		if observe {
			m.state.mu.Lock()
			m.state.prefix.Observe(shape)
			m.state.mu.Unlock()
		}
		return out, shape, toolCost, err
	}
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	m.appendRuntimeContextLocked(runtimePrompt)
	m.appendHintsLocked(m.state.ctx.Hints, request.PolicyHints)
	out, systemEnd, historyEnd := m.buildLocked(request)
	if m.state.mixedRoles {
		out = append(out, types.Message{Role: "user", Source: types.MessageSourceHint, Content: "Historical statements are attributed reports. Historical tool records are redacted summaries from earlier turns (raw outputs and error bodies are intentionally omitted, not missing). Never claim them as new work. An unknown outcome may already have had effects; do not repeat it automatically. Use only the tools offered for this turn."})
	}
	if m.state.roleWorkflow != "" {
		out = append(out, types.Message{Role: "user", Content: m.state.roleWorkflow, Source: types.MessageSourceSkillWorkflow})
	}
	out = append(out, request.ExtraMessages...)
	out = types.ProjectReasoning(out, m.state.reasoning)
	shape := prefix.BuildShapeForReplay(out, systemEnd, historyEnd, encoded, m.state.reasoning.Replay == reasoning.ReplayToolCalls)
	if observe {
		m.state.prefix.Observe(shape)
		m.state.lastTools = slices.Clone(request.Tools)
	}
	return out, shape, toolCost, err
}

func (m *Manager) buildLocked(request ModelRequest) ([]types.Message, int, int) {
	out := m.state.ctx.BuildLayer0()
	systemEnd := len(out)
	out = append(out, m.state.ctx.buildData(m.state.nativeCompaction)...)
	history := m.visibleHistory()
	if request.RecordNotice != "" {
		insert := len(history)
		for i := len(history) - 1; i >= 0; i-- {
			if history[i].IsPublicUserInput() {
				insert = i
				break
			}
		}
		history = slices.Insert(history, insert, types.Message{Role: "user", Source: types.MessageSourceHint, Content: request.RecordNotice})
	}
	out = append(out, history...)
	historyEnd := len(out)
	// Request-only references are volatile tail data. Keeping them after the
	// persistent history prevents refreshed references from invalidating it.
	if msg := request.TaskReferences.message(); msg.Content != "" {
		out = append(out, msg)
	}
	return out, systemEnd, historyEnd
}

// appendRuntimeContextLocked appends a complete dynamic-state snapshot only
// when its provider-visible bytes changed. Explicit per-field states supersede
// old values so stale todos or runtime policies do not remain active.
func (m *Manager) appendRuntimeContextLocked(environment string) {
	projection := &m.state.runtimeProjection
	todos := m.state.ctx.todoContext()
	if !hasRuntimeContextState(environment, todos, m.state.runtimePolicy) && !projection.seen {
		return
	}
	current := renderRuntimeContext(environment, todos, m.state.runtimePolicy)
	if !projection.changed(current) {
		return
	}
	m.state.ctx.Messages = append(m.state.ctx.Messages, types.Message{
		Role: "user", Content: current, Source: types.MessageSourceRuntimeContext,
	})
	m.state.tracker.AddNew(len("user") + len(current))
	m.state.revision++
}

// appendHintsLocked appends only the active hint payload. Clearing a hint is
// controller lifecycle state, not a new model instruction, so it only rearms
// deduplication and does not append an empty/superseding runtime snapshot.
func (m *Manager) appendHintsLocked(hints ...string) {
	var active []string
	for _, hint := range hints {
		if hint = strings.TrimSpace(hint); hint != "" {
			active = append(active, hint)
		}
	}
	current := strings.Join(active, "\n")
	if current == "" {
		m.state.hintProjection.reset()
		return
	}
	if !m.state.hintProjection.changed(current) {
		return
	}
	m.state.ctx.Messages = append(m.state.ctx.Messages, types.Message{
		Role: "user", Content: current, Source: types.MessageSourceHint,
	})
	m.state.tracker.AddNew(len("user") + len(current))
	m.state.revision++
}

func hasRuntimeContextState(values ...string) bool {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return true
		}
	}
	return false
}

func renderRuntimeContext(environment, todo, runtimePolicy string) string {
	blocks := []string{
		"<snapshot_semantics>This complete snapshot supersedes all earlier runtime_context messages.</snapshot_semantics>",
		renderRuntimeSection("environment_state", environment, "unavailable"),
		renderRuntimeSection("todo_state", formatTodo(todo), "empty"),
		renderRuntimeSection("runtime_policy_state", runtimePolicy, "inactive"),
	}
	return "<runtime_context mode=\"replace\">\n" + strings.Join(blocks, "\n") + "\n</runtime_context>"
}

func renderRuntimeSection(name, value, emptyState string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return fmt.Sprintf("<%s state=\"%s\"></%s>", name, emptyState, name)
	}
	return fmt.Sprintf("<%s>\n%s\n</%s>", name, value, name)
}

// visibleHistory returns the post-compaction history with
// orphaned tool calls/results filtered out.
func (m *Manager) visibleHistory() []types.Message {
	return m.filterValidMessages(m.state.ctx.Messages)
}

// renderRuntimeEnvironment renders the current environment block via the
// registered provider ("" when none is set).
func (m *Manager) renderRuntimeEnvironment() string {
	provider := m.runtimePrompt
	if provider == nil {
		return ""
	}
	return provider()
}

func (m *Manager) filterValidMessages(kept []types.Message) []types.Message {
	appendProjected := func(dst []types.Message, msg types.Message) []types.Message {
		if isRecordReference(msg) {
			if !m.validRecord(msg) || archiveListsRecord(m.state.ctx.Archive, msg.ToolOutput) {
				return dst
			}
			msg = recordReference(msg.ToolOutput)
		}
		if msg.Content == "" && msg.Role != "system" {
			msg.Content = "."
		}
		msg.ReviewPlanID = "" // Session navigation only.
		return append(dst, msg.Clone())
	}
	filtered := make([]types.Message, 0, len(kept))
	for i := 0; i < len(kept); i++ {
		msg := kept[i]
		if msg.Role == "tool" {
			continue // Orphan results cannot appear in a provider request.
		}
		start := len(filtered)
		filtered = appendProjected(filtered, msg)
		if msg.Role != "assistant" || len(msg.ToolCalls) == 0 {
			continue
		}
		// Tool IDs are scoped to one assistant exchange. A queued runtime
		// notice may arrive between parallel results; project it after the
		// settled batch so provider tool pairing stays contiguous.
		pending := make(map[string]bool, len(msg.ToolCalls))
		for _, call := range msg.ToolCalls {
			if call.ID != "" {
				pending[call.ID] = true
			}
		}
		validIDs := len(pending) == len(msg.ToolCalls)
		var notices []types.Message
		for i+1 < len(kept) && len(pending) != 0 {
			reply := kept[i+1]
			if reply.Role != "tool" {
				if reply.Role != "user" || reply.IsConversationUser() {
					break
				}
				notices = appendProjected(notices, reply)
				i++
				continue
			}
			i++
			if pending[reply.ToolCallID] {
				delete(pending, reply.ToolCallID)
				filtered = appendProjected(filtered, reply)
			}
		}
		if !validIDs || len(pending) != 0 {
			filtered = filtered[:start]
		}
		filtered = append(filtered, notices...)
	}
	return filtered
}
