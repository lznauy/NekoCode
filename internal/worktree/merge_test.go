package worktree

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRepeatedContextCannotMovePatchToAnotherSection(t *testing.T) {
	ctx := t.Context()
	root := fixture(t)
	path := filepath.Join(root, "same.txt")
	section := "port=1000\nmode=proxy\nretries=3\ntimeout=10\ntls=on\ncache=off\nlog=info\n"
	base := "[serverA]\n" + section + "[serverB]\n" + section
	put(t, path, base)
	rawGit(t, root, "commit", "-am", "repeated context")
	task := openTask(t, ctx, root, "task")
	put(t, filepath.Join(task.Info.Path, "same.txt"), strings.Replace(base, "timeout=10", "timeout=20", 1))
	patch, err := task.Diff(ctx)
	if err != nil {
		t.Fatal(err)
	}
	parent := strings.Replace(base, "timeout=10", "timeout=15", 1)
	put(t, path, parent)
	// Git can apply the hunk eight lines later. Both verify and apply must
	// reject that result even though the exact reviewed patch is unchanged.
	if status, err := task.Verify(ctx); err != nil || status.Forward || status.Reverse {
		t.Fatalf("ambiguous verification: %+v %v", status, err)
	}
	cp := new(recordingApplyCheckpoint)
	if changed, err := task.ApplyReviewed(ctx, cp, PatchID(patch)); changed || !errors.Is(err, ErrApplyCheck) || cp.begin != 0 {
		t.Fatalf("unexpected apply: %v %v, checkpoint %d", changed, err, cp.begin)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != parent {
		t.Fatalf("parent changed: %q %v", got, err)
	}
	// An external write during checkpoint capture must not reintroduce the offset.
	put(t, path, base)
	cp.capture = func(path string) error { return os.WriteFile(path, []byte(parent), 0600) }
	if changed, err := task.Apply(ctx, cp); changed || err == nil || len(cp.finalized) != 1 {
		t.Fatalf("late write: %t %v %+v", changed, err, cp)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != parent {
		t.Fatalf("late edit lost: %q %v", got, err)
	}
}

func TestThreeWayMergeUsesSnapshotAndPreservesParentIndex(t *testing.T) {
	ctx := t.Context()
	root := fixture(t)
	path := filepath.Join(root, "same.txt")
	put(t, path, "staged only\n")
	rawGit(t, root, "add", "same.txt")
	staged := rawGit(t, root, "ls-files", "--stage")
	base := "local\nfirst\nspacer\nsecond\nend\n"
	put(t, path, base)
	task, err := Acquire("session", "merge")
	if err != nil {
		t.Fatal(err)
	}
	defer task.Close()
	info, err := task.OpenSnapshot(ctx, root, "merge")
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(info.Path, "same.txt"), strings.Replace(base, "second", "worker", 1))
	put(t, path, strings.Replace(base, "first", "parent", 1))
	// A nearby parent edit invalidates patch context, but the two edits
	// are separated by an unchanged line in the common snapshot.
	if status, err := task.Verify(ctx); err != nil || !status.Forward || status.Reverse {
		t.Fatalf("before: %+v %v", status, err)
	}
	patch, err := task.Diff(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cp := new(recordingApplyCheckpoint)
	if changed, err := task.ApplyReviewed(ctx, cp, PatchID(patch)); err != nil || !changed {
		t.Fatalf("apply: %v %v", changed, err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "local\nparent\nspacer\nworker\nend\n" {
		t.Fatalf("merged: %q %v", got, err)
	}
	if got := rawGit(t, root, "ls-files", "--stage"); got != staged {
		t.Fatal("parent staging changed")
	}
	if s, err := task.Verify(ctx); err != nil || s.Forward || !s.Reverse {
		t.Fatalf("after: %+v %v", s, err)
	}
	if task.Info.AppliedPatchID != PatchID(patch) {
		t.Fatal("lost review digest")
	}
}

func TestPartialIntegrationKeepsRenamesTogether(t *testing.T) {
	ctx := t.Context()
	root := fixture(t)
	task := openTask(t, ctx, root, "move")
	if err := os.Rename(filepath.Join(task.Info.Path, "same.txt"), filepath.Join(task.Info.Path, "moved")); err != nil {
		t.Fatal(err)
	}
	newName := "new file\twith\nnewline"
	binary := "\x00binary\xff"
	put(t, filepath.Join(task.Info.Path, newName), binary)
	put(t, filepath.Join(root, "same.txt"), "external edit\n")
	patch, err := task.Diff(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cp := new(recordingApplyCheckpoint)
	if changed, err := task.ApplyReviewed(ctx, cp, PatchID(patch)); changed || !errors.Is(err, ErrApplyCheck) || cp.begin != 0 {
		t.Fatalf("whole patch: %t %v", changed, err)
	}
	if _, err := os.Stat(filepath.Join(root, newName)); !os.IsNotExist(err) {
		t.Fatalf("unexpected partial write: %v", err)
	}
	changed, err := task.ApplyReviewedFiles(ctx, cp, PatchID(patch))
	if !changed || !errors.Is(err, ErrApplyCheck) || !strings.Contains(err.Error(), "same.txt") || !strings.Contains(err.Error(), "moved") {
		t.Fatalf("partial: %t %v", changed, err)
	}
	if got, e := os.ReadFile(filepath.Join(root, "same.txt")); e != nil || string(got) != "external edit\n" {
		t.Fatalf("source: %q %v", got, e)
	}
	if _, e := os.Stat(filepath.Join(root, "moved")); !os.IsNotExist(e) {
		t.Fatalf("rename destination was created: %v", e)
	}
	if got, e := os.ReadFile(filepath.Join(root, newName)); e != nil || string(got) != binary {
		t.Fatalf("binary: %q %v", got, e)
	}
	if len(cp.captured) != 1 || cp.captured[0] != filepath.Join(root, newName) || len(cp.finalized) != 1 {
		t.Fatalf("checkpoint: %+v", cp)
	}
	if task.Info.Changes.State != "changed" || task.Info.AppliedPatchID == "" || task.Info.AppliedPatchID == PatchID(patch) {
		t.Fatalf("misleading apply record: %+v", task.Info)
	}
}
