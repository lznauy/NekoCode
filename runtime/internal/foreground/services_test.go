package foreground

import (
	"context"
	"errors"
	"testing"
	"time"

	"nekocode/runtime/api"
	"nekocode/runtime/internal/core"
)

type committedTestError struct{}

func (committedTestError) Error() string           { return "cleanup incomplete" }
func (committedTestError) MutationCommitted() bool { return true }

func TestManagerPublishesSessionChangeFromServiceState(t *testing.T) {
	runner := &sessionCommandRunner{current: "session_1"}
	runner.command = func(string, api.RunHost) api.CommandResult {
		runner.current = "session_2"
		return api.CommandResult{Action: api.CommandHandled}
	}
	rt := New(runner, sessionRunnerServices(runner))

	runID, err := rt.StartRun(context.Background(), core.Input{
		Source: core.SourceRef{Kind: "test"},
		Text:   "/sessions session_2",
	})
	if err != nil {
		t.Fatal(err)
	}
	waitForRun(t, rt, runID)
	events := rt.events.History(core.EventFilter{
		RunID: runID,
		Types: []core.EventType{core.EventSessionChanged},
	})
	if len(events) != 1 {
		t.Fatalf("session_changed events = %d, want 1", len(events))
	}
	payload, ok := events[0].Payload.(core.SessionPayload)
	if !ok || payload.ID != "session_2" {
		t.Fatalf("session_changed payload = %#v, want session_2", events[0].Payload)
	}
}

// TestManagerSessionClearanceDoesNotPublishSessionChange guards against a
// regression where a plain command (e.g. /model) cleared the empty session ID
// via saveSession's no-message cleanup, which used to be announced as a
// session_changed event and wiped the command's own system output from the UI.
func TestManagerSessionClearanceDoesNotPublishSessionChange(t *testing.T) {
	runner := &sessionCommandRunner{current: "session_1"}
	runner.command = func(string, api.RunHost) api.CommandResult {
		runner.current = "" // simulate saveSession clearing an empty session
		return api.CommandResult{Action: api.CommandHandled, Output: "handled"}
	}
	rt := New(runner, sessionRunnerServices(runner))

	runID, err := rt.StartRun(context.Background(), core.Input{
		Source: core.SourceRef{Kind: "test"},
		Text:   "/model deepseek",
	})
	if err != nil {
		t.Fatal(err)
	}
	waitForRun(t, rt, runID)
	events := rt.events.History(core.EventFilter{
		RunID: runID,
		Types: []core.EventType{core.EventSessionChanged},
	})
	if len(events) != 0 {
		t.Fatalf("session_changed events = %d, want 0 (empty session clearance must not be announced)", len(events))
	}
	// The command's system output must still be published.
	var sawOutput bool
	for _, ev := range rt.events.History(core.EventFilter{RunID: runID, Types: []core.EventType{core.EventSystemMessage}}) {
		p, ok := ev.Payload.(core.MessagePayload)
		if ok && p.Content == "handled" {
			sawOutput = true
		}
	}
	if !sawOutput {
		t.Fatal("command system output missing after session clearance")
	}
}

func TestManagerSessionMutationsPublishCurrentSession(t *testing.T) {
	runner := &sessionCommandRunner{current: "session_1"}
	rt := New(runner, sessionRunnerServices(runner))

	if err := rt.ResumeSession("session_2"); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.NewSession(); err != nil {
		t.Fatal(err)
	}
	if err := rt.DeleteSession("session_new"); err != nil {
		t.Fatal(err)
	}

	events := rt.events.History(core.EventFilter{Types: []core.EventType{core.EventSessionChanged}})
	want := []core.SessionPayload{
		{ID: "session_2", Reason: "resume", ChangedID: "session_2", CurrentChanged: true},
		{ID: "session_new", Reason: "new", ChangedID: "session_new", CurrentChanged: true},
		{ID: "", Reason: "delete", ChangedID: "session_new", CurrentChanged: true},
	}
	if len(events) != len(want) {
		t.Fatalf("session_changed events = %d, want %d", len(events), len(want))
	}
	for i, event := range events {
		payload, ok := event.Payload.(core.SessionPayload)
		if !ok || payload != want[i] {
			t.Fatalf("event %d payload = %#v, want %#v", i, event.Payload, want[i])
		}
	}
}

func TestDeleteInactiveSessionRejectsCurrentSession(t *testing.T) {
	runner := &sessionCommandRunner{current: "session_1"}
	rt := New(runner, sessionRunnerServices(runner))
	if err := rt.DeleteInactiveSession("session_1"); err == nil {
		t.Fatal("current session was deleted")
	}
	if runner.current != "session_1" {
		t.Fatalf("current session = %q", runner.current)
	}
	if err := rt.DeleteInactiveSession("session_2"); err != nil {
		t.Fatal(err)
	}
}

