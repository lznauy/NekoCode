package toolpolicy

import (
	"errors"
	"strings"
	"testing"

	"nekocode/agent/policy"
	"nekocode/protocol"
	"nekocode/tools/core"
)

// Build the matching dispatch for result-only fixtures.
func observeResults(g *Guidance, results []core.ToolCallResult) *policy.Hint {
	calls := make([]core.ToolCallItem, len(results))
	for i := range results {
		r := &results[i]
		calls[i] = core.ToolCallItem{ID: r.ID, Name: r.Name}
		var pending *protocol.PendingDelivery
		if errors.As(r.Cause, &pending) {
			calls[i].Args = map[string]any{"resume_id": pending.TaskID}
		}
	}
	hint, _, _ := g.ObserveBatch(calls, results)
	return hint
}

func TestRetryFailuresOnlyMatchesAdjacentFailures(t *testing.T) {
	x := protocol.ExecutionReceipt{Tool: "read", Status: "error", ArgumentsHash: "a", ErrorHash: "err", OutputHash: "out"}
	batch := func(x protocol.ExecutionReceipt) []core.ToolCallResult {
		return []core.ToolCallResult{{Name: x.Tool, Evidence: protocol.ToolEvidence{Executions: []protocol.ExecutionReceipt{x}}}}
	}
	failed := batch(x)
	var f Guidance
	for i, b := range [][]core.ToolCallResult{failed, failed, failed, nil, failed, failed} {
		if got := observeResults(&f, b) != nil; got != (i == 1 || i == 5) {
			t.Fatalf("turn %d hint=%t", i, got)
		}
	}
	for _, change := range []func(*protocol.ExecutionReceipt){
		func(r *protocol.ExecutionReceipt) { r.Status = "success" },
		func(r *protocol.ExecutionReceipt) { r.Status = "cancelled" },
		func(r *protocol.ExecutionReceipt) { r.ArgumentsHash = "other" },
		func(r *protocol.ExecutionReceipt) { r.ErrorHash = "other" },
		func(r *protocol.ExecutionReceipt) { r.Tool = "grep" },
		func(r *protocol.ExecutionReceipt) { r.OutputHash = "other" },
	} {
		other := x
		change(&other)
		if observeResults(&f, batch(other)) != nil || f.RepeatedFailure() || observeResults(&f, failed) != nil {
			t.Fatal(other)
		}
	}
	denied := batch(x)
	denied[0].PermissionDenied = true
	for _, b := range [][]core.ToolCallResult{denied, {failed[0], failed[0]}} {
		for range 2 {
			if observeResults(&f, b) != nil {
				t.Fatal("ambiguous failure")
			}
		}
		if f.RepeatedFailure() {
			t.Fatal("ambiguous failure")
		}
	}
	x.Tool = "shell"
	x.ErrorHash = ""
	x.Process = protocol.ProcessObservation{State: "exited", ExitCodeKnown: true, ExitCode: 1, OutputComplete: true, SampleHash: "sample"}
	observeResults(&f, batch(x))
	x.OutputHash = "new process handle"
	if observeResults(&f, batch(x)) == nil {
		t.Fatal("missed identical command failure")
	}
	x.Process.ExitCode = 2
	if observeResults(&f, batch(x)) != nil || f.RepeatedFailure() {
		t.Fatal("new exit status")
	}
}

func TestRepeatedShellDenialAcrossMixedBatches(t *testing.T) {
	var g Guidance
	denied := core.NotExecuted(t.Context(), core.ToolCallItem{ID: "1", Name: "shell"}, "permission", "private reason")
	denied.PermissionDenied = true
	read := core.ToolCallResult{Name: "read"}
	if observeResults(&g, []core.ToolCallResult{denied}) != nil || observeResults(&g, []core.ToolCallResult{read}) != nil {
		t.Fatal("premature hint")
	}
	hint := observeResults(&g, []core.ToolCallResult{read, denied})
	if hint == nil || hint.Type != "repeated_shell_denial" || g.RepeatedFailure() {
		t.Fatal("denial should only trigger an advisory")
	}
	if observeResults(&g, []core.ToolCallResult{denied}) != nil {
		t.Fatal("hint repeated")
	}
}

