package foreground

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"nekocode/agent/mode"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/core"
)

func TestModeChangePublishesTheSelectionThatChanged(t *testing.T) {
	selected := mode.Standard
	reads, menus := 0, 0
	b := &testBot{command: func(string, api.RunHost) api.CommandResult {
		selected = mode.Plan
		return api.CommandResult{Action: api.CommandHandled}
	}}
	services := testBotServices(b)
	services.Modes = api.ModesServices{
		Current: func() mode.ID { reads++; return selected },
		Options: func() []mode.Definition { menus++; return nil },
	}
	rt := New(b, services)
	id, err := rt.StartRun(t.Context(), core.Input{Text: "/mode plan"})
	if err != nil {
		t.Fatal(err)
	}
	waitForRun(t, rt, id)
	events := rt.EventHistory(core.EventFilter{Types: []core.EventType{core.EventInteractionModeChanged}})
	if len(events) != 1 || events[0].Payload != mode.Plan || reads != 2 || menus != 0 {
		t.Errorf("events=%+v, selection reads=%d, options reads=%d", events, reads, menus)
	}
	if err := rt.Close(); err != nil {
		t.Fatal(err)
	}
	if view := rt.InteractionMode(); view.Selected != mode.Standard || reads != 2 || menus != 0 {
		t.Fatalf("closed runtime read the host: view=%+v, selection reads=%d options reads=%d", view, reads, menus)
	}
}

type contextRunner struct {
	testBot
	snapshot protocol.ContextSnapshot
	memory   api.MemoryView
}

func (b *contextRunner) ContextSnapshot() protocol.ContextSnapshot { return b.snapshot }
func (b *contextRunner) MemoryView(api.MemoryScope) api.MemoryView { return b.memory }

func TestManagerUsesExplicitRunnerCapabilities(t *testing.T) {
	runner := &contextRunner{
		snapshot: protocol.ContextSnapshot{Budget: 100, Used: 40},
		memory:   api.MemoryView{Scope: api.MemoryScopeProject, Path: "/tmp/memory.md"},
	}
	rt := New(runner, api.ServiceGroups{
		Context: api.ContextServices{
			ContextSnapshot: runner.ContextSnapshot,
			MemoryView:      runner.MemoryView,
		},
	})

	if !rt.Capabilities().Context {
		t.Fatal("context capability not discovered")
	}
	if got := rt.ContextSnapshot(); got.Budget != 100 || got.Used != 40 {
		t.Fatalf("ContextSnapshot = %#v", got)
	}
	if got := rt.MemoryView(api.MemoryScopeProject); got.Path != "/tmp/memory.md" {
		t.Fatalf("MemoryView = %#v", got)
	}
}

func TestContextSamplesAreCachedClonedAndOnlyPublishedOnChange(t *testing.T) {
	calls := 0
	snapshot := protocol.ContextSnapshot{Budget: 100, Used: 10, Segments: []protocol.ContextSegment{{Key: "system", Tokens: 10}}}
	rt := New(&testBot{}, api.ServiceGroups{
		Context: api.ContextServices{
			ContextSnapshot: func() protocol.ContextSnapshot { calls++; return snapshot },
			MemoryView:      func(api.MemoryScope) api.MemoryView { return api.MemoryView{} },
		},
	})
	first := rt.ContextSnapshot()
	first.Segments[0].Tokens = 999
	if got := rt.ContextSnapshot(); got.Segments[0].Tokens != 10 || calls != 1 {
		t.Fatalf("cached snapshot=%+v calls=%d", got, calls)
	}
	rt.events.AddObserver(func(ev core.Event) {
		if sample, ok := ev.Payload.(protocol.ContextSnapshot); ok {
			sample.Segments[0].Tokens = 999
		}
	})
	rt.publishContext("run_1")
	rt.publishContext("run_1")
	if rt.ContextSnapshot().Segments[0].Tokens != 10 {
		t.Fatal("event consumer modified the cached snapshot")
	}
	if events := rt.events.History(core.EventFilter{Types: []core.EventType{core.EventContextUpdated}}); len(events) != 1 {
		t.Fatalf("unchanged events = %d", len(events))
	}
	snapshot.Used = 20
	rt.contextView.invalidate()
	rt.publishContext("run_1")
	if events := rt.events.History(core.EventFilter{Types: []core.EventType{core.EventContextUpdated}}); len(events) != 2 {
		t.Fatalf("changed events = %d", len(events))
	}
	if calls != 2 {
		t.Fatalf("samples = %d", calls)
	}
}