func TestRetentionChecksOnlyTheSessionBeingDeleted(t *testing.T) {
	runner := &sessionCommandRunner{current: "main"}
	services := sessionRunnerServices(runner)
	var deleted string
	services.Sessions.DeleteSession = func(id string) error { deleted = id; return nil }
	rt := New(runner, services)
	defer rt.Close()
	holdForeignWorker(t, rt)
	if err := rt.DeleteInactiveSession("other"); err == nil || deleted != "" {
		t.Fatalf("session with active work was deleted: %q, %v", deleted, err)
	}
	if err := rt.DeleteInactiveSession("expired"); err != nil || deleted != "expired" {
		t.Fatalf("unrelated session could not be cleaned up: %q, %v", deleted, err)
	}
}

func TestRetentionNotifiesSessionListObserversOnlyAfterDeletion(t *testing.T) {
	for _, tc := range []struct {
		name      string
		err       error
		committed bool
	}{
		{"deleted", nil, true},
		{"deleted with cleanup failure", committedTestError{}, true},
		{"busy", errors.New("still active in another window"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := &sessionCommandRunner{current: "main"}
			services := sessionRunnerServices(runner)
			services.Sessions.DeleteSession = func(string) error { return tc.err }
			rt := New(runner, services)
			defer rt.Close()
			if err := rt.DeleteInactiveSession("expired"); !errors.Is(err, tc.err) {
				t.Fatalf("deletion returned %v, want %v", err, tc.err)
			}
			events := rt.EventHistory(core.EventFilter{Types: []core.EventType{core.EventSessionChanged}})
			if !tc.committed {
				if len(events) != 0 {
					t.Fatalf("announced rejected deletion: %+v", events)
				}
				return
			}
			want := core.SessionPayload{ID: "main", ChangedID: "expired", Reason: "delete"}
			if len(events) != 1 || events[0].Payload != want || rt.SessionSelectionSequence() != 0 {
				t.Fatalf("deleted session missing from change stream or selection changed: %+v", events)
			}
		})
	}
}

func TestDeleteSessionPublishesCommittedStateWhenCleanupFails(t *testing.T) {
	runner := &sessionCommandRunner{current: "session_1"}
	services := sessionRunnerServices(runner)
	services.Sessions.DeleteSession = func(string) error {
		runner.current = ""
		return committedTestError{}
	}
	rt := New(runner, services)
	if err := rt.DeleteSession("session_1"); err == nil {
		t.Fatal("expected cleanup error")
	}
	events := rt.events.History(core.EventFilter{Types: []core.EventType{core.EventSessionChanged}})
	if len(events) != 1 {
		t.Fatalf("session_changed events = %d, want 1", len(events))
	}
	payload, ok := events[0].Payload.(core.SessionPayload)
	if !ok || payload.Reason != "delete" || payload.ChangedID != "session_1" || payload.ID != "" || !payload.CurrentChanged {
		t.Fatalf("session_changed payload = %#v", events[0].Payload)
	}
}

func TestSessionMutationsPublishCommittedFailures(t *testing.T) {
	for _, op := range []string{"resume", "new"} {
		for _, committed := range []bool{false, true} {
			outcome := "rejected"
			if committed {
				outcome = "committed"
			}
			t.Run(op+"/"+outcome, func(t *testing.T) {
				runner := &sessionCommandRunner{current: "session_1"}
				services := sessionRunnerServices(runner)
				var cause error = errors.New("operation rejected")
				if committed {
					cause = committedTestError{}
				}
				change := func() {
					if committed {
						runner.current = "session_2"
					}
				}
				services.Sessions.ResumeSession = func(string) error { change(); return cause }
				services.Sessions.NewSession = func() (api.SessionMeta, error) {
					change()
					if committed {
						return api.SessionMeta{ID: "session_2"}, cause
					}
					return api.SessionMeta{}, cause
				}
				rt := New(runner, services)
				defer rt.Close()
				var err error
				if op == "resume" {
					err = rt.ResumeSession("session_2")
				} else {
					_, err = rt.NewSession()
				}
				if !errors.Is(err, cause) {
					t.Fatalf("lost error: %v", err)
				}
				events := rt.events.History(core.EventFilter{Types: []core.EventType{core.EventSessionChanged}})
				if !committed {
					if len(events) != 0 {
						t.Fatal("rejected mutation announced a session switch")
					}
					return
				}
				if len(events) != 1 {
					t.Fatalf("committed mutation emitted %d session events", len(events))
				}
				payload, ok := events[0].Payload.(core.SessionPayload)
				if !ok || payload.ID != "session_2" || payload.ChangedID != "session_2" || payload.Reason != op || !payload.CurrentChanged {
					t.Fatalf("wrong committed state: %#v", events[0].Payload)
				}
			})
		}
	}
}

