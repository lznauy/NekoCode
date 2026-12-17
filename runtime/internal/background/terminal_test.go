package background

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"nekocode/agent/mode"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/testsupport"
)

func TestBackgroundTerminalIsPublishedOnceAfterWorkerSettles(t *testing.T) {
	for _, tc := range []struct {
		name, status, want              string
		cancel, fail, reportAfterCancel bool
	}{
		{name: "completed", status: "completed", want: "completed"},
		{name: "partial", status: "partial", want: "partial"},
		{name: "failure", status: "failed", want: "failed", fail: true},
		{name: "cancel_after_worker_completion", status: "completed", want: "interrupted", cancel: true},
		{name: "worker_summary_after_cancellation", status: "interrupted", want: "interrupted", cancel: true, reportAfterCancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			services := testsupport.Services(t.TempDir())
			services.Modes.Current = func() mode.ID { return mode.Standard }
			rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
			defer testutil.Cleanup(t, rt.Close)
			journals := t.TempDir()
			if err := rt.EnableEventRecording(journals); err != nil {
				t.Fatal(err)
			}
			if tc.name == "completed" {
				publish := rt.background.host.PublishStep
				rt.background.host.PublishStep = func(recordingID core.RunID, step protocol.StepEvent, sessionID string) {
					if step.Action == protocol.StepActionSubAgentEnd {
						// Simulate another window taking the session before the
						// recorder sees the end. No live task mapping is available.
						rt.background.lockMutation()
						rt.background.forgetSessionLocked(sessionID)
						rt.background.unlockMutation()
						if _, err := rt.background.coordinate(); err != nil {
							t.Error(err)
						}
						if !recordingID.IsTaskScope() {
							t.Error("terminal event lost its original recording scope")
						}
					}
					publish(recordingID, step, sessionID)
				}
			}
			var count atomic.Int32
			ends := make(chan core.SubAgentPayload, 4)
			rt.events.AddOrderedObserver(func(e core.Event) {
				if e.Type == core.EventSubAgentEnded {
					count.Add(1)
					ends <- e.Payload.(core.SubAgentPayload)
				}
			})
			reported, release := make(chan struct{}), make(chan struct{})
			var expectedAttempt string
			_, err := rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: "task", SessionID: "session", ReadOnly: true, Run: func(ctx context.Context, h protocol.BackgroundHost) (protocol.BackgroundResult, error) {
				expectedAttempt = protocol.ExecutionFromContext(ctx).AttemptID
				end := protocol.StepEvent{Action: protocol.StepActionSubAgentEnd, SubAgentStatus: tc.status, SubAgentAttemptID: expectedAttempt, SubAgentAttemptSeq: 2, Summary: &protocol.RunSummary{StepCount: 7, StopReason: "worker-result"}}
				if tc.reportAfterCancel {
					close(reported)
					<-ctx.Done()
					h.Step(end)
					return protocol.BackgroundResult{Text: "report"}, ctx.Err()
				}
				h.Step(end)
				close(reported)
				select {
				case <-release:
				case <-ctx.Done():
					return protocol.BackgroundResult{Text: "report"}, ctx.Err()
				}
				if tc.fail {
					return protocol.BackgroundResult{Text: "report"}, errors.New("execution failed")
				}
				return protocol.BackgroundResult{Text: "report"}, nil
			}})
			if err != nil {
				t.Fatal(err)
			}
			testsupport.Await(t, reported)
			if n := count.Load(); n != 0 {
				t.Errorf("published %d terminal events before worker returned", n)
			}
			task := waitBackgroundStatus(t, rt, "task", "running")
			if task.Status != "running" {
				t.Error("worker outcome prematurely changed lifecycle")
			}
			if tc.cancel {
				if err := rt.CancelBackgroundTask(t.Context(), "session", "task"); err != nil {
					t.Fatal(err)
				}
			} else {
				close(release)
			}
			select {
			case end := <-ends:
				if end.Status != tc.want || end.AttemptID != expectedAttempt || end.AttemptSeq != 2 || end.Summary.StepCount != 7 || end.Summary.StopReason != "worker-result" {
					t.Errorf("lost final status, identity or summary: %+v", end)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("missing final event")
			}
			waitBackgroundStatus(t, rt, "task", tc.want)
			testutil.Cleanup(t, rt.Close)
			snapshot, ok := rt.LookupRun("task_task")
			if !ok || len(snapshot.SubAgents) != 1 || snapshot.SubAgents[0].Active || snapshot.SubAgents[0].AttemptID != expectedAttempt || snapshot.SubAgents[0].Status != tc.want {
				t.Fatalf("task history did not settle the accepted work: %+v", snapshot.SubAgents)
			}
			for range 2 {
				runs := rt.Runs(10)
				if len(runs) != 1 {
					var ids []core.RunID
					for _, run := range runs {
						ids = append(ids, run.ID)
					}
					t.Fatalf("one background execution counted as %d runs: %v", len(runs), ids)
				}
			}
			restored := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
			defer testutil.Cleanup(t, restored.Close)
			if err := restored.EnableEventRecording(journals); err != nil {
				t.Fatal(err)
			}
			archive, ok := restored.CurrentRun()
			if !ok || archive.Status != snapshot.Status || archive.FinishedAt == nil || archive.SessionID != "session" || len(archive.SubAgents) != 1 || archive.SubAgents[0].Status != tc.want {
				t.Fatalf("reopened task run: %+v", archive)
			}
			if n := count.Load(); n != 1 {
				t.Errorf("terminal count=%d, want 1", n)
			}
		})
	}
}
