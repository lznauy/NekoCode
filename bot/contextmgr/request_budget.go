package contextmgr

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"nekocode/bot/contextmgr/internal/prefix"
	"nekocode/bot/contextmgr/token"
	"nekocode/bot/extension/tool/runtime/core"
	"nekocode/bot/provider/types"
	"nekocode/protocol"
	httputil "nekocode/util/http"
	"nekocode/util/modelbudget"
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
	// Budget observations belong inside the final request estimate and only
	// in its transient tail, never appended after context admission.
	if notice := modelbudget.Notice(ctx); notice != "" {
		request.ExtraMessages = append(append([]types.Message(nil), request.ExtraMessages...), types.Message{Role: "user", Content: notice, Source: types.MessageSourceRuntimeEvent})
	}
	for attempt := 0; attempt < 2; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		messages, shape, budget, autoCompact, err := m.budgetedProjection(request)
		if err != nil {
			return nil, err
		}
		for _, msg := range messages {
			if msg.Source == core.DeferredOutputSource {
				return nil, fmt.Errorf("%w; %s", budget, core.DeferredOutput)
			}
		}
		if outputLimit != nil {
			*outputLimit = fitHandoffOutput(budget, request.OutputTokens)
		}
		// A deterministic artifact checkpoint uses the same pressure boundary as
		// compaction. Never invalidate a warm prefix merely to shorten a request.
		shouldReduceHistory := func() bool {
			return !request.HandoffCorrection && attempt == 0 && ((!request.HandoffOnly && autoCompact) || budget.Remaining() < 0) &&
				budget.InputCapacity() >= 0
		}
		if shouldReduceHistory() && m.checkpointWorkingSet() {
			messages, shape, budget, autoCompact, err = m.budgetedProjection(request)
			if err != nil {
				return nil, err
			}
			if outputLimit != nil {
				*outputLimit = fitHandoffOutput(budget, request.OutputTokens)
			}
		}

		// Preserve the coordinator reserve for synthesis when the current request
		// already fits. Compaction may consume only ordinary work capacity.
		shared := modelbudget.FromContext(ctx)
		canCompact := shared == nil || shared.Snapshot().WorkRemaining > 0 || (!request.HandoffOnly && budget.Remaining() < 0)
		// Automatic threshold and final request admission share one attempt.
		// The accepted request is always rebuilt after a history replacement.
		if canCompact && shouldReduceHistory() {
			applied, err := m.compact(ctx, !autoCompact, budget.Output)
			if err != nil {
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
		m.state.mu.Unlock()
		return messages, nil
	}
	panic("unreachable request preparation state")
}

func (m *Manager) budgetedProjection(request ModelRequest) ([]types.Message, prefix.Shape, *RequestBudgetError, bool, error) {
	messages, shape := m.projectRequest(request, false)
	m.state.mu.RLock()
	defer m.state.mu.RUnlock()
	calibrated := m.state.tracker.PromptEstimate()
	if request.HandoffCorrection {
		calibrated = 0
	}
	budget, err := token.EstimateRequestBudget(messages, request.Tools, m.state.contextWindow, request.OutputTokens, m.state.reasoning, m.state.vision, calibrated)
	autoCompact := !request.HandoffCorrection && m.state.compressor != nil && m.state.compressor.ShouldAutoCompact(m.state.contextWindow, m.estimatedTokens())
	return messages, shape, budget, autoCompact, err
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