func TestDeleteSessionMarksNonCurrentDeletionWithoutChangingCurrentSession(t *testing.T) {
	runner := &sessionCommandRunner{current: "session_1"}
	rt := New(runner, sessionRunnerServices(runner))
	if err := rt.DeleteSession("session_2"); err != nil {
		t.Fatal(err)
	}
	events := rt.events.History(core.EventFilter{Types: []core.EventType{core.EventSessionChanged}})
	if len(events) != 1 {
		t.Fatalf("session_changed events = %d, want 1", len(events))
	}
	payload, ok := events[0].Payload.(core.SessionPayload)
	if !ok || payload.ID != "session_1" || payload.ChangedID != "session_2" || payload.CurrentChanged {
		t.Fatalf("session_changed payload = %#v", events[0].Payload)
	}
}

func TestManagerRejectsMutationsWhileRunIsActive(t *testing.T) {
	release := make(chan struct{})
	runner := &modelMutationRunner{}
	runner.run = func(_ string, _ api.RunHost) (string, error) {
		<-release
		return "", nil
	}
	rt := New(runner, api.ServiceGroups{
		Models: api.ModelsServices{
			SwitchModel: runner.SwitchModel,
		},
	})
	runID, err := rt.StartRun(context.Background(), core.Input{Source: core.SourceRef{Kind: "test"}, Text: "run"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.SwitchModel("other"); err == nil {
		t.Fatal("SwitchModel succeeded while run was active")
	} else {
		var protocolErr *api.ProtocolError
		if !errors.As(err, &protocolErr) || protocolErr.Code != api.ErrorBusy {
			t.Fatalf("SwitchModel error = %v, want busy", err)
		}
	}
	if runner.switches != 0 {
		t.Fatal("model mutation reached runner while busy")
	}
	close(release)
	waitForRun(t, rt, runID)
	if selection, err := rt.SwitchModel("other"); err != nil || selection.Model != "other" {
		t.Fatalf("SwitchModel after run = %+v, %v", selection, err)
	}
}

func TestRewindPassesRequestContextAndCancelsWhileWaiting(t *testing.T) {
	type key struct{}
	ctx := context.WithValue(t.Context(), key{}, "request")
	rt := New(&sessionCommandRunner{}, api.ServiceGroups{Tools: api.ToolsServices{Rewind: func(callbackCtx context.Context, turn string) (string, error) {
		if callbackCtx.Value(key{}) != "request" || turn != "checkpoint" {
			t.Fatalf("rewind lost context or checkpoint: %v, %q", callbackCtx, turn)
		}
		return "restored", nil
	}}})
	defer rt.Close()
	rt.mutationMu.Lock()
	cancelled, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { _, err := rt.Rewind(cancelled, "checkpoint"); done <- err }()
	cancel()
	select {
	case err := <-done:
		rt.mutationMu.Unlock()
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled rewind: %v", err)
		}
	case <-time.After(time.Second):
		rt.mutationMu.Unlock()
		t.Fatal("rewind waited for the mutation gate after cancellation")
	}
	if result, err := rt.Rewind(ctx, "checkpoint"); result != "restored" || err != nil {
		t.Fatalf("rewind: %q, %v", result, err)
	}
}

func TestReplaceMCPServersCancelsWhileAnotherMutationIsActive(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	lateCall := make(chan string, 1)
	rt := New(&sessionCommandRunner{}, api.ServiceGroups{MCP: api.MCPServices{ReplaceMCPServers: func(_ context.Context, source string, _ []api.MCPServerSpec) error {
		if source == "first" {
			close(started)
			<-release
		} else {
			lateCall <- source
		}
		return nil
	}}})
	defer rt.Close()
	first := make(chan error, 1)
	go func() { first <- rt.ReplaceMCPServers(t.Context(), "first", nil) }()
	<-started
	defer func() {
		close(release)
		if err := <-first; err != nil {
			t.Errorf("first mutation: %v", err)
		}
	}()

	ctx, cancel := context.WithCancel(t.Context())
	second := make(chan error, 1)
	go func() { second <- rt.ReplaceMCPServers(ctx, "second", nil) }()
	cancel()
	select {
	case err := <-second:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled replacement: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled replacement still waits for the first mutation")
	}
	select {
	case source := <-lateCall:
		t.Fatalf("backend invoked for cancelled %q replacement", source)
	default:
	}
}
