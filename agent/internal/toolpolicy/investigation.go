package toolpolicy

import (
	"nekocode/agent/policy"
	"nekocode/tools/core"
)

// Investigation remembers only bounded execution digests from one run.
// Re-reading stays legal, including explicit freshness and regression checks.
type Investigation struct {
	seen     Digests[investigationKey]
	reminded bool
	stalled  bool
}

type investigationKey struct{ tool, args string }

func (h *Investigation) Observe(results []core.ToolCallResult) *policy.Hint {
	if h.reminded {
		return nil
	}
	// Allow an independent recheck. Only nudge after two successive
	// batches consisting entirely of known evidence.
	previous := h.stalled
	h.stalled = len(results) > 0
	for _, r := range results {
		if !comparableLookup(r) {
			h.seen = Digests[investigationKey]{}
			h.stalled = false
			return nil
		}
		x := r.Evidence.Executions[0]
		if h.seen.Remember(investigationKey{x.Tool, x.ArgumentsHash}, x.OutputHash, 64) {
			h.stalled = false
		}
	}
	if !previous || !h.stalled {
		return nil
	}
	h.reminded = true
	return &policy.Hint{Type: "repeated_evidence", Content: "An identical tool request returned the same evidence again. Reuse it if it covers the question. Recheck when inputs change, freshness matters or independent verification is required."}
}

func comparableLookup(r core.ToolCallResult) bool {
	e := r.Evidence
	if r.Error != "" || r.PermissionDenied || r.NonExecution.Stage != "" || e.FileChanged || e.PreservationFailed || e.Bounded || len(e.Executions) != 1 {
		return false
	}
	x := e.Executions[0]
	if !x.ComparableSuccess() {
		return false
	}
	switch x.Tool {
	case "read", "grep", "glob", "task_result":
		return true
	case "shell":
		p := x.Process
		// A command without test metadata must have complete output.
		return x.RawComplete && p.SuccessfulCheck() && (p.TestOutcome == "pass" || p.OutputComplete)
	}
	return false
}
