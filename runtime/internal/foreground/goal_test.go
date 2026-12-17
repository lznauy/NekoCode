package foreground

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"nekocode/agent/mode"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/scheduler"
	"nekocode/runtime/internal/testsupport"
	"nekocode/session"
)

type interactiveGoalRunner struct {
	calls     atomic.Int32
	previous  atomic.Value
	continued chan core.RunID
}

func (g *interactiveGoalRunner) Run(ctx context.Context, _ string, _ api.RunHost) (string, error) {
	id := protocol.ExecutionFromContext(ctx).RunID
	if g.calls.Add(1) == 1 {
		g.previous.Store(id)
	} else if protocol.IsGoalContinuation(ctx) {
		g.continued <- core.RunID(id)
	}
	return "progress", nil
}
func (g *interactiveGoalRunner) PendingGoalRun(id string) bool { return id == g.previous.Load() }

type scopedGoalRunner struct {
	interactiveGoalRunner
	writerBusy atomic.Bool
	started    chan struct{}
	finish     chan struct{}
}

func (g *scopedGoalRunner) BeginSubmission(ctx context.Context, _ string) (context.Context, func(), error) {
	if protocol.IsGoalContinuation(ctx) && g.writerBusy.Load() {
		return ctx, nil, protocol.ErrSessionWriteBusy
	}
	return ctx, func() {}, nil
}

func (g *scopedGoalRunner) Run(ctx context.Context, input string, host api.RunHost) (string, error) {
	if input == "scoped request" {
		close(g.started)
		select {
		case <-g.finish:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return g.interactiveGoalRunner.Run(ctx, input, host)
}

func TestScopedRunOnlySupersedesGoalInItsOwnSession(t *testing.T) {
	for _, target := range []string{"other", "foreground"} {
		t.Run(target, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var selected atomic.Value
				selected.Store("foreground")
				services := testsupport.Services("")
				services.Sessions.BackgroundStatePath = nil
				services.Sessions.CurrentSessionID = func() string { return selected.Load().(string) }
				services.Sessions.ResumeSession = func(id string) error { selected.Store(id); return nil }
				services.Sessions.NewSession = func() (api.SessionMeta, error) { return api.SessionMeta{}, errors.New("unexpected new session") }
				services.Sessions.TaskRoleScope = func() protocol.TaskRoleScope {
					return protocol.TaskRoleScope{Role: protocol.RoleIdentity{ID: selected.Load().(string)}}
				}
				services.Modes.Current = func() mode.ID {
					if selected.Load() == "other" {
						return mode.Plan
					}
					return mode.Standard
				}
				services.Modes.Resolve = func(string) (mode.Snapshot, error) {
					d, err := mode.Resolve(services.Modes.Current())
					return d.Snapshot, err
				}
				runner := &scopedGoalRunner{interactiveGoalRunner: interactiveGoalRunner{continued: make(chan core.RunID, 2)}, started: make(chan struct{}), finish: make(chan struct{})}
				runner.writerBusy.Store(true)
				rt := New(runner, services)
				defer testutil.Cleanup(t, rt.Close)
				first, err := rt.StartRun(t.Context(), core.Input{Text: "work toward goal", ScheduleGoalContinuations: true})
				if err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if notices := rt.events.History(core.EventFilter{Types: []core.EventType{core.EventSystemMessage}}); len(notices) != 1 || !strings.Contains(notices[0].Payload.(core.MessagePayload).Content, "Goal continuation deferred") {
					t.Fatalf("expected a deferred goal, got %+v", notices)
				}
				id, sessionID, err := rt.StartRunInSession(t.Context(), target, core.Input{Text: "scoped request", Source: core.SourceRef{Kind: "a2a"}})
				if err != nil || sessionID != target {
					t.Fatalf("A2A admission returned %q, %v", sessionID, err)
				}
				<-runner.started
				runner.writerBusy.Store(false)
				// Keep the temporary session selected through the next retry.
				time.Sleep(2 * scheduler.RetryMin)
				close(runner.finish)
				if err := rt.WaitRun(t.Context(), id); err != nil {
					t.Fatal(err)
				}
				time.Sleep(2 * scheduler.RetryMax)
				synctest.Wait()
				if rt.CurrentSessionID() != "foreground" || !runner.PendingGoalRun(string(first)) {
					t.Fatal("foreground session or original pending goal changed")
				}
				if target == "foreground" {
					if runner.calls.Load() != 2 {
						t.Fatal("a newer turn in the goal's own session did not supersede it")
					}
				} else if runner.calls.Load() != 3 || len(runner.continued) != 1 {
					t.Fatalf("expected one foreground continuation after restoration, got %d model calls", runner.calls.Load())
				}
			})
		})
	}
}

