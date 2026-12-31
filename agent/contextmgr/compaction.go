package contextmgr

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	modelbudget "nekocode/agent/budget"
	"nekocode/agent/contextmgr/internal/compaction"
	"nekocode/agent/contextmgr/token"
	logger "nekocode/internal/logging"
	"nekocode/protocol"
	"nekocode/provider/llm"
	"nekocode/provider/types"
	"nekocode/tools/core"
)

// CompactionHooks are fixed for the manager lifetime. Only Backup may veto
// a compaction. Callbacks run outside the history lock.
type CompactionHooks struct {
	SessionID func() string
	Backup    func(id string) error
	// Observe receives one start and terminal event per summary, across all
	// batches and retries. Terminal delivery has its own cancellation deadline.
	Observe func(context.Context, protocol.CompactionEvent)
	// AfterReplace also runs for local history pruning without a model call.
	AfterReplace func()
}

type prefixForkPlan struct {
	client        llm.Client
	messages      []types.Message
	tools         []types.ToolDef
	recent        []types.Message
	trimmed       int
	inputTokens   int
	outputReserve int
	maxOutput     int
}

type compactionSnapshot struct {
	compressor compaction.Compactor
	history    []types.Message
	archive    string
	budget     int
	estimate   int
	revision   uint64
	prefixFork *prefixForkPlan
}

const (
	// minAssistantPruneRunes: only substantial assistant messages are worth
	// a judgment; trivial ones cost less to keep than to prune.
	minAssistantPruneRunes = 160
	// assistantCandidate marks assistant-message candidates to the pruner.
	assistantCandidate = "assistant"
)

// AutoCompactIfNeeded compacts only when the context has crossed the automatic
// threshold. The model call runs without holding the context state lock.
func (m *Manager) AutoCompactIfNeeded(ctx context.Context) (bool, error) {
	return m.compact(ctx, false, 0, nil)
}

// Summarize compacts the current history regardless of its token occupancy.
// It reports whether any messages were actually replaced.
func (m *Manager) Summarize(ctx context.Context) (bool, error) {
	applied, err := m.compact(ctx, true, 0, nil)
	if err != nil {
		return applied, err
	}
	restored, err := m.restoreDeferredResults()
	return applied || restored, err
}

// A manual compaction can free space while keeping the current user turn.
// Restore deferred deliveries only when their complete bounded previews fit again.
func (m *Manager) restoreDeferredResults() (bool, error) {
	m.state.mu.Lock()
	var loadedSkills []string
	defer func() {
		m.state.mu.Unlock()
		m.recordSkillsLoaded(loadedSkills)
	}()
	count, delta := 0, 0
	for _, msg := range m.state.ctx.Messages {
		if msg.Source != core.DeferredOutputSource {
			continue
		}
		if err := m.state.outputStore.CheckArtifact(msg.ToolOutput); err != nil {
			return false, fmt.Errorf("deferred tool result unavailable: %w; start a new session", err)
		}
		maxBytes := core.MaxOutputBytes
		if msg.SkillName != "" {
			maxBytes = core.MaxSkillOutputBytes
		}
		if msg.DeferredContent == "" || len(msg.DeferredContent) > maxBytes {
			return false, fmt.Errorf("deferred tool result has no valid bounded preview; start a new session")
		}
		if msg.SkillDelivery.Schema == 1 && msg.SkillDelivery.State == types.SkillDeferred && msg.SkillDelivery.ContentHash != types.SkillContentHash(msg.DeferredContent) {
			return false, fmt.Errorf("deferred skill content does not match its complete admission")
		}
		count++
		delta += token.EstimateString(msg.DeferredContent) - token.EstimateString(msg.Content)
	}
	if count == 0 {
		return false, nil
	}
	window := token.EffectiveWindow(m.state.contextWindow)
	// Admit the whole replacement, including savings from shorter results.
	// Validate everything before changing messages or delivery bookkeeping.
	if m.estimatedTokens()+delta > window-window/10 {
		return false, fmt.Errorf("context still cannot hold deferred tool result; start a new session or reduce context")
	}
	for i := range m.state.ctx.Messages {
		msg := &m.state.ctx.Messages[i]
		if msg.Source != core.DeferredOutputSource {
			continue
		}
		msg.Content, msg.Source, msg.DeferredContent = msg.DeferredContent, "", ""
		if msg.SkillDelivery.Schema == 1 && msg.SkillDelivery.State == types.SkillDeferred {
			msg.SkillDelivery.State = types.SkillReady
			m.appendSkillAdmissionLocked(msg.SkillDelivery)
		}

		if msg.SkillName != "" && !msg.IsError && (msg.SkillDelivery.Schema == 0 || msg.SkillDelivery.State == types.SkillReady) {
			loadedSkills = append(loadedSkills, msg.SkillName)
		}
	}
	m.state.tracker.AddEstimated(delta)
	m.state.revision++
	return true, nil
}

