package headless

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"nekocode/internal/testutil"
	"nekocode/protocol"
	rt "nekocode/runtime"
)

func TestSubagentSummaryKeepsExistingTerminalFrame(t *testing.T) {
	for _, withSummary := range []bool{false, true} {
		t.Run(fmt.Sprint(withSummary), func(t *testing.T) {
			h := newHarness(t, func(_ context.Context, _ string, host rt.RunHost) (string, error) {
				host.Step(protocol.StepEvent{Action: protocol.StepActionRunSummary, Summary: &protocol.RunSummary{StepCount: 1, StopReason: "completed"}})
				event := protocol.StepEvent{Action: protocol.StepActionSubAgentEnd, SubAgentID: "child", SubAgentAttemptID: "attempt", SubAgentAttemptSeq: 2, SubAgentStatus: "partial"}
				if withSummary {
					event.Summary = &protocol.RunSummary{StepCount: 3, StopReason: "step_limit"}
				}
				host.Step(event)
				return "parent done", nil
			}, Options{})
			h.send(t, user("one", "run"))
			found := false
			for {
				frame := h.next(t)
				if frame["type"] == "event" && frame["event"] == string(rt.EventSubAgentEnded) {
					found = true
					payload := frame["payload"].(map[string]any)
					if payload["id"] != "child" || payload["attempt_id"] != "attempt" {
						t.Fatal(frame)
					}
					if withSummary && payload["summary"].(map[string]any)["stop_reason"] != "step_limit" {
						t.Fatal(frame)
					}
					if !withSummary && payload["summary"] != nil {
						t.Fatal("legacy event acquired invented summary")
					}
				}
				if frame["type"] == "result" {
					if frame["stop_reason"] != "completed" {
						t.Fatal(frame)
					}
					break
				}
			}
			if !found {
				t.Fatal("existing terminal frame lost")
			}
			h.finish(t)
		})
	}
}

func TestToolResultCarriesNonExecutionForBlockedAndCompletedEvents(t *testing.T) {
	for _, action := range []protocol.StepAction{protocol.StepActionToolBlocked, protocol.StepActionExecuteTool} {
		t.Run(string(action), func(t *testing.T) {
			h := newHarness(t, func(_ context.Context, _ string, host rt.RunHost) (string, error) {
				host.Step(protocol.StepEvent{Action: action, CallID: "call", ToolName: "write", Output: "blocked", IsError: true, NonExecution: protocol.ToolNonExecution{Schema: 1, ID: "decision", Stage: "permission", Outcome: "blocked"}})
				return "done", nil
			}, Options{})
			h.send(t, user("one", "run"))
			frame := h.until(t, "tool_result")
			if frame["non_execution"].(map[string]any)["id"] != "decision" || frame["evidence"] != nil {
				t.Fatal(frame)
			}
			h.until(t, "result")
			h.finish(t)
		})
	}
}

func TestReviewToolInputPreservesLargeInteger(t *testing.T) {
	h := newHarness(t, func(_ context.Context, _ string, host rt.RunHost) (string, error) {
		host.Step(protocol.StepEvent{Action: protocol.StepActionToolStart, CallID: "large", ToolName: "read", ToolInput: json.RawMessage(`{"id":9007199254740993}`)})
		return "done", nil
	}, Options{})
	h.send(t, user("one", "run"))
	// The harness decodes JSON as float64; inspect it through a string-valued
	// json.Number test in the projection directly instead of rounding twice.
	h.until(t, "result")
	h.finish(t)
	value := toolInput(rt.ToolPayload{Input: json.RawMessage(`{"id":9007199254740993}`)})
	data, _ := json.Marshal(value)
	if string(data) != `{"id":9007199254740993}` {
		t.Fatalf("input rounded: %s", data)
	}
}

func TestReviewInitializeAfterCompletedTurnRejected(t *testing.T) {
	h := newHarness(t, func(context.Context, string, rt.RunHost) (string, error) { return "done", nil }, Options{})
	h.send(t, user("one", "run"))
	h.until(t, "result")
	h.send(t, control("late", "initialize"))
	if f := h.until(t, "control_response"); f["ok"] != false {
		t.Fatal(f)
	}
	h.finish(t)
}

