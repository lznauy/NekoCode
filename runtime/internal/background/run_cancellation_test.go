package background

import (
	"context"
	"testing"

	"nekocode/internal/testutil"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/coordination"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/foreground"
	"nekocode/runtime/internal/testsupport"
)

func TestCancellationReceiptDistinguishesQueueAndExecution(t *testing.T) {
	started := make(chan struct{})
	runtime := newTestRuntime(api.RunnerFunc(func(ctx context.Context, _ string, _ api.RunHost) (string, error) {
		close(started)
		<-ctx.Done()
		return "", ctx.Err()
	}), testsupport.Services(t.TempDir()))
	t.Cleanup(func() { testutil.Cleanup(t, runtime.Close) })
	active, err := runtime.StartRun(t.Context(), core.Input{Text: "hold"})
	if err != nil {
		t.Fatal(err)
	}
	testsupport.Await(t, started)
	queued, err := runtime.StartRun(t.Context(), core.Input{Text: "next"})
	if err != nil {
		t.Fatal(err)
	}
	runtime.background.mu.Lock()
	queuedContext := runtime.background.inputs.find(queued).ctx
	runtime.background.mu.Unlock()
	result, err := runtime.CancelRunWithResult(t.Context(), queued)
	if err != nil || result.RunID != queued || result.State != foreground.CancellationQueued {
		t.Fatalf("queue receipt=%+v err=%v", result, err)
	}
	if _, ok := runtime.LookupRun(queued); ok {
		t.Fatal("removed demand produced a started run")
	}
	if queuedContext.Err() == nil {
		t.Fatal("claimed demand retained permission to start after removal")
	}
	request := coordination.Admission{SessionID: runtime.CurrentSessionID(), QueuedID: queued, Claim: func() error { t.Error("cancelled demand claimed"); return nil }}
	if _, err := runtime.background.host.RunCoordinator(queuedContext, t.Context(), core.Input{Text: "next"}, request); err == nil {
		t.Fatal("removed demand started after cancellation")
	}
	result, err = runtime.CancelRunWithResult(t.Context(), "")
	if err != nil || result.RunID != active || result.State != foreground.CancellationStarted {
		t.Fatalf("current receipt=%+v err=%v", result, err)
	}
	if err := runtime.WaitRun(t.Context(), active); err != nil {
		t.Fatal(err)
	}
	result, err = runtime.CancelRunWithResult(t.Context(), active)
	if err != nil || result.State != foreground.CancellationTerminal {
		t.Fatalf("terminal receipt=%+v err=%v", result, err)
	}
	view, ok := runtime.LookupRun(active)
	if !ok || view.Status != core.RunCancelled {
		t.Fatalf("terminal run lost: %+v %v", view, ok)
	}
}
