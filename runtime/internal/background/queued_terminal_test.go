package background

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"nekocode/agent/mode"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/runtime/api"
	backgroundstate "nekocode/runtime/internal/background/state"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/testsupport"
)

func TestQueuedCancellationPublishesTerminalAndPreservesOldAttempt(t *testing.T) {
	for _, stopAll := range []bool{false, true} {
		for _, resumed := range []bool{false, true} {
			t.Run(map[bool]string{false: "cancel", true: "stop_all"}[stopAll]+map[bool]string{false: "_new", true: "_resume"}[resumed], func(t *testing.T) {
				services := testsupport.Services(t.TempDir())
				// Keep the coordinator from consuming the cancelled receipt.
				services.Modes.Current = func() mode.ID { return mode.Standard }
				services.Sessions.Subagents = func(string) ([]api.SubagentSummary, error) {
					if !resumed {
						return nil, nil
					}
					return []api.SubagentSummary{{ID: "queued", Recorded: true, Status: "completed", RunCount: 1, UpdatedAt: time.Unix(1, 0), LatestAttempt: &api.SubagentAttemptSummary{ID: "old", Seq: 1, Status: "completed"}}}, nil
				}
				rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
				defer testutil.Cleanup(t, rt.Close)
				rt.events.AddOrderedObserver(func(ev core.Event) {
					if ev.Type != core.EventSubAgentEnded {
						return
					}
					if !rt.background.host.Gate.TryLock() {
						t.Error("terminal event published under mutation lock")
					} else {
						rt.background.host.Gate.Unlock()
					}
					if !rt.background.mu.TryLock() {
						t.Error("terminal event published under background lock")
					} else {
						rt.background.mu.Unlock()
					}
				})
				rt.background.mu.Lock()
				rt.background.entries["queued"] = &backgroundEntry{Task: backgroundstate.Task{ResultVersion: 1, ID: "queued", SessionID: "session", Status: "queued", Prompt: "new accepted instruction", Title: "new title"}}
				rt.background.order = append(rt.background.order, "queued")
				rt.background.mu.Unlock()
				rt.background.host.PublishStep("", protocol.StepEvent{Action: protocol.StepActionSubAgentStart, SubAgentID: "queued", SubAgentStatus: "queued"}, "session")
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				events, err := rt.Events(ctx, core.EventFilter{SubAgentID: "queued", Types: []core.EventType{core.EventSubAgentEnded}})
				if err != nil {
					t.Fatal(err)
				}
				if stopAll {
					err = rt.StopBackgroundTasks(ctx, "session")
				} else {
					err = rt.CancelBackgroundTask(ctx, "session", "queued")
				}
				if err != nil {
					t.Fatal(err)
				}
				select {
				case ev := <-events:
					p := ev.Payload.(core.SubAgentPayload)
					if p.Status != "interrupted" || p.AttemptID != "" {
						t.Fatalf("wrong queued terminal: %+v", p)
					}
				case <-ctx.Done():
					t.Fatal("queued cancellation emitted no terminal event")
				}
				page, err := rt.Subagents(api.SubagentFilter{SessionID: "session", Limit: 10})
				if err != nil || len(page.Items) != 1 || page.Items[0].Status != "interrupted" {
					t.Fatalf("queued cancellation missing: %+v %v", page, err)
				}
				if resumed && (page.Items[0].LatestAttempt == nil || page.Items[0].LatestAttempt.ID != "old" || page.Items[0].LatestAttempt.Status != "completed") {
					t.Fatalf("cancelled admission altered old attempt: %+v", page.Items[0])
				}
				if page.Items[0].Prompt != "new accepted instruction" || page.Items[0].Title != "new title" {
					t.Fatalf("cancelled admission lost accepted prompt or title: %+v", page.Items[0])
				}
			})
		}
	}
}

func TestQueuedCancellationDoesNotFollowResubmission(t *testing.T) {
	task := backgroundstate.Task{ID: "same", SessionID: "session", Status: "queued"}
	original := &backgroundEntry{Task: task}
	replacement := &backgroundEntry{Task: task}
	b := &Service{entries: map[string]*backgroundEntry{task.ID: replacement}}
	if err := b.cancelQueued(t.Context(), task.ID, original); err == nil || replacement.Status != "queued" {
		t.Fatalf("stale cancellation reached replacement: status=%q err=%v", replacement.Status, err)
	}
}

