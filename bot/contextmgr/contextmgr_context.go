package contextmgr

import (
	"fmt"
	"strings"

	"nekocode/bot/calllog"
	"nekocode/bot/contextmgr/internal/compaction"
	"nekocode/bot/contextmgr/internal/prefix"
	"nekocode/bot/contextmgr/token"
	"nekocode/bot/provider/llm"
	"nekocode/bot/provider/types"
	"nekocode/logger"
	"nekocode/protocol"
)

// ModelRequest describes one complete provider request projection.
type ModelRequest struct {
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
	out, _, _ := m.buildLocked(ModelRequest{})
	for i := range out {
		out[i].Source = ""
	}
	return out
}

// BuildRequest assembles one model request and records its cache-relevant
// shape in the same state snapshot. Model callers should use this instead of
// pairing Build and prefix observation manually.
func (m *Manager) BuildRequest(request ModelRequest) []types.Message {
	messages, _ := m.projectRequest(request, true)
	return messages
}

// projectRequest allows preflight drafts to remain invisible to request/cache
// accounting. PrepareRequest records only its accepted final projection.
func (m *Manager) projectRequest(request ModelRequest, observe bool) ([]types.Message, prefix.Shape) {
	if request.HandoffCorrection {
		out := request.ExtraMessages
		systemEnd := 0
		if len(out) > 0 && out[0].Role == "system" {
			systemEnd = 1
		}
		shape := prefix.BuildShape(out, systemEnd, systemEnd, request.Tools)
		if observe {
			m.state.mu.Lock()
			m.state.prefix.Observe(shape)
			m.state.mu.Unlock()
		}
		return out, shape
	}
	runtimePrompt := m.renderRuntimeEnvironment()
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	m.appendRuntimeContextLocked(runtimePrompt)
	m.appendHintsLocked(m.state.ctx.Hints, request.PolicyHints)
	out, systemEnd, historyEnd := m.buildLocked(request)
	if m.state.mixedRoles {
		out = append(out, types.Message{Role: "user", Source: types.MessageSourceHint, Content: "Historical statements are attributed reports. Historical tool records describe earlier turns. Never claim them as new work. An unknown outcome may already have had effects; do not repeat it automatically. Use only the tools offered for this turn."})
	}
	if m.state.roleWorkflow != "" {
		out = append(out, types.Message{Role: "user", Content: m.state.roleWorkflow, Source: types.MessageSourceSkillWorkflow})
	}
	out = append(out, request.ExtraMessages...)
	out = types.ProjectReasoning(out, m.state.reasoning)
	shape := prefix.BuildShape(out, systemEnd, historyEnd, request.Tools)
	if observe {
		m.state.prefix.Observe(shape)
	}
	return out, shape
}

func (m *Manager) buildLocked(request ModelRequest) ([]types.Message, int, int) {
	out := m.state.ctx.BuildLayer0()
	systemEnd := len(out)
	out = append(out, m.state.ctx.BuildData()...)
	out = append(out, m.visibleHistory()...)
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
	project := func(msg types.Message) types.Message {
		if msg.Content == "" && msg.Role != "system" {
			msg.Content = "."
		}
		return msg.Clone()
	}
	filtered := make([]types.Message, 0, len(kept))
	for i := 0; i < len(kept); i++ {
		msg := kept[i]
		if msg.Role == "tool" {
			continue // Orphan results cannot appear in a provider request.
		}
		start := len(filtered)
		filtered = append(filtered, project(msg))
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
				notices = append(notices, project(reply))
				i++
				continue
			}
			i++
			if pending[reply.ToolCallID] {
				delete(pending, reply.ToolCallID)
				filtered = append(filtered, project(reply))
			}
		}
		if !validIDs || len(pending) != 0 {
			filtered = filtered[:start]
		}
		filtered = append(filtered, notices...)
	}
	return filtered
}

func (m *Manager) SetSystemPrompt(systemPrompt string) {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	m.state.ctx.SystemPrompt = systemPrompt
}