func TestCancelledGoalCannotContinueAfterRunnerReturns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runner := &interactiveGoalRunner{continued: make(chan core.RunID, 1)}
		capturing, release := make(chan struct{}), make(chan struct{})
		var captured atomic.Bool
		services := api.ServiceGroups{}
		services.Sessions.TaskRoleScope = func() protocol.TaskRoleScope {
			if runner.calls.Load() == 1 && captured.CompareAndSwap(false, true) {
				close(capturing)
				<-release
			}
			return protocol.TaskRoleScope{}
		}
		rt := New(runner, services)
		defer testutil.Cleanup(t, rt.Close)
		id, err := rt.StartRun(t.Context(), core.Input{Text: "work", ScheduleGoalContinuations: true})
		if err != nil {
			t.Fatal(err)
		}
		// The runner has returned success and requested continuation. The
		// terminal event has not yet been claimed.
		<-capturing
		cancel, err := rt.CancelRunWithResult(t.Context(), id)
		close(release)
		if err != nil || cancel.State != CancellationStarted {
			t.Fatalf("cancel=%+v err=%v", cancel, err)
		}
		synctest.Wait()
		view, ok := rt.LookupRun(id)
		if !ok || view.Status != core.RunCancelled || runner.calls.Load() != 1 {
			t.Fatalf("status=%s calls=%d", view.Status, runner.calls.Load())
		}
	})
}

func TestGoalIdleAdmissionStartsOneContinuation(t *testing.T) {
	runner := &interactiveGoalRunner{continued: make(chan core.RunID, 2)}
	rt := New(runner, api.ServiceGroups{})
	defer testutil.Cleanup(t, rt.Close)
	first, err := rt.StartRun(t.Context(), core.Input{Text: "work", ScheduleGoalContinuations: true})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case next := <-runner.continued:
		if next == first {
			t.Fatal("reused run identity")
		}
		waitForRun(t, rt, next)
		started := rt.events.History(core.EventFilter{RunID: next, Types: []core.EventType{core.EventRunStarted}})
		if len(started) != 1 || started[0].Source.Kind != "goal_continuation" {
			t.Fatalf("missing goal continuation lifecycle: %+v", started)
		}
		if len(rt.events.History(core.EventFilter{RunID: next, Types: []core.EventType{core.EventInputAccepted}})) != 0 {
			t.Fatal("automatic turn presented as user input")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("continuation missing")
	}
}

func TestSourceLabelDoesNotEnableInteractiveRunOptions(t *testing.T) {
	for _, source := range []string{"tui", "gui"} {
		t.Run(source, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				runner := &interactiveGoalRunner{continued: make(chan core.RunID, 1)}
				services := testsupport.Services("")
				services.Sessions.CurrentSessionID = func() string { return "" }
				services.Sessions.EnsureSessionIdentity = func() string {
					t.Error("source label allocated a session")
					return "unexpected"
				}
				rt := New(runner, services)
				defer testutil.Cleanup(t, rt.Close)
				id, err := rt.StartRun(t.Context(), core.Input{Text: "work", Source: core.SourceRef{Kind: source}})
				if err != nil {
					t.Fatal(err)
				}
				waitForRun(t, rt, id)
				synctest.Wait()
				if runner.calls.Load() != 1 {
					t.Fatalf("source label scheduled an extra run: %d calls", runner.calls.Load())
				}
			})
		})
	}
}

func TestGoalStartsAndContinuesDuringAnotherSessionsWorker(t *testing.T) {
	runner := &interactiveGoalRunner{continued: make(chan core.RunID, 1)}
	services := testsupport.Services(t.TempDir())
	services.Modes.Current = func() mode.ID { return mode.Standard }
	services.Modes.Resolve = func(string) (mode.Snapshot, error) { def, err := mode.Resolve(mode.Standard); return def.Snapshot, err }
	rt := New(runner, services)
	defer testutil.Cleanup(t, rt.Close)
	holdForeignWorker(t, rt)
	first, err := rt.StartRun(t.Context(), core.Input{Text: "/goal draft", ScheduleGoalContinuations: true})
	if err != nil {
		t.Fatal(err)
	}
	waitForRun(t, rt, first)
	if v, ok := rt.LookupRun(first); !ok || v.Status != core.RunDone {
		t.Fatalf("goal admission: %+v", v)
	}
	select {
	case next := <-runner.continued:
		waitForRun(t, rt, next)
	case <-time.After(3 * time.Second):
		t.Fatal("independent worker prevented goal continuation")
	}
}

