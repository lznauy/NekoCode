package token

import (
	"encoding/json"
	"fmt"
	"math"

	"nekocode/provider/types"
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

// remainingTokens returns -1 if the nonnegative costs exceed the limit.
func remainingTokens(limit int, costs ...int) int {
	for _, cost := range costs {
		if cost > limit {
			return -1
		}
		limit -= cost
	}
	return limit
}

// InputCapacity excludes the fixed costs that shortening history cannot reduce.
func (e *RequestBudgetError) InputCapacity() int {
	return remainingTokens(e.Window, e.Tools, e.Output, e.Safety)
}

// Remaining is negative for an oversized request, even at the largest window.
func (e *RequestBudgetError) Remaining() int {
	return remainingTokens(e.InputCapacity(), e.Messages, e.Calibration)
}

func (e *RequestBudgetError) Total() int {
	left := remainingTokens(math.MaxInt, e.Messages, e.Tools, e.Calibration, e.Output, e.Safety)
	return math.MaxInt - max(0, left)
}

func (e *RequestBudgetError) Error() string {
	status := "request budget exceeded"
	if e.Remaining() >= 0 {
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
	_, cost, err := EstimateTools(tools)
	if err != nil {
		return nil, err
	}
	return BudgetWithToolCost(messages, cost, window, output, reasoning, vision, calibrated), nil
}

// EstimateTools returns the same encoding used to measure the tool definitions
// so prefix tracking can hash it without a second JSON traversal.
func EstimateTools(tools []types.ToolDef) ([]byte, int, error) {
	if len(tools) == 0 {
		return nil, 0, nil
	}
	data, err := json.Marshal(tools)
	if err != nil {
		return nil, 0, fmt.Errorf("encode tool definitions for request budget: %w", err)
	}
	return data, EstimateString(string(data)) + 8*len(tools), nil
}

// BudgetWithToolCost remeasures messages and calibration after history changes.
func BudgetWithToolCost(messages []types.Message, toolCost, window, output int, reasoning types.ReasoningSettings, vision bool, calibrated int) *RequestBudgetError {
	window = EffectiveWindow(window)
	budget := &RequestBudgetError{Window: window, Output: OutputReserve(window, output), Safety: max(32, window/100), Tools: toolCost}
	budget.Messages = estimateTokens(messages, &reasoning, vision, true)
	budget.Calibration = max(0, remainingTokens(calibrated, budget.Messages, budget.Tools))
	return budget
}
