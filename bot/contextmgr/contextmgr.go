// Package contextmgr provides a layered context management system for LLM conversations.
package contextmgr

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"nekocode/bot/calllog"
	"nekocode/bot/contextmgr/internal/compaction"
	"nekocode/bot/contextmgr/internal/prefix"
	"nekocode/bot/contextmgr/memory"
	"nekocode/bot/contextmgr/token"
	"nekocode/bot/decision"
	"nekocode/bot/extension/tool/runtime/core"
	"nekocode/bot/internal/modelretry"
	"nekocode/bot/provider/llm"
	"nekocode/bot/provider/types"
	"nekocode/protocol"
	"nekocode/util/modelbudget"
)

type Manager struct {
	hostMemory  string
	todoWriteMu sync.Mutex
	state       *managerState

	// compactionMu serializes slow summary operations without blocking normal
	// context reads and writes for the duration of the model call.
	compactionMu sync.Mutex

	// runtimePrompt is evaluated for every Build and excluded from snapshots.
	runtimePrompt func() string

	usageMu             sync.RWMutex
	usageRecorder       func(types.StreamUsage)
	skillLoadedRecorder func(string)
	compactionObserver  func(protocol.CompactionEvent)
	compactionLifecycle func(context.Context, string)
	sessionIDProvider   func() string
	beforeCompaction    func(string) error
	afterCompaction     func()
	toolPruner          decision.ToolPruner
}

type managerState struct {
	actor              types.MessageActor
	mixedRoles         bool
	roleTodos          RoleTodos
	roleWorkflow       string
	taskUpdateSequence uint64
	mu                 sync.RWMutex

	outputStore   *core.OutputStore
	ctx           contextContent
	contextWindow int
	tracker       *token.Tracker
	prefix        prefix.Tracker
	revision      uint64
	compactCount  int
	trimCount     int
	compressor    *compaction.Compactor
	reasoning     types.ReasoningSettings
	// vision mirrors the active model's native image input capability so
	// token estimation charges image tokens only when requests carry them.
	vision bool
	// Append-only projections remember their latest provider-visible value so
	// unchanged controller state does not add noise to the cached prefix.
	runtimeProjection appendProjection
	hintProjection    appendProjection
	// runtimePolicy is controller-owned, per-run policy state (for example
	// plan mode). BuildRequest folds it into the next tagged runtime snapshot.
	runtimePolicy string
	// restoredTurn is the last turn recorded in the session file. It is shown
	// only until this process completes a turn of its own, so a reloaded
	// session keeps reporting the previous turn instead of going blank.
	restoredTurn PrefixTurnStats
	// transcript is the append-only, user-visible conversation. Compaction and
	// context repair mutate ctx.Messages but never this record.
	transcript            []types.Message
	transcriptBase        int
	lastAssistantSequence int
	transcriptLazy        bool
}

type appendProjection struct {
	last string
	seen bool
}

func (p *appendProjection) changed(value string) bool {
	if p.seen && p.last == value {
		return false
	}
	p.last, p.seen = value, true
	return true
}

func (p *appendProjection) reset() { *p = appendProjection{} }

type Summarizer = compaction.Summarizer

type Config struct {
	SystemPrompt       string
	ContextWindow      int
	AutoCompactPercent int
	Memory             *memory.File
	Summarizer         Summarizer
	CompactionModel    llm.Client
	Reasoning          types.ReasoningSettings
	RuntimePrompt      func() string
	// ToolPruner is an optional fail-open relevance judge consulted before
	// compaction summarizes old tool results. nil (the default) keeps the
	// unpruned behavior; the capability-enhancement entry for decision
	// engines such as Jev.
	ToolPruner decision.ToolPruner
}

var writeCompactionRecord = calllog.Write

// SetToolPruner applies configuration changes to subsequent compactions.
func (m *Manager) SetToolPruner(pruner decision.ToolPruner) {
	m.usageMu.Lock()
	m.toolPruner = pruner
	m.usageMu.Unlock()
}

// One closure belongs to one compaction and shares its physical-call budget
// across batches and empty-response retries.
func (m *Manager) streamingSummarizer(ctx context.Context, client llm.Client, delta func(string)) Summarizer {
	remaining := compaction.MaxSummaryCalls
	return func(msgs []types.Message, prevSummary string) (string, error) {
		var summary string
		var err error
		for attempt := 0; attempt < 2; attempt++ {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			if remaining <= 0 {
				return "", fmt.Errorf("compaction exceeded %d model calls; history preserved", compaction.MaxSummaryCalls)
			}
			remaining--
			summary, err = m.summarizeStreamOnce(ctx, client, msgs, prevSummary, delta)
			// Never replay streamed deltas. Retry an empty response or a
			// transient failure before the first token, within the call budget.
			if strings.TrimSpace(summary) != "" || ctx.Err() != nil || (err != nil && !modelretry.IsRetryable(err)) {
				return summary, err
			}
		}
		if err == nil {
			if source, ok := client.(interface{ RequestMeta() types.RequestMeta }); ok {
				meta := source.RequestMeta()
				err = fmt.Errorf("summarizer model %q returned no content (retried once); check the flash/compaction model", meta.Model)
			} else {
				err = fmt.Errorf("summarizer returned no content (retried once)")
			}
		}
		return summary, err
	}
}