func TestGoalCanBeInspectedAndPausedDuringOwnSessionsWorker(t *testing.T) {
	for _, window := range []string{"local", "remote"} {
		t.Run(window, func(t *testing.T) {
			services := testsupport.Services(t.TempDir())
			var handled atomic.Int32
			services.Commands.ExecuteCommand = func(context.Context, string, api.RunHost) (api.CommandResult, error) {
				handled.Add(1)
				return api.CommandResult{Action: api.CommandHandled}, nil
			}
			services.Commands.CommandMenu = func(context.Context, string) (api.CommandMenu, bool) { return api.CommandMenu{}, false }
			rt := New(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) {
				return "", errors.New("unexpected model turn")
			}), services)
			defer testutil.Cleanup(t, rt.Close)
			owner := rt
			if window == "remote" {
				owner = New(rt.runner, services)
				defer testutil.Cleanup(t, owner.Close)
			}
			started := make(chan struct{})
			_, err := owner.background.Submit(t.Context(), protocol.BackgroundWork{ID: "worker", SessionID: rt.CurrentSessionID(), Run: func(ctx context.Context, _ protocol.BackgroundHost) (protocol.BackgroundResult, error) {
				close(started)
				<-ctx.Done()
				return protocol.BackgroundResult{}, ctx.Err()
			}})
			if err != nil {
				t.Fatal(err)
			}
			testsupport.Await(t, started)
			for _, command := range []string{"/goal", "/goal pause", " /GOAL  PAUSE ", "/goal resume", "/goal pause extra"} {
				t.Run(command, func(t *testing.T) {
					before := handled.Load()
					id, err := rt.StartRun(t.Context(), core.Input{Text: command})
					if err != nil {
						t.Fatal(err)
					}
					waitForRun(t, rt, id)
					view, _ := rt.LookupRun(id)
					if command == "/goal resume" || command == "/goal pause extra" {
						if view.Status != core.RunFailed || handled.Load() != before {
							t.Fatalf("goal resumed during worker: %+v", view)
						}
					} else if view.Status != core.RunDone || handled.Load() != before+1 {
						t.Fatalf("goal control was blocked: %+v", view)
					}
				})
			}
		})
	}
}

func TestGoalContinuationWaitsForOtherWindowsWorker(t *testing.T) {
	runner := &interactiveGoalRunner{continued: make(chan core.RunID, 1)}
	services := testsupport.Services(t.TempDir())
	services.Modes.Current = func() mode.ID { return mode.Standard }
	services.Modes.Resolve = func(string) (mode.Snapshot, error) { def, err := mode.Resolve(mode.Standard); return def.Snapshot, err }
	rt := New(runner, services)
	defer testutil.Cleanup(t, rt.Close)
	owner := New(runner, services)
	defer testutil.Cleanup(t, owner.Close)

	started, release := make(chan struct{}), make(chan struct{})
	_, err := owner.background.Submit(t.Context(), protocol.BackgroundWork{
		ID: "worker", SessionID: rt.CurrentSessionID(),
		Run: func(ctx context.Context, _ protocol.BackgroundHost) (protocol.BackgroundResult, error) {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
			}
			return protocol.BackgroundResult{}, ctx.Err()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	testsupport.Await(t, started)
	deferred := make(chan struct{}, 1)
	rt.events.AddOrderedObserver(func(event core.Event) {
		msg, ok := event.Payload.(core.MessagePayload)
		if ok && event.Type == core.EventSystemMessage && strings.Contains(msg.Content, "Goal continuation deferred") {
			select {
			case deferred <- struct{}{}:
			default:
			}
		}
	})
	if _, err := rt.StartRun(t.Context(), core.Input{Text: "work", ScheduleGoalContinuations: true}); err != nil {
		t.Fatal(err)
	}
	testsupport.Await(t, deferred)
	if runner.calls.Load() != 1 {
		t.Fatal("goal continued during another window's worker")
	}
	close(release)
	select {
	case id := <-runner.continued:
		waitForRun(t, rt, id)
	case <-time.After(5 * time.Second):
		t.Fatal("goal failed to resume after the worker finished")
	}
}

func holdForeignWorker(t *testing.T, rt *Runtime) {
	t.Helper()
	started := make(chan struct{})
	_, err := rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: "worker", SessionID: "other", Run: func(ctx context.Context, _ protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		close(started)
		<-ctx.Done()
		return protocol.BackgroundResult{}, ctx.Err()
	}})
	if err != nil {
		t.Fatal(err)
	}
	testsupport.Await(t, started)
}

