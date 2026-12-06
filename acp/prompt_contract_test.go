package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"nekocode/protocol"
	rt "nekocode/runtime"
	"nekocode/util/modelbudget"
)

func TestPromptRealRuntimeDiscardsRetriedText(t *testing.T) {
	backend := newPromptContractBackend(func(_ context.Context, _ string, host rt.RunHost) (string, error) {
		host.Text("discarded-attempt")
		host.(rt.RunTextResetter).ResetText()
		host.Text("provisional-answer")
		host.Step(protocol.StepEvent{Action: protocol.StepActionChat, Output: "canonical-answer"})
		return "canonical-answer", nil
	})
	defer backend.Close()
	var wire bytes.Buffer
	s := &server{backend: backend, cwd: "/workspace", active: make(map[string]*activeTurn), conn: newConnection(&wire)}
	result, rpcErr := s.prompt(t.Context(), json.RawMessage(`{"sessionId":"session-1","prompt":[{"type":"text","text":"hello"}]}`))
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	if result.(map[string]any)["stopReason"] != "end_turn" {
		t.Fatal(result)
	}
	if output := wire.String(); strings.Contains(output, "discarded-attempt") || strings.Contains(output, "provisional-answer") || strings.Count(output, "canonical-answer") != 1 {
		t.Fatalf("wire output=%s", output)
	}
}

func newPromptContractBackend(run rt.RunnerFunc) *rt.Runtime {
	return rt.New(run, rt.ServiceGroups{
		Models: rt.ModelsServices{
			ModelOptions:        func() ([]rt.ModelOption, string) { return nil, "" },
			CurrentModel:        func() rt.ModelSelection { return rt.ModelSelection{} },
			SwitchSessionModel:  func(string) (rt.ModelSelection, error) { return rt.ModelSelection{}, nil },
			SetSessionReasoning: func(string) error { return nil },
		},
		Permissions: rt.PermissionsServices{
			PermissionMode: func() string { return "manual" },
			SetFullAccess:  func(bool) {},
		},
		Sessions: rt.SessionsServices{
			CurrentSessionID: func() string { return "session-1" },
			ListSessions:     func() []rt.SessionMeta { return []rt.SessionMeta{{ID: "session-1", CWD: "/workspace"}} },
			SessionMessages:  func() []rt.DisplayMessage { return nil },
		},
		MCP: rt.MCPServices{
			ReplaceMCPServers: func(context.Context, string, []rt.MCPServerSpec) error { return nil },
		},
	})
}

// Buffer complete outbound frames so the test acts as a peer without blocking its writer.
type permissionFrames chan []byte

func (w permissionFrames) Write(p []byte) (int, error) {
	w <- bytes.Clone(p)
	return len(p), nil
}

func (w permissionFrames) request(t *testing.T) message {
	t.Helper()
	timeout := time.After(2 * time.Second)
	for {
		select {
		case raw := <-w:
			var frame message
			if err := json.Unmarshal(raw, &frame); err != nil {
				t.Fatal(err)
			}
			if frame.Method == "session/request_permission" {
				return frame
			}
		case <-timeout:
			t.Fatal("missing permission frame")
		}
	}
}

