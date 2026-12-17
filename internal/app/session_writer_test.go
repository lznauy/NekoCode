package app

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"nekocode/agent/contextmgr"
	"nekocode/agent/mode"
	"nekocode/internal/filelock"
	"nekocode/internal/fs"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/session"
	"nekocode/session/checkpoint"
)

func TestSessionCommandsAndTargetedWritesRespectForegroundOwner(t *testing.T) {
	t.Chdir(t.TempDir())
	first := newPersistTestBot(t)
	first.sessions.ctxMgr.Add("user", "initial history", "user")
	if err := first.saveSession(); err != nil {
		t.Fatal(err)
	}
	id := first.CurrentSessionID()
	reader, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, reader.Close)
	_, release, err := first.BeginSubmission(t.Context(), "perform work")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := reader.ResumeSession(id); err != nil {
		t.Fatal(err)
	}
	if _, releaseQuery, err := reader.BeginSubmission(t.Context(), "/help"); err != nil || releaseQuery != nil {
		t.Fatalf("read-only command requested a writer or cleanup: %v", err)
	}
	for _, cmd := range []string{"/help", "/context", "/mode", "/goal", "/sessions", "/sessions " + id, "/worktree list", "/model", "/workspace"} {
		if _, err := reader.ExecuteCommand(t.Context(), cmd, nil); err != nil {
			t.Fatalf("query %s: %v", cmd, err)
		}
	}
	for _, cmd := range []string{"/mode plan", "/model deepseek/alt", "/effort high", "/compact", "/rewind 1", "/worktree apply task", "/goal pause", "/fork", "$check review"} {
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
	first.sessions.ctxMgr.Add("assistant", "finished")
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

func TestWriterCannotRestoreCheckpointsAfterSessionSwitch(t *testing.T) {
	t.Chdir(t.TempDir())
	b := newPersistTestBot(t)
	previous := b.CurrentSessionID()
	ctx, release, err := b.sessions.store.BeginWrite(t.Context(), previous)
	testutil.Check(t, err)
	defer release()
	current, err := b.NewSession()
	testutil.Check(t, err)
	b.sessions.mu.Lock()
	defer b.sessions.mu.Unlock()
	if err := b.restoreWriterCheckpoints(ctx, previous); !errors.Is(err, session.ErrSessionConflict) {
		t.Fatalf("stale writer admitted after switching sessions: %v", err)
	}
	if b.sessions.store.CurrentID() != current.ID {
		t.Fatal("stale writer replaced the selected session")
	}
}

func TestRejectedCommandsDoNotPublishPendingHistory(t *testing.T) {
	for _, input := range []string{"/mode invalid", "/mode plan extra", "/model missing", "/effort invalid", "/index invalid", "/rewind 1 2", "/workspace invalid", "/worktree apply", "/worktree apply example extra", "/worktree apply missing"} {
		t.Run(input[1:], func(t *testing.T) {
			b := newPersistTestBot(t)
			b.sessions.ctxMgr.Add("user", "pending conversation")
			result, err := b.ExecuteCommand(t.Context(), input, nil)
			if err != nil || result.Action != protocol.CommandHandled || result.Output == "" {
				t.Fatalf("%s: %+v, %v", input, result, err)
			}
			if b.InteractionMode() != mode.Standard || len(b.ListSessions()) != 0 {
				t.Fatalf("%s published a rejected mode or unsaved history", input)
			}
		})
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
	reader := &Bot{cwd: cwd, sessions: sessionState{ctxMgr: contextmgr.New(contextmgr.Config{}), store: session.New(cwd), checkpoints: checkpoint.New(root)}}
	if err := reader.ResumeSession(id); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.Checkpoints(); err != nil {
		t.Fatal(err)
	}
	if hasRewindEvent(t, reader, rewind.RewindID) || len(reader.sessions.checkpoints.Recovered(id)) != 0 {
		t.Fatal("opening or querying a busy session recovered its rewind")
	}
	release()
	if err := reader.SetInteractionMode(mode.Plan); err != nil {
		t.Fatal(err)
	}
	if !hasRewindEvent(t, reader, rewind.RewindID) || len(reader.sessions.checkpoints.Recovered(id)) != 0 {
		t.Fatal("the next admitted writer did not persist and acknowledge the rewind")
	}
}

func TestEmptyRecoveryJournalNeedsNoWorkspaceReservation(t *testing.T) {
	for _, late := range []bool{false, true} {
		name := "pending-at-open"
		if late {
			name = "appeared-after-open"
		}
		t.Run(name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			b := newPersistTestBot(t)
			b.sessions.ctxMgr.Add("user", "earlier conversation", "user")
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
			_, release, err := b.BeginSubmission(t.Context(), "new input")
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
