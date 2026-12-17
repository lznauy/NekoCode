package foreground

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"nekocode/agent/mode"
	"nekocode/internal/attachment"
	"nekocode/internal/filelock"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/coordination"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/runstore"
	"nekocode/runtime/internal/testsupport"
)

type preparationRunner struct {
	api.Runner
	before  func() error
	release func()
}

func (r preparationRunner) BeginSubmission(ctx context.Context, _ string) (context.Context, func(), error) {
	if err := r.before(); err != nil {
		return ctx, nil, err
	}
	return ctx, r.release, nil
}

func TestSubmissionAdmittedOnceWithoutCleanup(t *testing.T) {
	for _, kind := range []string{"interactive", "goal", "coordinator"} {
		t.Run(kind, func(t *testing.T) {
			var starts, executions atomic.Int32
			rt := New(preparationRunner{
				before: func() error { starts.Add(1); return nil },
				Runner: api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) {
					executions.Add(1)
					return "done", nil
				}),
			}, testsupport.Services(t.TempDir()))
			defer testutil.Cleanup(t, rt.Close)
			ctx := t.Context()
			var admission *coordination.Admission
			switch kind {
			case "goal":
				ctx = protocol.WithGoalContinuation(ctx)
			case "coordinator":
				admission = &coordination.Admission{SessionID: "session", Claim: func() error {
					if starts.Load() != 1 {
						t.Error("coordinator claimed input before submission")
					}
					return nil
				}}
			}
			turn, err := rt.startCurrentRun(ctx, core.Input{Text: "work"}, nil, admission)
			id := turn.id
			if err != nil {
				t.Fatal(err)
			}
			if err := rt.WaitRun(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			if starts.Load() != 1 || executions.Load() != 1 {
				t.Fatalf("submissions=%d executions=%d", starts.Load(), executions.Load())
			}
		})
	}
}

