package foreground

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"nekocode/mode"
	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/testsupport"
	"nekocode/util/attachment"
	"nekocode/util/filelock"
)

type preparationRunner struct {
	api.Runner
	before func() error
}

func (r preparationRunner) BeginSubmission(ctx context.Context, _ string) (context.Context, func(), error) {
	if err := r.before(); err != nil {
		return ctx, nil, err
	}
	return ctx, func() {}, nil
}

func TestRejectedSubmissionReleasesWorkspaceBeforeRunFailed(t *testing.T) {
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
		if err := otherWriter(); !errors.Is(err, filelock.ErrWorkspaceBusy) {
			t.Errorf("workspace admission did not hold the writer: %v", err)
		}
		return protocol.ErrSessionWriteConflict
	}}, services)
	defer rt.Close()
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
			defer rt.Close()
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
			images := []core.ImageAttachment{{Label: "image", Path: path, Release: func() { released.Store(true); _ = os.Remove(path) }}}
			if outcome == "failed" {
				images = append(images, core.ImageAttachment{Label: "invalid", Path: t.TempDir()})
			}
			preparing.Store(true)
			second, err := rt.StartRun(t.Context(), core.Input{Source: core.SourceRef{Kind: "gui", ID: "client"}, Text: "new image draft", Images: images})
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