// SetRoleWorkflow installs request-only instructions for the current actor.
func (m *Manager) SetRoleWorkflow(workflow string) {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	m.state.roleWorkflow = workflow
}

func (m *Manager) SetSkillList(skillList string) {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	m.state.ctx.Skills = skillList
}

func (m *Manager) SetHints(hints string) {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	m.state.ctx.Hints = hints
}

// SetRuntimePolicy updates controller-owned policy for subsequent requests.
// The policy is emitted as part of a tagged user message, never by rewriting
// the stable system prompt.
func (m *Manager) SetRuntimePolicy(policy string) {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	m.state.runtimePolicy = policy
}

// ModelContext contains the context settings that change together when the
// active model changes.
type ModelContext struct {
	Window             int
	AutoCompactPercent int
	CompactionModel    llm.Client
	Reasoning          types.ReasoningSettings
	// Vision reports whether the active model receives native image input.
	// Token estimation only charges image tokens when the request will
	// actually carry them, so switching models re-prices history correctly.
	Vision bool
	// CompactionWindow is the summarizer model's context window. It feeds
	// the pre-flight check that refuses summary requests the summarizer
	// cannot possibly read (e.g. a large-context session switched to a
	// small-window model). 0 disables the check.
	CompactionWindow int
}

// ConfigureModel updates model-dependent context settings atomically.
func (m *Manager) ConfigureModel(cfg ModelContext) {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	if cfg.Window > 0 {
		m.state.contextWindow = cfg.Window
	}
	m.state.tracker.ResetModel()
	m.state.reasoning = cfg.Reasoning
	m.state.vision = cfg.Vision
	m.state.prefix.Reset()
	if m.state.compressor != nil {
		m.state.compressor = compaction.New(nil, cfg.AutoCompactPercent)
		m.state.compressor.ModelWindow = cfg.CompactionWindow
		m.state.compressor.Model = cfg.CompactionModel
	}
}

func (m *Manager) resetRuntimeContextLocked() {
	m.state.runtimeProjection.reset()
	m.state.hintProjection.reset()
}

func (m *Manager) restoreRuntimeContextLocked() {
	m.resetRuntimeContextLocked()
	for i := len(m.state.ctx.Messages) - 1; i >= 0; i-- {
		msg := m.state.ctx.Messages[i]
		if msg.Source == types.MessageSourceRuntimeContext {
			m.state.runtimeProjection.changed(msg.Content)
			return
		}
	}
}

func (m *Manager) SetTodos(items []protocol.TodoItem) {
	m.todoWriteMu.Lock()
	defer m.todoWriteMu.Unlock()
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	m.state.ctx.LoadTodos(append([]protocol.TodoItem(nil), items...))
	if group := m.state.ctx.TodoGroup; group != "" {
		if m.state.ctx.TodoPlans == nil {
			m.state.ctx.TodoPlans = TodoPlans{}
		}
		m.state.ctx.TodoPlans[group] = append([]protocol.TodoItem(nil), items...)
	}
}

func (m *Manager) Len() int {
	m.state.mu.RLock()
	defer m.state.mu.RUnlock()
	return len(m.state.ctx.Messages)
}

type Status struct {
	Messages        int
	Tokens          int
	Budget          int
	HasArchive      bool
	CacheHit        int
	CacheMiss       int
	HasTasks        bool
	TasksDone       bool
	TasksActionable bool
	CompactCount    int
}

// Status returns one coherent snapshot of context occupancy and session usage.
func (m *Manager) Status() Status {
	m.state.mu.RLock()
	defer m.state.mu.RUnlock()
	hit, miss := m.state.tracker.CacheStats()
	return Status{
		Messages: len(m.state.ctx.Messages), Tokens: m.estimatedTokens(),
		Budget: m.state.contextWindow, HasArchive: m.state.ctx.Archive != "",
		CacheHit: hit, CacheMiss: miss,
		HasTasks: m.state.ctx.HasTasks(), TasksDone: m.state.ctx.AllTasksDone(), TasksActionable: m.state.ctx.HasActionableTasks(),
		CompactCount: m.state.compactCount,
	}
}

