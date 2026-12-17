package background

import (
	"context"
	"testing"
	"time"

	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/runtime/api"
	backgroundstate "nekocode/runtime/internal/background/state"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/testsupport"
)

func TestResumedTaskInteractionsSurviveOldAttemptCleanup(t *testing.T) {
	for _, question := range []bool{false, true} {
		name := "approval"
		eventType := core.EventApprovalRequested
		if question {
			name = "question"
			eventType = core.EventQuestionRequested
		}
		t.Run(name, func(t *testing.T) {
			rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), testsupport.Services(t.TempDir()))
			defer testutil.Cleanup(t, rt.Close)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			oldCtx, oldCancel := context.WithCancel(protocol.WithExecutionIdentity(ctx, protocol.ExecutionIdentity{AttemptID: "old-attempt"}))
			defer oldCancel()
			newCtx, newCancel := context.WithCancel(protocol.WithExecutionIdentity(ctx, protocol.ExecutionIdentity{AttemptID: "new-attempt"}))
			defer newCancel()
			old := backgroundHost{tasks: rt.background, ctx: oldCtx, id: "same-task", sessionID: "session", interactionID: "old-scope"}
			current := backgroundHost{tasks: rt.background, ctx: newCtx, id: "same-task", sessionID: "session", interactionID: "new-scope"}
			var archived []core.Event
			rt.events.SetRecordingSink(func(event core.Event) error {
				switch event.Type {
				case core.EventApprovalRequested, core.EventApprovalResolved, core.EventQuestionRequested, core.EventQuestionResolved:
					archived = append(archived, event)
				}
				return nil
			})
			setEntry := func(owner core.RunID, cancel context.CancelFunc) {
				rt.background.mu.Lock()
				rt.background.entries["same-task"] = &backgroundEntry{interactionID: owner, cancel: cancel, Task: backgroundstate.Task{ResultVersion: 1, ID: "same-task", SessionID: "session", Status: "running"}}
				rt.background.mu.Unlock()
			}
			events, err := rt.Events(ctx, core.EventFilter{Types: []core.EventType{eventType}})
			if err != nil {
				t.Fatal(err)
			}
			request := func(host backgroundHost) bool {
				if question {
					return !host.Ask(protocol.QuestionRequest{Questions: []protocol.QuestionItem{{Question: "Continue?", Custom: true}}}).Rejected
				}
				return host.Confirm(protocol.ConfirmRequest{Approval: (&protocol.ApprovalContext{Scope: protocol.ApprovalScopeProject}).WithDecisionOptions("shell"), ToolName: "shell"}).Allowed
			}
			nextID := func() string {
				select {
				case event := <-events:
					if event.RunID != "task_same-task" {
						t.Errorf("public event routing changed: %s", event.RunID)
					}
					if question {
						return event.Payload.(core.QuestionView).ID
					}
					return event.Payload.(core.ApprovalView).ID
				case <-ctx.Done():
					t.Fatal(ctx.Err())
					return ""
				}
			}
			oldReply, newReply := make(chan bool, 1), make(chan bool, 1)
			setEntry(old.interactionID, oldCancel)
			go func() { oldReply <- request(old) }()
			nextID()
			// Expose the resumed entry before the old cancellation callback drains.
			setEntry(current.interactionID, newCancel)
			go func() { newReply <- request(current) }()
			newID := nextID()
			old.Step(protocol.StepEvent{SubAgentAttemptID: "old-attempt", SubAgentAttemptSeq: 1})
			oldCancel()
			select {
			case allowed := <-oldReply:
				if allowed {
					t.Fatal("cancelled old attempt approved")
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			rt.background.host.Approvals.RejectRun(old.interactionID)
			rt.background.host.Questions.RejectRun(old.interactionID)
			if question {
				if len(rt.background.host.Questions.Pending()) != 1 {
					t.Fatal("old cleanup rejected new question")
				}
				err = rt.background.host.Questions.Answer(newID, protocol.QuestionReply{Answers: [][]string{{"Yes"}}})
			} else {
				if len(rt.background.host.Approvals.Pending()) != 1 {
					t.Fatal("old cleanup rejected new approval")
				}
				err = rt.background.host.Approvals.Decide(newID, core.ApprovalDecision{Allowed: true})
			}
			if err != nil {
				t.Fatal(err)
			}
			select {
			case allowed := <-newReply:
				if !allowed {
					t.Fatal("new interaction was rejected")
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			wantScopes := []core.RunID{old.interactionID, current.interactionID, old.interactionID, current.interactionID}
			if len(archived) != len(wantScopes) {
				t.Fatalf("interaction archive has %d events", len(archived))
			}
			for i, event := range archived {
				wantAttempt := "old-attempt"
				if wantScopes[i] == current.interactionID {
					wantAttempt = "new-attempt"
				}
				var attempt string
				switch view := event.Payload.(type) {
				case core.ApprovalView:
					attempt = view.AttemptID
				case core.QuestionView:
					attempt = view.AttemptID
				}
				if event.SessionID != "session" || event.RunID != wantScopes[i] || attempt != wantAttempt {
					t.Errorf("interaction %d: session=%q journal=%q attempt=%q", i, event.SessionID, event.RunID, attempt)
				}
			}
			old.Step(protocol.StepEvent{SubAgentAttemptID: "old-attempt", SubAgentAttemptSeq: 1})
			rt.background.mu.Lock()
			defer rt.background.mu.Unlock()
			if rt.background.entries["same-task"].AttemptID != "" {
				t.Fatal("stale callback changed resumed attempt")
			}
		})
	}
}

func TestBackgroundTaskWaitsUntilLastInteractionResolves(t *testing.T) {
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), testsupport.Services(t.TempDir()))
	defer testutil.Cleanup(t, rt.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	host := backgroundHost{tasks: rt.background, ctx: ctx, id: "worker", sessionID: "session", interactionID: "scope"}
	b := rt.background
	b.mu.Lock()
	b.entries[host.id] = &backgroundEntry{interactionID: host.interactionID, cancel: cancel, Task: backgroundstate.Task{ResultVersion: 1, ID: host.id, SessionID: host.sessionID, Status: "running"}}
	b.mu.Unlock()

	events, err := rt.Events(ctx, core.EventFilter{Types: []core.EventType{core.EventSubAgentUpdated}, SubAgentID: host.id})
	if err != nil {
		t.Fatal(err)
	}
	nextStatus := func(want string) {
		t.Helper()
		select {
		case ev := <-events:
			if got := ev.Payload.(core.SubAgentPayload).Status; got != want {
				t.Fatalf("worker status = %s, want %s", got, want)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	go host.Ask(protocol.QuestionRequest{Done: ctx.Done()})
	nextStatus("waiting_question")
	go host.Confirm(protocol.ConfirmRequest{Approval: (&protocol.ApprovalContext{Scope: protocol.ApprovalScopeProject}).WithDecisionOptions("shell"), Done: ctx.Done()})
	nextStatus("waiting_approval")
	if err := rt.background.host.Approvals.Decide(rt.background.host.Approvals.Pending()[0].ID, core.ApprovalDecision{Allowed: true}); err != nil {
		t.Fatal(err)
	}
	nextStatus("waiting_question")
	if err := rt.background.host.Questions.Answer(rt.background.host.Questions.Pending()[0].ID, protocol.QuestionReply{}); err != nil {
		t.Fatal(err)
	}
	nextStatus("running")
}