func TestReviewInterleavedTextCanonicalDoesNotDuplicate(t *testing.T) {
	h := newHarness(t, func(_ context.Context, _ string, host rt.RunHost) (string, error) {
		host.Text("A")
		host.Step(protocol.StepEvent{Action: protocol.StepActionToolStart, CallID: "read", SubAgentID: "worker", ToolName: "read"})
		host.Reason("think")
		host.Text("B")
		host.Step(protocol.StepEvent{Action: protocol.StepActionChat, Output: "AB"})
		return "AB", nil
	}, Options{})
	h.send(t, user("one", "run"))
	text := ""
	for {
		f := h.next(t)
		if f["type"] == "result" {
			break
		}
		if f["type"] == "assistant" && f["kind"] == "text" {
			text += f["text"].(string)
		}
	}
	if text != "AB" {
		t.Fatalf("text=%q", text)
	}
	h.finish(t)
}

func TestReviewReusedToolIDsRemainPaired(t *testing.T) {
	h := newHarness(t, func(_ context.Context, _ string, host rt.RunHost) (string, error) {
		for _, sub := range []string{"", "", "sub-a", "sub-b"} {
			host.Step(protocol.StepEvent{Action: protocol.StepActionToolStart, CallID: "same", SubAgentID: sub, ToolName: "read"})
			host.Step(protocol.StepEvent{Action: protocol.StepActionExecuteTool, CallID: "same", SubAgentID: sub, Output: "ok"})
		}
		return "done", nil
	}, Options{})
	h.send(t, user("one", "run"))
	uses := map[string]bool{}
	results := 0
	for {
		f := h.next(t)
		if f["type"] == "result" {
			break
		}
		if f["type"] == "tool_use" {
			id := f["id"].(string)
			if uses[id] {
				t.Fatalf("duplicate wire ID %s", id)
			}
			uses[id] = true
		}
		if f["type"] == "tool_result" {
			if !uses[f["tool_use_id"].(string)] {
				t.Fatal(f)
			}
			results++
		}
	}
	if len(uses) != 4 || results != 4 {
		t.Fatalf("uses=%d results=%d", len(uses), results)
	}
	h.finish(t)
}

func TestReviewSubagentPermissionUsesScopedWireID(t *testing.T) {
	h := newHarness(t, func(_ context.Context, _ string, host rt.RunHost) (string, error) {
		for _, id := range []string{"sub-a", "sub-b"} {
			host.Step(protocol.StepEvent{Action: protocol.StepActionToolStart, CallID: "same", SubAgentID: id, ToolName: "read"})
		}
		for _, id := range []string{"sub-a", "sub-b"} {
			if !host.Confirm(rt.ConfirmRequest{Approval: (&rt.ApprovalContext{Scope: rt.ApprovalScopeProject}).WithDecisionOptions("read"), ToolName: "read", CallID: "same", SubAgentID: id}).Allowed {
				return "denied", nil
			}
			host.Step(protocol.StepEvent{Action: protocol.StepActionExecuteTool, CallID: "same", SubAgentID: id, Output: "ok"})
		}
		return "done", nil
	}, Options{})
	h.send(t, user("one", "run"))
	ids := map[string]string{}
	for len(ids) < 2 {
		f := h.until(t, "tool_use")
		ids[f["subagent_id"].(string)] = f["id"].(string)
	}
	if ids["sub-a"] == ids["sub-b"] {
		t.Fatal(ids)
	}
	for _, id := range []string{"sub-a", "sub-b"} {
		request := h.until(t, "control_request")
		if request["params"].(map[string]any)["tool_use_id"] != ids[id] {
			t.Fatal(request)
		}
		h.send(t, reply(request["request_id"], map[string]any{"behavior": "allow"}))
	}
	if f := h.until(t, "result"); f["result"] != "done" {
		t.Fatal(f)
	}
	h.finish(t)
}

func TestReviewCorrectedCanonicalReplacesEarlierText(t *testing.T) {
	h := newHarness(t, func(_ context.Context, _ string, host rt.RunHost) (string, error) {
		host.Text("old")
		host.Step(protocol.StepEvent{Action: protocol.StepActionToolStart, CallID: "read", SubAgentID: "worker", ToolName: "read"})
		host.Reason("think")
		host.Text("tail")
		host.Step(protocol.StepEvent{Action: protocol.StepActionChat, Output: "correct"})
		return "correct", nil
	}, Options{})
	h.send(t, user("one", "run"))
	texts := map[string]string{}
	order := []string{}
	for {
		f := h.next(t)
		if f["type"] == "result" {
			break
		}
		if f["type"] == "assistant" && f["kind"] == "text" {
			id := f["message_id"].(string)
			if _, ok := texts[id]; !ok {
				order = append(order, id)
			}
			texts[id] = f["text"].(string)
		}
	}
	text := ""
	for _, id := range order {
		text += texts[id]
	}
	if text != "correct" {
		t.Fatalf("canonical=%q", text)
	}
	h.finish(t)
}