func permissionCallID(t *testing.T, req message) string {
	t.Helper()
	var params struct {
		ToolCall struct {
			ID string `json:"toolCallId"`
		} `json:"toolCall"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil || params.ToolCall.ID == "" {
		t.Fatalf("permission missing its projected ID: %s", req.Params)
	}
	return params.ToolCall.ID
}

func TestExpiredWorkerPermissionAllowsNextApprovalAndTurnSettlement(t *testing.T) {
	expire := make(chan struct{})
	replies := make(chan rt.ConfirmReply, 2)
	backend := newPromptContractBackend(func(_ context.Context, _ string, host rt.RunHost) (string, error) {
		replies <- host.Confirm(rt.ConfirmRequest{Approval: (&rt.ApprovalContext{Scope: rt.ApprovalScopeProject}).WithDecisionOptions("read"), CallID: "expired", ToolName: "read", Done: expire})
		replies <- host.Confirm(rt.ConfirmRequest{Approval: (&rt.ApprovalContext{Scope: rt.ApprovalScopeProject}).WithDecisionOptions("write"), CallID: "current", ToolName: "write"})
		return "done", nil
	})
	defer backend.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	wire := make(permissionFrames, 32)
	s := &server{backend: backend, cwd: "/workspace", active: make(map[string]*activeTurn), conn: newConnection(wire)}
	finished := make(chan *wireError, 1)
	go func() {
		_, err := s.prompt(ctx, json.RawMessage(`{"sessionId":"session-1","prompt":[{"type":"text","text":"go"}]}`))
		finished <- err
	}()
	old := wire.request(t)
	close(expire)
	current := wire.request(t)
	if bytes.Equal(old.ID, current.ID) || permissionCallID(t, old) == permissionCallID(t, current) {
		t.Fatalf("unexpected permission request: %s", current.Params)
	}
	// The expired RPC must retire even while the next permission stays open.
	deadline := time.Now().Add(2 * time.Second)
	for {
		s.conn.mu.Lock()
		_, pending := s.conn.pending[string(old.ID)]
		s.conn.mu.Unlock()
		if !pending {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("expired RPC retained until turn exit")
		}
		time.Sleep(time.Millisecond)
	}
	s.conn.resolve(message{ID: old.ID, Result: json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"reject_once"}}`)})
	s.conn.resolve(message{ID: current.ID, Result: json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"allow_once"}}`)})
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("unanswered expired approval blocked prompt settlement")
	}
	if first, second := <-replies, <-replies; !first.Cancelled || !second.Allowed {
		t.Fatalf("expired=%+v current=%+v", first, second)
	}
	if len(s.conn.pending) != 0 {
		t.Fatalf("pending RPCs after settlement: %d", len(s.conn.pending))
	}
}

type pendingPermissionBackend struct{ fakeBackend }

func (b *pendingPermissionBackend) StartRun(context.Context, rt.Input) (rt.RunID, error) {
	b.events <- rt.Event{RunID: "run-1", Type: rt.EventApprovalRequested, Payload: rt.ApprovalView{ID: "pending", CallID: "call-read", ToolName: "read", Approval: (&rt.ApprovalContext{Scope: rt.ApprovalScopeOnce}).WithDecisionOptions("read")}}
	return "run-1", nil
}

func TestPromptDisposesUnansweredPermissionOnExit(t *testing.T) {
	for _, exit := range []string{"done", "failed", "cancelled", "disconnect", "stream-closed"} {
		t.Run(exit, func(t *testing.T) {
			b := &pendingPermissionBackend{fakeBackend{current: "s", events: make(chan rt.Event, 2)}}
			wire := make(permissionFrames, 8)
			s := &server{backend: b, active: make(map[string]*activeTurn), conn: newConnection(wire)}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan *wireError, 1)
			go func() {
				_, err := s.prompt(ctx, json.RawMessage(`{"sessionId":"s","prompt":[{"type":"text","text":"go"}]}`))
				done <- err
			}()
			req := wire.request(t)
			switch exit {
			case "disconnect":
				cancel()
			case "stream-closed":
				close(b.events)
			default:
				kind := map[string]rt.EventType{"done": rt.EventRunDone, "failed": rt.EventRunFailed, "cancelled": rt.EventRunCancelled}[exit]
				b.events <- rt.Event{RunID: "run-1", Type: kind, Payload: rt.RunResult{}}
			}
			select {
			case err := <-done:
				wantError := exit == "disconnect" || exit == "failed" || exit == "stream-closed"
				if (err != nil) != wantError {
					t.Fatalf("turn error: %+v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("turn exit waited for stale permission")
			}
			if !b.waited || len(s.conn.pending) != 0 || len(s.active) != 0 {
				t.Fatal("turn left pending state")
			}
			s.conn.resolve(message{ID: req.ID, Result: json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"allow_always"}}`)})
		})
	}
}

