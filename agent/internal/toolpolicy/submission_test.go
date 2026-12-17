package toolpolicy

import (
	"errors"
	"fmt"
	"testing"

	"nekocode/protocol"
	"nekocode/tools/core"
	"nekocode/tools/taskbridge"
)

func TestSubmissionFailures(t *testing.T) {
	var s Guidance
	bad := []core.ToolCallResult{{Name: "task_submit", Error: "bad", Cause: fmt.Errorf("tool: %w", &taskbridge.InvalidSubmission{Err: errors.New("invalid resume_id")})}}
	other := []core.ToolCallResult{{Name: "task_submit", Error: "bad", Cause: &taskbridge.InvalidSubmission{Err: errors.New("invalid group")}}}
	if observeResults(&s, bad) != nil || observeResults(&s, other) != nil {
		t.Fatal("different rejections matched")
	}
	if hint := observeResults(&s, other); hint == nil || hint.Type != "invalid_submission" {
		t.Fatalf("wrong hint %+v", hint)
	}
	for _, reset := range [][]core.ToolCallResult{nil, {{Name: "task_submit"}}, {{Name: "task_submit", PermissionDenied: true, Error: "bad", Cause: bad[0].Cause}}, {{Name: "task_submit", Error: "bad", Cause: errors.New("bad")}}} {
		if observeResults(&s, bad) != nil || observeResults(&s, bad) == nil || observeResults(&s, bad) != nil || observeResults(&s, reset) != nil {
			t.Fatal("unexpected rejection or reset")
		}
	}
}

func TestPendingResumeGuidance(t *testing.T) {
	pending := func(id, prompt string) core.ToolCallResult {
		err := &protocol.PendingDelivery{TaskID: id}
		x := protocol.ExecutionReceipt{CallID: "call", Tool: "task_submit", Status: "error", ErrorHash: core.EvidenceHash([]byte(err.Error())), ArgumentsHash: core.EvidenceHash([]byte(prompt))}
		return core.ToolCallResult{ID: "call", Name: x.Tool, Error: "same visible text", Cause: errors.Join(err), Evidence: protocol.ToolEvidence{Executions: []protocol.ExecutionReceipt{x}}}
	}
	var g Guidance
	if observeResults(&g, []core.ToolCallResult{pending("other", "continue")}) != nil {
		t.Fatal("first rejection triggered hint")
	}
	for i := 0; i < 10; i++ {
		hint := observeResults(&g, []core.ToolCallResult{pending("worker", fmt.Sprint(i))})
		if hint != nil || g.RepeatedFailure() != (i > 0) {
			t.Fatalf("attempt %d, repeated=%v hint=%+v", i+1, g.RepeatedFailure(), hint)
		}
	}
	r := pending("worker", "continue")
	spoof := r
	spoof.Cause = errors.New(r.Cause.Error())
	denied := r
	denied.PermissionDenied = true
	recovered := r
	recovered.Error = ""
	ambiguous := r
	ambiguous.Evidence.Executions = append(ambiguous.Evidence.Executions, protocol.ExecutionReceipt{Status: "success"})
	for _, reset := range [][]core.ToolCallResult{{spoof}, {denied}, {recovered}, {ambiguous}, {r, r}, {{Name: "task_result"}}} {
		if observeResults(&g, reset) != nil || g.RepeatedFailure() || observeResults(&g, []core.ToolCallResult{r}) != nil {
			t.Fatalf("did not reset after %+v", reset)
		}
	}
}

func TestWaitTargetUsesSchedulerIdentity(t *testing.T) {
	var g Guidance
	calls := []core.ToolCallItem{{ID: "resume", Name: "task_submit", Args: map[string]any{"resume_id": "owner"}}}
	results := []core.ToolCallResult{{ID: "resume", Name: "task_submit", Error: "rejected", Cause: &protocol.PendingDelivery{TaskID: "owner"}, Evidence: protocol.ToolEvidence{Executions: []protocol.ExecutionReceipt{{CallID: "resume", Tool: "task_submit", Status: "error", ErrorHash: "first"}}}}}
	if _, id, _ := g.ObserveBatch(calls, results); id != "" {
		t.Fatal("first rejection ended the turn")
	}
	results[0].Evidence.Executions[0].ErrorHash = "different localized diagnostic"
	if _, id, complete := g.ObserveBatch(calls, results); id != "owner" || complete {
		t.Fatal("lost scheduler identity")
	}
	calls[0].Args["resume_id"] = "other"
	if _, id, _ := g.ObserveBatch(calls, results); id != "" {
		t.Fatal("mismatched request yielded")
	}
}