func TestContextCallbackCanInvalidateWithoutDeadlocking(t *testing.T) {
	var rt *Runtime
	services := api.ServiceGroups{
		Context: api.ContextServices{
			ContextSnapshot: func() protocol.ContextSnapshot {
				rt.contextView.invalidate()
				return protocol.ContextSnapshot{Budget: 12}
			},
			MemoryView: func(api.MemoryScope) api.MemoryView { return api.MemoryView{} },
		},
	}
	rt = New(&testBot{}, services)
	if got := rt.ContextSnapshot(); got.Budget != 12 {
		t.Fatalf("ContextSnapshot = %+v", got)
	}
	if !rt.contextView.sampledAt.IsZero() {
		t.Fatal("sample invalidated during callback was cached")
	}
	rt.publishContext("run_1")
	if events := rt.events.History(core.EventFilter{Types: []core.EventType{core.EventContextUpdated}}); len(events) != 0 {
		t.Fatalf("sample invalidated during callback was broadcast: %d events", len(events))
	}
}

func TestManagerReportsUnsupportedOptionalCapabilities(t *testing.T) {
	rt := New(api.RunnerFunc(func(_ context.Context, _ string, _ api.RunHost) (string, error) {
		return "", nil
	}), api.ServiceGroups{})

	if rt.Capabilities().Models {
		t.Fatal("unexpected model capability")
	}
	if rt.Capabilities().Sessions {
		t.Fatal("unexpected session capability")
	}
	if got := rt.CurrentModel(); got != (api.ModelSelection{}) {
		t.Fatalf("CurrentModel = %#v, want zero value", got)
	}
	if got := rt.SessionMessages(); got != nil {
		t.Fatalf("SessionMessages = %#v, want nil", got)
	}
}

func TestNewRejectsNilRunner(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("New(nil) did not panic")
		}
	}()
	New(nil, api.ServiceGroups{})
}

type modelServiceRunner struct{ testBot }

func (*modelServiceRunner) CurrentModel() api.ModelSelection {
	return api.ModelSelection{Model: "runner-method"}
}

func TestOptionalServicesRequireExplicitComposition(t *testing.T) {
	runner := &modelServiceRunner{}
	plain := New(runner, api.ServiceGroups{})
	if plain.Capabilities().Models || plain.CurrentModel() != (api.ModelSelection{}) {
		t.Fatal("New must not discover optional services from runner methods")
	}

	explicit := New(runner, api.ServiceGroups{
		Models: api.ModelsServices{
			CurrentModel: func() api.ModelSelection { return api.ModelSelection{Model: "explicit"} },
		},
	})
	if !explicit.Capabilities().Models || explicit.CurrentModel().Model != "explicit" {
		t.Fatal("New did not expose the supplied model service")
	}
}

func TestReadOnlyHostCanSupplyIndividualServices(t *testing.T) {
	rt := New(&modelServiceRunner{}, api.ServiceGroups{
		Context:  api.ContextServices{ContextSnapshot: func() protocol.ContextSnapshot { return protocol.ContextSnapshot{Budget: 42} }},
		Config:   api.ConfigServices{ConfigView: func() api.ConfigView { return api.ConfigView{Active: "local"} }},
		Sessions: api.SessionsServices{ListSessions: func() []api.SessionMeta { return []api.SessionMeta{{ID: "saved"}} }},
	})
	defer testutil.Cleanup(t, rt.Close)
	c := rt.Capabilities()
	if !c.Context || c.Memory || !c.Configuration || !c.Sessions || c.SessionMessages || c.SessionHistory {
		t.Fatalf("capabilities = %+v", c)
	}
	if rt.ContextSnapshot().Budget != 42 || rt.ConfigView().Active != "local" || rt.ListSessions()[0].ID != "saved" {
		t.Fatal("read-only services were not used")
	}
	_, err := rt.ApplyConfig(api.ConfigView{})
	var failure *api.ProtocolError
	if !errors.As(err, &failure) || failure.Code != api.ErrorUnsupported {
		t.Fatalf("write through read-only config: %v", err)
	}
}

type reentrantModelMutator struct {
	testBot
	runtime *Runtime
	called  chan struct{}
}

type closeDuringMutationRunner struct {
	testBot
	started chan struct{}
	release chan struct{}
	closed  chan struct{}
}

func (r *closeDuringMutationRunner) SwitchModel(name string) (api.ModelSelection, error) {
	close(r.started)
	<-r.release
	return api.ModelSelection{Model: name}, nil
}

func (r *closeDuringMutationRunner) Close() error {
	close(r.closed)
	return nil
}

func (r *reentrantModelMutator) SwitchModel(name string) (api.ModelSelection, error) {
	_ = r.runtime.Status()
	close(r.called)
	return api.ModelSelection{Model: name}, nil
}

