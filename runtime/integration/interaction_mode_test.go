package integration_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"nekocode/agent/mode"
	"nekocode/internal/testutil"
	"nekocode/runtime"
)

func testModeServices(initial mode.ID) runtime.ModesServices {
	var selected atomic.Pointer[mode.ID]
	selected.Store(&initial)
	return runtime.ModesServices{
		Current: func() mode.ID { return *selected.Load() },
		Options: mode.Definitions,
		Set: func(id mode.ID) error {
			selected.Store(&id)
			return nil
		},
		Resolve: func(string) (mode.Snapshot, error) {
			d, err := mode.Resolve(*selected.Load())
			return d.Snapshot, err
		},
	}
}

func TestModeSelectionRequiresRunResolver(t *testing.T) {
	modes := testModeServices(mode.Standard)
	modes.Resolve = nil
	rt := runtime.New(runtime.RunnerFunc(func(context.Context, string, runtime.RunHost) (string, error) {
		return "", nil
	}), runtime.ServiceGroups{Modes: modes})
	defer testutil.Cleanup(t, rt.Close)

	if rt.Capabilities().InteractionModes {
		t.Error("mode selection advertised without a run resolver")
	}
	err := rt.SetInteractionMode(mode.SuperAgent)
	var failure *runtime.ProtocolError
	if !errors.As(err, &failure) || failure.Code != runtime.ErrorUnsupported {
		t.Errorf("want unsupported mode selection, got %v", err)
	}
	if got := rt.InteractionMode(); got.Selected != mode.Standard || len(got.Options) == 0 {
		t.Errorf("read-only mode view: selected %q, %d options", got.Selected, len(got.Options))
	}
}

func TestRunWithUnresolvableSelectedMode(t *testing.T) {
	for _, selected := range []mode.ID{mode.Standard, mode.Plan, mode.SuperAgent} {
		t.Run(string(selected), func(t *testing.T) {
			called := false
			rt := runtime.New(runtime.RunnerFunc(func(context.Context, string, runtime.RunHost) (string, error) {
				called = true
				return "done", nil
			}), runtime.ServiceGroups{Modes: runtime.ModesServices{Current: func() mode.ID { return selected }}})
			defer testutil.Cleanup(t, rt.Close)
			id, err := rt.StartRun(t.Context(), runtime.Input{Text: "inspect"})
			if err != nil {
				t.Fatal(err)
			}
			if err := rt.WaitRun(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			run, _ := rt.LookupRun(id)
			if selected == mode.Standard && (!called || run.Status != runtime.RunDone) {
				t.Errorf("standard run: called=%v status=%s", called, run.Status)
			}
			if selected != mode.Standard && (called || run.Status != runtime.RunFailed) {
				t.Errorf("unresolved mode: called=%v status=%s", called, run.Status)
			}
		})
	}
}

func TestResolverOnlyHostCanRunPlanButCannotCoordinate(t *testing.T) {
	for _, id := range []mode.ID{mode.Plan, mode.SuperAgent} {
		t.Run(string(id), func(t *testing.T) {
			var called bool
			modes := runtime.ModesServices{Resolve: testModeServices(id).Resolve}
			rt := runtime.New(runtime.RunnerFunc(func(context.Context, string, runtime.RunHost) (string, error) {
				called = true
				return "done", nil
			}), runtime.ServiceGroups{Modes: modes})
			defer testutil.Cleanup(t, rt.Close)
			runID, err := rt.StartRun(t.Context(), runtime.Input{Text: "inspect"})
			if err != nil {
				t.Fatal(err)
			}
			if err := rt.WaitRun(t.Context(), runID); err != nil {
				t.Fatal(err)
			}
			run, _ := rt.LookupRun(runID)
			if id == mode.Plan && (!called || run.Status != runtime.RunDone) {
				t.Errorf("plan: called=%v status=%s", called, run.Status)
			}
			if id == mode.SuperAgent && (called || run.Status != runtime.RunFailed) {
				t.Errorf("coordinator: called=%v status=%s", called, run.Status)
			}
		})
	}
}

func TestRunCapturesModeAndRejectsMidRunSwitch(t *testing.T) {
	started := make(chan mode.Snapshot, 1)
	release := make(chan struct{})
	rt := runtime.New(runtime.RunnerFunc(func(ctx context.Context, _ string, _ runtime.RunHost) (string, error) {
		snapshot, _ := mode.FromContext(ctx)
		started <- snapshot
		<-release
		return "done", nil
	}), runtime.ServiceGroups{Modes: testModeServices(mode.Plan)})
	t.Cleanup(func() { _ = rt.Close() })
	id, err := rt.StartRun(context.Background(), runtime.Input{Text: "inspect"})
	if err != nil {
		t.Fatal(err)
	}
	captured := <-started
	if captured.ID != mode.Plan {
		t.Fatalf("missing captured mode: %+v", captured)
	}
	if err := rt.SetInteractionMode(mode.Standard); err == nil {
		t.Fatal("mid-run switch accepted")
	}
	close(release)
	if err := rt.WaitRun(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if err := rt.SetInteractionMode(mode.Standard); err != nil {
		t.Fatal(err)
	}
	snapshot, ok := rt.LookupRun(id)
	if !ok || snapshot.InteractionMode != captured {
		t.Fatalf("historical run followed selection: %+v", snapshot)
	}
}

func TestUnknownModeCannotReachRunnerButControlCommandsRemainUsable(t *testing.T) {
	modes := testModeServices("unknown")
	called := false
	rt := runtime.New(runtime.RunnerFunc(func(context.Context, string, runtime.RunHost) (string, error) { called = true; return "", nil }), runtime.ServiceGroups{
		Modes: modes,
		Commands: runtime.CommandsServices{ExecuteCommand: func(_ context.Context, input string, _ runtime.RunHost) (runtime.CommandResult, error) {
			if input == "/mode standard" {
				return runtime.CommandResult{Action: runtime.CommandHandled}, modes.Set(mode.Standard)
			}
			return runtime.CommandResult{Action: runtime.CommandIgnored}, nil
		}, CommandMenu: func(context.Context, string) (runtime.CommandMenu, bool) { return runtime.CommandMenu{}, false }},
	})
	defer testutil.Cleanup(t, rt.Close)
	id, err := rt.StartRun(context.Background(), runtime.Input{Text: "execute"})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.WaitRun(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	snapshot, _ := rt.LookupRun(id)
	if called || snapshot.Status != runtime.RunFailed {
		t.Fatalf("unknown mode ran: %+v", snapshot)
	}
	id, err = rt.StartRun(context.Background(), runtime.Input{Text: "/mode standard"})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.WaitRun(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if modes.Current() != mode.Standard || called {
		t.Fatal("control recovery was blocked or executed agent")
	}
}
