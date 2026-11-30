package core

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"nekocode/bot/checkpoint"
	"nekocode/bot/contextmgr"
	"nekocode/bot/session"
	"nekocode/mode"
	"nekocode/util/filelock"
	"nekocode/util/fs"
)

func TestSessionCommandsAndTargetedWritesRespectForegroundOwner(t *testing.T) {
	t.Chdir(t.TempDir())
	first := newPersistTestBot(t)
	first.ctxMgr.Add("user", "initial history", "user")
	if err := first.saveSession(); err != nil {
		t.Fatal(err)
	}
	id := first.CurrentSessionID()
	reader, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	_, release, err := first.BeginSubmission(t.Context(), "perform work")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := reader.ResumeSession(id); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"/help", "/context", "/mode", "/goal", "/sessions", "/sessions " + id, "/worktree list", "/model", "/workspace"} {
		if _, err := reader.ExecuteCommand(t.Context(), cmd, nil); err != nil {
			t.Fatalf("query %s: %v", cmd, err)
		}
	}
	for _, cmd := range []string{"/mode plan", "/compact", "/rewind 1", "/worktree apply task", "/goal pause", "/fork", "$check review"} {
		if _, err := reader.ExecuteCommand(t.Context(), cmd, nil); !errors.Is(err, session.ErrForegroundBusy) {
			t.Fatalf("%s while running: %v", cmd, err)
		}
	}
	if err := reader.SetInteractionMode(mode.Plan); !errors.Is(err, session.ErrForegroundBusy) {
		t.Fatalf("set mode while running: %v", err)
	}
	if _, err := reader.Rewind(t.Context(), "1"); !errors.Is(err, session.ErrForegroundBusy) {
		t.Fatalf("rewind while running: %v", err)
	}
	if _, err := reader.ForkSession(t.Context()); !errors.Is(err, session.ErrForegroundBusy) {
		t.Fatalf("fork while running: %v", err)
	}
	if reader.InteractionMode() != mode.Standard {
		t.Fatal("rejected command changed the reader's mode")
	}
	// Navigating away is allowed. Mutating the other window's ID still has
	// to acquire the other window's lease, even with a different active ID.
	if _, err := reader.NewSession(); err != nil {
		t.Fatal(err)
	}
	if err := reader.RenameSession(id, "changed"); !errors.Is(err, session.ErrForegroundBusy) {
		t.Fatalf("rename inactive target: %v", err)
	}
	if err := reader.DeleteSession(id); !errors.Is(err, session.ErrForegroundBusy) {
		t.Fatalf("delete inactive target: %v", err)
	}
	if err := reader.ResumeSession(id); err != nil {
		t.Fatal(err)
	}
	first.ctxMgr.Add("assistant", "finished")
	if err := first.saveSession(); err != nil {
		t.Fatalf("reader invalidated foreground save: %v", err)
	}
	release()
	if _, err := reader.ExecuteCommand(t.Context(), "/compact", nil); !errors.Is(err, session.ErrSessionConflict) {
		t.Fatalf("stale reader admitted: %v", err)
	}
	if err := reader.ResumeSession(id); err != nil {
		t.Fatal(err)
	}
	if err := reader.SetInteractionMode(mode.Plan); err != nil {
		t.Fatalf("reloaded reader cannot write: %v", err)
	}
}

func TestBusyReaderDefersRewindRecoveryUntilItCanWrite(t *testing.T) {
	writer, cwd, root, rewind := sessionWithPendingRewind(t)
	id := writer.CurrentID()
	release, err := writer.BeginForeground(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	reader := &Bot{cwd: cwd, sess: session.New(cwd), checkpoints: checkpoint.New(root), ctxMgr: contextmgr.New(contextmgr.Config{})}
	if err := reader.ResumeSession(id); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.Checkpoints(); err != nil {
		t.Fatal(err)
	}
	if reader.hasRewindEvent(rewind.RewindID) || len(reader.checkpoints.Recovered(id)) != 0 {
		t.Fatal("opening or querying a busy session recovered its rewind")
	}
	release()
	if err := reader.SetInteractionMode(mode.Plan); err != nil {
		t.Fatal(err)
	}
	if !reader.hasRewindEvent(rewind.RewindID) || len(reader.checkpoints.Recovered(id)) != 0 {
		t.Fatal("the next admitted writer did not persist and acknowledge the rewind")
	}
}

func TestResumeDefersCheckpointRecoveryUntilWorkspaceIsAvailable(t *testing.T) {
	for _, late := range []bool{false, true} {
		name := "pending-at-open"
		if late {
			name = "appeared-after-open"
		}
		t.Run(name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			b := newPersistTestBot(t)
			b.ctxMgr.Add("user", "earlier conversation", "user")
			if err := b.saveSession(); err != nil {
				t.Fatal(err)
			}
			id := b.CurrentSessionID()
			if _, err := b.NewSession(); err != nil {
				t.Fatal(err)
			}
			if late {
				if err := b.ResumeSession(id); err != nil {
					t.Fatal(err)
				}
			}
			stage := filepath.Join(fs.NekocodeDataDir("checkpoints"), id, ".rewind-test")
			if err := os.MkdirAll(stage, 0700); err != nil {
				t.Fatal(err)
			}
			lease, err := filelock.WorkspaceWriter(b.BackgroundStatePath("other"), b.cwd)
			if err != nil {
				t.Fatal(err)
			}
			defer lease.Close()
			if !late {
				if err = b.ResumeSession(id); err != nil {
					t.Fatal(err)
				}
			}
			if _, err = os.Stat(stage); err != nil {
				t.Fatalf("session browse ran recovery: %v", err)
			}
			if _, release, err := b.BeginSubmission(t.Context(), "new input"); !errors.Is(err, filelock.ErrWorkspaceBusy) {
				if release != nil {
					release()
				}
				t.Fatalf("writing during recovery: %v", err)
			}
			if _, err := b.Run(t.Context(), "new checkpoint", nil, nil); !errors.Is(err, filelock.ErrWorkspaceBusy) {
				t.Fatalf("foreground run began a checkpoint while recovery was blocked: %v", err)
			}
			// A turn that owns the workspace must be able to finish the deferred
			// recovery without trying to lock itself out.
			_, release, err := b.BeginSubmission(lease.Context(t.Context()), "new input")
			if err != nil {
				t.Fatal(err)
			}
			release()
			if _, err = os.Stat(stage); !os.IsNotExist(err) {
				t.Fatalf("pending recovery did not finish: %v", err)
			}
		})
	}
}