func TestMutationDoesNotHoldRuntimeStateLockAcrossRunnerCall(t *testing.T) {
	runner := &reentrantModelMutator{called: make(chan struct{})}
	rt := New(runner, api.ServiceGroups{
		Models: api.ModelsServices{
			SwitchModel: runner.SwitchModel,
		},
	})
	runner.runtime = rt

	done := make(chan error, 1)
	go func() {
		_, err := rt.SwitchModel("next")
		done <- err
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("SwitchModel: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("SwitchModel deadlocked when mutator queried runtime status")
	}
}

func TestInteractionResolutionHonorsCancelledContext(t *testing.T) {
	rt := New(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) {
		return "", nil
	}), api.ServiceGroups{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := rt.DecideApproval(ctx, "approval", core.ApprovalDecision{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("DecideApproval error = %v, want context.Canceled", err)
	}
	if err := rt.AnswerQuestion(ctx, "question", protocol.QuestionReply{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("AnswerQuestion error = %v, want context.Canceled", err)
	}
}

func TestCloseWaitsForActiveMutation(t *testing.T) {
	runner := &closeDuringMutationRunner{
		started: make(chan struct{}),
		release: make(chan struct{}),
		closed:  make(chan struct{}),
	}
	rt := New(runner, api.ServiceGroups{
		Models: api.ModelsServices{
			SwitchModel: runner.SwitchModel,
		},
		Lifecycle: api.LifecycleServices{
			Close: runner.Close,
		},
	})
	mutationDone := make(chan error, 1)
	go func() {
		_, err := rt.SwitchModel("next")
		mutationDone <- err
	}()
	<-runner.started

	closeDone := make(chan error, 1)
	go func() { closeDone <- rt.Close() }()
	select {
	case <-runner.closed:
		t.Fatal("runner closed while mutation was still active")
	case <-time.After(50 * time.Millisecond):
	}

	close(runner.release)
	if err := <-mutationDone; err != nil {
		t.Fatalf("SwitchModel: %v", err)
	}
	if err := <-closeDone; err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case <-runner.closed:
	default:
		t.Fatal("runner was not closed after mutation completed")
	}
}

type liveMetricsRunner struct {
	started     chan struct{}
	release     chan struct{}
	releaseOnce sync.Once
	live        atomic.Int64 // packed live metrics marker, 0 = default snapshot
}

func newLiveMetricsRunner() *liveMetricsRunner {
	return &liveMetricsRunner{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
}

func (r *liveMetricsRunner) Run(ctx context.Context, _ string, _ api.RunHost) (string, error) {
	close(r.started)
	select {
	case <-r.release:
		return "done", nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (r *liveMetricsRunner) Metrics() protocol.Metrics {
	if marker := r.live.Load(); marker != 0 {
		return protocol.Metrics{ContextTokens: int(marker), ContextBudget: 9000}
	}
	return protocol.Metrics{TurnPrompt: 12, TurnCompletion: 3}
}

// setLive overrides the runner's live snapshot for the remainder of the test.
func (r *liveMetricsRunner) setLive(snapshot protocol.Metrics) {
	r.live.Store(int64(snapshot.ContextTokens))
}

func (r *liveMetricsRunner) unblock() {
	r.releaseOnce.Do(func() { close(r.release) })
}

func TestCancelledRunPublishesFinalMetricsBeforeTerminal(t *testing.T) {
	runner := newLiveMetricsRunner()
	rt := New(runner, api.ServiceGroups{
		Lifecycle: api.LifecycleServices{
			Metrics: runner.Metrics,
		},
	})
	runID, err := rt.StartRun(context.Background(), core.Input{Text: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	<-runner.started
	if err := rt.CancelRun(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	waitForRun(t, rt, runID)

	events := rt.events.History(core.EventFilter{RunID: runID})
	if len(events) < 2 || events[len(events)-2].Type != core.EventMetricsUpdated || events[len(events)-1].Type != core.EventRunCancelled {
		t.Fatalf("terminal events = %+v, want final metrics then cancellation", events)
	}
}

func TestMetricsUpdatedPublishedWhileRunActive(t *testing.T) {
	runner := newLiveMetricsRunner()
	rt := New(runner, api.ServiceGroups{
		Lifecycle: api.LifecycleServices{
			Metrics: runner.Metrics,
		},
	})
	t.Cleanup(func() {
		runner.unblock()
		if err := rt.Close(); err != nil {
			t.Error(err)
		}
	})

	events, err := rt.Events(context.Background(), core.EventFilter{})
	if err != nil {
		t.Fatal(err)
	}
	runID, err := rt.StartRun(context.Background(), core.Input{Text: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	<-runner.started

	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	started := false
	for {
		select {
		case event := <-events:
			if event.RunID != runID {
				continue
			}
			if event.Type == core.EventRunStarted {
				started = true
				continue
			}
			if event.Type != core.EventMetricsUpdated {
				continue
			}
			if !started {
				t.Fatal("metrics_updated arrived before run_started")
			}
			metrics, ok := event.Payload.(protocol.Metrics)
			if !ok {
				t.Fatalf("metrics payload type = %T", event.Payload)
			}
			if metrics.TurnPrompt != 12 || metrics.TurnCompletion != 3 {
				t.Fatalf("metrics payload = %+v", metrics)
			}
			if status := rt.Status().RunStatus; status != core.RunRunning {
				t.Fatalf("metrics arrived after run stopped: status = %s", status)
			}
			runner.unblock()
			waitForRun(t, rt, runID)
			return
		case <-timer.C:
			t.Fatal("no metrics_updated event while run was active")
		}
	}
}

func TestMetricsPrefersLiveServiceOverCache(t *testing.T) {
	runner := newLiveMetricsRunner()
	rt := New(runner, api.ServiceGroups{
		Lifecycle: api.LifecycleServices{
			Metrics: runner.Metrics,
		},
	})
	t.Cleanup(func() {
		runner.unblock()
		if err := rt.Close(); err != nil {
			t.Error(err)
		}
	})
	runID, err := rt.StartRun(context.Background(), core.Input{Text: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	<-runner.started
	runner.unblock()
	waitForRun(t, rt, runID)

	// The live service changes its answer after the run settled; Metrics()
	// must report the live value, not the cached event snapshot, so session
	// switches cannot leak the previous session's usage.
	runner.setLive(protocol.Metrics{ContextTokens: 777, ContextBudget: 9000})
	if got := rt.Metrics(); got.ContextTokens != 777 || got.ContextBudget != 9000 {
		t.Fatalf("Metrics() = %+v, want live snapshot", got)
	}
}

func TestToolNamesDoesNotCallServiceAfterClose(t *testing.T) {
	calls := 0
	r := New(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), api.ServiceGroups{
		Tools: api.ToolsServices{
			ToolNames: func() []string { calls++; return []string{"read"} },
		},
	})
	if names := r.ToolNames(); len(names) != 1 {
		t.Fatal(names)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if names := r.ToolNames(); names != nil || calls != 1 {
		t.Fatalf("closed runtime called tool service: names=%v calls=%d", names, calls)
	}
}

type btwRunner struct{ *liveMetricsRunner }

func (r *btwRunner) PrepareSideQuestion(q string) (func(context.Context) (string, error), error) {
	return func(ctx context.Context) (string, error) { return q, ctx.Err() }, nil
}

func TestBTWActiveSession(t *testing.T) {
	runner := &btwRunner{newLiveMetricsRunner()}
	rt := New(runner, api.ServiceGroups{})
	defer testutil.Cleanup(t, rt.Close)
	defer runner.unblock()
	id, err := rt.StartRun(t.Context(), core.Input{Text: "main"})
	if err != nil {
		t.Fatal(err)
	}
	<-runner.started
	if _, err := rt.PrepareSideQuestion("wrong", "side"); err == nil {
		t.Fatal("accepted stale session")
	}
	ask, err := rt.PrepareSideQuestion(rt.CurrentSessionID(), "side")
	if err != nil {
		t.Fatal(err)
	}
	if !rt.mutationMu.TryLock() {
		t.Fatal("session lock held during inference")
	}
	rt.mutationMu.Unlock()
	if got, err := ask(t.Context()); err != nil || got != "side" {
		t.Fatal(got, err)
	}
	runner.unblock()
	waitForRun(t, rt, id)
}

type roleStatusRunner struct{ testBot }

func (*roleStatusRunner) CurrentAssistantRole() (string, string) { return "writer", "Writer" }

func TestReadServicesStopAtCloseAndAllowRuntimeCallbacks(t *testing.T) {
	var r *Runtime
	calls := 0
	r = New(&roleStatusRunner{}, api.ServiceGroups{
		Sessions: api.SessionsServices{
			SessionMessages: func() []api.DisplayMessage {
				calls++
				_ = r.Status()
				return []api.DisplayMessage{{}}
			},
		},
		Models: api.ModelsServices{VisionEnabled: func() bool { calls++; return true }},
	})
	if id, _ := r.CurrentAssistantRole(); id != "writer" || len(r.ReplayMessages()) != 1 || !r.VisionEnabled() || calls != 2 {
		t.Fatal("open services unavailable")
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if id, name := r.CurrentAssistantRole(); id != "" || name != "" || r.ReplayMessages() != nil || r.VisionEnabled() || calls != 2 {
		t.Errorf("closed services exposed role %q or made another request, calls=%d", id, calls)
	}
}
