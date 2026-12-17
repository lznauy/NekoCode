package foreground

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"nekocode/agent/mode"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/recording"
	"nekocode/runtime/internal/testsupport"
)

func TestStartRunRejectsInvalidInputBeforeSessionSelection(t *testing.T) {
	runner := &sessionCommandRunner{current: "foreground"}
	services := sessionRunnerServices(runner)
	services.Sessions.ResumeSession = func(string) error {
		t.Error("switched session for invalid input")
		return errors.New("unexpected switch")
	}
	services.Sessions.NewSession = func() (api.SessionMeta, error) {
		t.Error("created session for invalid input")
		return api.SessionMeta{}, errors.New("unexpected session")
	}
	rt := New(runner, services)
	defer testutil.Cleanup(t, rt.Close)
	check := func(err error, op string) {
		t.Helper()
		var failure *api.ProtocolError
		if !errors.As(err, &failure) || failure.Operation != op || failure.Code != api.ErrorInvalidInput {
			t.Fatalf("%s rejection: %v", op, err)
		}
	}
	for _, input := range []core.Input{{Text: "   "}, {Text: "work", Images: make([]core.ImageAttachment, MaxImageAttachments+1)}} {
		_, err := rt.StartRun(t.Context(), input)
		check(err, "start_run")
		for _, target := range []string{"", "other"} {
			_, _, err := rt.StartRunInSession(t.Context(), target, input)
			check(err, "start_run_in_session")
		}
	}
}