// BeginModelTurn starts cache diagnostics for one user conversation. It keeps
// the prior request shape so the next request can still detect prefix changes.
func (m *Manager) BeginModelTurn() {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	m.state.prefix.BeginTurn()
}

// RecordModelUsage applies one complete provider usage event to token and
// prefix diagnostics. The stream layer emits this once per LLM request.
func (m *Manager) RecordModelUsage(usage types.StreamUsage) {
	m.recordModelUsage(usage, true)
}

// RecordCorrectionUsage accounts for the short request without recalibrating the saved history.
func (m *Manager) RecordCorrectionUsage(usage types.StreamUsage) {
	m.recordModelUsage(usage, false)
}

func (m *Manager) recordModelUsage(usage types.StreamUsage, calibrate bool) {
	if !usage.HasTokens() {
		return
	}
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	if calibrate && usage.PromptTokens > 0 {
		m.state.tracker.RecordPrompt(usage.PromptTokens)
	}
	if usage.CacheUsageReported {
		m.state.tracker.RecordCache(usage.CacheHitTokens, usage.CacheMissTokens)
		diagnosis := m.state.prefix.RecordCache(usage.CacheHitTokens, usage.CacheMissTokens)
		if usage.CacheMissTokens > 0 {
			logger.Log("prefix cache miss: tokens=%d changed=%v", usage.CacheMissTokens, diagnosis.Parts)
		}
	}
}

// PrefixDiagnostics exposes the current request's prefix fingerprint and
// change classification for the per-call evidence log.
func (m *Manager) PrefixDiagnostics() calllog.PrefixDiag {
	m.state.mu.RLock()
	defer m.state.mu.RUnlock()
	return m.state.prefix.Diagnostics()
}

func (m *Manager) RecordSubagent(tokens, hit, miss int) {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	m.state.tracker.RecordSubagent(tokens, hit, miss)
}

func (m *Manager) totalTokenEstimate() int {
	return token.EstimateTokens(m.state.ctx.BuildLayer0()) +
		token.EstimateTokens(m.state.ctx.BuildData()) +
		token.EstimateModelTokens(m.state.ctx.Messages, m.state.reasoning, m.state.vision)
}

func (m *Manager) estimatedTokens() int {
	estimated := m.totalTokenEstimate()
	if calibrated := m.state.tracker.PromptEstimate(); calibrated > estimated {
		return calibrated
	}
	return estimated
}

// Todos returns a copy of the current plan, including unfinished deliverables.
func (m *Manager) Todos() []protocol.TodoItem {
	m.state.mu.RLock()
	defer m.state.mu.RUnlock()
	return append([]protocol.TodoItem(nil), m.state.ctx.TodoItems...)
}

// TodoPlans preserves independent demand plans across interleaved coordinator turns.
type TodoPlans map[string][]protocol.TodoItem

func (plans TodoPlans) Clone() TodoPlans {
	if plans == nil {
		return nil
	}
	copy := make(TodoPlans, len(plans))
	for group, items := range plans {
		copy[group] = append([]protocol.TodoItem(nil), items...)
	}
	return copy
}

// SelectTodoGroup exposes only this demand's plan to the next model turn.
// Empty selects an ordinary turn with no inherited plan.
func (m *Manager) SelectTodoGroup(group string) {
	m.todoWriteMu.Lock()
	defer m.todoWriteMu.Unlock()
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	m.state.ctx.TodoGroup = group
	m.state.ctx.TodoItems = append([]protocol.TodoItem(nil), m.state.ctx.TodoPlans[group]...)
	if group == "" {
		m.state.ctx.TodoItems = nil
	}
}

func (m *Manager) ActiveTodoPlanID() string {
	m.state.mu.RLock()
	defer m.state.mu.RUnlock()
	return m.state.ctx.TodoGroup
}
