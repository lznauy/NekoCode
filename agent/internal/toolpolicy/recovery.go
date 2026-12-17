package toolpolicy

import (
	"nekocode/agent/policy"
	"nekocode/tools/core"
)

// retryFailures compares adjacent serial batches in one run. Keep only digests and scheduler task IDs:
// tool output is untrusted and must never become a policy instruction.
type retryFailures struct {
	last     failureKey
	repeated bool
}

type failureKey struct {
	tool, args, output, problem string
	exit                        int
	waitingTask                 string
}

func failedCall(r *core.ToolCallResult) failureKey {
	if r.PermissionDenied || r.NonExecution.Stage != "" || r.Evidence.PreservationFailed {
		return failureKey{}
	}
	if r.Name == "task_submit" {
		return submissionFailure(r)
	}
	e := r.Evidence
	if e.FileChanged || e.Bounded || len(e.Executions) != 1 {
		return failureKey{}
	}
	x := e.Executions[0]
	if x.Status != "error" || x.Tool == "" || x.ArgumentsHash == "" || x.Artifact.Incomplete {
		return failureKey{}
	}
	key := failureKey{tool: x.Tool, args: x.ArgumentsHash, output: x.OutputHash, problem: x.ErrorHash}
	if p := x.Process; p.State != "" {
		if p.State != "exited" || !p.FailedExit() || !p.OutputComplete {
			return failureKey{}
		}
		key.exit = p.ExitCode
		// Process handles vary between runs of the same command.
		if p.SampleHash != "" {
			key.output = p.SampleHash
		}
	} else if x.ErrorHash == "" {
		return failureKey{}
	}
	if key.output == "" {
		return failureKey{}
	}
	return key
}

func (f *retryFailures) observe(key failureKey) *policy.Hint {
	if key != f.last {
		*f = retryFailures{last: key}
		return nil
	}
	if key.tool == "" || f.repeated {
		return nil
	}
	f.repeated = true
	if key.waitingTask != "" {
		return nil
	}
	if key.tool == "task_submit" {
		return submissionHint()
	}
	return &policy.Hint{Type: "repeated_failure", Content: "The same call failed twice with unchanged evidence. Check the failing input or prerequisite before retrying. Verify any side effects first. If blocked, report the missing prerequisite and preserve completed work."}
}

// Guidance emits at most one advisory per batch. Both observers must see
// every batch to reset their independent histories.
type Guidance struct {
	investigation    Investigation
	failures         retryFailures
	lastShellDenials map[string]bool
	denialReminded   bool
}

func (g *Guidance) observe(results []core.ToolCallResult, key failureKey) *policy.Hint {
	hint := g.investigation.Observe(results)
	if failure := g.failures.observe(key); failure != nil {
		return failure
	}
	if g.repeatedShellDenial(results) {
		return &policy.Hint{Type: "repeated_shell_denial", Content: "The same shell permission restriction blocked multiple calls before execution. Stop repeating that pattern. Use available evidence or an allowed read-only tool such as list, tree or glob. If still blocked, report the limitation."}
	}
	return hint
}

// Compare with the last batch containing denials. Parallel calls cannot
// react to each other, and their order must not affect the next batch.
func (g *Guidance) repeatedShellDenial(results []core.ToolCallResult) bool {
	if g.denialReminded {
		return false
	}
	var current map[string]bool
	for i := range results {
		r := &results[i]
		n := &r.NonExecution
		if !r.PermissionDenied || n.Tool != "shell" || n.Stage != "permission" || n.Outcome != "blocked" || n.ReasonHash == "" {
			continue
		}
		if g.lastShellDenials[n.ReasonHash] {
			g.lastShellDenials = nil
			g.denialReminded = true
			return true
		}
		if current == nil {
			current = make(map[string]bool)
		}
		current[n.ReasonHash] = true
	}
	if current != nil {
		g.lastShellDenials = current
	}
	return false
}

func (g *Guidance) RepeatedFailure() bool { return g.failures.repeated }

// ObserveBatch compares only evidence belonging to this batch. Both the
// coordinator and workers use the identities resolved by the executor.
func (g *Guidance) ObserveBatch(calls []core.ToolCallItem, results []core.ToolCallResult) (hint *policy.Hint, taskID string, requireComplete bool) {
	if !matchesBatch(calls, results) {
		return g.observe(nil, failureKey{}), "", false
	}
	if len(calls) != 1 {
		return g.observe(results, failureKey{}), "", false
	}
	name, args := calls[0].Effective()
	key := failedCall(&results[0])
	if key.waitingTask != "" && args["resume_id"] != key.waitingTask {
		return g.observe(nil, failureKey{}), "", false
	}
	hint = g.observe(results, key)
	if hint != nil {
		return hint, "", false
	}
	if key.waitingTask != "" && g.RepeatedFailure() {
		return nil, key.waitingTask, false
	}
	// A pinned attempt, page or shared reference may be historical.
	if name == "task_result" && calls[0].ID != "" && len(args) == 1 && comparableLookup(results[0]) {
		id, _ := args["id"].(string)
		return nil, id, true
	}
	return nil, "", false
}

func matchesBatch(calls []core.ToolCallItem, results []core.ToolCallResult) bool {
	if len(calls) != len(results) {
		return false
	}
	for i := range calls {
		name, _ := calls[i].Effective()
		r := &results[i]
		if calls[i].ID != r.ID || name != r.Name {
			return false
		}
		if n := r.NonExecution; n.Stage != "" && (n.CallID != r.ID || n.Tool != name) {
			return false
		}
		for j := range r.Evidence.Executions {
			x := &r.Evidence.Executions[j]
			if x.CallID != r.ID || x.Tool != name {
				return false
			}
		}
	}
	return true
}
