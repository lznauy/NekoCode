package budget

import "context"

// DeliveryReserve estimates the space for one more tool round and its final reply.
// Each coordinator owns its estimate. The shared token ledger remains authoritative.
type DeliveryReserve struct {
	recent   int
	lastCost int64
}

// SharedDeliveryDue forecasts a tool round plus a reply at this coordinator's
// own cost. Other actors spend the same budget but have different histories.
func (r DeliveryReserve) SharedDeliveryDue(ctx context.Context) bool {
	s, _ := ctx.Value(contextKey{}).(scope)
	if s.role != Coordinator || r.lastCost <= 0 {
		return false
	}
	b := s.budget.Snapshot()
	return b.ExternalTokenLimit > 0 && (b.ExternalTokenLimit-b.ObservedTokens)/r.lastCost < 2
}

func (s DeliveryReserve) AllowsWork(remaining int64, messages, tools, maxOutput int) bool {
	return remaining > int64(tools)+2*int64(messages)+s.Reserve(maxOutput)
}

func (s *DeliveryReserve) Observe(prompt, completion int) {
	s.lastCost = int64(prompt) + int64(completion)
	if completion <= 0 {
		return
	}
	// Smooth and bound the output estimate for the per-run reserve.
	tokens := min(completion, 1024)
	if s.recent == 0 {
		s.recent = tokens
		return
	}
	s.recent = (s.recent + tokens + 1) / 2
}

func (s *DeliveryReserve) Reserve(maxOutput int) int64 {
	n := max(64, s.recent)
	if maxOutput > 0 {
		n = min(n, maxOutput)
	}
	// Next tool call output, its replay in history and the final answer.
	return 3 * int64(n)
}