func TestExpandTaskRequest(t *testing.T) {
	const original = "审查\n保留 $request 和符号"
	calls := []core.ToolCallItem{
		{Name: "task_submit", Args: map[string]any{"prompt": "$request"}},
		{Name: "task_submit", Args: map[string]any{"prompt": "part $request"}},
		{Name: "other", Args: map[string]any{"prompt": "$request"}},
		{Name: "task_submit", Args: map[string]any{"prompt": "$request", "resume_id": "old"}},
		{Name: "task_submit", Args: map[string]any{"prompt": "$request\n\n工作区根目录"}},
		{Name: "task_submit", Args: map[string]any{"prompt": "$request_suffix"}},
	}
	ResolveTaskPrompts(calls, original, false)
	for i, want := range []any{original, "part $request", "$request", nil, original + "\n\n工作区根目录", "$request_suffix"} {
		if got := calls[i].Args["prompt"]; got != want {
			t.Errorf("call %d got %v, want %v", i, got, want)
		}
	}
	calls[0].Args["prompt"] = "$request"
	ResolveTaskPrompts(calls, "", false)
	if _, ok := calls[0].Args["prompt"]; ok {
		t.Fatal("forwarded an unavailable request")
	}
}

func TestDefaultInspectionRequest(t *testing.T) {
	const input = "调研下当前harness的三种模式底层原理设计"
	fresh := func() core.ToolCallItem {
		return core.ToolCallItem{Name: "task_submit", Args: map[string]any{"tool_scope": "inspect"}}
	}
	call := fresh()
	ResolveTaskPrompts([]core.ToolCallItem{call}, input, true)
	if call.Args["prompt"] != input {
		t.Fatal(call.Args)
	}
	for _, key := range []string{"resume_id", "fork_from", "after", "inputs", "prompt", "tool_scope"} {
		call = fresh()
		call.Args[key] = "explicit"
		ResolveTaskPrompts([]core.ToolCallItem{call}, input, true)
		if call.Args[key] != "explicit" || key != "prompt" && call.Args["prompt"] != nil {
			t.Fatal(call.Args)
		}
	}
	call = fresh()
	ResolveTaskPrompts([]core.ToolCallItem{call, fresh()}, input, true)
	ResolveTaskPrompts([]core.ToolCallItem{call}, "", true)
	ResolveTaskPrompts([]core.ToolCallItem{call}, input, false)
	if call.Args["prompt"] != nil {
		t.Fatal(call.Args)
	}
}

func TestInvalidSubmissionBeforeExecutionStillGetsGuidance(t *testing.T) {
	var g Guidance
	calls := []core.ToolCallItem{{ID: "submit", Name: "task_submit"}}
	results := []core.ToolCallResult{{ID: "submit", Name: "task_submit", Error: "invalid", Cause: &taskbridge.InvalidSubmission{Err: errors.New("invalid group")}}}
	g.ObserveBatch(calls, results)
	if hint, id, _ := g.ObserveBatch(calls, results); hint == nil || hint.Type != "invalid_submission" || id != "" {
		t.Fatalf("hint=%+v wait=%q", hint, id)
	}
}

func TestBrokenReceiptCannotPrimeWait(t *testing.T) {
	calls := []core.ToolCallItem{{ID: "call", Name: "task_submit", Args: map[string]any{"resume_id": "owner"}}}
	for _, damage := range []string{"result", "receipt", "preservation", "permission", "mixed", "owner"} {
		t.Run(damage, func(t *testing.T) {
			var g Guidance
			observe := func(damage string) string {
				r := core.ToolCallResult{ID: "call", Name: "task_submit", Error: "pending", Cause: &protocol.PendingDelivery{TaskID: "owner"}}
				r.Evidence.Executions = []protocol.ExecutionReceipt{{CallID: "call", Tool: r.Name, Status: "error", ErrorHash: "diagnostic"}}
				batch := calls
				switch damage {
				case "result":
					r.ID = "old"
				case "receipt":
					r.Evidence.Executions[0].CallID = "old"
				case "preservation":
					r.Evidence.PreservationFailed = true
				case "permission":
					r.PermissionDenied = true
				case "owner":
					batch = []core.ToolCallItem{{ID: "call", Name: "task_submit", Args: map[string]any{"resume_id": "other"}}}
				case "mixed":
					batch = append(batch, core.ToolCallItem{Name: "read"})
				}
				_, id, _ := g.ObserveBatch(batch, []core.ToolCallResult{r})
				return id
			}
			if observe(damage) != "" || observe("") != "" || observe("") != "owner" {
				t.Fatal("only two matching rejections may yield")
			}
		})
	}
}
