package contextmgr

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	modelbudget "nekocode/agent/budget"
	"nekocode/agent/contextmgr/internal/prefix"
	"nekocode/agent/contextmgr/token"
	httputil "nekocode/internal/httpx"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools/core"
)

type RequestBudgetError = token.RequestBudgetError

type compactionFailure struct {
	budget *RequestBudgetError
	cause  error
}

func (e *compactionFailure) Error() string {
	var upstream *httputil.HTTPError
	hint := ""
	if errors.As(e.cause, &upstream) && upstream.StatusCode == http.StatusPaymentRequired {
		hint = "summary provider requires payment (HTTP 402). Restore credit or switch provider credentials, then resume the session. "
	}
	return fmt.Sprintf("automatic compaction failed: %s%v\nRequest budget: %s", hint, e.cause, e.budget.Details())
}

func (e *compactionFailure) Unwrap() []error {
	return []error{e.cause, e.budget}
}

// PrepareRequest is the last context boundary before an inference call. It
// validates the assembled request, compacts at most once, then rebuilds and
// checks again. Transient messages are included without persisting them.
func (m *Manager) PrepareRequest(ctx context.Context, request ModelRequest) ([]types.Message, error) {
	return m.prepareRequest(ctx, request, nil)
}

// PrepareHandoffRequest can trade unused completion capacity for history.
// Callers must apply the returned token limit to the same provider request.
func (m *Manager) PrepareHandoffRequest(ctx context.Context, request ModelRequest) ([]types.Message, int, error) {
	request.HandoffOnly = true
	limit := request.OutputTokens
	messages, err := m.prepareRequest(ctx, request, &limit)
	return messages, limit, err
}

func (m *Manager) prepareRequest(ctx context.Context, request ModelRequest, outputLimit *int) ([]types.Message, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	original := request.ExtraMessages
	for attempt := 0; attempt < 2; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// Budget observations belong inside the final request estimate and only
		// in its transient tail, never appended after context admission.
		if err := modelbudget.CheckTokens(ctx); err != nil {
			return nil, err
		}
		request.ExtraMessages = original[:len(original):len(original)]
		for _, notice := range []string{modelbudget.Notice(ctx), modelbudget.TokenNotice(ctx)} {
			if notice == "" {
				continue
			}
			request.ExtraMessages = append(request.ExtraMessages, types.Message{Role: "user", Content: notice, Source: types.MessageSourceRuntimeEvent})
		}
		messages, shape, budget, pressure, err := m.budgetedProjection(request, outputLimit)
		if err != nil {
			return nil, err
		}
		// Re-evaluate after checkpointing. Fixed costs cannot be reduced
		// by shortening history, and a summary gets only one attempt.
		historyDeficit := func() int {
			if request.HandoffCorrection || attempt != 0 || budget.InputCapacity() < 0 {
				return 0
			}
			if budget.Remaining() >= 0 {
				return pressure
			}
			// Remaining reports any overflow as -1. Total saturates at MaxInt.
			return max(pressure, budget.Total()-budget.Window, 1)
		}
		// Preserve the coordinator reserve for synthesis when the current request
		// already fits. Compaction may consume only ordinary work capacity.
		shared := modelbudget.FromContext(ctx)
		canCompact := shared == nil || shared.Snapshot().WorkRemaining > 0 || (!request.HandoffOnly && budget.Remaining() < 0)
		// When a cache-preserving summarizer is available and the request still
		// fits within the window, only shrink old working-set previews if doing
		// so covers the full deficit and avoids calling the summarizer; otherwise
		// leave the warm KV prefix untouched for cache-preserving summary.
		if deficit := historyDeficit(); deficit > 0 {
			var shrunk bool
			if canCompact && budget.Remaining() >= 0 && m.hasPrefixCacheSummarizer() {
				shrunk = m.checkpointWorkingSetIfSufficient(deficit)
			} else {
				shrunk = m.checkpointWorkingSet(deficit)
			}
			if shrunk {
				messages, shape, budget, pressure, err = m.budgetedProjection(request, outputLimit)
				if err != nil {
					return nil, err
				}
			}
		}

		// Automatic threshold and final request admission share one attempt.
		// The accepted request is always rebuilt after a history replacement.
		if canCompact && historyDeficit() > 0 {
			applied, err := m.compact(ctx, pressure <= 0, budget.Output, request.Tools)
			if err != nil {
				if errors.Is(err, modelbudget.ErrTokenLimit) {
					return nil, modelbudget.ErrTokenLimit
				}
				if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					return nil, err
				}
				// A sibling may consume the last ordinary admission after our
				// snapshot. Keep an already fitting request usable in that race.
				if !protocol.OnlyFailure(err, modelbudget.ErrExhausted) || budget.Remaining() < 0 {
					return nil, &compactionFailure{budget: budget, cause: err}
				}
			}
			if applied {
				continue
			}
		}
		if budget.Remaining() < 0 {
			return nil, budget
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		m.state.mu.Lock()
		m.state.prefix.Observe(shape)
		if !request.HandoffCorrection {
			m.state.lastTools = slices.Clone(request.Tools)
		}
		m.state.mu.Unlock()
		return messages, nil
	}
	panic("unreachable request preparation state")
}

func (m *Manager) budgetedProjection(request ModelRequest, outputLimit *int) ([]types.Message, prefix.Shape, *RequestBudgetError, int, error) {
	messages, shape, cost, err := m.projectRequest(request, false)
	if err != nil {
		return nil, shape, nil, 0, err
	}
	m.state.mu.RLock()
	calibrated := m.state.tracker.PromptEstimate()
	if request.HandoffCorrection {
		calibrated = 0
	}
	budget := token.BudgetWithToolCost(messages, cost, m.state.contextWindow, request.OutputTokens, m.state.reasoning, m.state.vision, calibrated)
	pressure := 0
	if c := m.state.compressor; c != nil && !request.HandoffCorrection && !request.HandoffOnly {
		pressure = max(0, m.estimatedTokens()-c.Threshold(m.state.contextWindow)+1)
	}
	m.state.mu.RUnlock()
	// Apply the same checks and output fitting after every history change.
	for i := range messages {
		if messages[i].Source == core.DeferredOutputSource {
			return nil, shape, nil, 0, fmt.Errorf("%w; %s", budget, core.DeferredOutput)
		}
	}
	if outputLimit != nil {
		*outputLimit = fitHandoffOutput(budget, request.OutputTokens)
	}
	return messages, shape, budget, pressure, nil
}

// Preserve the configured cap when possible. If less than a normal report
// allowance remains, prefer compacting old history over clipping the report.
func fitHandoffOutput(budget *RequestBudgetError, configured int) int {
	if configured <= 0 || budget.Remaining() >= 0 {
		return configured
	}
	budget.Output = 0
	room := budget.Remaining()
	budget.Output = max(min(4096, configured), room)
	return budget.Output
}