func TestStartRunInSessionRestoresPreviousSession(t *testing.T) {
	runner := &sessionCommandRunner{current: "main_session"}
	runner.run = func(_ string, _ api.RunHost) (string, error) {
		if runner.current != "a2a_session" {
			t.Errorf("run session = %q, want a2a_session", runner.current)
		}
		return "done", nil
	}
	runtime := New(runner, sessionRunnerServices(runner))
	defer testutil.Cleanup(t, runtime.Close)
	runID, sessionID, err := runtime.StartRunInSession(context.Background(), "a2a_session", core.Input{Text: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	if sessionID != "a2a_session" {
		t.Fatalf("selected session = %q", sessionID)
	}
	if err := runtime.WaitRun(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	if runner.current != "main_session" {
		t.Fatalf("restored session = %q, want main_session", runner.current)
	}
}

func TestSessionRunDoesNotSwitchSessionDuringNormalRun(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	runner := &sessionCommandRunner{current: "main_session"}
	runner.run = func(string, api.RunHost) (string, error) { close(started); <-release; return "done", nil }
	rt := New(runner, sessionRunnerServices(runner))
	defer testutil.Cleanup(t, rt.Close)
	runID, err := rt.StartRun(t.Context(), core.Input{Text: "normal run"})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	_, _, a2aErr := rt.StartRunInSession(t.Context(), "a2a_session", core.Input{Text: "must not switch"})
	current := runner.current
	close(release)
	if err := rt.WaitRun(t.Context(), runID); err != nil {
		t.Fatal(err)
	}
	if a2aErr == nil || current != "main_session" {
		t.Fatalf("session changed during existing run: current=%q err=%v", current, a2aErr)
	}
}

func TestSessionRunDoesNotSwitchSessionDuringBackgroundWork(t *testing.T) {
	runner := &sessionCommandRunner{current: "main_session"}
	rt := New(runner, sessionRunnerServices(runner))
	defer testutil.Cleanup(t, rt.Close)
	_, err := rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: "worker", SessionID: "main_session", ReadOnly: true,
		Run: func(ctx context.Context, _ protocol.BackgroundHost) (protocol.BackgroundResult, error) {
			<-ctx.Done()
			return protocol.BackgroundResult{}, ctx.Err()
		}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := rt.StartRunInSession(t.Context(), "a2a_session", core.Input{Text: "must not switch"}); err == nil {
		t.Fatal("session switched during background work")
	}
	if runner.current != "main_session" {
		t.Fatalf("current=%q", runner.current)
	}
}

func TestScopedRunIgnoresWorkersOutsideBothSessions(t *testing.T) {
	runner := &sessionCommandRunner{}
	services := sessionRunnerServices(runner)
	var selected atomic.Value
	selected.Store("main")
	services.Sessions.CurrentSessionID = func() string { return selected.Load().(string) }
	services.Sessions.ResumeSession = func(id string) error { selected.Store(id); return nil }
	rt := New(runner, services)
	defer testutil.Cleanup(t, rt.Close)
	holdForeignWorker(t, rt)
	if _, _, err := rt.StartRunInSession(t.Context(), "other", core.Input{Text: "worker session"}); err == nil {
		t.Fatal("selected a session with active work")
	}
	id, _, err := rt.StartRunInSession(t.Context(), "remote", core.Input{Text: "independent session"})
	if err != nil {
		t.Fatal(err)
	}
	waitForRun(t, rt, id)
	if got := selected.Load(); got != "main" {
		t.Fatalf("restored %v", got)
	}
}

func TestSessionRunRejectsSuperAgentWithoutChangingNormalAdmission(t *testing.T) {
	runner := &sessionCommandRunner{current: "main_session"}
	services := sessionRunnerServices(runner)
	services.Modes = api.ModesServices{
		Current: func() mode.ID { return mode.SuperAgent }, Options: mode.Definitions, Set: func(mode.ID) error { return nil },
		Resolve: func(string) (mode.Snapshot, error) {
			definition, err := mode.Resolve(mode.SuperAgent)
			return definition.Snapshot, err
		},
	}
	rt := New(runner, services)
	defer testutil.Cleanup(t, rt.Close)
	if _, _, err := rt.StartRunInSession(t.Context(), "a2a_session", core.Input{Text: "scoped run"}); err == nil {
		t.Fatal("Super Agent admitted as session-scoped run")
	}
	if runner.current != "main_session" {
		t.Fatalf("main session not restored: %q", runner.current)
	}
	id, err := rt.StartRun(t.Context(), core.Input{Text: "normal Super Agent run"})
	if err != nil {
		t.Fatalf("normal admission changed: %v", err)
	}
	if err := rt.WaitRun(t.Context(), id); err != nil {
		t.Fatal(err)
	}
}

func TestStartRunInSessionRestoresEmptySessionWithFreshIdentity(t *testing.T) {
	for _, tc := range []struct {
		name             string
		failFirstRestore bool
		want             string
	}{
		{"first attempt", false, "session_2"},
		{"fallback after temporary failure", true, "session_3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := ""
			next := 0
			services := api.SessionsServices{
				CurrentSessionID: func() string { return current },
				ResumeSession:    func(id string) error { current = id; return nil },
				NewSession: func() (api.SessionMeta, error) {
					next++
					if tc.failFirstRestore && next == 2 {
						return api.SessionMeta{}, errors.New("temporary storage error")
					}
					current = fmt.Sprintf("session_%d", next)
					return api.SessionMeta{ID: current}, nil
				},
				ListSessions:    func() []api.SessionMeta { return nil },
				SessionMessages: func() []api.DisplayMessage { return nil },
			}
			runtime := New(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "done", nil }), api.ServiceGroups{Sessions: services})
			defer testutil.Cleanup(t, runtime.Close)
			runID, selected, err := runtime.StartRunInSession(context.Background(), "", core.Input{Text: "hello"})
			if err != nil {
				t.Fatal(err)
			}
			if err := runtime.WaitRun(context.Background(), runID); err != nil {
				t.Fatal(err)
			}
			if selected != "session_1" || current != tc.want {
				t.Fatalf("selected=%q restored=%q", selected, current)
			}
			changes := runtime.EventHistory(core.EventFilter{Types: []core.EventType{core.EventSessionChanged}})
			want := core.SessionPayload{ID: current, ChangedID: current, Reason: "new", CurrentChanged: true}
			if len(changes) != 1 || changes[0].Payload != want {
				t.Fatalf("new foreground identity missing after restoring the empty draft: %+v", changes)
			}
		})
	}
}