type pausableGoalRunner struct {
	started chan struct{}
}

func (p *pausableGoalRunner) ActiveSessionGoal() bool { return true }
func (p *pausableGoalRunner) Run(ctx context.Context, _ string, _ api.RunHost) (string, error) {
	close(p.started)
	<-ctx.Done()
	return "", ctx.Err()
}

func TestGoalPauseCancelsRunningGoal(t *testing.T) {
	runner := &pausableGoalRunner{started: make(chan struct{})}
	rt := New(runner, api.ServiceGroups{Commands: api.CommandsServices{ExecuteLocalCommand: func(context.Context, string) (string, protocol.LocalCommandResult) {
		return "", protocol.LocalCommandRequiresIdle
	}}})
	defer testutil.Cleanup(t, rt.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	id, err := rt.StartRun(ctx, core.Input{Text: "work", ScheduleGoalContinuations: true})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-runner.started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, _, err := rt.ExecuteInteractiveCommandIfCurrent(ctx, "stale", "/goal pause"); err == nil {
		t.Fatal("stale command paused a different goal")
	}
	_, result, err := rt.ExecuteInteractiveCommandIfCurrent(ctx, rt.CurrentSessionID(), "/GOAL  PAUSE")
	if err != nil {
		t.Fatal(err)
	}
	if result != protocol.LocalCommandExecuted {
		t.Fatal(result)
	}
	if err := rt.WaitRun(ctx, id); err != nil {
		t.Fatal(err)
	}
	if events := rt.events.History(core.EventFilter{RunID: id, Types: []core.EventType{core.EventRunCancelled}}); len(events) != 1 {
		t.Fatal(events)
	}
}

func TestGoalAdmissionUsesSessionCreatedByFirstRun(t *testing.T) {
	runner := &interactiveGoalRunner{continued: make(chan core.RunID, 1)}
	// Deleting the current session leaves no identity until the bot handles the
	// first command. Its runtime admission precedes creating the new session.
	rt := New(runner, api.ServiceGroups{Sessions: api.SessionsServices{ListSessions: func() []api.SessionMeta { return nil }, SessionMessages: func() []api.DisplayMessage { return nil }, CurrentSessionID: func() string {
		if runner.calls.Load() == 0 {
			return ""
		}
		return "new-session"
	}}})
	defer testutil.Cleanup(t, rt.Close)
	if _, err := rt.StartRun(t.Context(), core.Input{Text: "/goal work", ScheduleGoalContinuations: true}); err != nil {
		t.Fatal(err)
	}
	select {
	case id := <-runner.continued:
		waitForRun(t, rt, id)
	case <-time.After(time.Second):
		t.Fatal("goal never continued in its newly created session")
	}
}

type sessionGoalRunner struct {
	*session.Manager
	interactiveGoalRunner
	owner     protocol.TaskRoleScope
	rechecked chan struct{}
}

func (g *sessionGoalRunner) BeginSubmission(ctx context.Context, _ string) (context.Context, func(), error) {
	return g.BeginWrite(ctx, g.CurrentID())
}

func (g *sessionGoalRunner) Run(ctx context.Context, text string, host api.RunHost) (string, error) {
	if protocol.IsGoalContinuation(ctx) {
		if protocol.TaskRoleFromContext(ctx) != g.owner {
			return "", errors.New("goal entered under a different role")
		}
	} else {
		snapshot := g.Current()
		snapshot.Goal.PendingFrom = protocol.ExecutionFromContext(ctx).RunID
		if err := g.Save(snapshot); err != nil {
			return "", err
		}
	}
	return g.interactiveGoalRunner.Run(ctx, text, host)
}

func (g *sessionGoalRunner) PendingGoalRun(previous string) bool {
	goal := g.CurrentGoal()
	if goal != nil && goal.Status == "paused" {
		select {
		case g.rechecked <- struct{}{}:
		default:
		}
	}
	return goal != nil && goal.Status == "active" && goal.PendingFrom == previous
}

func TestGoalRetriesSessionWriterAndRechecksPersistedState(t *testing.T) {
	for _, outcome := range []string{"continue", "paused", "role changed"} {
		t.Run(outcome, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			project := t.TempDir()
			manager := session.New(project)
			snapshot := manager.StartNew()
			snapshot.Goal = &session.Goal{Objective: "Prepare the draft", Status: "active"}
			if err := manager.Save(snapshot); err != nil {
				t.Fatal(err)
			}
			owner := protocol.TaskRoleScope{Role: protocol.RoleIdentity{ID: "writer", Revision: "original"}}
			rechecked := make(chan struct{}, 1)
			runner := &sessionGoalRunner{Manager: manager, interactiveGoalRunner: interactiveGoalRunner{continued: make(chan core.RunID, 1)}, owner: owner, rechecked: rechecked}
			other := session.New(project)
			var scope atomic.Value
			scope.Store(owner)
			services := testsupport.Services(t.TempDir())
			services.Tools.WorkspaceRoot = func() string { return project }
			services.Modes.Current = func() mode.ID { return mode.Standard }
			services.Modes.Resolve = func(string) (mode.Snapshot, error) { d, err := mode.Resolve(mode.Standard); return d.Snapshot, err }
			services.Sessions.CurrentSessionID = manager.CurrentID
			services.Sessions.TaskRoleScope = func() protocol.TaskRoleScope {
				current := scope.Load().(protocol.TaskRoleScope)
				if current != owner {
					select {
					case rechecked <- struct{}{}:
					default:
					}
				}
				return current
			}
			refreshed := make(chan struct{}, 1)
			services.Sessions.ResumeSession = func(id string) error {
				saved, err := manager.Load(id)
				if err != nil {
					return err
				}
				if err = manager.Activate(saved); err != nil {
					return err
				}
				if outcome == "role changed" {
					scope.Store(protocol.TaskRoleScope{Role: protocol.RoleIdentity{ID: "reader", Revision: "other"}})
				}
				refreshed <- struct{}{}
				return nil
			}
			rt := New(runner, services)
			defer testutil.Cleanup(t, rt.Close)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var first atomic.Bool
			locked := make(chan func(), 1)
			deferred := make(chan struct{}, 1)
			rt.events.AddOrderedObserver(func(e core.Event) {
				if e.Type == core.EventRunDone && first.CompareAndSwap(false, true) {
					_, unlock, err := other.BeginWrite(ctx, snapshot.ID)
					if err != nil {
						t.Error(err)
						return
					}
					locked <- unlock
				}
				if msg, ok := e.Payload.(core.MessagePayload); e.Type == core.EventSystemMessage && ok && strings.Contains(msg.Content, "Goal continuation deferred") {
					deferred <- struct{}{}
				}
			})
			if _, err := rt.StartRun(ctx, core.Input{Text: "Work on the draft", ScheduleGoalContinuations: true}); err != nil {
				t.Fatal(err)
			}
			var release func()
			select {
			case release = <-locked:
				defer release()
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			testsupport.Await(t, deferred)
			if started := rt.events.History(core.EventFilter{Types: []core.EventType{core.EventRunStarted}}); len(started) != 1 {
				t.Fatalf("published an automatic turn before admission: %+v", started)
			}
			saved, err := other.Load(snapshot.ID)
			if err != nil {
				t.Fatal(err)
			}
			saved.Goal.Evidence = "Updated in the other window"
			if outcome == "paused" {
				saved.Goal.Status = "paused"
				saved.Goal.PendingFrom = ""
			}
			if err = other.Save(saved); err != nil {
				t.Fatal(err)
			}
			release()
			testsupport.Await(t, refreshed)
			if outcome == "continue" {
				select {
				case id := <-runner.continued:
					waitForRun(t, rt, id)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			} else {
				testsupport.Await(t, rechecked)
				if runner.calls.Load() != 1 {
					t.Fatalf("unexpected model calls: %d", runner.calls.Load())
				}
			}
		})
	}
}