func TestSubmissionReleasedOnceBeforePublication(t *testing.T) {
	for _, outcome := range []string{"completed", "claim rejected", "runner panicked", "cleanup panicked"} {
		t.Run(outcome, func(t *testing.T) {
			var releases, events atomic.Int32
			rt := New(preparationRunner{
				before: func() error { return nil },
				release: func() {
					releases.Add(1)
					if outcome == "cleanup panicked" {
						panic("cleanup")
					}
				},
				Runner: api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) {
					if releases.Load() != 0 {
						t.Error("writer released before execution")
					}
					if outcome == "runner panicked" {
						panic("runner")
					}
					return "done", nil
				}),
			}, testsupport.Services(t.TempDir()))
			defer testutil.Cleanup(t, rt.Close)
			rt.events.AddOrderedObserver(func(event core.Event) {
				if event.Type != core.EventRunDone && event.Type != core.EventRunFailed {
					return
				}
				events.Add(1)
				if releases.Load() != 1 || (event.Type == core.EventRunDone) != (outcome == "completed") {
					t.Errorf("event %s after %d releases", event.Type, releases.Load())
				}
			})
			turn, err := rt.startCurrentRun(t.Context(), core.Input{Text: "automatic turn"}, nil, &coordination.Admission{SessionID: "session", Claim: func() error {
				if outcome == "claim rejected" {
					return errors.New("already claimed")
				}
				return nil
			}})
			id := turn.id
			if outcome == "claim rejected" {
				if err == nil || id != "" || events.Load() != 0 || releases.Load() != 1 {
					t.Fatalf("rejected claim id=%q err=%v releases=%d events=%d", id, err, releases.Load(), events.Load())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := rt.WaitRun(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			if releases.Load() != 1 || events.Load() != 1 {
				t.Fatalf("releases=%d events=%d", releases.Load(), events.Load())
			}
		})
	}
}

func TestRejectedSubmissionNeverReservesWorkspace(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	project := t.TempDir()
	services.Tools.WorkspaceRoot = func() string { return project }
	services.Modes.Current = func() mode.ID { return mode.Standard }
	otherWriter := func() error {
		writer, err := filelock.WorkspaceWriter(services.Sessions.BackgroundStatePath("other"), project)
		if err == nil {
			writer.Close()
		}
		return err
	}
	rt := New(preparationRunner{before: func() error {
		if err := otherWriter(); err != nil {
			t.Errorf("workspace reserved during submission: %v", err)
		}
		return protocol.ErrSessionWriteConflict
	}}, services)
	defer testutil.Cleanup(t, rt.Close)
	var failed atomic.Bool
	rt.events.AddObserver(func(ev core.Event) {
		if ev.Type == core.EventRunFailed {
			failed.Store(true)
			if err := otherWriter(); err != nil {
				t.Errorf("workspace still locked when failure was published: %v", err)
			}
		}
	})
	id, err := rt.StartRun(t.Context(), core.Input{Text: "stale turn"})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.WaitRun(t.Context(), id); err != nil || !failed.Load() {
		t.Fatalf("missing failed run: %v", err)
	}
}

func TestCurrentRunExistsThroughoutAttachmentPreparation(t *testing.T) {
	for _, outcome := range []string{"completed", "failed", "cancelled"} {
		t.Run(outcome, func(t *testing.T) {
			var started atomic.Int32
			entered, release := make(chan struct{}), make(chan struct{})
			var releaseOnce sync.Once
			services := api.ServiceGroups{}
			services.Models.ImageAttachmentsEnabled = func() bool { return true }
			services.Sessions.ListSessions = func() []api.SessionMeta { return nil }
			services.Sessions.SessionMessages = func() []api.DisplayMessage { return nil }
			services.Sessions.CurrentSessionID = func() string { return "session" }
			t.Setenv("HOME", t.TempDir())
			var encoded bytes.Buffer
			if err := png.Encode(&encoded, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "source.png")
			if err := os.WriteFile(path, encoded.Bytes(), 0600); err != nil {
				t.Fatal(err)
			}

			var preparing atomic.Bool
			rt := New(preparationRunner{Runner: api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "done", nil }), before: func() error {
				if preparing.Load() {
					close(entered)
					<-release
				}
				return nil
			}}, services)
			defer testutil.Cleanup(t, rt.Close)
			defer releaseOnce.Do(func() { close(release) })
			rt.events.AddOrderedObserver(func(e core.Event) {
				if e.Type == core.EventRunStarted {
					started.Add(1)
				}
			})
			first, err := rt.StartRun(t.Context(), core.Input{Text: "first"})
			if err != nil {
				t.Fatal(err)
			}
			if err := rt.WaitRun(t.Context(), first); err != nil {
				t.Fatal(err)
			}
			var released atomic.Bool
			text := "new image draft [Image #1]"
			images := []core.ImageAttachment{{Label: "[Image #1]", Path: path, Release: func() { released.Store(true); _ = os.Remove(path) }}}
			if outcome == "failed" {
				text += " [Image #2]"
				images = append(images, core.ImageAttachment{Label: "[Image #2]", Path: t.TempDir()})
			}
			preparing.Store(true)
			second, err := rt.StartRun(t.Context(), core.Input{Source: core.SourceRef{Kind: "gui", ID: "client"}, Text: text, Images: images})
			if err != nil {
				t.Fatal(err)
			}
			testsupport.Await(t, entered)
			current, ok := rt.CurrentRun()
			if !ok || current.ID != second || current.Status != core.RunRunning || current.Source.Kind != "gui" || current.Source.ID != "client" {
				t.Errorf("missing or wrong preparing run: %+v %v", current, ok)
			}
			if snapshot, ok := rt.LookupRun(second); !ok || snapshot.EventCount != 0 || snapshot.Input != "" || snapshot.StartedAt.IsZero() {
				t.Errorf("preparation snapshot fabricated acceptance or missing: %+v %v", snapshot, ok)
			}
			if started.Load() != 1 {
				t.Error("published run_started before attachment preparation finished")
			}
			if outcome == "cancelled" {
				if err := rt.CancelRun(t.Context(), second); err != nil {
					t.Fatal(err)
				}
			}
			releaseOnce.Do(func() { close(release) })
			if err := rt.WaitRun(t.Context(), second); err != nil {
				t.Fatal(err)
			}
			final, ok := rt.CurrentRun()
			want := core.RunDone
			if outcome == "failed" {
				want = core.RunFailed
			}
			if outcome == "cancelled" {
				want = core.RunCancelled
			}
			if !ok || final.ID != second || final.Status != want {
				t.Errorf("wrong settled run: %+v %v", final, ok)
			}
			if released.Load() != final.InputAccepted {
				t.Fatalf("source released=%v, input accepted=%v", released.Load(), final.InputAccepted)
			}
			dir, _ := attachment.ImageDir("session")
			files, err := os.ReadDir(dir)
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if final.InputAccepted && len(files) != 1 || !final.InputAccepted && len(files) != 0 {
				t.Fatalf("unexpected attachment files: %v", files)
			}

		})
	}
}

func TestCoordinatorSettlementSurvivesHistoryEviction(t *testing.T) {
	const id core.RunID = "queued-123"
	claimed := 0
	rt := New(api.RunnerFunc(func(ctx context.Context, _ string, _ api.RunHost) (string, error) {
		if protocol.ExecutionFromContext(ctx).RunID != string(id) {
			t.Error("queued ID lost on admission")
		}
		return "done", nil
	}), testsupport.Services(t.TempDir()))
	defer testutil.Cleanup(t, rt.Close)
	rt.events.AddOrderedObserver(func(ev core.Event) {
		if ev.RunID != id || ev.Type != core.EventRunDone {
			return
		}
		// Fill the bounded view between terminal publication and cleanup.
		for n := range runstore.DefaultLimit + 1 {
			rt.runs.Record(core.Event{RunID: core.RunID(fmt.Sprintf("newer_%d", n)), Type: core.EventRunDone, Time: ev.Time})
		}
	})
	admission := coordination.Admission{SessionID: "session", QueuedID: id}
	if outcome, err := rt.runCoordinator(t.Context(), t.Context(), core.Input{Text: "unclaimed"}, admission); err == nil || outcome != coordination.Rejected {
		t.Fatalf("unclaimed demand admitted: result=%v err=%v", outcome, err)
	}
	admission.Claim = func() error { claimed++; return nil }
	outcome, err := rt.runCoordinator(t.Context(), t.Context(), core.Input{Text: "work"}, admission)
	if _, ok := rt.LookupRun(id); ok {
		t.Fatal("fixture failed to evict completed run")
	}
	if err != nil || outcome != coordination.Completed || claimed != 1 {
		t.Fatalf("settlement depended on history: result=%v err=%v claims=%d", outcome, err, claimed)
	}
}
