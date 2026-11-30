package integration_test

import (
	"context"
	"sync/atomic"
	"testing"

	"nekocode/mode"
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
	defer rt.Close()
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
