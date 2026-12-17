package background

import (
	"context"
	"sync"
	"testing"

	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/connectors"
	"nekocode/runtime/internal/coordination"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/eventbus"
	"nekocode/runtime/internal/foreground"
	"nekocode/runtime/internal/testsupport"
)

type testRuntime struct {
	coordination.TaskControl
	*foreground.Runtime
	background *Service
	events     *eventbus.EventBus
}

func newTestRuntime(runner api.Runner, services api.ServiceGroups) *testRuntime {
	rt := &testRuntime{events: eventbus.NewEventBus()}
	rt.Runtime, rt.background, _ = foreground.Assemble(runner, services, rt.events, connectors.NewManager(rt), New)
	// Background scenarios seed receipts directly before exercising the scheduler.
	rt.background.initMapsLocked()
	rt.TaskControl = rt.background
	return rt
}
func storageHost(root string) coordination.Host {
	services := testsupport.Services(root)
	return coordination.Host{Storage: coordination.TaskStorage{StatePath: services.Sessions.BackgroundStatePath}}
}

// Exercise the production constructor without the pre-seeded state of background fixtures.
func TestLightweightRuntimeStartsSchedulerOnFirstTask(t *testing.T) {
	runner := api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "ok", nil })
	rt := &testRuntime{events: eventbus.NewEventBus()}
	rt.Runtime, rt.background, _ = foreground.Assemble(runner, api.ServiceGroups{}, rt.events, connectors.NewManager(rt), New)
	defer testutil.Cleanup(t, rt.Close)
	id, err := rt.StartRun(t.Context(), core.Input{Text: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.WaitRun(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	b := rt.background
	b.Signal()
	if b.wake != nil || b.entries != nil {
		t.Fatal("ordinary foreground work initialized the background scheduler")
	}
	started := make(chan struct{})
	_, err = b.Submit(t.Context(), protocol.BackgroundWork{
		ID: "first", Run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
			close(started)
			return protocol.BackgroundResult{Text: "done"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	testsupport.Await(t, started)
}

func TestSchedulerFirstWakeConcurrentWithClose(t *testing.T) {
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), testsupport.Services(t.TempDir()))
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(rt.background.Signal)
	}
	if err := rt.Close(); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	rt.background.Signal()
}
