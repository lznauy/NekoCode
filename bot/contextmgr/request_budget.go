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
		// A deterministic artifact checkpoint uses the same pressure boundary as
		// compaction. Never invalidate a warm prefix merely to shorten a request.
		shouldReduceHistory := func() bool {
			return !request.HandoffOnly && attempt == 0 && (autoCompact || budget.Total() > budget.Window) &&
				budget.Tools+budget.Output+budget.Safety <= budget.Window
		}
		if shouldReduceHistory() && m.checkpointWorkingSet() {
			messages, shape, budget, autoCompact, err = m.budgetedProjection(request)
			if err != nil {
				return nil, err
			}
		}

		// Preserve the coordinator reserve for synthesis when the current request
		// already fits. Compaction may consume only ordinary work capacity.
		shared := modelbudget.FromContext(ctx)
		canCompact := shared == nil || shared.Snapshot().WorkRemaining > 0 || budget.Total() > budget.Window
		// Automatic threshold and final request admission share one attempt.
		// The accepted request is always rebuilt after a history replacement.
		if canCompact && shouldReduceHistory() {
			applied, err := m.compact(ctx, !autoCompact, request.OutputTokens)
			if err != nil {
				if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					return nil, err
				}
				// A sibling may consume the last ordinary admission after our
				// snapshot. Keep an already fitting request usable in that race.
				if !protocol.OnlyFailure(err, modelbudget.ErrExhausted) || budget.Total() > budget.Window {
					return nil, &compactionFailure{budget: budget, cause: err}
				}
			}
			if applied {
				continue
			}
		}
		if budget.Total() > budget.Window {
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
	budget, err := token.EstimateRequestBudget(messages, request.Tools, m.state.contextWindow, request.OutputTokens, m.state.reasoning, m.state.vision, m.state.tracker.PromptEstimate())
	autoCompact := m.state.compressor != nil && m.state.compressor.ShouldAutoCompact(m.state.contextWindow, m.estimatedTokens())
	return messages, shape, budget, autoCompact, err
}