var errCompactionChanged = errors.New("context changed while compacting; summary was not applied")

// Avoid paying for another batch or retry after a concurrent edit or model
// switch. The commit still checks under the write lock after the final call.
func (m *Manager) checkCompaction(ctx context.Context, snap *compactionSnapshot) error {
	m.state.mu.RLock()
	defer m.state.mu.RUnlock()
	if m.state.revision != snap.revision {
		return errCompactionChanged
	}
	return ctx.Err()
}

func (m *Manager) compact(ctx context.Context, force bool, outputTokens int, tools []types.ToolDef) (applied bool, resultErr error) {
	m.compactionMu.Lock()
	defer m.compactionMu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}

	snap, err := m.compactionInputWithTools(force, tools)
	if err != nil || snap == nil {
		return false, err
	}
	// Recheck the current revision after narrowing archived previews.
	// When a cache-preserving prefix fork is viable, only shrink previews if
	// they cover the full deficit and avoid calling the summarizer; otherwise
	// preserve the warm prefix cache intact. For isolated-only or overflow
	// compaction, partial shrinking still reduces summarizer input tokens.
	if !force {
		deficit := snap.estimate - snap.compressor.Threshold(snap.budget) + 1
		var shrunk bool
		if snap.prefixFork != nil {
			shrunk = m.checkpointWorkingSetIfSufficient(deficit)
		} else {
			shrunk = m.checkpointWorkingSet(deficit)
		}
		if shrunk {
			snap, err = m.compactionInputWithTools(false, tools)
			if err != nil {
				return false, err
			}
			if snap == nil {
				return true, nil
			}
		}
	}
	compressor := &snap.compressor
	start := time.Now()
	ev := protocol.CompactionEvent{ID: uuid.NewString(), Trigger: protocol.CompactionAuto, BeforeTokens: snap.estimate, BeforeMessages: len(snap.history)}
	if force {
		ev.Trigger = protocol.CompactionManual
	}
	hooks := m.compaction
	if hooks.Backup != nil {
		if err := hooks.Backup(ev.ID); err != nil {
			return false, fmt.Errorf("backup before compaction: %w", err)
		}
	}
	if hooks.AfterReplace != nil {
		defer func() {
			if applied {
				hooks.AfterReplace()
			}
		}()
	}

	// The compressor is a per-attempt copy. Never install this wrapper on
	// the manager's shared strategy or later attempts will replay old events.
	var streamed strings.Builder
	remainingCalls := compaction.MaxSummaryCalls
	var emitDelta func(string)
	if hooks.Observe != nil {
		emitDelta = func(delta string) {
			streamed.WriteString(delta)
			ev.Status, ev.Delta = protocol.CompactionDelta, delta
			hooks.Observe(ctx, ev)
		}
	}
	inner := compressor.Summarizer
	if compressor.Model != nil {
		inner = m.streamingSummarizerWithBudget(ctx, snap, emitDelta, &remainingCalls)
	}
	if inner != nil {
		compressor.Summarizer = func(messages []types.Message, previous string) (string, error) {
			if err := m.checkCompaction(ctx, snap); err != nil {
				return "", err
			}
			if ev.Status == "" && hooks.Observe != nil {
				ev.Status = protocol.CompactionStarted
				hooks.Observe(ctx, ev)
			}
			return inner(messages, previous)
		}
	}
	defer func() {
		if ev.Status == "" {
			return
		}
		ev.Delta = ""
		ev.ElapsedMs = time.Since(start).Milliseconds()
		ev.Status = protocol.CompactionCompleted
		if !applied {
			ev.Status = protocol.CompactionFailed
			ev.Summary = streamed.String()
			ev.AfterTokens, ev.AfterMessages = ev.BeforeTokens, ev.BeforeMessages
			if resultErr != nil {
				ev.Error = resultErr.Error()
			}
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		hooks.Observe(cleanup, ev)
	}()

	var archive string
	var compactionBlob string
	var recent []types.Message
	var trimmed int
	usedNative := false
	usedFork := false
	if snap.prefixFork != nil {
		if nc, ok := snap.prefixFork.client.(llm.NativeCompactor); ok {
			var fatalErr error
			compactionBlob, usedNative, fatalErr = m.tryNativeCompaction(ctx, snap, nc, &ev, &remainingCalls)
			if fatalErr != nil {
				if !force {
					return false, fmt.Errorf("auto compact failed: %w", fatalErr)
				}
				return false, fatalErr
			}
			if usedNative {
				recent = snap.prefixFork.recent
				trimmed = snap.prefixFork.trimmed
			}
		}
	}
	if !usedNative && snap.prefixFork != nil {
		var fatalErr error
		archive, usedFork, fatalErr = m.tryCachePreservingSummary(ctx, snap, &ev, emitDelta, &remainingCalls)
		if fatalErr != nil {
			if !force {
				return false, fmt.Errorf("auto compact failed: %w", fatalErr)
			}
			return false, fatalErr
		}
		if usedFork {
			recent = snap.prefixFork.recent
			trimmed = snap.prefixFork.trimmed
		} else {
			streamed.Reset()
		}
	}
	if !usedNative && !usedFork {
		// Optional relevance pruning (e.g. Jev): stale tool results in the
		// summarized prefix are replaced by placeholders before the summarizer
		// runs. Fail-open — pruner errors leave history untouched.
		archive, recent, trimmed, err = compressor.Summarize(snap.history, snap.archive, snap.budget, func(history []types.Message, keepStart int) []types.Message {
			return m.pruneStaleToolResults(ctx, history, keepStart)
		})
		if err != nil {
			if !force {
				return false, fmt.Errorf("auto compact failed: %w", err)
			}
			return false, err
		}
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if trimmed == 0 {
		if !force && snap.estimate >= token.EffectiveWindow(snap.budget) {
			return false, contextFullError(snap.estimate, snap.budget)
		}
		return false, nil
	}

	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	if m.state.revision != snap.revision {
		return false, errCompactionChanged
	}
	// Validate the candidate before the sole commit point. Request-specific
	// tools/transients are still admitted by PrepareRequest after rebuilding.
	candidate := m.state.ctx
	candidate.Archive, candidate.CompactionBlob, candidate.UserRequests, candidate.Messages = archive, compactionBlob, nil, recent
	projected := append(candidate.BuildLayer0(), candidate.buildData(m.state.nativeCompaction)...)
	projected = append(projected, recent...)
	finalBudget, err := token.EstimateRequestBudget(projected, nil, snap.budget, outputTokens, m.state.reasoning, m.state.vision, 0)
	if err != nil {
		return false, err
	}
	if finalBudget.Remaining() < 0 {
		return false, finalBudget
	}
	userRequests := mergePreservedUserRequests(m.state.ctx.UserRequests, snap.history, recent, snap.budget, finalBudget.Remaining())
	if len(userRequests) > 0 {
		candidate.UserRequests = userRequests
		withUsers := append(candidate.BuildLayer0(), candidate.buildData(m.state.nativeCompaction)...)
		withUsers = append(withUsers, recent...)
		if userBudget, budgetErr := token.EstimateRequestBudget(withUsers, nil, snap.budget, outputTokens, m.state.reasoning, m.state.vision, 0); budgetErr == nil && userBudget.Remaining() >= 0 {
			finalBudget = userBudget
		} else {
			userRequests = nil
		}
	}
	recent = m.withRecordReferences(recent, finalBudget.Remaining())
	if err := ctx.Err(); err != nil {
		return false, err
	}
	m.state.ctx.Archive = archive
	m.state.ctx.CompactionBlob = compactionBlob
	m.state.ctx.UserRequests = userRequests
	m.state.ctx.Messages = recent
	// Compacted-away prefix reads are revoked automatically by ReadEvidence.Observe
	// on the next model request; verbatim retained recent messages keep their ReadIDs
	// so edits on files still visible in context do not require redundant re-reads.
	m.restoreRuntimeContextLocked()
	m.state.revision++
	m.state.compactCount++
	m.state.prefix.MarkCompacted()
	m.state.trimCount += trimmed
	m.state.tracker.RecordPrompt(m.totalTokenEstimate())

	used := m.estimatedTokens()
	summaryText := archive
	if summaryText == "" && compactionBlob != "" {
		summaryText = "[server-side compaction]"
	}
	ev.Summary, ev.AfterTokens, ev.AfterMessages = summaryText, used, len(m.state.ctx.Messages)
	return true, nil
}

func contextFullError(used, budget int) error {
	budget = token.EffectiveWindow(budget)
	return fmt.Errorf("context full: %d tokens used of %d budget (only %d remaining)",
		used, budget, budget-used)
}

// tryNativeCompaction calls a provider's server-side compaction endpoint
// (e.g. OpenAI Responses /v1/responses/compact) on the prefix being trimmed.
// Any recoverable error falls back seamlessly to local text summarization.
func (m *Manager) tryNativeCompaction(ctx context.Context, snap *compactionSnapshot, nc llm.NativeCompactor, ev *protocol.CompactionEvent, remaining *int) (blob string, ok bool, fatalErr error) {
	plan := snap.prefixFork
	if plan == nil || len(plan.messages) < 2 {
		return "", false, nil
	}
	if err := m.checkCompaction(ctx, snap); err != nil {
		return "", false, err
	}
	if m.compaction.Observe != nil && ev.Status == "" {
		ev.Status = protocol.CompactionStarted
		m.compaction.Observe(ctx, *ev)
	}
	*remaining--
	prefix := plan.messages[:len(plan.messages)-1]
	inputTokens := token.EstimateTokens(prefix)
	start := time.Now()
	if err := modelbudget.AdmitWithInput(modelbudget.WithRole(ctx, modelbudget.Work, ""), inputTokens); err != nil {
		return "", false, err
	}
	blob, usage, err := nc.Compact(ctx, prefix)
	usage.Normalize()
	m.recordLLMUsage(usage)
	modelbudget.ChargeTokens(ctx, usage.PromptTokens+usage.CompletionTokens, usage.UsageReported || usage.HasTokens(), func() int {
		return inputTokens + token.EstimateString(blob)
	})
	m.writeCompactionCall(ctx, plan.client, usage, start, err)
	if ctx.Err() != nil {
		return "", false, ctx.Err()
	}
	if checkErr := m.checkCompaction(ctx, snap); checkErr != nil {
		return "", false, checkErr
	}
	if errors.Is(err, modelbudget.ErrTokenLimit) || errors.Is(err, modelbudget.ErrExhausted) {
		return "", false, err
	}
	if err == nil && strings.TrimSpace(blob) != "" {
		logger.Log("native_compact: compacted %d prefix msgs, kept %d recent msgs, blob_bytes=%d",
			len(prefix), len(plan.recent), len(blob))
		return blob, true, nil
	}
	logger.Log("native_compact: falling back to text summary (%v)", err)
	return "", false, nil
}

// tryCachePreservingSummary executes a single summary call that forks the warm
// main-conversation wire prefix (Layer 0..2 + Layer 3[:keepStart] + Tools) so
// providers serve the prefix from prompt cache. Any recoverable failure
// (tool request, empty/malformed <summary>, oversized summary, upstream error)
// falls back seamlessly to the isolated JSONL summarizer when configured.
func (m *Manager) tryCachePreservingSummary(ctx context.Context, snap *compactionSnapshot, ev *protocol.CompactionEvent, emitDelta func(string), remaining *int) (archive string, ok bool, fatalErr error) {
	plan := snap.prefixFork
	if err := m.checkCompaction(ctx, snap); err != nil {
		return "", false, err
	}
	if m.compaction.Observe != nil && ev.Status == "" {
		ev.Status = protocol.CompactionStarted
		m.compaction.Observe(ctx, *ev)
	}
	maxOut := plan.maxOutput
	clientMax := llm.MaxOutputTokensFor(plan.client)
	effectiveWindow := token.EffectiveWindow(snap.budget)
	if snap.compressor.ModelWindow > 0 && snap.compressor.ModelWindow < effectiveWindow {
		effectiveWindow = token.EffectiveWindow(snap.compressor.ModelWindow)
	}
	var raw string
	var err error
	for expand := 0; expand < 3; expand++ {
		if expand > 0 {
			if err := m.checkCompaction(ctx, snap); err != nil {
				return "", false, err
			}
			if *remaining <= 0 {
				break
			}
		}
		*remaining--
		callMaxOut := maxOut
		var opts types.RequestOptions
		if llm.SupportsRequestOptions(plan.client) {
			opts.MaxTokens = &callMaxOut
		}
		// Gate live CompactionDelta delivery until <summary> opens so tool-call
		// preambles or refusals never pollute the UI before falling back.
		// Never replay streamed deltas on an output-limit retry.
		var forkEmitDelta func(string)
		if emitDelta != nil && expand == 0 {
			var gateBuf strings.Builder
			gateOpen := false
			forkEmitDelta = func(chunk string) {
				if gateOpen {
					emitDelta(chunk)
					return
				}
				gateBuf.WriteString(chunk)
				if idx := strings.Index(gateBuf.String(), "<summary>"); idx >= 0 {
					gateOpen = true
					emitDelta(gateBuf.String()[idx:])
					gateBuf.Reset()
				}
			}
		}
		raw, err = m.summarizeStreamOnceWithOptions(ctx, plan.client, plan.messages, plan.tools, opts, plan.inputTokens, forkEmitDelta)
		if ctx.Err() != nil {
			return "", false, ctx.Err()
		}
		if checkErr := m.checkCompaction(ctx, snap); checkErr != nil {
			return "", false, checkErr
		}
		if errors.Is(err, modelbudget.ErrTokenLimit) || errors.Is(err, modelbudget.ErrExhausted) {
			return "", false, err
		}
		if errors.Is(err, protocol.ErrOutputTokenLimit) && llm.SupportsRequestOptions(plan.client) {
			if next := nextCompactionMaxTokens(maxOut, plan.inputTokens, effectiveWindow, clientMax); next > 0 {
				logger.Log("cache_preserving_compact: output truncated at max_tokens=%d, retrying with max_tokens=%d", maxOut, next)
				maxOut = next
				continue
			}
		}
		break
	}
	if err == nil {
		archive = compaction.ExtractSummaryBlock(raw)
		if archive == "" {
			err = fmt.Errorf("cache-preserving summary missing complete non-empty <summary> block")
		} else if token.EstimateString(archive) > plan.outputReserve {
			err = fmt.Errorf("cache-preserving summary exceeded output reserve")
		} else {
			logger.Log("cache_preserving_compact: summarized %d prefix msgs, kept %d recent msgs, archive_tokens=%d",
				len(plan.messages)-1, len(plan.recent), token.EstimateString(archive))
			return archive, true, nil
		}
	}
	if snap.compressor.Model == nil {
		return "", false, err
	}
	logger.Log("cache_preserving_compact: falling back to isolated summary (%v)", err)
	return "", false, nil
}

// Copy history and the active strategy together only when a summary is needed.
// Deferred results block automatic calls even below the compaction threshold.
func (m *Manager) compactionInput(force bool) (*compactionSnapshot, error) {
	return m.compactionInputWithTools(force, nil)
}

func (m *Manager) compactionInputWithTools(force bool, tools []types.ToolDef) (*compactionSnapshot, error) {
	m.state.mu.RLock()
	defer m.state.mu.RUnlock()
	messages := m.state.ctx.Messages
	if !force {
		for i := range messages {
			if messages[i].Source == core.DeferredOutputSource {
				return nil, fmt.Errorf("%s", core.DeferredOutput)
			}
		}
	}
	c := m.state.compressor
	if c == nil {
		return nil, nil
	}
	window, estimate := m.state.contextWindow, m.estimatedTokens()
	if !force && !c.ShouldAutoCompact(window, estimate) {
		return nil, nil
	}
	history := make([]types.Message, 0, len(messages))
	for _, msg := range messages {
		if !isRecordReference(msg) {
			history = append(history, msg)
		}
	}
	snap := &compactionSnapshot{
		history: history, archive: m.state.ctx.Archive, compressor: *c,
		budget: window, estimate: estimate, revision: m.state.revision,
	}
	// Prefer cache-preserving prefix fork whenever viable even if a tool pruner
	// is configured; the pruner still applies when falling back to isolated
	// compaction where cold input tokens matter.
	if m.state.prefixCacheModel != nil && c.Summarizer == nil {
		activeTools := tools
		if activeTools == nil {
			activeTools = m.state.lastTools
		}
		snap.prefixFork = m.buildPrefixForkPlanLocked(window, c, slices.Clone(activeTools))
	}
	return snap, nil
}

func (m *Manager) buildPrefixForkPlanLocked(window int, c *compaction.Compactor, tools []types.ToolDef) *prefixForkPlan {
	rawKeepStart, recent, trimmed := compaction.PlanPrefixSplit(m.state.ctx.Messages, isRecordReference, window, c)
	if rawKeepStart <= 0 {
		return nil
	}
	prefixRaw := m.state.ctx.Messages[:rawKeepStart]
	visiblePrefix := m.filterValidMessages(prefixRaw)
	if len(visiblePrefix) == 0 && strings.TrimSpace(m.state.ctx.Archive) == "" && strings.TrimSpace(m.state.ctx.CompactionBlob) == "" {
		return nil
	}
	wirePrefix := make([]types.Message, 0, len(visiblePrefix)+6)
	wirePrefix = append(wirePrefix, m.state.ctx.BuildLayer0()...)
	wirePrefix = append(wirePrefix, m.state.ctx.buildData(m.state.nativeCompaction)...)
	wirePrefix = append(wirePrefix, visiblePrefix...)
	wirePrefix = append(wirePrefix, types.Message{
		Role:    "user",
		Content: compaction.BuildCachePreservingInstruction(visiblePrefix, m.state.vision),
	})
	wirePrefix = types.ProjectReasoning(wirePrefix, m.state.reasoning)

	forkWindow := window
	if c.ModelWindow > 0 && (forkWindow <= 0 || c.ModelWindow < forkWindow) {
		forkWindow = c.ModelWindow
	}
	effectiveForkWindow := token.EffectiveWindow(forkWindow)
	outputReserve := token.OutputReserve(effectiveForkWindow, llm.MaxOutputTokensFor(c.Model))
	maxOut := outputReserve
	reasoningActive := !m.state.reasoning.Disabled &&
		(m.state.reasoning.Effort != "" || m.state.reasoning.ThinkingMode != "" ||
			m.state.reasoning.DisableEffort != "" || m.state.reasoning.Replay != 0)
	if reasoningActive && effectiveForkWindow >= 16384 {
		// Reasoning models share max_tokens between thinking and the <summary>
		// body. Keep the archive text bounded by outputReserve while giving the
		// wire request enough headroom so thinking does not truncate the summary.
		floor := min(16384, effectiveForkWindow/4)
		if maxOut < floor {
			maxOut = floor
		}
	}
	if clientMax := llm.MaxOutputTokensFor(m.state.prefixCacheModel); clientMax > 0 && maxOut > clientMax {
		maxOut = clientMax
	}
	budget, err := token.EstimateRequestBudget(wirePrefix, tools, forkWindow, maxOut, m.state.reasoning, m.state.vision, 0)
	if err != nil || (forkWindow > 0 && budget.Remaining() < 0) {
		return nil
	}
	return &prefixForkPlan{
		client:        m.state.prefixCacheModel,
		messages:      wirePrefix,
		tools:         tools,
		recent:        recent,
		trimmed:       trimmed,
		inputTokens:   budget.Messages + budget.Tools,
		outputReserve: outputReserve,
		maxOutput:     maxOut,
	}
}

// nextCompactionMaxTokens doubles a truncated compaction output limit up to
// ceiling and the remaining context window room. Returns 0 if no larger limit fits.
func nextCompactionMaxTokens(current, inputTokens, window, ceiling int) int {
	if current <= 0 {
		return 0
	}
	if ceiling <= 0 {
		ceiling = 32768
	}
	if window > 0 {
		safety := max(32, window/100)
		room := window - inputTokens - safety
		if room < ceiling {
			ceiling = room
		}
	}
	next := min(current*2, ceiling)
	if next <= current {
		return 0
	}
	return next
}
