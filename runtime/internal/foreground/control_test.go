package foreground

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"nekocode/agent/mode"
	"nekocode/internal/attachment"
	"nekocode/internal/filelock"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/broker"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/recording"
	"nekocode/runtime/internal/testsupport"
)

func TestRedactInputText(t *testing.T) {
	cases := []struct {
		input string
		want  string
	}{
		{"/im connect telegram token 123:secret-token", "/im connect telegram token [redacted]"},
		{"/im connect wecom add bot-id bot-secret", "/im connect wecom add bot-id [redacted]"},
		{"/connect telegram token 123:secret-token", "/connect telegram token [redacted]"},
		{"/connect telegram add personal 123:secret-token", "/connect telegram add personal [redacted]"},
		{"/connect telegram add 123:secret-token", "/connect telegram add [redacted]"},
		{"/connect slack token xoxb-secret-token", "/connect slack token [redacted]"},
		{"/connect slack add workspace xoxb-secret-token", "/connect slack add workspace [redacted]"},
		{"/connect wecom add bot-id bot-secret", "/connect wecom add bot-id [redacted]"},
		{"/connect discord token secret-token", "/connect discord token [redacted]"},
		{"/connect telegram status", "/connect telegram status"},
		{"/plugin install https://token:secret@github.com/owner/repo --yes", "/plugin install https://github.com/owner/repo --yes"},
		{"/plugin install token@github.com:owner/repo --yes", "/plugin install github.com:owner/repo --yes"},
		{"  CoNnEcT\tdemo token secret", "CoNnEcT demo token [redacted]"},
		{"/IM\u3000/connect demo add name secret", "/IM /connect demo add name [redacted]"},
		{"plugin install https://user:pass@github.com/org/repo", "plugin install https://github.com/org/repo"},
		{"/plan keep  original\ntext", "/plan keep  original\ntext"},
		{"hello world", "hello world"},
	}

	for _, tc := range cases {
		if got := RedactInputText(tc.input); got != tc.want {
			t.Fatalf("RedactInputText(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}

func TestManagerCancelsCompletedRunContext(t *testing.T) {
	contextDone := make(chan struct{})
	rt := New(api.RunnerFunc(func(ctx context.Context, _ string, _ api.RunHost) (string, error) {
		go func() {
			<-ctx.Done()
			close(contextDone)
		}()
		return "done", nil
	}), api.ServiceGroups{})

	runID, err := rt.StartRun(context.Background(), core.Input{
		Source: core.SourceRef{Kind: "test"}, Text: "run",
	})
	if err != nil {
		t.Fatal(err)
	}
	waitForRun(t, rt, runID)
	select {
	case <-contextDone:
	case <-time.After(time.Second):
		t.Fatal("completed run context was not cancelled")
	}
}

func TestSteerCallbackDoesNotDeadlockWithCancel(t *testing.T) {
	runner := &callbackSteererRunner{
		started:      make(chan struct{}),
		steerStarted: make(chan struct{}),
		invoke:       make(chan struct{}),
	}
	var addressedRun string
	rt := New(runner, api.ServiceGroups{
		Commands: api.CommandsServices{
			Steer: func(ctx context.Context, message string) error {
				addressedRun = protocol.ExecutionFromContext(ctx).RunID
				return runner.Steer(ctx, message)
			},
		},
	})
	runID, err := rt.StartRun(context.Background(), core.Input{
		Source: core.SourceRef{Kind: "test"}, Text: "run",
	})
	if err != nil {
		t.Fatal(err)
	}
	<-runner.started

	steered := make(chan error, 1)
	go func() {
		steered <- rt.SteerRun(context.Background(), runID, core.Input{
			Source: core.SourceRef{Kind: "test"}, Text: "more",
		})
	}()
	<-runner.steerStarted

	cancelled := make(chan error, 1)
	go func() { cancelled <- rt.CancelRun(context.Background(), runID) }()
	time.Sleep(20 * time.Millisecond)
	close(runner.invoke)

	select {
	case err := <-steered:
		if err != nil {
			t.Fatalf("accepted steering returned an error after cancellation raced: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("SteerRun deadlocked with CancelRun")
	}
	accepted := rt.events.History(core.EventFilter{RunID: runID, Types: []core.EventType{core.EventInputAccepted}})
	steeringEvents := 0
	for _, event := range accepted {
		if payload, ok := event.Payload.(core.MessagePayload); ok && payload.Content == "more" {
			steeringEvents++
		}
	}
	if addressedRun != string(runID) {
		t.Fatalf("steering addressed run %q, want %q", addressedRun, runID)
	}
	if steeringEvents != 1 {
		t.Fatalf("accepted steering events = %d, want 1", steeringEvents)
	}
	select {
	case err := <-cancelled:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("CancelRun deadlocked with Steer callback")
	}
	waitForRun(t, rt, runID)
}

func TestSteerEnvelopeNeverClaimsNativeDelivery(t *testing.T) {
	// The steer chain delivers text only; images never become content parts.
	// Even with VisionEnabled the envelope must keep the tool-proxy
	// instruction — the vision variant would tell the model images are
	// already visible when they are not.
	steered := make(chan string, 1)
	runner := &steerCaptureRunner{started: make(chan struct{}), steered: steered}
	rt := New(runner, api.ServiceGroups{
		Sessions: api.SessionsServices{
			CurrentSessionID: func() string { return "displayed" },
			ListSessions:     func() []api.SessionMeta { return nil },
			SessionMessages:  func() []api.DisplayMessage { return nil },
		},
		Commands: api.CommandsServices{
			Steer: func(_ context.Context, message string) error { steered <- message; return nil },
		},
		Models: api.ModelsServices{
			ImageAttachmentsEnabled: func() bool { return true },
			VisionEnabled:           func() bool { return true },
		},
	})
	runID, err := rt.StartRun(context.Background(), core.Input{Source: core.SourceRef{Kind: "test"}, Text: "run"})
	if err != nil {
		t.Fatal(err)
	}
	<-runner.started

	if err := rt.SteerRunIfCurrent(t.Context(), "previous", core.Input{Text: "stale"}); err == nil {
		t.Fatal("steered a different session")
	}
	if err := rt.SteerRunIfCurrent(t.Context(), "displayed", core.Input{
		Source: core.SourceRef{Kind: "test"},
		Text:   "look at [Image #1]",
		Images: []core.ImageAttachment{{Label: "[Image #1]", Path: "/tmp/paste.png"}},
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case message := <-steered:
		if !strings.Contains(message, "Use the image_understand tool") {
			t.Fatalf("steer envelope lost the tool instruction: %q", message)
		}
		if strings.Contains(message, "delivered natively") {
			t.Fatalf("steer envelope claimed native delivery that never happens: %q", message)
		}
		if !strings.Contains(message, `"path":"/tmp/paste.png"`) {
			t.Fatalf("steer envelope missing image path: %q", message)
		}
	case <-time.After(time.Second):
		t.Fatal("steer was never invoked")
	}
	if err := rt.CancelRun(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	waitForRun(t, rt, runID)
}

// steerCaptureRunner blocks the run so SteerRun can race it.
type steerCaptureRunner struct {
	started chan struct{}
	steered chan string
}

func (r *steerCaptureRunner) Run(ctx context.Context, _ string, _ api.RunHost) (string, error) {
	close(r.started)
	<-ctx.Done()
	return "", ctx.Err()
}

func TestCancelInterruptsBlockingSteerer(t *testing.T) {
	runner := &cancelAwareSteererRunner{
		started:      make(chan struct{}),
		steerStarted: make(chan struct{}),
	}
	rt := New(runner, api.ServiceGroups{
		Commands: api.CommandsServices{
			Steer: runner.Steer,
		},
	})
	runID, err := rt.StartRun(context.Background(), core.Input{
		Source: core.SourceRef{Kind: "test"}, Text: "run",
	})
	if err != nil {
		t.Fatal(err)
	}
	<-runner.started

	steered := make(chan error, 1)
	go func() {
		steered <- rt.SteerRun(context.Background(), runID, core.Input{
			Source: core.SourceRef{Kind: "test"}, Text: "more",
		})
	}()
	<-runner.steerStarted
	if err := rt.CancelRun(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-steered:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("SteerRun error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("blocking Steerer did not receive run cancellation")
	}
	waitForRun(t, rt, runID)
}

func TestCancelDeadlineDefersTerminalUntilLeaseDrains(t *testing.T) {
	runner := &callbackSteererRunner{
		started:      make(chan struct{}),
		steerStarted: make(chan struct{}),
		invoke:       make(chan struct{}),
	}
	rt := New(runner, api.ServiceGroups{
		Commands: api.CommandsServices{
			Steer: runner.Steer,
		},
	})
	runID, err := rt.StartRun(context.Background(), core.Input{
		Source: core.SourceRef{Kind: "test"}, Text: "run",
	})
	if err != nil {
		t.Fatal(err)
	}
	<-runner.started

	steered := make(chan error, 1)
	go func() {
		steered <- rt.SteerRun(context.Background(), runID, core.Input{
			Source: core.SourceRef{Kind: "test"}, Text: "more",
		})
	}()
	<-runner.steerStarted

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := rt.CancelRun(ctx, runID); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("CancelRun error = %v, want deadline exceeded", err)
	}
	if events := rt.events.History(core.EventFilter{
		RunID: runID, Types: []core.EventType{core.EventRunCancelled},
	}); len(events) != 0 {
		t.Fatal("cancellation terminal published before lease drained")
	}

	close(runner.invoke)
	if err := <-steered; err != nil {
		t.Logf("steer during cancellation: %v", err)
	}
	waitForRun(t, rt, runID)
	events := rt.events.History(core.EventFilter{RunID: runID})
	if len(events) == 0 {
		t.Fatal("run produced no events")
	}
	if events[len(events)-1].Type != core.EventRunCancelled {
		t.Fatalf("last event = %#v, want run cancellation terminal", events[len(events)-1])
	}
}

func TestManagerRejectsMessageWhileWaitingApproval(t *testing.T) {
	bot := &testBot{}
	rt := newTestRuntime(bot)
	bot.run = func(_ string, host api.RunHost) (string, error) {
		req := protocol.ConfirmRequest{
			Approval: (&protocol.ApprovalContext{Scope: protocol.ApprovalScopeProject}).WithDecisionOptions("shell"),
			ToolName: "shell",
			Args:     map[string]any{"command": "go test"},
			Kind:     protocol.ConfirmKindPermission,
		}
		reply := host.Confirm(req)
		if !reply.Allowed {
			return "", nil
		}
		return "ok", nil
	}

	runID, err := rt.StartRun(context.Background(), core.Input{Source: core.SourceRef{Kind: "test"}, Text: "run command"})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	waitForStatus(t, rt, core.RunWaitingApproval)

	gotRunID, err := rt.StartRun(context.Background(), core.Input{Source: core.SourceRef{Kind: "test"}, Text: "new text"})
	if err == nil {
		t.Fatal("Submit while waiting approval succeeded")
	}
	if gotRunID != runID {
		t.Fatalf("run id = %q, want %q", gotRunID, runID)
	}
	if bot.steerCount() != 0 {
		t.Fatalf("steer count = %d, want 0", bot.steerCount())
	}

	run, ok := rt.LookupRun(runID)
	if !ok || len(run.Approvals) != 1 {
		t.Fatalf("run approvals = %+v, want one", run.Approvals)
	}
	if err := rt.DecideApproval(context.Background(), run.Approvals[0].ID, core.ApprovalDecision{Allowed: true}); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	waitForRun(t, rt, runID)
	var resolved, terminal uint64
	for _, event := range rt.events.History(core.EventFilter{RunID: runID}) {
		switch event.Type {
		case core.EventApprovalResolved:
			resolved = event.Sequence
		case core.EventRunDone:
			terminal = event.Sequence
		}
	}
	if resolved == 0 || terminal == 0 || resolved >= terminal {
		t.Fatalf("approval ordering: resolved=%d terminal=%d", resolved, terminal)
	}
}

func TestManagerSerializesParallelInteractions(t *testing.T) {
	bot := &testBot{}
	rt := newTestRuntime(bot)
	bot.run = func(_ string, host api.RunHost) (string, error) {
		var wg sync.WaitGroup
		for _, tool := range []string{"shell", "write"} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				host.Confirm(protocol.ConfirmRequest{
					Approval: (&protocol.ApprovalContext{Scope: protocol.ApprovalScopeProject}).WithDecisionOptions(tool),
					ToolName: tool,
				})
			}()
		}
		wg.Wait()
		return "done", nil
	}

	runID, err := rt.StartRun(context.Background(), core.Input{
		Source: core.SourceRef{Kind: "test"}, Text: "parallel tools",
	})
	if err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, rt, core.RunWaitingApproval)
	run, ok := rt.LookupRun(runID)
	if !ok || len(run.Approvals) != 1 {
		t.Fatalf("initial approvals = %+v, want exactly one", run.Approvals)
	}
	if err := rt.DecideApproval(context.Background(), run.Approvals[0].ID, core.ApprovalDecision{Allowed: true}); err != nil {
		t.Fatal(err)
	}

	var secondID string
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		run, _ = rt.LookupRun(runID)
		for _, approval := range run.Approvals {
			if approval.Status == core.ApprovalPending {
				secondID = approval.ID
			}
		}
		if secondID != "" {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if secondID == "" {
		t.Fatalf("second approval was not presented: %+v", run.Approvals)
	}
	if err := rt.DecideApproval(context.Background(), secondID, core.ApprovalDecision{Allowed: true}); err != nil {
		t.Fatal(err)
	}
	waitForRun(t, rt, runID)
}

func TestManagerAbortPreservesAbortedRunAfterApprovalReturns(t *testing.T) {
	bot := &testBot{}
	rt := newTestRuntime(bot)
	runReturned := make(chan struct{})
	bot.run = func(_ string, host api.RunHost) (string, error) {
		defer close(runReturned)
		req := protocol.ConfirmRequest{
			Approval: (&protocol.ApprovalContext{Scope: protocol.ApprovalScopeProject}).WithDecisionOptions("shell"),
			ToolName: "shell",
			Args:     map[string]any{"command": "go test"},
			Kind:     protocol.ConfirmKindPermission,
		}
		reply := host.Confirm(req)
		if reply.Allowed {
			return "approved", nil
		}
		return "rejected", nil
	}

	runID, err := rt.StartRun(context.Background(), core.Input{Source: core.SourceRef{Kind: "test"}, Text: "run command"})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	waitForStatus(t, rt, core.RunWaitingApproval)
	if err := rt.CancelRun(context.Background(), runID); err != nil {
		t.Fatalf("Abort: %v", err)
	}
	select {
	case <-runReturned:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for bot run to return")
	}
	waitForRun(t, rt, runID)
	run, ok := rt.LookupRun(runID)
	if !ok {
		t.Fatal("run snapshot missing")
	}
	if run.Status != core.RunCancelled {
		t.Fatalf("run status = %s, want %s; output=%q error=%q", run.Status, core.RunCancelled, run.Output, run.Error)
	}
	if run.Output != "" {
		t.Fatalf("aborted run output = %q, want empty", run.Output)
	}
}

func TestManagerAbortRejectsPendingApproval(t *testing.T) {
	bot := &testBot{}
	rt := newTestRuntime(bot)
	bot.run = func(_ string, host api.RunHost) (string, error) {
		req := protocol.ConfirmRequest{
			Approval: (&protocol.ApprovalContext{Scope: protocol.ApprovalScopeProject}).WithDecisionOptions("shell"),
			ToolName: "shell",
			Args:     map[string]any{"command": "go test"},
			Kind:     protocol.ConfirmKindPermission,
		}
		reply := host.Confirm(req)
		if reply.Allowed {
			return "approved", nil
		}
		return "rejected", nil
	}

	runID, err := rt.StartRun(context.Background(), core.Input{Source: core.SourceRef{Kind: "test"}, Text: "run command"})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	waitForStatus(t, rt, core.RunWaitingApproval)
	if err := rt.CancelRun(context.Background(), runID); err != nil {
		t.Fatalf("Abort: %v", err)
	}
	waitForRun(t, rt, runID)
	run, ok := rt.LookupRun(runID)
	if !ok || len(run.Approvals) != 1 || run.Approvals[0].Status == core.ApprovalPending {
		t.Fatalf("approval after abort = %+v, want resolved", run.Approvals)
	}
}

func TestManagerSteerRejectsInactiveRun(t *testing.T) {
	bot := &testBot{}
	rt := newTestRuntime(bot)
	started := make(chan struct{})
	release := make(chan struct{})
	bot.run = func(string, api.RunHost) (string, error) {
		close(started)
		<-release
		return "ok", nil
	}

	runID, err := rt.StartRun(context.Background(), core.Input{Source: core.SourceRef{Kind: "test"}, Text: "start"})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for bot run to start")
	}
	if err := rt.SteerRun(context.Background(), core.RunID("run_missing"), core.Input{Source: core.SourceRef{Kind: "test"}, Text: "stale"}); err == nil {
		t.Fatal("Steer with inactive run succeeded")
	}
	if bot.steerCount() != 0 {
		t.Fatalf("steer count = %d, want 0", bot.steerCount())
	}
	close(release)
	waitForRun(t, rt, runID)
}

func TestManagerAbortRejectsInactiveRun(t *testing.T) {
	bot := &testBot{}
	rt := newTestRuntime(bot)
	started := make(chan struct{})
	release := make(chan struct{})
	bot.run = func(string, api.RunHost) (string, error) {
		close(started)
		<-release
		return "ok", nil
	}

	runID, err := rt.StartRun(context.Background(), core.Input{Source: core.SourceRef{Kind: "test"}, Text: "start"})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for bot run to start")
	}
	if err := rt.CancelRun(context.Background(), core.RunID("run_missing")); err == nil {
		t.Fatal("Abort with inactive run succeeded")
	}
	if bot.abortCount() != 0 {
		t.Fatalf("abort count = %d, want 0", bot.abortCount())
	}
	close(release)
	waitForRun(t, rt, runID)
}

func TestManagerCloseRejectsPendingApprovalAndBecomesTerminal(t *testing.T) {
	bot := &testBot{}
	replies := make(chan protocol.ConfirmReply, 1)
	bot.run = func(_ string, host api.RunHost) (string, error) {
		reply := host.Confirm(protocol.ConfirmRequest{
			Approval: (&protocol.ApprovalContext{Scope: protocol.ApprovalScopeProject}).WithDecisionOptions("shell"),
			ToolName: "shell",
			Args:     map[string]any{"command": "go test"},
		})
		replies <- reply
		return "", nil
	}
	rt := newTestRuntime(bot)

	if _, err := rt.StartRun(context.Background(), core.Input{Source: core.SourceRef{Kind: "test"}, Text: "run"}); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	waitForStatus(t, rt, core.RunWaitingApproval)
	if err := rt.Close(); err != nil {
		t.Fatal(err)
	}

	select {
	case reply := <-replies:
		if reply.Allowed {
			t.Fatalf("close approval reply = %+v, want rejection", reply)
		}
	case <-time.After(time.Second):
		t.Fatal("close did not release pending approval")
	}
	if _, err := rt.StartRun(context.Background(), core.Input{Source: core.SourceRef{Kind: "test"}, Text: "again"}); err == nil {
		t.Fatal("Submit after Close succeeded")
	}
	if _, err := rt.Events(context.Background(), core.EventFilter{}); err == nil {
		t.Fatal("Subscribe after Close succeeded")
	}
}

func TestRunFinishReleasesConcurrentApproval(t *testing.T) {
	replies := make(chan protocol.ConfirmReply, 1)
	started := make(chan struct{})
	bot := &testBot{run: func(_ string, host api.RunHost) (string, error) {
		go func() {
			close(started)
			replies <- host.Confirm(protocol.ConfirmRequest{Approval: (&protocol.ApprovalContext{Scope: protocol.ApprovalScopeProject}).WithDecisionOptions("late"), ToolName: "late"})
		}()
		<-started
		return "done", nil
	}}
	rt := newTestRuntime(bot)
	runID, err := rt.StartRun(context.Background(), core.Input{Source: core.SourceRef{Kind: "test"}, Text: "run"})
	if err != nil {
		t.Fatal(err)
	}
	waitForRun(t, rt, runID)

	select {
	case reply := <-replies:
		if reply.Allowed {
			t.Fatalf("concurrent approval = %+v, want rejection", reply)
		}
	case <-time.After(time.Second):
		t.Fatal("run finish left concurrent approval blocked")
	}
}

func TestManagerDoesNotStartNextRunUntilCancelledRunnerExits(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var startedOnce sync.Once
	bot := &testBot{run: func(_ string, _ api.RunHost) (string, error) {
		startedOnce.Do(func() { close(started) })
		<-release
		return "", nil
	}}
	rt := newTestRuntime(bot)
	runID, err := rt.StartRun(context.Background(), core.Input{Source: core.SourceRef{Kind: "test"}, Text: "first"})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	if err := rt.CancelRun(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.StartRun(context.Background(), core.Input{Source: core.SourceRef{Kind: "test"}, Text: "second"}); err == nil {
		t.Fatal("second run started before cancelled runner exited")
	}
	close(release)
	waitForStatus(t, rt, core.RunIdle)
	if _, err := rt.StartRun(context.Background(), core.Input{Source: core.SourceRef{Kind: "test"}, Text: "second"}); err != nil {
		t.Fatalf("second run after exit: %v", err)
	}
}

func TestCancelAndClosePreserveCancellationTerminal(t *testing.T) {
	runner := &closeBarrierRunner{
		started: make(chan struct{}),
		release: make(chan struct{}),
		closed:  make(chan struct{}),
	}
	rt := New(runner, api.ServiceGroups{
		Lifecycle: api.LifecycleServices{
			Close: runner.Close,
		},
	})
	runID, err := rt.StartRun(context.Background(), core.Input{Source: core.SourceRef{Kind: "test"}, Text: "run"})
	if err != nil {
		t.Fatal(err)
	}
	<-runner.started

	publishing := make(chan struct{})
	releasePublish := make(chan struct{})
	rt.events.AddObserver(func(event core.Event) {
		if event.Type == core.EventRunCancelled {
			close(publishing)
			<-releasePublish
		}
	})
	cancelled := make(chan error, 1)
	go func() { cancelled <- rt.CancelRun(context.Background(), runID) }()
	waitForStatus(t, rt, core.RunCancelled)
	close(runner.release)
	<-publishing
	if _, err := rt.StartRun(context.Background(), core.Input{Source: core.SourceRef{Kind: "test"}, Text: "next"}); err == nil {
		t.Fatal("new run started before cancellation terminal was published")
	}

	closed := make(chan error, 1)
	go func() { closed <- rt.Close() }()
	select {
	case err := <-closed:
		t.Fatalf("Close returned before cancellation publication: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	close(releasePublish)
	if err := <-cancelled; err != nil {
		t.Fatal(err)
	}
	if err := <-closed; err != nil {
		t.Fatal(err)
	}

	run, ok := rt.LookupRun(runID)
	if !ok || run.Status != core.RunCancelled {
		t.Fatalf("cancelled run snapshot = %#v, ok=%v", run, ok)
	}
}

func TestToolCancellationReleasesOnlyItsInteraction(t *testing.T) {
	bot := &testBot{}
	hosts := make(chan api.RunHost, 1)
	release := make(chan struct{})
	defer close(release)
	bot.run = func(_ string, host api.RunHost) (string, error) {
		hosts <- host
		<-release
		return "done", nil
	}
	rt := newTestRuntime(bot)
	runID, err := rt.StartRun(t.Context(), core.Input{Source: core.SourceRef{Kind: "test"}, Text: "run"})
	if err != nil {
		t.Fatal(err)
	}
	host := <-hosts
	confirm := func(name string, done <-chan struct{}) <-chan protocol.ConfirmReply {
		replies := make(chan protocol.ConfirmReply, 1)
		go func() {
			replies <- host.Confirm(protocol.ConfirmRequest{Approval: (&protocol.ApprovalContext{Scope: protocol.ApprovalScopeProject}).WithDecisionOptions("shell"), ToolName: "shell", SubAgentID: name, Done: done})
		}()
		return replies
	}
	requireCancelled := func(replies <-chan protocol.ConfirmReply) {
		t.Helper()
		select {
		case reply := <-replies:
			if !reply.Cancelled || reply.Allowed {
				t.Fatalf("approval cancellation returned %+v", reply)
			}
		case <-time.After(time.Second):
			t.Fatal("tool cancellation left approval blocked")
		}
	}

	active, cancelActive := context.WithCancel(t.Context())
	defer cancelActive()
	pending := confirm("active", active.Done())
	waitForStatus(t, rt, core.RunWaitingApproval)
	queueFilter := core.EventFilter{RunID: runID, Types: []core.EventType{core.EventInteractionQueue}}
	transitions, err := rt.events.Subscribe(t.Context(), queueFilter)
	if err != nil {
		t.Fatal(err)
	}
	queued, cancelQueued := context.WithCancel(t.Context())
	defer cancelQueued()
	waiter := confirm("queued", queued.Done())
	select {
	case <-transitions:
	case <-time.After(time.Second):
		t.Fatal("tool did not enter the interaction queue")
	}
	cancelQueued()
	requireCancelled(waiter)
	queue := rt.events.History(queueFilter)
	if len(queue) != 2 {
		t.Fatalf("queue boundaries: %+v", queue)
	}
	start, end := queue[0].Payload.(core.InteractionQueuePayload), queue[1].Payload.(core.InteractionQueuePayload)
	if start.SubAgentID != "queued" || !start.Waiting || end.Waiting || start.ID != end.ID {
		t.Fatalf("queue boundaries %v %v", start, end)
	}
	records := rt.approvals.Pending()
	ask := func(done <-chan struct{}) <-chan protocol.QuestionReply {
		replies := make(chan protocol.QuestionReply, 1)
		go func() { replies <- host.Ask(protocol.QuestionRequest{SubAgentID: "child", Done: done}) }()
		return replies
	}
	requireRejected := func(replies <-chan protocol.QuestionReply) {
		t.Helper()
		select {
		case reply := <-replies:
			if !reply.Rejected {
				t.Fatal("cancelled question accepted")
			}
		case <-time.After(time.Second):
			t.Fatal("question did not release on tool cancellation")
		}
	}
	requireRejected(ask(queued.Done()))
	if len(records) != 1 || records[0].SubAgentID != "active" {
		t.Fatalf("queued cancellation disturbed pending approval: %+v", records)
	}
	cancelActive()
	requireCancelled(pending)
	resolved := rt.events.History(core.EventFilter{RunID: runID, Types: []core.EventType{core.EventApprovalResolved}})
	if len(resolved) != 1 || resolved[0].Payload.(core.ApprovalView).Status != core.ApprovalExpired {
		t.Fatalf("cancelled approval recorded as a decision: %+v", resolved)
	}
	if len(rt.approvals.Pending()) != 0 {
		t.Fatal("cancelled tool left a pending approval")
	}
	if err := rt.DecideApproval(t.Context(), records[0].ID, core.ApprovalDecision{Allowed: true}); err == nil {
		t.Fatal("late approval accepted after tool cancellation")
	}
	if events := rt.events.History(core.EventFilter{RunID: runID, Types: []core.EventType{core.EventApprovalRequested}}); len(events) != 1 {
		t.Fatalf("queued tool published an approval after cancellation: %v", events)
	}
	question, cancelQuestion := context.WithCancel(t.Context())
	defer cancelQuestion()
	answer := ask(question.Done())
	waitForStatus(t, rt, core.RunWaitingQuestion)
	cancelQuestion()
	requireRejected(answer)
	if len(rt.questions.Pending()) != 0 {
		t.Fatal("cancelled tool left a pending question")
	}
	if events := rt.events.History(core.EventFilter{RunID: runID, Types: []core.EventType{core.EventQuestionRequested}}); len(events) != 1 {
		t.Fatalf("queued question was published after cancellation: %v", events)
	}
}

func TestCancelDuringInteractionRegistration(t *testing.T) {
	for _, kind := range []string{"approval", "question"} {
		t.Run(kind, func(t *testing.T) {
			entered, resume := make(chan struct{}), make(chan struct{})
			replied := make(chan bool, 1)
			rt := New(api.RunnerFunc(func(_ context.Context, _ string, host api.RunHost) (string, error) {
				if kind == "approval" {
					replied <- host.Confirm(protocol.ConfirmRequest{Approval: (&protocol.ApprovalContext{Scope: protocol.ApprovalScopeProject}).WithDecisionOptions("shell"), ToolName: "shell"}).Cancelled
				} else {
					replied <- host.Ask(protocol.QuestionRequest{}).Rejected
				}
				return "", nil
			}), api.ServiceGroups{})
			defer testutil.Cleanup(t, rt.Close)
			// Registration has entered the run lease, but the broker has not
			// inserted the request into its pending map yet.
			current := func() core.RunID {
				close(entered)
				<-resume
				return rt.currentRunID()
			}
			rt.approvals = broker.NewApprovalBroker(rt.events, core.SourceRef{}, current)
			rt.questions = broker.NewQuestionBroker(rt.events, core.SourceRef{}, current)
			run, err := rt.StartRun(t.Context(), core.Input{Text: "ask"})
			if err != nil {
				t.Fatal(err)
			}
			<-entered
			ctx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
			err = rt.CancelRun(ctx, run)
			cancel()
			close(resume)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("cancel = %v", err)
			}
			select {
			case rejected := <-replied:
				if !rejected {
					t.Fatal("late registration accepted after cancellation")
				}
			case <-time.After(time.Second):
				rt.approvals.RejectRun(run)
				rt.questions.RejectRun(run)
				t.Fatal("cancel waited for a runner that was still waiting for its interaction")
			}
			if err := rt.WaitRun(t.Context(), run); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestConcurrentChildApprovalsAndQuestions(t *testing.T) {
	const children = 16
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	rt := New(api.RunnerFunc(func(ctx context.Context, _ string, host api.RunHost) (string, error) {
		replies := make(chan bool, children)
		for i := range children {
			go func() {
				child := fmt.Sprintf("child-%d", i)
				if i%2 == 0 {
					replies <- host.Confirm(protocol.ConfirmRequest{Approval: (&protocol.ApprovalContext{Scope: protocol.ApprovalScopeProject}).WithDecisionOptions("shell"), SubAgentID: child, ToolName: "shell", Done: ctx.Done()}).Allowed
				} else {
					replies <- !host.Ask(protocol.QuestionRequest{SubAgentID: child, Done: ctx.Done()}).Rejected
				}
			}()
		}
		for range children {
			if !<-replies {
				return "", errors.New("child interaction rejected")
			}
		}
		return "done", nil
	}), api.ServiceGroups{})
	defer testutil.Cleanup(t, rt.Close)
	if err := rt.EnableEventRecording(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	stream, err := rt.events.Subscribe(ctx, core.EventFilter{Types: []core.EventType{
		core.EventInteractionQueue, core.EventApprovalRequested, core.EventQuestionRequested, core.EventApprovalResolved, core.EventQuestionResolved, core.EventRunDone, core.EventRunFailed,
	}})
	if err != nil {
		t.Fatal(err)
	}
	runID, err := rt.StartRun(ctx, core.Input{Text: "parallel interactions"})
	if err != nil {
		t.Fatal(err)
	}

	// Hold the first reply until every other child has queued.
	queued := map[uint64]string{}
	starts, ends, resolved := 0, 0, 0
	var active string
	var answer func() error
	for event := range stream {
		switch event.Type {
		case core.EventInteractionQueue:
			p := event.Payload.(core.InteractionQueuePayload)
			if p.Waiting {
				if _, found := queued[p.ID]; found {
					t.Fatalf("duplicate start: %+v", p)
				}
				queued[p.ID] = p.SubAgentID
				starts++
			} else {
				if queued[p.ID] != p.SubAgentID || p.SubAgentID == "" {
					t.Fatalf("unmatched end: %+v", p)
				}
				delete(queued, p.ID)
				ends++
			}
		case core.EventApprovalRequested, core.EventQuestionRequested:
			if active != "" {
				t.Fatalf("new request before resolution of %s", active)
			}
			switch p := event.Payload.(type) {
			case core.ApprovalView:
				active = p.ID
				answer = func() error { return rt.DecideApproval(ctx, p.ID, core.ApprovalDecision{Allowed: true}) }
			case core.QuestionView:
				active = p.ID
				answer = func() error { return rt.AnswerQuestion(ctx, p.ID, protocol.QuestionReply{}) }
			}
		case core.EventApprovalResolved, core.EventQuestionResolved:
			var id string
			switch p := event.Payload.(type) {
			case core.ApprovalView:
				id = p.ID
			case core.QuestionView:
				id = p.ID
			}
			if id != active {
				t.Fatalf("resolved %q, active %q", id, active)
			}
			active = ""
			resolved++
		case core.EventRunDone:
			if starts != children-1 || ends != starts || len(queued) != 0 || resolved != children || active != "" {
				t.Fatalf("starts=%d ends=%d resolved=%d active=%q queued=%v", starts, ends, resolved, active, queued)
			}
			if err := rt.WaitRun(ctx, runID); err != nil {
				t.Fatal(err)
			}
			record, _ := rt.history.Record(runID)
			path := record.Path
			var recorded int
			if err := recording.WalkRecordedEventFile(path, func(ev core.Event) {
				if ev.Type == core.EventInteractionQueue {
					recorded++
				}
			}); err != nil {
				t.Fatal(err)
			}
			if recorded != starts+ends {
				t.Fatalf("journal has %d queue events, observed %d", recorded, starts+ends)
			}
			return
		case core.EventRunFailed:
			t.Fatalf("run failed: %+v", event.Payload)
		}
		if starts >= children-1 && answer != nil {
			if err := answer(); err != nil {
				t.Fatal(err)
			}
			answer = nil
		}
	}
	t.Fatalf("stream closed before all children finished: %v", ctx.Err())
}

func TestSteeredImagesAreAdoptedOnlyOnAcceptance(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	sessionID := "steering-session"
	source := filepath.Join(t.TempDir(), "download.png")
	if err := os.WriteFile(source, []byte("\x89PNG\r\n\x1a\n"), 0600); err != nil {
		t.Fatal(err)
	}
	dir, _ := attachment.ImageDir(sessionID)
	runner := &steerCaptureRunner{started: make(chan struct{})}
	var target core.RunID
	var copied string
	released, accept, panicking := false, false, false
	rt := New(runner, api.ServiceGroups{
		Sessions: api.SessionsServices{
			CurrentSessionID: func() string { return sessionID },
			SessionMessages:  func() []api.DisplayMessage { return nil },
			ListSessions:     func() []api.SessionMeta { return nil },
		},
		Models: api.ModelsServices{ImageAttachmentsEnabled: func() bool { return true }},
		Commands: api.CommandsServices{
			Steer: func(context.Context, string) error { return errors.New("missing typed attachments") },
			SteerImages: func(ctx context.Context, message string, images []core.ImageAttachment) error {
				if len(images) != 1 || protocol.ExecutionFromContext(ctx).RunID != string(target) {
					return errors.New("wrong steering target or image count")
				}
				copied = images[0].Path
				if filepath.Dir(copied) != dir || !strings.Contains(message, copied) {
					return errors.New("image and message do not point to the adopted file")
				}
				if panicking {
					panic("steering receiver failed")
				}
				if !accept {
					return errors.New("queue full")
				}
				return nil
			},
		},
	})
	defer testutil.Cleanup(t, rt.Close)
	var err error
	target, err = rt.StartRun(t.Context(), core.Input{Text: "run"})
	if err != nil {
		t.Fatal(err)
	}
	<-runner.started
	input := core.Input{Text: "read [image]", Images: []core.ImageAttachment{{Label: "[image]", Path: source, Release: func() { released = true }}}}
	if err := rt.SteerRun(t.Context(), target, input); err == nil || err.Error() != "queue full" {
		t.Fatalf("expected rejection from typed receiver, got %v", err)
	}
	if _, err := os.Stat(copied); !os.IsNotExist(err) || released {
		t.Fatalf("rejection lost source ownership or kept a copy: %v", err)
	}
	panicking = true
	func() {
		defer func() {
			if value := recover(); value != "steering receiver failed" {
				t.Fatalf("unexpected callback outcome: %v", value)
			}
		}()
		_ = rt.SteerRun(t.Context(), target, input)
	}()
	if _, err := os.Stat(copied); !os.IsNotExist(err) || released {
		t.Fatalf("panic lost source ownership or kept a copy: %v", err)
	}
	panicking = false
	accept = true
	if err := rt.SteerRun(t.Context(), target, input); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(copied); err != nil || !released {
		t.Fatalf("accepted input lost its file: %v", err)
	}
	if err := rt.CancelRun(t.Context(), target); err != nil {
		t.Fatal(err)
	}
	waitForRun(t, rt, target)
}

func TestCloseSettlesRunWhileScopedMenuWaitsForIt(t *testing.T) {
	started := make(chan struct{})
	waiting := make(chan struct{})
	menuDone := make(chan error, 1)
	var rt *Runtime
	var runID core.RunID
	rt = New(api.RunnerFunc(func(ctx context.Context, _ string, _ api.RunHost) (string, error) {
		close(started)
		<-ctx.Done()
		return "", ctx.Err()
	}), api.ServiceGroups{Commands: api.CommandsServices{
		ExecuteCommand: func(context.Context, string, api.RunHost) (api.CommandResult, error) {
			return api.CommandResult{Action: api.CommandIgnored}, nil
		},
		CommandMenu: func(ctx context.Context, _ string) (api.CommandMenu, bool) {
			close(waiting)
			menuDone <- rt.WaitRun(ctx, runID)
			return api.CommandMenu{}, false
		},
	}})
	defer testutil.Cleanup(t, rt.Close)
	var err error
	runID, err = rt.StartRun(t.Context(), core.Input{Text: "work"})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	go rt.CommandMenuIfCurrent(ctx, "", "/tasks")
	<-waiting
	rt.background.Signal()
	if err := rt.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-menuDone; err != nil {
		t.Fatalf("menu had to abandon the run before shutdown could complete: %v", err)
	}
}

func TestFirstDraftCanRequestSessionIdentityDuringWorkspaceContention(t *testing.T) {
	root, project := t.TempDir(), t.TempDir()
	services := testsupport.Services(root)
	services.Tools.WorkspaceRoot = func() string { return project }
	services.Modes.Current = func() mode.ID { return mode.Standard }
	var current atomic.Value
	current.Store("")
	services.Sessions.CurrentSessionID = func() string { return current.Load().(string) }
	services.Sessions.EnsureSessionIdentity = func() string {
		current.Store("allocated")
		return "allocated"
	}
	rt := New(api.RunnerFunc(func(ctx context.Context, _ string, _ api.RunHost) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	}), services)
	defer testutil.Cleanup(t, rt.Close)
	recordings := t.TempDir()
	if err := rt.EnableEventRecording(recordings); err != nil {
		t.Fatal(err)
	}
	otherWindow, err := filelock.WorkspaceWriter(services.Sessions.BackgroundStatePath("elsewhere"), project)
	if err != nil {
		t.Fatal(err)
	}
	defer otherWindow.Close()
	input := core.Input{Text: "draft", EnsureSessionIdentity: true}
	displayed := rt.CurrentSessionID()
	id, err := rt.StartRunIfCurrent(t.Context(), displayed, input)
	if err != nil {
		t.Fatalf("start during workspace contention: displayed=%q current=%q error=%v", displayed, rt.CurrentSessionID(), err)
	}
	if _, err := os.Stat(filepath.Join(recordings, "allocated", "runs", string(id))); err != nil {
		t.Fatalf("first run is not recorded under its session while active: %v", err)
	}
}

func TestUnnamedSteerCannotFollowNextRunDuringImageCheck(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	firstDone := make(chan struct{})
	var rt *Runtime
	var first core.RunID
	var delivered bool
	rt = New(api.RunnerFunc(func(ctx context.Context, text string, _ api.RunHost) (string, error) {
		if text == "first" {
			select {
			case <-firstDone:
			case <-ctx.Done():
			}
		} else {
			<-ctx.Done()
		}
		return "", nil
	}), api.ServiceGroups{
		Commands: api.CommandsServices{Steer: func(context.Context, string) error { delivered = true; return nil }},
		Models: api.ModelsServices{ImageAttachmentsEnabled: func() bool {
			close(firstDone)
			if err := rt.WaitRun(ctx, first); err != nil {
				t.Fatal(err)
			}
			if _, err := rt.StartRun(ctx, core.Input{Text: "second"}); err != nil {
				t.Fatal(err)
			}
			return true
		}},
	})
	defer testutil.Cleanup(t, rt.Close)
	var err error
	first, err = rt.StartRun(ctx, core.Input{Text: "first"})
	if err != nil {
		t.Fatal(err)
	}
	err = rt.SteerRun(ctx, "", core.Input{Text: "[Image #1]", Images: []core.ImageAttachment{{Label: "[Image #1]", Path: "image.png"}}})
	var failure *api.ProtocolError
	if !errors.As(err, &failure) || failure.Code != api.ErrorConflict || delivered {
		t.Fatalf("steer crossed a run boundary: delivered=%t err=%v", delivered, err)
	}
}
