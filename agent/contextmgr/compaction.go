package contextmgr

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"nekocode/agent/contextmgr/internal/compaction"
	"nekocode/agent/contextmgr/token"
	"nekocode/protocol"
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

type compactionSnapshot struct {
	compressor compaction.Compactor
	history    []types.Message
	archive    string
	budget     int
	estimate   int
	revision   uint64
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
	return m.compact(ctx, false, 0)
}

// Summarize compacts the current history regardless of its token occupancy.
// It reports whether any messages were actually replaced.
func (m *Manager) Summarize(ctx context.Context) (bool, error) {
	applied, err := m.compact(ctx, true, 0)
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
		if msg.DeferredContent == "" || len(msg.DeferredContent) > core.MaxOutputBytes {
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

func (m *Manager) compact(ctx context.Context, force bool, outputTokens int) (applied bool, resultErr error) {
	m.compactionMu.Lock()
	defer m.compactionMu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}

	snap, err := m.compactionInput(force)
	if err != nil || snap == nil {
		return false, err
	}
	// Recheck the current revision after narrowing archived previews.
	if !force && m.checkpointWorkingSet(snap.estimate-snap.compressor.Threshold(snap.budget)+1) {
		snap, err = m.compactionInput(false)
		if err != nil {
			return false, err
		}
		if snap == nil {
			return true, nil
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
	inner := compressor.Summarizer
	if compressor.Model != nil {
		inner = m.streamingSummarizer(ctx, snap, func(delta string) {
			if hooks.Observe != nil {
				streamed.WriteString(delta)
				ev.Status, ev.Delta = protocol.CompactionDelta, delta
				hooks.Observe(ctx, ev)
			}
		})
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

	// Optional relevance pruning (e.g. Jev): stale tool results in the
	// summarized prefix are replaced by placeholders before the summarizer
	// runs. Fail-open — pruner errors leave history untouched.
	archive, recent, trimmed, err := compressor.Summarize(snap.history, snap.archive, snap.budget, func(history []types.Message, keepStart int) []types.Message {
		return m.pruneStaleToolResults(ctx, history, keepStart)
	})
	if err != nil {
		if !force {
			return false, fmt.Errorf("auto compact failed: %w", err)
		}
		return false, err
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
	candidate.Archive, candidate.Messages = archive, recent
	projected := append(candidate.BuildLayer0(), candidate.BuildData()...)
	projected = append(projected, recent...)
	finalBudget, err := token.EstimateRequestBudget(projected, nil, snap.budget, outputTokens, m.state.reasoning, m.state.vision, 0)
	if err != nil {
		return false, err
	}
	if finalBudget.Remaining() < 0 {
		return false, finalBudget
	}
	recent = m.withRecordReferences(recent, finalBudget.Remaining())
	if err := ctx.Err(); err != nil {
		return false, err
	}
	m.state.ctx.Archive = archive
	m.state.ctx.Messages = recent
	for i := range m.state.ctx.Messages {
		m.state.ctx.Messages[i].ReadID = ""
	}
	m.restoreRuntimeContextLocked()
	m.state.revision++
	m.state.compactCount++
	m.state.prefix.MarkCompacted()
	m.state.trimCount += trimmed
	m.state.tracker.RecordPrompt(m.totalTokenEstimate())

	used := m.estimatedTokens()
	ev.Summary, ev.AfterTokens, ev.AfterMessages = archive, used, len(m.state.ctx.Messages)
	return true, nil
}

func contextFullError(used, budget int) error {
	budget = token.EffectiveWindow(budget)
	return fmt.Errorf("context full: %d tokens used of %d budget (only %d remaining)",
		used, budget, budget-used)
}

// Copy history and the active strategy together only when a summary is needed.
// Deferred results block automatic calls even below the compaction threshold.
func (m *Manager) compactionInput(force bool) (*compactionSnapshot, error) {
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
	return &compactionSnapshot{
		history: history, archive: m.state.ctx.Archive, compressor: *c,
		budget: window, estimate: estimate, revision: m.state.revision,
	}, nil
}
