// Package contextmgr provides a layered context management system for LLM conversations.
package contextmgr

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	modelbudget "nekocode/agent/budget"
	"nekocode/agent/contextmgr/internal/compaction"
	"nekocode/agent/contextmgr/internal/prefix"
	"nekocode/agent/contextmgr/memory"
	"nekocode/agent/contextmgr/token"
	"nekocode/agent/decision"
	"nekocode/internal/calllog"
	logger "nekocode/internal/logging"
	"nekocode/internal/modelretry"
	"nekocode/protocol"
	"nekocode/provider/llm"
	"nekocode/provider/types"
	"nekocode/tools/core"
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
	compaction          CompactionHooks
	toolPruner          decision.ToolPruner
}

type managerState struct {
	actor              types.MessageActor
	mixedRoles         bool
	roleTodos          RoleTodos
	roleWorkflow       string
	taskUpdateSequence uint64
	mu                 sync.RWMutex

	outputStore      *core.OutputStore
	ctx              contextContent
	contextWindow    int
	tracker          *token.Tracker
	prefix           prefix.Tracker
	revision         uint64
	compactCount     int
	trimCount        int
	compressor       *compaction.Compactor
	prefixCacheModel llm.Client
	lastTools        []types.ToolDef
	reasoning        types.ReasoningSettings
	// vision mirrors the active model's native image input capability so
	// token estimation charges image tokens only when requests carry them.
	vision bool
	// nativeCompaction reports whether the active model understands opaque
	// server-side compaction items (e.g. OpenAI Responses /responses/compact).
	nativeCompaction bool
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
	Compaction         CompactionHooks
	SystemPrompt       string
	ContextWindow      int
	AutoCompactPercent int
	Memory             *memory.File
	Summarizer         Summarizer
	CompactionModel    llm.Client
	PrefixCacheModel   llm.Client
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
func (m *Manager) streamingSummarizer(ctx context.Context, snap *compactionSnapshot, delta func(string)) Summarizer {
	remaining := compaction.MaxSummaryCalls
	return m.streamingSummarizerWithBudget(ctx, snap, delta, &remaining)
}

func (m *Manager) streamingSummarizerWithBudget(ctx context.Context, snap *compactionSnapshot, delta func(string), remaining *int) Summarizer {
	client := snap.compressor.Model
	return func(msgs []types.Message, prevSummary string) (string, error) {
		request, inputTokens, err := compaction.PrepareRequest(msgs, prevSummary, snap.compressor.ModelWindow, client)
		if err != nil {
			return "", err
		}
		var summary string
		var opts types.RequestOptions
		currentMax := llm.MaxOutputTokensFor(client)
		window := snap.compressor.ModelWindow
		if window <= 0 {
			window = snap.budget
		}
		ceiling := min(32768, max(currentMax, token.EffectiveWindow(window)/4))
		if snap.prefixFork != nil {
			if mainMax := llm.MaxOutputTokensFor(snap.prefixFork.client); mainMax > 0 && mainMax < ceiling {
				ceiling = mainMax
			}
		}
		deltaSent := false
		wrappedDelta := delta
		if delta != nil {
			wrappedDelta = func(chunk string) {
				deltaSent = true
				delta(chunk)
			}
		}
		for attempt, expansions := 0, 0; attempt < 2; attempt++ {
			if err := m.checkCompaction(ctx, snap); err != nil {
				return "", err
			}
			if *remaining <= 0 {
				return "", fmt.Errorf("compaction exceeded %d model calls; history preserved", compaction.MaxSummaryCalls)
			}
			*remaining--
			callDelta := wrappedDelta
			if deltaSent {
				// Never replay streamed deltas after partial output on an earlier attempt.
				callDelta = nil
			}
			summary, err = m.summarizeStreamOnceWithOptions(ctx, client, request, nil, opts, inputTokens, callDelta)
			if ctx.Err() != nil {
				return summary, err
			}
			if errors.Is(err, protocol.ErrOutputTokenLimit) && llm.SupportsRequestOptions(client) && expansions < 2 && *remaining > 0 {
				if next := nextCompactionMaxTokens(currentMax, inputTokens, token.EffectiveWindow(window), ceiling); next > 0 {
					logger.Log("replacement_compact: output truncated at max_tokens=%d, retrying with max_tokens=%d", currentMax, next)
					currentMax = next
					nextCopy := next
					opts.MaxTokens = &nextCopy
					expansions++
					attempt--
					continue
				}
			}
			// Never replay streamed deltas. Retry an empty response or a
			// transient failure before the first token, within the call budget.
			if strings.TrimSpace(summary) != "" || (err != nil && !modelretry.IsRetryable(err)) {
				return summary, err
			}
			if err != nil && attempt == 0 && *remaining > 0 {
				if waitErr := modelretry.Default().Wait(ctx, attempt, err); waitErr != nil {
					return "", waitErr
				}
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

var errCompactionToolCall = errors.New("compaction summary requested a tool")

func (m *Manager) summarizeStreamOnceWithOptions(ctx context.Context, client llm.Client, requestMessages []types.Message, tools []types.ToolDef, options types.RequestOptions, inputTokens int, delta func(string)) (string, error) {
	start := time.Now()
	if err := modelbudget.AdmitWithInput(modelbudget.WithRole(ctx, modelbudget.Work, ""), inputTokens); err != nil {
		return "", err
	}
	requestCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	tokens, errs := llm.ChatStream(client, requestCtx, requestMessages, tools, options)
	var summary strings.Builder
	var usage types.StreamUsage
	toolRequested := false
	err := llm.ReadStream(requestCtx, tokens, errs, func(tok types.StreamToken) error {
		if tok.Usage != nil {
			usage.Merge(tok.Usage)
		}
		if tok.ToolCallDelta != nil || tok.FinishReason == "tool_use" || tok.FinishReason == "tool_calls" {
			toolRequested = true
			cancel()
			return errCompactionToolCall
		}
		if tok.Content != "" && ctx.Err() == nil {
			summary.WriteString(tok.Content)
			if delta != nil {
				delta(tok.Content)
			}
		}
		return nil
	})
	if ctx.Err() != nil {
		// Account for usage a producer was already sending when cancelled.
		// A stalled custom provider must not hold the session open.
		drainCancelledSummary(tokens, errs, &usage)
		err = ctx.Err()
	} else if toolRequested {
		drainCancelledSummary(tokens, errs, &usage)
		err = fmt.Errorf("%w: %v", protocol.ErrIncompleteResponse, errCompactionToolCall)
	}
	// An empty stream with no error is reported by the caller
	// (streamingSummarizer), which names the flash/compaction model so the
	// failure is diagnosable from the message alone.
	usage.Normalize()
	m.recordLLMUsage(usage)
	modelbudget.ChargeTokens(ctx, usage.PromptTokens+usage.CompletionTokens, usage.UsageReported || usage.HasTokens(), func() int {
		return inputTokens + token.EstimateString(summary.String())
	})
	if errors.Is(err, protocol.ErrOutputTokenLimit) {
		limit := llm.MaxOutputTokensFor(client)
		if options.MaxTokens != nil && *options.MaxTokens > 0 {
			limit = *options.MaxTokens
		}
		if limit > 0 || usage.CompletionTokens > 0 || usage.ReasoningTokens > 0 {
			err = fmt.Errorf("%w (max_tokens=%d, completion_tokens=%d, reasoning_tokens=%d)", err, limit, usage.CompletionTokens, usage.ReasoningTokens)
		}
	}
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
		case err := <-errs:
			if err != nil {
				slog.Debug("summary stream stopped after cancellation", "error_type", fmt.Sprintf("%T", err))
			}
			errs = nil
		}
	}
}

func (m *Manager) writeCompactionCall(ctx context.Context, client llm.Client, usage types.StreamUsage, start time.Time, callErr error) {
	sessionID := ""
	if m.compaction.SessionID != nil {
		sessionID = m.compaction.SessionID()
	}
	rec := calllog.NewRecord(ctx, "compaction", sessionID, start)
	var meta *types.RequestMeta
	if source, ok := client.(interface{ RequestMeta() types.RequestMeta }); ok {
		value := source.RequestMeta()
		meta = &value
	}
	rec.SetOutcome(usage, meta, callErr)
	writeCompactionRecord(rec)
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
		ctx:              ctx,
		outputStore:      core.NewOutputStore(""),
		tracker:          &token.Tracker{},
		contextWindow:    cfg.ContextWindow,
		reasoning:        cfg.Reasoning,
		prefixCacheModel: cfg.PrefixCacheModel,
		nativeCompaction: isNativeCompactor(cfg.PrefixCacheModel),
	}, runtimePrompt: cfg.RuntimePrompt, toolPruner: cfg.ToolPruner, compaction: cfg.Compaction}
	m.state.compressor = compaction.New(cfg.Summarizer, cfg.AutoCompactPercent)
	if cfg.Summarizer == nil {
		m.state.compressor.Model = cfg.CompactionModel
	}
	return m
}

func isNativeCompactor(client llm.Client) bool {
	_, ok := client.(llm.NativeCompactor)
	return ok
}

func (m *Manager) hasPrefixCacheSummarizer() bool {
	m.state.mu.RLock()
	defer m.state.mu.RUnlock()
	c := m.state.compressor
	return c != nil && c.Summarizer == nil && m.state.prefixCacheModel != nil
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
