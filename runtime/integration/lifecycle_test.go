package integration_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"nekocode/internal/testutil"
	"nekocode/runtime"
	"nekocode/runtime/internal/testsupport"
)

func TestWaitRunWaitsForLifecycleCleanup(t *testing.T) {
	release := make(chan struct{})
	rt := runtime.New(runtime.RunnerFunc(func(context.Context, string, runtime.RunHost) (string, error) {
		<-release
		return "done", nil
	}), runtime.ServiceGroups{})
	defer testutil.Cleanup(t, rt.Close)
	runID, err := rt.StartRun(context.Background(), runtime.Input{Text: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		close(started)
		done <- rt.WaitRun(context.Background(), runID)
	}()
	<-started
	select {
	case err := <-done:
		t.Fatalf("WaitRun returned before cleanup: %v", err)
	default:
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if status := rt.Status(); status.State != runtime.RuntimeReady {
		t.Fatalf("state = %s, want %s", status.State, runtime.RuntimeReady)
	}
}

func TestTerminalReceiptSurvivesNewCurrentRun(t *testing.T) {
	release := make(chan struct{})
	rt := runtime.New(runtime.RunnerFunc(func(ctx context.Context, input string, _ runtime.RunHost) (string, error) {
		if input == "next" {
			select {
			case <-release:
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		return "done", nil
	}), runtime.ServiceGroups{})
	t.Cleanup(func() { close(release); testutil.Cleanup(t, rt.Close) })
	old, err := rt.StartRun(t.Context(), runtime.Input{Text: "first"})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.WaitRun(t.Context(), old); err != nil {
		t.Fatal(err)
	}
	next, err := rt.StartRun(t.Context(), runtime.Input{Text: "next"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := rt.CancelRunWithResult(t.Context(), old)
	if err != nil || result.RunID != old || result.State != runtime.CancellationTerminal {
		t.Fatalf("old terminal receipt=%+v err=%v", result, err)
	}
	if rt.Status().ActiveRun != next || rt.Status().RunStatus != runtime.RunRunning {
		t.Fatal("cancelling settled run changed current execution")
	}
}

func TestDetachedRunOutlivesAdmissionContext(t *testing.T) {
	started := make(chan context.Context, 1)
	rt := runtime.New(runtime.RunnerFunc(func(ctx context.Context, _ string, _ runtime.RunHost) (string, error) {
		started <- ctx
		<-ctx.Done()
		return "", ctx.Err()
	}), runtime.ServiceGroups{})
	t.Cleanup(func() { testutil.Cleanup(t, rt.Close) })
	parent, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	id, err := rt.StartRun(runtime.WithDetachedRun(parent), runtime.Input{Text: "task"})
	if err != nil {
		t.Fatal(err)
	}
	var execution context.Context
	select {
	case execution = <-started:
	case <-time.After(time.Second):
		t.Fatal("runner did not start")
	}
	cancel()
	if execution.Err() != nil {
		t.Fatalf("accepted run cancelled with admission: %v", execution.Err())
	}
	if _, ok := execution.Deadline(); ok {
		t.Fatal("accepted run retained admission deadline")
	}
	if err := rt.CancelRun(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if execution.Err() == nil {
		t.Fatal("explicit abort did not cancel detached run")
	}
}

func TestProtocolManifestAndBusyError(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	runner := runtime.RunnerFunc(func(ctx context.Context, _ string, _ runtime.RunHost) (string, error) {
		close(started)
		select {
		case <-release:
			return "done", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	})
	rt := runtime.New(runner, runtime.ServiceGroups{})
	t.Cleanup(func() {
		if err := rt.Close(); err != nil {
			t.Error(err)
		}
	})

	if got := rt.Capabilities(); got.Protocol != runtime.ProtocolVersion || got.Steering {
		t.Fatalf("capabilities = %+v", got)
	}
	runID, err := rt.StartRun(context.Background(), runtime.Input{Text: "first", Source: runtime.SourceRef{Kind: "test"}})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	gotID, err := rt.StartRun(context.Background(), runtime.Input{Text: "second", Source: runtime.SourceRef{Kind: "test"}})
	if gotID != runID {
		t.Fatalf("busy run id = %q, want %q", gotID, runID)
	}
	var protocolErr *runtime.ProtocolError
	if !errors.As(err, &protocolErr) || protocolErr.Code != runtime.ErrorBusy {
		t.Fatalf("busy error = %#v", err)
	}
	close(release)
}

func TestBindRecordedSessionWithoutRuntime(t *testing.T) {
	var rt *runtime.Runtime
	rt.BindRecordedSession("session")
}

func TestSuperAgentSteerBindsExplicitRun(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	release, started := make(chan struct{}), make(chan struct{})
	rt := runtime.New(runtime.RunnerFunc(func(ctx context.Context, input string, _ runtime.RunHost) (string, error) {
		if input == "active" {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		return input, nil
	}), testsupport.Services(t.TempDir()))
	defer testutil.Cleanup(t, rt.Close)
	run, err := rt.StartRun(ctx, runtime.Input{Text: "active"})
	if err != nil {
		t.Fatal(err)
	}
	testsupport.Await(t, started)
	// WaitRun settles the demand, while the background coordinator can still
	// briefly hold the admission gate to check whether another demand is ready.
	steer := func(id runtime.RunID, text string) error {
		for {
			err := rt.SteerRun(ctx, id, runtime.Input{Text: text})
			var target *runtime.ProtocolError
			if !errors.As(err, &target) || target.Code != runtime.ErrorBusy {
				return err
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Millisecond):
			}
		}
	}
	assertConflict := func(id runtime.RunID) {
		t.Helper()
		err := steer(id, "wrong target")
		var target *runtime.ProtocolError
		if !errors.As(err, &target) || target.Code != runtime.ErrorConflict {
			t.Fatalf("steer %s: %v", id, err)
		}
	}
	assertConflict("different")
	if err := steer(run, "valid next demand"); err != nil {
		t.Fatal(err)
	}
	demands, err := rt.BackgroundDemands("session")
	if err != nil || len(demands) != 1 || demands[0].Input.Text != "valid next demand" {
		t.Fatalf("unexpected queued demands: %+v, %v", demands, err)
	}
	close(release)
	if err := rt.WaitRun(ctx, demands[0].ID); err != nil {
		t.Fatal(err)
	}
	assertConflict(demands[0].ID)
}
