package session

import (
	"errors"
	"os"
	"strings"
	"testing"

	"nekocode/agent/contextmgr"
	"nekocode/internal/filelock"
	"nekocode/internal/testutil"
	"nekocode/provider/types"
)

func TestParentDeletionSerializesWithSubagentStartupAndLifetime(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := New(t.TempDir())
	s := m.Current()
	if err := m.Save(s); err != nil {
		t.Fatal(err)
	}
	worker, err := OpenSubagent(s.ID, "worker", s.CWD, false)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, worker.Close)
	if err = worker.BeginBackground("run-1", "reader", "Review chapter one", nil); err != nil {
		t.Fatal(err)
	}
	if err = worker.Checkpoint(contextmgr.ManagerSnapshot{}, "running", ""); err != nil {
		t.Fatal(err)
	}
	if err = m.Delete(s.ID); !errors.Is(err, filelock.ErrSessionActive) {
		t.Fatalf("deletion while worker owns parent: %v", err)
	}
	if err = worker.Checkpoint(contextmgr.ManagerSnapshot{}, "completed", "Finished"); err != nil {
		t.Fatal(err)
	}
	if err = worker.Close(); err != nil {
		t.Fatal(err)
	}
	deleting, err := BeginDeletion(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = OpenSubagent(s.ID, "late", s.CWD, false); !errors.Is(err, filelock.ErrSessionActive) {
		t.Fatalf("startup during delete: %v", err)
	}
	if err = deleting.Remove(); err != nil {
		t.Fatal(err)
	}
	if err = deleting.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = OpenSubagent(s.ID, "late", s.CWD, false); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("startup recreated deleted parent: %v", err)
	}
}

func TestDeleteDifferentCaseKeepsExistingSessionUsable(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := New(t.TempDir())
	s := m.Current()
	s.ID = "MixedCaseSession"
	s.Messages = []types.Message{{Role: "user", Content: "first turn"}}
	if err := m.Save(s); err != nil {
		t.Fatal(err)
	}
	alias := strings.ToLower(s.ID)
	if err := m.Delete(alias); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if _, err := m.Load(s.ID); err != nil {
		t.Fatal(err)
	}
	worker, err := OpenSubagent(s.ID, "worker", s.CWD, false)
	if err != nil {
		t.Fatalf("live session no longer accepts workers: %v", err)
	}
	testutil.Cleanup(t, worker.Close)
}

func TestClearingLastGoalKeepsDelegatedTaskAndParentIdentity(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	manager := New(t.TempDir())
	parent := manager.Current()
	parent.Goal = &Goal{Objective: "Review the new chapter", Status: "active"}
	if err := manager.SavePreservingDraft(parent); err != nil {
		t.Fatal(err)
	}
	worker, err := OpenSubagent(parent.ID, "editor", parent.CWD, false)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, worker.Close)
	if err := worker.BeginBackground("run-1", "reader", "Review chapter one", nil); err != nil {
		t.Fatal(err)
	}
	if err := worker.Checkpoint(contextmgr.ManagerSnapshot{}, "running", ""); err != nil {
		t.Fatal(err)
	}
	parent.Goal = nil
	if err := manager.SavePreservingDraft(parent); err != nil {
		t.Fatal(err)
	}
	if manager.CurrentID() != parent.ID || len(manager.List()) != 0 {
		t.Fatal("cleared goal did not return to an unlisted draft")
	}
	if _, err := ReadSubagentMetadata(parent.ID, "editor"); err != nil {
		t.Fatalf("clearing an empty conversation erased its live worker: %v", err)
	}
	if err := worker.Checkpoint(contextmgr.ManagerSnapshot{}, "completed", "Reviewed"); err != nil {
		t.Fatal(err)
	}
	parent.Messages = []types.Message{{Role: "user", Content: "continue"}}
	if err := manager.SavePreservingDraft(parent); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Load(parent.ID); err != nil {
		t.Fatal(err)
	}
}
