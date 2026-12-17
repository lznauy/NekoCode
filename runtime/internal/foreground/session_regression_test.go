package foreground

import (
	"context"
	"errors"
	"testing"

	"nekocode/agent/mode"
	"nekocode/internal/testutil"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/core"
)

func TestSessionRestorePreservesCommittedSelection(t *testing.T) {
	current := "main"
	newCalls := 0
	services := api.ServiceGroups{Sessions: api.SessionsServices{
		CurrentSessionID: func() string { return current }, ListSessions: func() []api.SessionMeta { return nil }, SessionMessages: func() []api.DisplayMessage { return nil },
		ResumeSession: func(id string) error {
			current = id
			if id == "main" {
				return committedTestError{}
			}
			return nil
		},
		NewSession: func() (api.SessionMeta, error) {
			newCalls++
			current = "unexpected_fallback"
			return api.SessionMeta{ID: current}, nil
		},
	}}
	r := New(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "done", nil }), services)
	defer testutil.Cleanup(t, r.Close)
	id, _, err := r.StartRunInSession(t.Context(), "a2a", core.Input{Text: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.WaitRun(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if current != "main" || newCalls != 0 {
		t.Fatalf("committed restore was replaced: current=%q newSessionCalls=%d", current, newCalls)
	}
	if r.Status().State != core.RuntimeReady {
		t.Fatal("committed housekeeping error blocked the restored runtime")
	}
	id, err = r.StartRun(t.Context(), core.Input{Text: "normal run after committed restore"})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.WaitRun(t.Context(), id); err != nil {
		t.Fatal(err)
	}
}

func TestScopedDraftLifetimeFollowsSessionDeletion(t *testing.T) {
	current := "main"
	r := New(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "done", nil }), api.ServiceGroups{Sessions: api.SessionsServices{
		CurrentSessionID: func() string { return current },
		ListSessions:     func() []api.SessionMeta { return nil }, SessionMessages: func() []api.DisplayMessage { return nil },
		ResumeSession: func(id string) error { current = id; return nil },
		NewSession:    func() (api.SessionMeta, error) { current = "scoped"; return api.SessionMeta{ID: current}, nil },
		DeleteSession: func(string) error { return nil },
		CaptureDraft:  func() (func() error, error) { id := current; return func() error { current = id; return nil }, nil },
	}})
	defer testutil.Cleanup(t, r.Close)
	id, selected, err := r.StartRunInSession(t.Context(), "", core.Input{Text: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.WaitRun(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if current != "main" || len(r.sessionDrafts) != 1 || r.sessionDrafts[selected] == nil {
		t.Fatal("draft capture or foreground restoration failed")
	}
	if err := r.DeleteInactiveSession(selected); err != nil {
		t.Fatal(err)
	}
	if len(r.sessionDrafts) != 0 {
		t.Fatal("deleted session retained its draft")
	}
}

func TestScopedDraftCannotOverrideForegroundHistory(t *testing.T) {
	for _, origin := range []string{"foreground", "resumed"} {
		t.Run(origin, func(t *testing.T) {
			runner := &sessionCommandRunner{current: "main"}
			services := sessionRunnerServices(runner)
			saved, stale := false, false
			services.Sessions.CaptureDraft = func() (func() error, error) {
				id := runner.current
				if saved || id != "draft" {
					return nil, nil
				}
				return func() error {
					stale = saved
					runner.current = id
					return nil
				}, nil
			}
			if origin == "foreground" {
				runner.current = "draft"
			}
			rt := New(runner, services)
			defer testutil.Cleanup(t, rt.Close)
			scoped := func() {
				t.Helper()
				id, _, err := rt.StartRunInSession(t.Context(), "draft", core.Input{Text: "/help"})
				testutil.Check(t, err)
				testutil.Check(t, rt.WaitRun(t.Context(), id))
			}
			scoped()
			// A foreground turn (or another window) has now saved the draft.
			saved = true
			if origin == "resumed" {
				testutil.Check(t, rt.ResumeSession("draft"))
			}
			testutil.Check(t, rt.ResumeSession("main"))
			scoped()
			if stale || runner.current != "main" {
				t.Fatalf("used an obsolete draft instead of saved history: stale=%v foreground=%q", stale, runner.current)
			}
		})
	}
}

func TestSessionModeCommandDoesNotLockContext(t *testing.T) {
	runner := &sessionCommandRunner{current: "main"}
	selected := map[string]mode.ID{}
	currentMode := func() mode.ID {
		if selected[runner.current] == "" {
			return mode.Standard
		}
		return selected[runner.current]
	}
	services := sessionRunnerServices(runner)
	services.Modes = api.ModesServices{Current: currentMode, Options: mode.Definitions, Set: func(id mode.ID) error { selected[runner.current] = id; return nil }, Resolve: func(string) (mode.Snapshot, error) { d, err := mode.Resolve(currentMode()); return d.Snapshot, err }}
	runner.command = func(input string, _ api.RunHost) api.CommandResult {
		switch input {
		case "/mode super-agent":
			selected[runner.current] = mode.SuperAgent
		case "/mode standard", "/MODE standard":
			selected[runner.current] = mode.Standard
		default:
			return api.CommandResult{Action: api.CommandIgnored}
		}
		return api.CommandResult{Action: api.CommandHandled}
	}
	r := New(runner, services)
	defer testutil.Cleanup(t, r.Close)
	if _, _, err := r.StartRunInSession(t.Context(), "a2a", core.Input{Text: "/mode super-agent"}); err == nil {
		t.Fatal("unsupported mode command was allowed to change the session")
	}
	if selected["a2a"] == mode.SuperAgent {
		t.Fatal("rejected command changed the mode")
	}
	// Recover a Context persisted by an earlier version or another transport.
	selected["a2a"] = mode.SuperAgent
	id, _, err := r.StartRunInSession(t.Context(), "a2a", core.Input{Text: "/MODE standard"})
	if err != nil {
		t.Fatalf("context cannot recover after mode command: %v", err)
	}
	if err := r.WaitRun(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if selected["a2a"] != mode.Standard || runner.current != "main" {
		t.Fatal("mode recovery failed or changed the main session")
	}
}

func TestSessionRunRejectsCommandsThatChangeContextOwnership(t *testing.T) {
	for _, input := range []string{"/new", "/fork", "/fork branch", "/sessions main", "/sessions delete main", "  /SESSIONS\tmain", "/NEW"} {
		t.Run(input, func(t *testing.T) {
			runner := &sessionCommandRunner{current: "main"}
			calls := 0
			runner.command = func(string, api.RunHost) api.CommandResult {
				calls++
				return api.CommandResult{Action: api.CommandHandled}
			}
			r := New(runner, sessionRunnerServices(runner))
			defer testutil.Cleanup(t, r.Close)
			_, _, err := r.StartRunInSession(t.Context(), "context_session", core.Input{Text: input})
			var failure *api.ProtocolError
			if !errors.As(err, &failure) || failure.Code != api.ErrorUnsupported || failure.Operation != api.OpScopedSessionNavigation {
				t.Fatalf("unsupported session command: %v", err)
			}
			if calls != 0 || runner.current != "main" {
				t.Fatal("rejected command changed session state")
			}
			id, err := r.StartRun(t.Context(), core.Input{Text: input})
			if err != nil {
				t.Fatalf("normal command behavior changed: %v", err)
			}
			if err := r.WaitRun(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			if calls != 1 {
				t.Fatalf("normal command calls=%d", calls)
			}
		})
	}
}