func TestQueuedCancellationFollowsDispatchUntilSettlement(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	services.Modes.Current = func() mode.ID { return mode.Standard }
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer testutil.Cleanup(t, rt.Close)
	b := rt.background
	for _, settling := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		entry := &backgroundEntry{Task: backgroundstate.Task{ID: "task", SessionID: "session", Status: "queued"}}
		b.mu.Lock()
		b.entries[entry.ID] = entry
		// Dispatch wins the writer before the cancellation takes it.
		entry.Status, entry.cancel, entry.settling = "running", cancel, settling
		b.mu.Unlock()
		err := b.cancelQueued(t.Context(), "task", entry)
		cancelled := ctx.Err() != nil
		cancel()
		b.mu.Lock()
		delete(b.entries, "task")
		b.mu.Unlock()
		if err != nil || cancelled == settling {
			t.Fatalf("settling=%t cancelled=%t err=%v", settling, cancelled, err)
		}
	}
}

func TestStoppedTaskPublishesBeforeIDReuse(t *testing.T) {
	for _, stage := range []string{"queued", "running"} {
		t.Run(stage, func(t *testing.T) {
			b := manualScheduler(t)
			defer b.Close()
			work := protocol.BackgroundWork{ID: "same"}
			resume := func() error {
				_, err := b.Submit(t.Context(), work)
				return err
			}
			// A worker can finish before its first start callback. Its queued
			// receipt must be closed before another one with the same ID arrives.
			var events []string
			var attempted bool
			retry := func() { attempted = true; _ = resume() }
			b.host.PublishStep = func(_ core.RunID, step protocol.StepEvent, _ string) {
				if stage == "running" && step.Action == protocol.StepActionSubAgentEnd {
					retry()
				}
				events = append(events, step.SubAgentStatus)
			}
			first := work
			settle := make(chan struct{})
			if stage == "running" {
				first.Run = func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
					<-settle
					return protocol.BackgroundResult{}, nil
				}
			} else {
				first.Release = retry
			}
			if _, err := b.Submit(t.Context(), first); err != nil {
				t.Fatal(err)
			}
			if stage == "running" {
				if err := b.dispatch(); err != nil {
					t.Fatal(err)
				}
			}
			err := b.StopBackgroundTasks(t.Context(), "")
			close(settle)
			b.wg.Wait()
			if err != nil {
				t.Fatal(err)
			}
			if !attempted || !slices.Equal(events, []string{"queued", "interrupted"}) {
				t.Fatalf("old cancellation could close the new submission: %v", events)
			}
			if err := resume(); err != nil || !slices.Equal(events, []string{"queued", "interrupted", "queued"}) {
				t.Fatalf("ID unavailable after stop: events=%v error=%v", events, err)
			}
		})
	}
}

func TestDeleteDuringTerminalPublicationRequiresTombstone(t *testing.T) {
	b := manualScheduler(t)
	defer b.Close()
	work := protocol.BackgroundWork{ID: "task", Run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		return protocol.BackgroundResult{Text: "done"}, nil
	}}
	var deleted bool
	b.host.Storage.Delete = func(string, string) error { deleted = true; return nil }
	b.host.PublishStep = func(_ core.RunID, step protocol.StepEvent, _ string) {
		if step.Action != protocol.StepActionSubAgentEnd {
			return
		}
		// A reader already sees the terminal receipt. The worker still
		// holds its ID until this callback returns.
		if _, err := b.Submit(t.Context(), work); !errors.Is(err, protocol.ErrBackgroundResumeDeliveryPending) {
			t.Errorf("resume during terminal publication = %v", err)
		}
		if err := b.DeleteHistory(t.Context(), "", work.ID); err == nil || deleted {
			t.Error("released task name before terminal publication without a deletion marker")
		}
		b.host.Storage.Deleted = func(string, string) bool { return deleted }
		if err := b.DeleteHistory(t.Context(), "", work.ID); err != nil || !deleted {
			t.Errorf("committed result unavailable for deletion: %v", err)
		}
		if _, err := b.Submit(t.Context(), work); err == nil {
			t.Error("deleted task was admitted again")
		}
	}
	if _, err := b.Submit(t.Context(), work); err != nil {
		t.Fatal(err)
	}
	if err := b.dispatch(); err != nil {
		t.Fatal(err)
	}
	b.wg.Wait()
	if !deleted || b.entries[work.ID] != nil {
		t.Error("terminal event restored deleted history")
	}
}
