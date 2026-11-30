package broker

import (
	"context"
	"testing"
	"time"

	"nekocode/protocol"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/eventbus"
)

func TestApprovalBrokerDecideUnblocksRequest(t *testing.T) {
	bus := eventbus.NewEventBus()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	events, err := bus.Subscribe(ctx, core.EventFilter{Types: []core.EventType{core.EventApprovalRequested}})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}

	broker := NewApprovalBroker(bus, core.SourceRef{Kind: "test"}, func() core.RunID { return "run_1" })
	result := make(chan protocol.ConfirmReply, 1)
	go func() {
		req := protocol.ConfirmRequest{
			Approval: (&protocol.ApprovalContext{Scope: protocol.ApprovalScopeProject}).WithDecisionOptions("shell"),
			ToolName: "shell",
			Args:     map[string]any{"command": "go test ./..."},
			Kind:     protocol.ConfirmKindPermission,
		}
		result <- broker.Request(req)
	}()

	var approval core.ApprovalView
	select {
	case ev := <-events:
		if ev.RunID != "run_1" {
			t.Fatalf("approval event run id = %q, want run_1", ev.RunID)
		}
		var ok bool
		approval, ok = ev.Payload.(core.ApprovalView)
		if !ok {
			t.Fatalf("payload type = %T, want core.ApprovalView", ev.Payload)
		}
		if approval.ArgsHash == "" || approval.ToolCallHash == "" {
			t.Fatalf("approval hashes were not set: %#v", approval)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for approval request")
	}

	if err := broker.Decide(approval.ID, core.ApprovalDecision{Allowed: true}); err != nil {
		t.Fatalf("decide: %v", err)
	}

	select {
	case got := <-result:
		if !got.Allowed {
			t.Fatal("approval reply was not allowed")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for broker request to unblock")
	}
}

func TestApprovalBrokerHashesAreStable(t *testing.T) {
	first := stableHash(map[string]any{
		"command": "go test",
		"path":    "runtime",
	})
	second := stableHash(map[string]any{
		"path":    "runtime",
		"command": "go test",
	})
	if first == "" {
		t.Fatal("hash is empty")
	}
	if first != second {
		t.Fatalf("hashes differ for equivalent args: %q != %q", first, second)
	}
}

func TestApprovalBrokerRejectsRememberForOnceScope(t *testing.T) {
	broker := NewApprovalBroker(nil, core.SourceRef{Kind: "test"}, nil)
	wait := broker.Register(protocol.ConfirmRequest{
		ToolName: "shell",
		Kind:     protocol.ConfirmKindPermission,
		Approval: (&protocol.ApprovalContext{Scope: protocol.ApprovalScopeOnce}).WithDecisionOptions("shell"),
	})
	pending := broker.Pending()
	if len(pending) != 1 {
		t.Fatalf("pending approvals = %d, want 1", len(pending))
	}
	if err := broker.Decide(pending[0].ID, core.ApprovalDecision{Allowed: true, Remember: true}); err == nil {
		t.Fatal("once-scoped approval accepted a remembered decision")
	}
	if err := broker.Decide(pending[0].ID, core.ApprovalDecision{Allowed: true}); err != nil {
		t.Fatalf("decide once: %v", err)
	}
	reply := wait()
	if !reply.Allowed || reply.Remember {
		t.Fatalf("reply = %+v, want allowed without remember", reply)
	}
}

func TestCancelledApprovalDiscardsGrant(t *testing.T) {
	for _, scope := range []protocol.ApprovalScope{protocol.ApprovalScopeOnce, protocol.ApprovalScopeProject} {
		t.Run(string(scope), func(t *testing.T) {
			bus := eventbus.NewEventBus()
			var status core.ApprovalStatus
			bus.AddObserver(func(event core.Event) {
				if event.Type == core.EventApprovalResolved {
					status = event.Payload.(core.ApprovalView).Status
				}
			})
			b := NewApprovalBroker(bus, core.SourceRef{}, nil)
			wait := b.Register(protocol.ConfirmRequest{Approval: (&protocol.ApprovalContext{Scope: scope}).WithDecisionOptions("shell")})
			if err := b.Decide(b.Pending()[0].ID, core.ApprovalDecision{Cancelled: true, Allowed: true, Remember: true}); err != nil {
				t.Fatal(err)
			}
			if reply := wait(); status != core.ApprovalExpired || reply != (protocol.ConfirmReply{Cancelled: true}) {
				t.Fatalf("resolved status=%q, execution reply=%+v", status, reply)
			}
		})
	}
}

func TestApprovalBrokerRequestAfterCloseIsRejected(t *testing.T) {
	broker := NewApprovalBroker(nil, core.SourceRef{Kind: "test"}, nil)
	broker.Close()

	reply := broker.Request(protocol.ConfirmRequest{Approval: (&protocol.ApprovalContext{Scope: protocol.ApprovalScopeProject}).WithDecisionOptions("shell"), ToolName: "shell"})
	if reply.Allowed {
		t.Fatal("approval request was allowed after broker close")
	}
	if pending := broker.Pending(); len(pending) != 0 {
		t.Fatalf("pending approvals = %d, want 0", len(pending))
	}
}

func TestApprovalHashesIgnoreDisplayPreview(t *testing.T) {
	bus := eventbus.NewEventBus()
	b := NewApprovalBroker(bus, core.SourceRef{}, func() core.RunID { return "run" })
	defer b.RejectAll()
	register := func(preview, command string) core.ApprovalView {
		t.Helper()
		b.Register(protocol.ConfirmRequest{Approval: (&protocol.ApprovalContext{Scope: protocol.ApprovalScopeProject}).WithDecisionOptions("shell"), ToolName: "shell", Args: map[string]any{"command": command, "_preview": preview}})
		for _, v := range b.Pending() {
			if v.Args["_preview"] == preview {
				return v
			}
		}
		t.Fatal("missing preview in approval view")
		return core.ApprovalView{}
	}
	a := register("display one", "echo ok")
	second := register("display two", "echo ok")
	changed := register("display three", "echo changed")
	if a.ArgsHash == "" || a.ArgsHash != second.ArgsHash || a.ToolCallHash != second.ToolCallHash {
		t.Fatal("display-only change affected call identity")
	}
	if a.ArgsHash == changed.ArgsHash || a.ToolCallHash == changed.ToolCallHash {
		t.Fatal("real argument change did not affect identity")
	}
}

func TestApprovalBrokerCancellationProvenance(t *testing.T) {
	for _, mode := range []string{"deny", "cancel", "close"} {
		t.Run(mode, func(t *testing.T) {
			b := NewApprovalBroker(nil, core.SourceRef{}, nil)
			wait := b.Register(protocol.ConfirmRequest{Approval: (&protocol.ApprovalContext{Scope: protocol.ApprovalScopeProject}).WithDecisionOptions("shell"), ToolName: "shell"})
			switch mode {
			case "deny":
				if err := b.Decide(b.Pending()[0].ID, core.ApprovalDecision{}); err != nil {
					t.Fatal(err)
				}
			case "cancel":
				b.RejectAll()
			case "close":
				b.Close()
			}
			reply := wait()
			if reply.Allowed || reply.Cancelled != (mode != "deny") {
				t.Fatalf("%s reply=%+v", mode, reply)
			}
			if mode == "close" && !b.Request(protocol.ConfirmRequest{Approval: (&protocol.ApprovalContext{Scope: protocol.ApprovalScopeProject}).WithDecisionOptions("shell")}).Cancelled {
				t.Fatal("closed broker fabricated a decision")
			}
		})
	}
}

func TestApprovalBrokerDecisionAfterToolCancellation(t *testing.T) {
	bus := eventbus.NewEventBus()
	b := NewApprovalBroker(bus, core.SourceRef{}, nil)
	done := make(chan struct{})
	wait := b.Register(protocol.ConfirmRequest{Approval: (&protocol.ApprovalContext{Scope: protocol.ApprovalScopeProject}).WithDecisionOptions("shell"), Done: done})
	id := b.Pending()[0].ID
	close(done)
	if err := b.Decide(id, core.ApprovalDecision{Allowed: true, Remember: true}); err == nil {
		t.Error("accepted remembered approval after tool cancellation")
	}
	if reply := wait(); !reply.Cancelled || reply.Allowed || reply.Remember {
		t.Errorf("cancelled tool got %+v", reply)
	}
	events := bus.History(core.EventFilter{Types: []core.EventType{core.EventApprovalResolved}})
	if len(events) != 1 || events[0].Payload.(core.ApprovalView).Status != core.ApprovalExpired {
		t.Fatalf("expected one expired approval, got %+v", events)
	}
}

func TestApprovalWithoutOptionsCanOnlyBeRejected(t *testing.T) {
	b := NewApprovalBroker(nil, core.SourceRef{}, nil)
	wait := b.Register(protocol.ConfirmRequest{ToolName: "shell"})
	id := b.Pending()[0].ID
	if err := b.Decide(id, core.ApprovalDecision{Allowed: true}); err == nil {
		t.Fatal("accepted an unadvertised decision")
	}
	if err := b.Decide(id, core.ApprovalDecision{}); err != nil {
		t.Fatal(err)
	}
	if wait().Allowed {
		t.Fatal("request was granted")
	}
}