func (m *Manager) summarizeStreamOnce(ctx context.Context, client llm.Client, msgs []types.Message, prevSummary string, delta func(string)) (string, error) {
	start := time.Now()
	m.state.mu.RLock()
	window := 0
	if m.state.compressor != nil {
		window = m.state.compressor.ModelWindow
	}
	m.state.mu.RUnlock()
	requestMessages, err := compaction.PrepareRequest(msgs, prevSummary, window, client)
	if err != nil {
		return "", err
	}
	if err := modelbudget.Admit(modelbudget.WithRole(ctx, modelbudget.Work, "")); err != nil {
		return "", err
	}
	requestCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	tokens, errs := client.ChatStream(requestCtx, requestMessages, nil)
	var summary strings.Builder
	var usage types.StreamUsage
	toolRequested := false
	err = llm.ReadStream(requestCtx, tokens, errs, func(tok types.StreamToken) error {
		if tok.ToolCallDelta != nil || tok.FinishReason == "tool_use" || tok.FinishReason == "tool_calls" {
			toolRequested = true
		}
		if tok.Usage != nil {
			usage.Merge(tok.Usage)
		}
		if tok.Content != "" && ctx.Err() == nil {
			summary.WriteString(tok.Content)
			if delta != nil {
				delta(tok.Content)
			}
		}
		return nil
	})
	if err == nil && toolRequested {
		err = fmt.Errorf("%w: compaction summary requested a tool", protocol.ErrIncompleteResponse)
	}
	if ctx.Err() != nil {
		// Account for usage a producer was already sending when cancelled.
		// A stalled custom provider must not hold the session open.
		drainCancelledSummary(tokens, errs, &usage)
		err = ctx.Err()
	}
	// An empty stream with no error is reported by the caller
	// (streamingSummarizer), which names the flash/compaction model so the
	// failure is diagnosable from the message alone.
	usage.Normalize()
	m.recordLLMUsage(usage)
	m.writeCompactionCall(ctx, client, usage, start, err)
	return summary.String(), err
}

const summaryDrainTimeout = 250 * time.Millisecond

func drainCancelledSummary(tokens <-chan types.StreamToken, errs <-chan error, usage *types.StreamUsage) {
	timer := time.NewTimer(summaryDrainTimeout)
	defer timer.Stop()
	for tokens != nil || errs != nil {
		select {
		case <-timer.C:
			return
		case tok, ok := <-tokens:
			if !ok {
				tokens = nil
			} else if tok.Usage != nil {
				usage.Merge(tok.Usage)
			}
		case <-errs:
			errs = nil
		}
	}
}

func (m *Manager) writeCompactionCall(ctx context.Context, client llm.Client, usage types.StreamUsage, start time.Time, callErr error) {
	m.usageMu.RLock()
	sessionIDProvider := m.sessionIDProvider
	m.usageMu.RUnlock()
	sessionID := ""
	if sessionIDProvider != nil {
		sessionID = sessionIDProvider()
	}
	rec := calllog.NewRecord(ctx, "compaction", sessionID, start)
	var meta *types.RequestMeta
	if source, ok := client.(interface{ RequestMeta() types.RequestMeta }); ok {
		value := source.RequestMeta()
		meta = &value
	}
	rec.SetOutcome(usage, meta, callErr)
	modelbudget.FromContext(ctx).ObserveTokens(rec.TotalTokens, *rec.UsageReported)
	writeCompactionRecord(rec)
}

// SetSessionIDProvider scopes compaction call logs to this manager instance.
func (m *Manager) SetSessionIDProvider(provider func() string) {
	m.usageMu.Lock()
	m.sessionIDProvider = provider
	m.usageMu.Unlock()
}

func (m *Manager) recordLLMUsage(usage types.StreamUsage) {
	if usage.PromptTokens <= 0 && usage.CompletionTokens <= 0 {
		return
	}
	m.usageMu.RLock()
	recorder := m.usageRecorder
	m.usageMu.RUnlock()
	if recorder != nil {
		recorder(usage)
	}
}

// SetLLMUsageRecorder connects compaction calls to the owning
// run's token meter. It does not affect the per-call JSONL record.
func (m *Manager) SetLLMUsageRecorder(recorder func(types.StreamUsage)) {
	m.usageMu.Lock()
	m.usageRecorder = recorder
	m.usageMu.Unlock()
}

func New(cfg Config) *Manager {
	ctx := newContextContent(cfg.SystemPrompt)
	if cfg.Memory != nil {
		ctx.Memory = cfg.Memory.Build()
	}
	m := &Manager{hostMemory: ctx.Memory, state: &managerState{
		ctx:           ctx,
		outputStore:   core.NewOutputStore(""),
		tracker:       &token.Tracker{},
		contextWindow: cfg.ContextWindow,
		reasoning:     cfg.Reasoning,
	}, runtimePrompt: cfg.RuntimePrompt, toolPruner: cfg.ToolPruner}
	m.state.compressor = compaction.New(cfg.Summarizer, cfg.AutoCompactPercent)
	if cfg.Summarizer == nil {
		m.state.compressor.Model = cfg.CompactionModel
	}
	return m
}

// SetOutputStore binds result artifacts to the active session and actor.
func (m *Manager) SetOutputStore(store *core.OutputStore) {
	if store == nil {
		return
	}
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	m.state.outputStore = store
}

// SetSkillLoadedRecorder connects successful context delivery to skill tracking.
func (m *Manager) SetSkillLoadedRecorder(recorder func(string)) {
	m.usageMu.Lock()
	m.skillLoadedRecorder = recorder
	m.usageMu.Unlock()
}

func (m *Manager) recordSkillsLoaded(names []string) {
	if len(names) == 0 {
		return
	}
	m.usageMu.RLock()
	recorder := m.skillLoadedRecorder
	m.usageMu.RUnlock()
	if recorder != nil {
		for _, name := range names {
			recorder(name)
		}
	}
}