func TestShellRetryFeedback(t *testing.T) {
	failure := func(args, exception string) core.ToolCallResult {
		return core.ToolCallResult{Name: "shell", Output: "status: failed\noutput:\nTraceback (most recent call last):\n  File \"/project/planner.py\", line 42, in run\n    raise error\n" + exception + ": private detail\n",
			Evidence: protocol.ToolEvidence{Executions: []protocol.ExecutionReceipt{{Tool: "shell", ArgumentsHash: args, Status: "error",
				Process: protocol.ProcessObservation{State: "exited", ExitCodeKnown: true, ExitCode: 1, OutputComplete: true}}}}}
	}
	var g Guidance
	first, second := failure("same", "KeyError"), failure("same", "ValueError")
	for _, r := range []core.ToolCallResult{first, second} {
		r.Evidence.Executions[0].OutputHash = core.EvidenceHash([]byte(r.Output))
		if hint := observeResults(&g, []core.ToolCallResult{r}); hint != nil {
			t.Fatal("different failures must not trigger a replay hint", hint)
		}
	}
	hint := observeResults(&g, []core.ToolCallResult{second})
	if hint == nil || hint.Type != "repeated_failure" || strings.Contains(hint.Content, "private") {
		t.Fatal(hint)
	}
}

func TestDigestsReplaceAndEvictOneAtATime(t *testing.T) {
	var h Digests[string]
	if !h.Remember("a", "1", 2) || !h.Remember("b", "2", 2) || !h.Remember("a", "3", 2) || h.Remember("a", "3", 2) {
		t.Fatal("changed or repeated digest misclassified")
	}
	if !h.Remember("c", "4", 2) || h.Remember("b", "2", 2) || !h.Remember("a", "3", 2) || h.Len() != 2 {
		t.Fatal("new keys must only evict the oldest entry")
	}
}

func TestShellDenialRequiresAnotherBatch(t *testing.T) {
	var g Guidance
	calls := []core.ToolCallItem{{ID: "one", Name: "proxy", EffectiveName: "shell"}, {ID: "two", Name: "proxy", EffectiveName: "shell"}}
	results := make([]core.ToolCallResult, len(calls))
	for i, call := range calls {
		results[i] = core.NotExecuted(t.Context(), call, "permission", "private reason")
		results[i].PermissionDenied = true
	}
	if h, _, _ := g.ObserveBatch(calls, results); h != nil {
		t.Errorf("parallel denials were mistaken for a retry: %v", h)
	}
	if h, _, _ := g.ObserveBatch(calls[:1], results[:1]); h == nil || h.Type != "repeated_shell_denial" {
		t.Errorf("lost repeated effective denial: %v", h)
	}
}

func TestShellDenialViaProxy(t *testing.T) {
	var g Guidance
	call := core.ToolCallItem{ID: "one", Name: "proxy", EffectiveName: "shell"}
	denied := core.NotExecuted(t.Context(), call, "permission", "private reason")
	denied.PermissionDenied = true
	for i := range 2 {
		h, _, _ := g.ObserveBatch([]core.ToolCallItem{call}, []core.ToolCallResult{denied})
		if (h != nil) != (i == 1) {
			t.Fatalf("batch %d hint %v", i, h)
		}
	}
}

func TestForeignDenialInMixedBatchCannotPrimeReminder(t *testing.T) {
	var g Guidance
	calls := []core.ToolCallItem{{ID: "read", Name: "read"}, {ID: "shell", Name: "shell"}}
	denied := core.NotExecuted(t.Context(), calls[1], "permission", "same reason")
	denied.PermissionDenied = true
	foreign := denied
	foreign.NonExecution.CallID = "earlier"
	g.ObserveBatch(calls, []core.ToolCallResult{{ID: "read", Name: "read"}, foreign})
	if h, _, _ := g.ObserveBatch(calls[1:], []core.ToolCallResult{denied}); h != nil {
		t.Fatal(h)
	}
}

func TestDenialComparisonIgnoresParallelOrder(t *testing.T) {
	for _, id := range []string{"first", "second"} {
		t.Run(id, func(t *testing.T) {
			var g Guidance
			denied := func(id string) core.ToolCallResult {
				r := core.NotExecuted(t.Context(), core.ToolCallItem{ID: id, Name: "shell"}, "permission", id)
				r.PermissionDenied = true
				return r
			}
			if h := observeResults(&g, []core.ToolCallResult{denied("first"), denied("second")}); h != nil {
				t.Fatal(h)
			}
			if h := observeResults(&g, []core.ToolCallResult{denied(id)}); h == nil || h.Type != "repeated_shell_denial" {
				t.Fatal("parallel order hid repeated denial")
			}
		})
	}
}