// A queued input must carry its own input_id, never the running turn's input_id.
func TestReviewQueuedInputIsNotAttributedToTheRunningTurn(t *testing.T) {
	h := newHarness(t, func(ctx context.Context, _ string, _ rt.RunHost) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	}, Options{})
	h.send(t, user("active", "run"))
	h.until(t, "system")
	h.send(t, user("queued", "later"))
	for {
		f := h.next(t)
		if f["subtype"] != "input_queued" {
			continue
		}
		if f["input_id"] != "queued" {
			t.Fatalf("input_id = %v", f["input_id"])
		}
		if _, ok := f["run_id"]; ok {
			t.Fatalf("queued input attributed to running turn: %v", f)
		}
		break
	}
	request := control("stop", "interrupt")
	request["params"] = map[string]any{"cancel_queued": true}
	h.send(t, request)
	h.until(t, "result")
	h.finish(t)
}

// A tool event that only carries the human-readable Args summary must project an
// empty input object rather than fail the connection.
func TestReviewToolArgsWithoutStructuredInputStaysConnected(t *testing.T) {
	h := newHarness(t, func(_ context.Context, _ string, host rt.RunHost) (string, error) {
		host.Step(protocol.StepEvent{Action: protocol.StepActionToolStart, CallID: "t1", ToolName: "read", ToolArgs: "path=a.go"})
		host.Step(protocol.StepEvent{Action: protocol.StepActionExecuteTool, CallID: "t1", ToolName: "read", ToolArgs: "path=a.go", Output: "ok"})
		return "done", nil
	}, Options{})
	h.send(t, user("one", "run"))
	block := h.until(t, "tool_use")
	input, ok := block["input"].(map[string]any)
	if !ok || len(input) != 0 {
		t.Fatalf("tool_use = %v", block)
	}
	result := h.until(t, "tool_result")
	if result["tool_use_id"] != block["id"] || result["content"] != "ok" {
		t.Fatalf("tool_result = %v", result)
	}
	if f := h.until(t, "result"); f["ok"] != true || f["stop_reason"] != "completed" || f["result"] != "done" {
		t.Fatalf("result = %v", f)
	}
	h.finish(t)
}

func TestReviewInitCarriesAllocatedRunID(t *testing.T) {
	h := newHarness(t, func(context.Context, string, rt.RunHost) (string, error) { return "done", nil }, Options{})
	h.send(t, user("one", "run"))
	var init map[string]any
	for {
		f := h.next(t)
		if f["type"] == "system" && f["subtype"] == "init" {
			init = f
		}
		if f["type"] == "result" {
			if init == nil || init["run_id"] == "" || init["run_id"] != f["run_id"] || init["input_id"] != "one" {
				t.Fatalf("init=%v result=%v", init, f)
			}
			break
		}
	}
	h.finish(t)
}

// A requested event can already be queued when shutdown/cancel rejects the
// broker. Processing that event afterward must not reopen a host prompt.
func TestReviewCancelShutdownRejectsBufferedInteractions(t *testing.T) {
	for _, mode := range []string{"drain", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			backend := rt.New(rt.RunnerFunc(func(context.Context, string, rt.RunHost) (string, error) { return "", nil }), rt.ServiceGroups{})
			defer testutil.Cleanup(t, backend.Close)
			s := &server{backend: backend, conn: &transport{ctx: ctx, writes: make(chan writeItem, 8)}, pending: make(map[string]pendingRequest)}
			params, _ := json.Marshal(map[string]any{"mode": mode})
			if err := s.manage(ctx, frame{RequestID: "close", Method: "shutdown", Params: params}); err != nil {
				t.Fatal(err)
			}
			if err := s.request(ctx, pendingRequest{kind: "question", id: "buffered"}, "question", nil); err != nil {
				t.Fatal(err)
			}
			want := 0
			if mode == "drain" {
				want = 1
			}
			if len(s.pending) != want {
				t.Fatalf("pending=%d, want %d", len(s.pending), want)
			}
		})
	}
}

type rejectingCancelBackend struct{ Backend }

