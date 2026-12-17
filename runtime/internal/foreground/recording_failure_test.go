package foreground

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/recording"
)

func TestCancelledReplayDoesNotWaitForRecordingMaintenance(t *testing.T) {
	rt := New(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), api.ServiceGroups{})
	defer testutil.Cleanup(t, rt.Close)
	rt.recordingMu.Lock()
	defer rt.recordingMu.Unlock()
	ctx, cancel := context.WithCancel(t.Context())
	started := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		close(started)
		_, err := rt.ReplayEvents(ctx, core.EventFilter{RunID: "archived"})
		result <- err
	}()
	<-started
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled replay returned %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled replay remained blocked on recording maintenance")
	}
}

func TestFinalRecordingFailureReachesLiveResultIncludingCancellation(t *testing.T) {
	for _, mode := range []string{"done", "cancel", "close"} {
		t.Run(mode, func(t *testing.T) {
			started := make(chan struct{})
			cause := errors.New("last recording frame failed")
			var executions atomic.Int32
			rt := New(api.RunnerFunc(func(ctx context.Context, _ string, host api.RunHost) (string, error) {
				executions.Add(1)
				host.Step(protocol.StepEvent{Action: protocol.StepActionExecuteTool, CallID: "once", ToolName: "write", Output: "executed"})
				close(started)
				if mode != "done" {
					<-ctx.Done()
				}
				return "already produced", nil
			}), api.ServiceGroups{})
			if err := rt.EnableEventRecording(t.TempDir()); err != nil {
				t.Fatal(err)
			}
			rec := rt.recorder
			// Fault injection at the single recording boundary: no retry or second
			// terminal event is available to hide failure of the final write itself.
			rt.events.SetRecordingSink(func(event core.Event) error {
				if event.IsRunTerminal() {
					rec.RecordFailure(event.RunID, cause)
					return cause
				}
				return rec.RecordRunEvent(event, false)
			})
			id, err := rt.StartRun(t.Context(), core.Input{Text: "run"})
			if err != nil {
				t.Fatal(err)
			}
			<-started
			switch mode {
			case "cancel":
				if err := rt.CancelRun(t.Context(), id); err != nil {
					t.Fatal(err)
				}
			case "close":
				if err := rt.Close(); !protocol.EvidenceIncomplete(err) || !errors.Is(err, cause) {
					t.Fatalf("Close lost recording cause: %v", err)
				}
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			if err := rt.WaitRun(ctx, id); err != nil {
				t.Fatal(err)
			}
			snapshot, ok := rt.LookupRun(id)
			if !ok || !snapshot.EvidenceIncomplete {
				t.Fatalf("snapshot=%+v", snapshot)
			}
			terminals := 0
			for _, event := range rt.events.History(core.EventFilter{RunID: id}) {
				if event.IsRunTerminal() {
					terminals++
					result := event.Payload.(core.RunResult)
					if !result.EvidenceIncomplete {
						t.Fatal("live result omitted recording failure")
					}
					if mode == "done" && (event.Type != core.EventRunDone || result.Output != "already produced") {
						t.Fatalf("recording changed executed result: %+v", event)
					}
				}
			}
			if executions.Load() != 1 || terminals != 1 {
				t.Fatalf("executions=%d terminals=%d", executions.Load(), terminals)
			}
			if mode != "close" {
				filter := core.EventFilter{RunID: id}
				replay, err := rt.ReplayEvents(ctx, filter)
				if err != nil {
					t.Fatal(err)
				}
				for _, want := range rt.EventHistory(filter) {
					select {
					case got := <-replay:
						if got.Sequence != want.Sequence || got.Type != want.Type || (got.IsRunTerminal() && !got.Payload.(core.RunResult).EvidenceIncomplete) {
							t.Fatalf("replayed %+v, want %+v", got, want)
						}
					case <-ctx.Done():
						t.Fatalf("replay omitted %s at sequence %d", want.Type, want.Sequence)
					}
				}
			}
			if err := rt.Close(); !protocol.EvidenceIncomplete(err) || !errors.Is(err, cause) {
				t.Fatalf("recording failure lost at Close: %v", err)
			}
		})
	}
}

func TestRecordingBindFailureIsPersistedAndDoesNotContaminateNextRun(t *testing.T) {
	root := t.TempDir()
	var session atomic.Value
	session.Store("")
	var executions atomic.Int32
	rt := New(api.RunnerFunc(func(ctx context.Context, _ string, _ api.RunHost) (string, error) {
		if executions.Add(1) == 1 {
			id := protocol.ExecutionFromContext(ctx).RunID
			if err := os.MkdirAll(filepath.Join(root, "bound", "runs", id), 0700); err != nil {
				return "", err
			}
			session.Store("bound")
		}
		return "actual result", nil
	}), api.ServiceGroups{Sessions: api.SessionsServices{ListSessions: func() []api.SessionMeta { return nil }, SessionMessages: func() []api.DisplayMessage { return nil }, CurrentSessionID: func() string { return session.Load().(string) }}})
	if err := rt.EnableEventRecording(root); err != nil {
		t.Fatal(err)
	}
	for _, broken := range []bool{true, false} {
		id, err := rt.StartRun(t.Context(), core.Input{Text: "run"})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		err = rt.WaitRun(ctx, id)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		snapshot, ok := rt.LookupRun(id)
		if !ok || snapshot.EvidenceIncomplete != broken || snapshot.Status != core.RunDone || snapshot.Output != "actual result" {
			t.Fatalf("snapshot=%+v", snapshot)
		}
		record, _ := rt.history.Record(id)
		path := record.Path
		var terminal core.RunResult
		if err := recording.WalkRecordedEventFile(path, func(event core.Event) {
			if event.IsRunTerminal() {
				terminal = event.Payload.(core.RunResult)
			}
		}); err != nil {
			t.Fatal(err)
		}
		if terminal.EvidenceIncomplete != broken {
			t.Fatalf("persisted terminal=%+v", terminal)
		}
	}
	if executions.Load() != 2 {
		t.Fatal("binding failure replayed runner")
	}
	if err := rt.Close(); !protocol.EvidenceIncomplete(err) {
		t.Fatalf("binding error missing from Close: %v", err)
	}
}

func TestRecordingRegistrationFailurePreventsExecution(t *testing.T) {
	root := t.TempDir()
	var calls atomic.Int32
	rt := New(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { calls.Add(1); return "", nil }), api.ServiceGroups{Sessions: api.SessionsServices{ListSessions: func() []api.SessionMeta { return nil }, SessionMessages: func() []api.DisplayMessage { return nil }, CurrentSessionID: func() string { return "session" }}})
	defer testutil.Cleanup(t, rt.Close)
	if err := rt.EnableEventRecording(root); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "session"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "session", "runs"), []byte("blocked"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := rt.StartRun(t.Context(), core.Input{Text: "run"})
	if !protocol.EvidenceIncomplete(err) || calls.Load() != 0 {
		t.Fatalf("err=%v executions=%d", err, calls.Load())
	}
}