func TestPromptKeepsChildToolIDsSeparateAndWarnsOnUncorrelatedEvents(t *testing.T) {
	backend := newPromptContractBackend(func(_ context.Context, _ string, h rt.RunHost) (string, error) {
		step := func(action protocol.StepAction, owner, id, out string) {
			h.Step(protocol.StepEvent{Action: action, SubAgentID: owner, CallID: id, ToolName: "read", Output: out})
		}
		step(protocol.StepActionToolStart, "left", "one", "")
		step(protocol.StepActionToolStart, "right", "two", "")
		step(protocol.StepActionExecuteTool, "right", "one", "wrong-owner-output")
		step(protocol.StepActionExecuteTool, "left", "", "missing-id-output")
		step(protocol.StepActionExecuteTool, "right", "two", "right-result")
		step(protocol.StepActionExecuteTool, "left", "one", "left-result")
		step(protocol.StepActionToolStart, "right", "one", "")
		step(protocol.StepActionToolStart, "left", "one", "")
		step(protocol.StepActionExecuteTool, "right", "one", "parallel right")
		step(protocol.StepActionExecuteTool, "left", "one", "new batch left")
		return "done", nil
	})
	defer backend.Close()
	var wire bytes.Buffer
	s := &server{backend: backend, cwd: "/workspace", active: make(map[string]*activeTurn), conn: newConnection(&wire)}
	_, err := s.prompt(t.Context(), json.RawMessage(`{"sessionId":"session-1","prompt":[{"type":"text","text":"go"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	out := wire.String()
	for _, want := range []string{"no active invocation", "missing its tool call ID", "right-result", "left-result"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in %s", want, out)
		}
	}
	for _, bad := range []string{"wrong-owner-output", "missing-id-output"} {
		if strings.Contains(out, bad) {
			t.Fatalf("uncorrelated %q in %s", bad, out)
		}
	}
	starts := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		var entry struct {
			Params struct {
				Update struct {
					SessionUpdate string `json:"sessionUpdate"`
					ToolCallID    string `json:"toolCallId"`
				} `json:"update"`
			} `json:"params"`
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatal(err)
		}
		u := entry.Params.Update
		switch u.SessionUpdate {
		case "tool_call":
			if _, used := starts[u.ToolCallID]; used || u.ToolCallID == "" {
				t.Fatalf("nonunique invocation: %+v", u)
			}
			starts[u.ToolCallID] = true
		case "tool_call_update":
			if !starts[u.ToolCallID] {
				t.Fatalf("misrouted completion: %+v", u)
			}
			starts[u.ToolCallID] = false
		}
	}
	if len(starts) != 4 {
		t.Fatalf("wrong invocation count: %v", starts)
	}
	for id, open := range starts {
		if open {
			t.Errorf("unclosed invocation %s", id)
		}
	}
}

func TestPromptModelRequestLimitStopReason(t *testing.T) {
	for _, tc := range []struct {
		name       string
		summary    string
		runErr     error
		wantReason string
	}{
		{"step limit", "step_limit", nil, "max_turn_requests"},
		{"call budget", "call_budget", modelbudget.ErrExhausted, "max_turn_requests"},
		{"finished", "completed", nil, "end_turn"},
		{"unrelated failure despite step limit", "step_limit", errors.New("save failed"), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := newPromptContractBackend(func(_ context.Context, _ string, host rt.RunHost) (string, error) {
				host.Step(protocol.StepEvent{Action: protocol.StepActionRunSummary, Summary: &protocol.RunSummary{StopReason: tc.summary}})
				return "report from this turn", tc.runErr
			})
			defer backend.Close()
			var wire bytes.Buffer
			s := &server{backend: backend, cwd: "/workspace", active: make(map[string]*activeTurn), conn: newConnection(&wire)}
			result, failure := s.prompt(t.Context(), json.RawMessage(`{"sessionId":"session-1","prompt":[{"type":"text","text":"hello"}]}`))
			if tc.wantReason == "" {
				if failure == nil || !strings.Contains(failure.Message, "save failed") {
					t.Fatalf("expected original failure: %#v %v", result, failure)
				}
				return
			}
			if failure != nil || result.(map[string]any)["stopReason"] != tc.wantReason {
				t.Fatalf("expected %s: %#v %v", tc.wantReason, result, failure)
			}
			if strings.Count(wire.String(), "report from this turn") != 1 {
				t.Fatalf("terminal text must be delivered once: %s", &wire)
			}
		})
	}
}