func (rejectingCancelBackend) CancelRunWithResult(context.Context, rt.RunID) (rt.RunCancellation, error) {
	return rt.RunCancellation{}, errors.New("cancel rejected")
}

func (rejectingCancelBackend) CancelRun(context.Context, rt.RunID) error {
	return errors.New("cancel rejected")
}

func TestReviewFailedInterruptPreservesQueue(t *testing.T) {
	ctx := context.Background()
	s := &server{
		backend: rejectingCancelBackend{},
		conn:    &transport{ctx: ctx, writes: make(chan writeItem, 8)},
		active:  &turn{runID: "active"},
		queue:   []userInput{{id: "queued", text: "next"}}, queueBytes: 4,
	}
	params := json.RawMessage(`{"cancel_queued":true}`)
	if err := s.control(ctx, frame{RequestID: "stop", Method: "interrupt", Params: params}); err != nil {
		t.Fatal(err)
	}
	if len(s.queue) != 1 || s.queue[0].id != "queued" || s.queueBytes != 4 {
		t.Fatalf("failed cancellation lost queued input: queue=%v bytes=%d", s.queue, s.queueBytes)
	}
}

func TestInvalidUserPreservesBodyError(t *testing.T) {
	h := newHarness(t, func(context.Context, string, rt.RunHost) (string, error) {
		t.Error("invalid input ran")
		return "", nil
	}, Options{})
	f := user("invalid", "")
	f["session_id"] = "wrong-session"
	h.send(t, f)
	if got := h.until(t, "system"); got["error"] != "empty user message" {
		t.Fatal(got)
	}
	h.finish(t)
}

func TestToolCompletionEvidenceIsOptionalAndKeepsResultShape(t *testing.T) {
	evidence := protocol.ToolEvidence{Schema: 1, ReturnedHash: "delivery", Executions: []protocol.ExecutionReceipt{{ID: "physical", Tool: "shell", Status: "error", Execution: protocol.ExecutionIdentity{TaskID: "child", AttemptID: "one"}}}}
	h := newHarness(t, func(_ context.Context, _ string, host rt.RunHost) (string, error) {
		host.Step(protocol.StepEvent{Action: protocol.StepActionExecuteTool, CallID: "call", ToolName: "shell", SubAgentID: "child", SubAgentAttemptID: "one", Output: "failed", IsError: true, Evidence: evidence})
		host.Step(protocol.StepEvent{Action: protocol.StepActionExecuteTool, CallID: "legacy", ToolName: "read", Output: "ok"})
		return "done", nil
	}, Options{})
	h.send(t, user("one", "run"))
	results := 0
	for {
		frame := h.next(t)
		if frame["type"] == "result" {
			break
		}
		if frame["type"] != "tool_result" {
			continue
		}
		results++
		if frame["content"] == "failed" {
			raw, err := json.Marshal(frame["evidence"])
			if err != nil {
				t.Fatal(err)
			}
			var got protocol.ToolEvidence
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if len(got.Executions) != 1 || got.Executions[0].ID != "physical" || got.Executions[0].Execution.AttemptID != "one" || got.ReturnedHash != "delivery" || got.Admission != "" {
				t.Fatalf("lost evidence: %+v", got)
			}
			if frame["is_error"] != true || frame["subagent_id"] != "child" {
				t.Fatal("changed result metadata")
			}
		} else if _, exists := frame["evidence"]; exists {
			t.Fatal("result without evidence gained evidence")
		}
	}
	if results != 2 {
		t.Fatalf("results=%d", results)
	}
	h.finish(t)
}

func TestHistoryPersistenceFailurePreservesOutputAndIncompleteFlag(t *testing.T) {
	for _, marked := range []bool{true, false} {
		t.Run(fmt.Sprint(marked), func(t *testing.T) {
			h := newHarness(t, func(context.Context, string, rt.RunHost) (string, error) {
				cause := errors.New("history write failed")
				if marked {
					cause = protocol.MarkEvidenceIncomplete(cause)
				}
				return "already produced", cause
			}, Options{})
			h.send(t, user("one", "run"))
			result := h.until(t, "result")
			if result["result"] != "already produced" || result["ok"] != false {
				t.Fatalf("result=%+v", result)
			}
			flag, present := result["evidence_incomplete"]
			if present != marked || (marked && flag != true) {
				t.Fatalf("incomplete evidence=%+v", result)
			}
			h.finish(t)
		})
	}
}
