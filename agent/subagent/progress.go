package subagent

import (
	"nekocode/agent/internal/toolpolicy"
	"nekocode/tools/core"
)

const progressWindow = 512

// Local to one attempt. Execution hashes are evidence of new work, never
// proof that a check passed. A silent running process gets one grace interval.
type attemptProgress struct {
	seen                  toolpolicy.Digests[[3]string]
	fresh, waiting, grace bool
}

func (p *attemptProgress) observe(results []core.ToolCallResult) {
	p.waiting = false
	for _, r := range results {
		if r.Error != "" || r.Evidence.PreservationFailed {
			continue
		}
		for _, x := range r.Evidence.Executions {
			if x.Process.State == "running" {
				p.waiting = true
				if x.Process.NewOutputBytes == 0 {
					continue
				}
			}
			if !x.ComparableSuccess() {
				continue
			}
			k := [3]string{x.Tool, x.ArgumentsHash, x.OutputHash}
			if p.seen.Remember(k, "", progressWindow) {
				p.fresh = true
			}
		}
	}
}

func (p *attemptProgress) advance() bool {
	// Rechecks near the boundary do not invalidate earlier progress.
	if p.fresh {
		p.fresh = false
		return true
	}
	if p.waiting && !p.grace {
		p.grace = true
		return true
	}
	return false
}
