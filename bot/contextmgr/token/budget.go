package token

import (
	"encoding/json"
	"fmt"

	"nekocode/bot/provider/types"
)

// EffectiveWindow returns the configured context size or the fallback used for estimates.
func EffectiveWindow(window int) int {
	if window > 0 {
		return window
	}
	return 64000
}

// RequestBudgetError describes the final provider-visible request estimate.
// Counts remain heuristic; framing slack and output capacity are reserved
// separately instead of treating the entire window as available input.
type RequestBudgetError struct {
	Window      int
	Messages    int
	Tools       int
	Calibration int
	Output      int
	Safety      int
}

func (e *RequestBudgetError) Total() int {
	return e.Messages + e.Tools + e.Calibration + e.Output + e.Safety
}

func (e *RequestBudgetError) Error() string {
	status := "request budget exceeded"
	if e.Total() <= e.Window {
		status = "request preparation blocked"
	}
	return status + ": " + e.Details() + "; compact history, reduce request content, or select a larger context window"
}

func (e *RequestBudgetError) Details() string {
	return fmt.Sprintf("estimated %d tokens of %d window (messages=%d, tools=%d, calibration=%d, output reserve=%d, safety=%d)",
		e.Total(), e.Window, e.Messages, e.Tools, e.Calibration, e.Output, e.Safety)
}

// OutputReserve is the requested output allowance or the shared default for this window.
func OutputReserve(window, configured int) int {
	if configured > 0 {
		return configured
	}
	return min(4096, max(1, window/4))
}

func EstimateRequestBudget(messages []types.Message, tools []types.ToolDef, window, output int, reasoning types.ReasoningSettings, vision bool, calibrated int) (*RequestBudgetError, error) {
	window = EffectiveWindow(window)
	budget := &RequestBudgetError{Window: window, Output: OutputReserve(window, output), Safety: max(32, window/100)}
	budget.Messages = EstimateModelTokens(messages, reasoning, vision)
	// Message boundaries and tool-result pairing fields are omitted from the
	// content estimator but still occupy provider framing.
	for _, msg := range messages {
		budget.Messages += 8 + EstimateString(msg.ToolCallID)
	}
	if len(tools) > 0 {
		data, err := json.Marshal(tools)
		if err != nil {
			return nil, fmt.Errorf("encode tool definitions for request budget: %w", err)
		}
		budget.Tools = EstimateString(string(data)) + 8*len(tools)
	}
	budget.Calibration = max(0, calibrated-budget.Messages-budget.Tools)
	return budget, nil
}