func TestStartRunInSessionRestoresSessionAfterCancellation(t *testing.T) {
	current := "main_session"
	started := make(chan struct{})
	services := api.SessionsServices{
		CurrentSessionID: func() string { return current },
		ResumeSession:    func(id string) error { current = id; return nil },
		NewSession:       func() (api.SessionMeta, error) { return api.SessionMeta{ID: "new_session"}, nil },
		ListSessions:     func() []api.SessionMeta { return nil },
		SessionMessages:  func() []api.DisplayMessage { return nil },
	}
	runtime := New(api.RunnerFunc(func(ctx context.Context, _ string, _ api.RunHost) (string, error) {
		close(started)
		<-ctx.Done()
		return "", ctx.Err()
	}), api.ServiceGroups{Sessions: services, Commands: api.CommandsServices{
		ExecuteLocalCommand: func(context.Context, string) (string, protocol.LocalCommandResult) {
			t.Fatal("interactive command reached a temporary session")
			return "", protocol.LocalCommandExecuted
		},
	}})
	defer testutil.Cleanup(t, runtime.Close)
	runID, _, err := runtime.StartRunInSession(context.Background(), "a2a_session", core.Input{Text: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	if _, _, err := runtime.ExecuteInteractiveCommandIfCurrent(t.Context(), "a2a_session", "/permission full"); err == nil {
		t.Fatal("interactive command accepted while the foreground session was borrowed")
	}
	if err := runtime.CancelRun(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	if err := runtime.WaitRun(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	if current != "main_session" {
		t.Fatalf("restored session = %q, want main_session", current)
	}
}

func TestStartRunInSessionFallsBackWhenRestoreFails(t *testing.T) {
	current := "main_session"
	restoring, resume := make(chan struct{}), make(chan struct{})
	services := api.SessionsServices{
		CurrentSessionID: func() string { return current },
		ResumeSession: func(id string) error {
			if id == "main_session" {
				close(restoring)
				<-resume
				return errors.New("session disappeared")
			}
			current = id
			return nil
		},
		NewSession: func() (api.SessionMeta, error) {
			current = "fallback_session"
			return api.SessionMeta{ID: current}, nil
		},
		ListSessions:    func() []api.SessionMeta { return nil },
		SessionMessages: func() []api.DisplayMessage { return nil },
	}
	runtime := New(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "done", nil }), api.ServiceGroups{Sessions: services})
	defer testutil.Cleanup(t, runtime.Close)
	root := t.TempDir()
	if err := runtime.EnableEventRecording(root); err != nil {
		t.Fatal(err)
	}
	runID, _, err := runtime.StartRunInSession(context.Background(), "a2a_session", core.Input{Text: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	finishRestore := sync.OnceFunc(func() { close(resume) })
	defer finishRestore()
	testsupport.Await(t, restoring)
	reopened := New(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), api.ServiceGroups{Sessions: services})
	defer testutil.Cleanup(t, reopened.Close)
	if err := reopened.EnableEventRecording(root); err != nil {
		t.Fatal(err)
	}
	if snapshot, exists := reopened.LookupRun(runID); !exists || snapshot.Status != core.RunDone {
		t.Fatalf("terminal missing while session cleanup is pending: %+v", snapshot)
	}
	finishRestore()
	if err := runtime.WaitRun(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	if current != "fallback_session" {
		t.Fatalf("current session = %q, want fallback_session", current)
	}
	changes := runtime.EventHistory(core.EventFilter{Types: []core.EventType{core.EventSessionChanged}})
	wantChange := core.SessionPayload{ID: current, Reason: "new", ChangedID: current, CurrentChanged: true}
	if len(changes) != 1 || changes[0].Payload != wantChange {
		t.Fatalf("fallback selection missing from change stream: %+v", changes)
	}
	runs, err := recording.ScanRecordedRuns(root, 0)
	if err != nil || len(runs) != 1 {
		t.Fatalf("session cleanup split one run across journals: %+v, %v", runs, err)
	}
	got, ok := reopened.LookupRun(runID)
	if !ok || got.SessionID != "a2a_session" || got.Status != core.RunDone || !strings.Contains(got.Output, "done") || !strings.Contains(got.Output, "previous session could not be restored") {
		t.Fatalf("unexpected restored run after fallback: %+v", got)
	}
}

func TestStartRunInSessionRestoresPreviousSessionAfterPartialSelectionFailure(t *testing.T) {
	current := "main_session"
	var runtime *Runtime
	services := api.SessionsServices{
		CurrentSessionID: func() string { return current },
		ResumeSession: func(id string) error {
			current = id
			if id == "a2a_session" {
				// Observation can sample the temporary session before selection fails.
				_ = runtime.ContextSnapshot()
				return errors.New("failed after activating session")
			}
			return nil
		},
		NewSession: func() (api.SessionMeta, error) {
			current = "fallback_session"
			return api.SessionMeta{ID: current}, nil
		},
		ListSessions:    func() []api.SessionMeta { return nil },
		SessionMessages: func() []api.DisplayMessage { return nil },
	}
	runtime = New(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "done", nil }), api.ServiceGroups{
		Sessions: services,
		Context: api.ContextServices{ContextSnapshot: func() protocol.ContextSnapshot {
			if current == "a2a_session" {
				return protocol.ContextSnapshot{Used: 99}
			}
			return protocol.ContextSnapshot{Used: 10}
		}},
	})
	defer testutil.Cleanup(t, runtime.Close)
	if _, _, err := runtime.StartRunInSession(context.Background(), "a2a_session", core.Input{Text: "hello"}); err == nil {
		t.Fatal("partially failed session selection succeeded")
	}
	if current != "main_session" {
		t.Fatalf("current session = %q, want main_session", current)
	}
	if got := runtime.ContextSnapshot().Used; got != 10 {
		t.Fatalf("temporary context survived rollback: used=%d", got)
	}
	runID, err := runtime.StartRun(context.Background(), core.Input{Text: "run after rollback"})
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.WaitRun(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
}

func TestRejectedScopedRunPublishesCommittedFallbackOutsideAdmissionLock(t *testing.T) {
	runner := &sessionCommandRunner{current: "main"}
	services := sessionRunnerServices(runner)
	services.Sessions.ResumeSession = func(id string) error {
		if id == "remote" {
			runner.current = id
		}
		return errors.New("cannot finish selecting session")
	}
	services.Sessions.NewSession = func() (api.SessionMeta, error) {
		runner.current = "fallback"
		return api.SessionMeta{ID: runner.current}, committedTestError{}
	}
	services.Context.ContextSnapshot = func() protocol.ContextSnapshot {
		if runner.current == "fallback" {
			return protocol.ContextSnapshot{}
		}
		return protocol.ContextSnapshot{Used: 42}
	}
	rt := New(runner, services)
	_ = rt.ContextSnapshot()
	defer testutil.Cleanup(t, rt.Close)
	var changes []core.SessionPayload
	reentered := false
	rt.events.AddObserver(func(event core.Event) {
		if event.Type != core.EventSessionChanged {
			return
		}
		changes = append(changes, event.Payload.(core.SessionPayload))
		if got := rt.ContextSnapshot().Used; got != 0 {
			t.Errorf("fallback event exposed previous context: used=%d", got)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := rt.mutationMu.LockContext(ctx); err == nil {
			rt.mutationMu.Unlock()
			reentered = true
		}
	})
	id, _, err := rt.StartRunInSession(t.Context(), "remote", core.Input{Text: "work"})
	want := core.SessionPayload{ID: "fallback", ChangedID: "fallback", Reason: "new", CurrentChanged: true}
	if err == nil || id != "" || !reentered || len(changes) != 1 || changes[0] != want {
		t.Fatalf("run=%q err=%v reentered=%v changes=%+v", id, err, reentered, changes)
	}
}

func TestStartRunInSessionBlocksRunsUntilFailedRestoreIsRecovered(t *testing.T) {
	current := "main_session"
	newSessionFails := true
	services := api.SessionsServices{
		CurrentSessionID: func() string { return current },
		ResumeSession: func(id string) error {
			if id == "main_session" {
				return errors.New("session disappeared")
			}
			current = id
			return nil
		},
		NewSession: func() (api.SessionMeta, error) {
			if newSessionFails {
				return api.SessionMeta{}, errors.New("cannot create fallback")
			}
			current = "recovered_session"
			return api.SessionMeta{ID: current}, nil
		},
		ListSessions:    func() []api.SessionMeta { return nil },
		SessionMessages: func() []api.DisplayMessage { return nil },
	}
	runtime := New(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "done", nil }), api.ServiceGroups{Sessions: services})
	defer testutil.Cleanup(t, runtime.Close)
	runID, _, err := runtime.StartRunInSession(context.Background(), "a2a_session", core.Input{Text: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.WaitRun(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.StartRun(context.Background(), core.Input{Text: "must not run"}); err == nil {
		t.Fatal("run started while the current session was left in an invalid state")
	}
	if status := runtime.Status(); status.State != core.RuntimeBusy {
		t.Fatalf("state = %s, want %s until session recovery", status.State, core.RuntimeBusy)
	}

	newSessionFails = false
	if _, err := runtime.NewSession(); err != nil {
		t.Fatal(err)
	}
	recoveredRunID, err := runtime.StartRun(context.Background(), core.Input{Text: "run after recovery"})
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.WaitRun(context.Background(), recoveredRunID); err != nil {
		t.Fatal(err)
	}
}

func TestMenuIfCurrentDropsResultsAfterScopedRunRestoresSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	finish := make(chan struct{})
	endRun := sync.OnceFunc(func() { close(finish) })
	runner := &sessionCommandRunner{current: "foreground"}
	runner.run = func(string, api.RunHost) (string, error) { <-finish; return "done", nil }
	services := sessionRunnerServices(runner)
	var rt *Runtime
	var runID core.RunID
	services.Commands.CommandMenu = func(ctx context.Context, input string) (api.CommandMenu, bool) {
		if input != "/a2a tasks" {
			return api.CommandMenu{}, false
		}
		// A remote run finishes while a menu is reading its task records.
		endRun()
		if err := rt.WaitRun(ctx, runID); err != nil {
			t.Fatal(err)
		}
		return api.CommandMenu{Title: runner.CurrentSessionID()}, true
	}
	rt = New(runner, services)
	defer testutil.Cleanup(t, rt.Close)
	defer endRun()
	var err error
	runID, _, err = rt.StartRunInSession(ctx, "remote", core.Input{Text: "work"})
	if err != nil {
		t.Fatal(err)
	}
	if menu, ok := rt.CommandMenuIfCurrent(ctx, "remote", "/a2a tasks"); ok {
		t.Fatalf("stale lookup returned %q after restoring the foreground session", menu.Title)
	}
}

func TestStartRunIfCurrentRejectsMovedSession(t *testing.T) {
	runner := &sessionCommandRunner{current: "new-session"}
	rt := New(runner, sessionRunnerServices(runner))
	defer testutil.Cleanup(t, rt.Close)
	if _, err := rt.StartRunIfCurrent(t.Context(), "old-session", core.Input{Text: "queued work"}); err == nil {
		t.Fatal("accepted queued work after session change")
	}
	if rt.Status().RunStatus != core.RunIdle {
		t.Fatal("session mismatch started a run")
	}
}
