package budget

// DeliveryReserve estimates the space for one more tool round and its final reply.
// Each coordinator owns its estimate. The shared token ledger remains authoritative.
type DeliveryReserve struct{ recent int }

func (s DeliveryReserve) AllowsWork(remaining int64, messages, tools, maxOutput int) bool {
	return remaining > int64(tools)+2*int64(messages)+s.Reserve(maxOutput)
}

// Smooth out one unusually long generation. Bound the estimate so a long
// reasoning trace cannot monopolize the remaining tool budget.
func (s *DeliveryReserve) Observe(tokens int) {
	if tokens <= 0 {
		return
	}
	tokens = min(tokens, 1024)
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
