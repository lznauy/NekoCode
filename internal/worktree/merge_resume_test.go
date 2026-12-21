package worktree

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"nekocode/internal/testutil"
)

// Linked parent worktrees share Git objects and the apply lock, but have
// different working copies and indexes. Task IDs are local to each session.
func TestMergeLinkedParentsWithSameTaskID(t *testing.T) {
	ctx := t.Context()
	main := fixture(t)
	linked := filepath.Join(t.TempDir(), "linked checkout")
	rawGit(t, main, "worktree", "add", "--detach", linked, "HEAD")
	type job struct {
		root, session, index, digest string
		lease                        *Lease
		wrote                        bool
		err                          error
	}
	jobs := []job{{root: main, session: "first"}, {root: linked, session: "second"}}
	for i := range jobs {
		j := &jobs[i]
		put(t, filepath.Join(j.root, "same.txt"), "staged "+j.session+"\n")
		rawGit(t, j.root, "add", "same.txt")
		j.index = rawGit(t, j.root, "ls-files", "--stage")
		put(t, filepath.Join(j.root, "same.txt"), "draft "+j.session+"\n")
		lease, err := Acquire(j.session, "edit")
		testutil.Check(t, err)
		defer testutil.Cleanup(t, lease.Close)
		info, err := lease.OpenSnapshot(ctx, j.root, "edit")
		testutil.Check(t, err)
		put(t, filepath.Join(info.Path, "same.txt"), "result "+j.session+"\n")
		put(t, filepath.Join(info.Path, j.session), "local\n")
		patch, err := lease.Diff(ctx)
		testutil.Check(t, err)
		j.lease, j.digest = lease, PatchID(patch)
		if _, err := lease.LoadForReview(ctx, jobs[1-i].root, "edit"); err == nil {
			t.Fatal("review from another checkout was accepted")
		}
		_, err = lease.LoadForReview(ctx, j.root, "edit")
		testutil.Check(t, err)
	}
	if jobs[0].lease.Info.CommonDir != jobs[1].lease.Info.CommonDir {
		t.Fatal("expected both checkouts to use the same Git common directory")
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range jobs {
		wg.Go(func() {
			j := &jobs[i]
			<-start
			j.wrote, j.err = j.lease.ApplyReviewedFiles(ctx, nil, j.digest)
		})
	}
	close(start)
	wg.Wait()
	for i, j := range jobs {
		if !j.wrote || j.err != nil || rawGit(t, j.root, "ls-files", "--stage") != j.index {
			t.Fatalf("%s: applied=%v err=%v or index changed", j.session, j.wrote, j.err)
		}
		for name, want := range map[string]string{"same.txt": "result " + j.session + "\n", j.session: "local\n"} {
			if got, err := os.ReadFile(filepath.Join(j.root, name)); err != nil || string(got) != want {
				t.Fatalf("%s/%s: %q %v", j.session, name, got, err)
			}
		}
		if _, err := os.Lstat(filepath.Join(j.root, jobs[1-i].session)); !os.IsNotExist(err) {
			t.Fatalf("foreign file in %s: %v", j.session, err)
		}
	}
}

// Both the line numbers and the text around the reviewed edit can change
// while the parent is waiting for other tasks. Check the complete file.
func TestMergeAfterParentEdits(t *testing.T) {
	for _, tc := range []struct{ name, base, parent, task, want string }{
		{"insert-before", "a\nb\nc\n", "start\na\nb\nc\n", "a\nb\nC\n", "start\na\nb\nC\n"},
		{"delete-before", "a\nb\nc\n", "b\nc\n", "a\nb\nC\n", "b\nC\n"},
		{"insert-after", "a\nb\nc\n", "a\nb\nc\nend\n", "A\nb\nc\n", "A\nb\nc\nend\n"},
		{"no-final-newline", "a\nb\nc", "A\nb\nc", "a\nb\nC", "A\nb\nC"},
		{"multibyte", "东\n# 保留\n西\n", "上海\n# 保留\n西\n", "东\n# 保留\n成都\n", "上海\n# 保留\n成都\n"},
		{"same-edit-plus-new", "a\nb\nc\n", "A\nb\nc\n", "A\nb\nC\n", "A\nb\nC\n"},
		{"two-inserts", "a\nb\nc\n", "a\n1\nb\nc\n", "a\nb\n2\nc\n", "a\n1\nb\n2\nc\n"},
		{"two-deletes", "a\nb\nc\n", "b\nc\n", "a\nb\n", "b\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			root := fixture(t)
			path := filepath.Join(root, "same.txt")
			put(t, path, tc.base)
			rawGit(t, root, "commit", "-am", "base for merge")
			task := openTask(t, ctx, root, "editing")
			put(t, filepath.Join(task.Info.Path, "same.txt"), tc.task)
			patch, err := task.Diff(ctx)
			testutil.Check(t, err)
			put(t, path, tc.parent)
			rawGit(t, root, "add", "same.txt")
			index := rawGit(t, root, "ls-files", "--stage")
			if wrote, err := task.ApplyReviewedFiles(ctx, nil, PatchID(patch)); !wrote || err != nil {
				t.Fatalf("merge: %v %v", wrote, err)
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != tc.want {
				t.Fatalf("merged %q, want %q: %v", got, tc.want, err)
			}
			if got := rawGit(t, root, "ls-files", "--stage"); got != index {
				t.Fatal("overwrote staged parent edit")
			}
			if got, err := task.Diff(ctx); err != nil || !bytes.Equal(got, patch) {
				t.Fatalf("worker patch changed: %v", err)
			}
		})
	}
}

func TestMergeRetryAfterResume(t *testing.T) {
	for _, scenario := range []string{"cancel-before-write", "late-parent-edit", "worker-amends", "worker-withdraws", "finalize-error"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			root := fixture(t)
			parent := filepath.Join(root, "same.txt")
			first, err := Acquire("parent", "resume")
			testutil.Check(t, err)
			info, err := first.OpenSnapshot(ctx, root, "resume")
			testutil.Check(t, err)
			worker := filepath.Join(info.Path, "same.txt")
			put(t, worker, "v1\n")
			patch, err := first.Diff(ctx)
			testutil.Check(t, err)
			testutil.Check(t, first.Close())

			lease, err := AcquireExisting("parent", "resume")
			testutil.Check(t, err)
			defer testutil.Cleanup(t, lease.Close)
			_, err = lease.Open(ctx, root, "resume", true)
			testutil.Check(t, err)
			cp := new(recordingApplyCheckpoint)
			attempt, cancel := context.WithCancel(ctx)
			defer cancel()
			want, before := "v1\n", "base\n"
			switch scenario {
			case "cancel-before-write":
				cp.capture = func(string) error { cancel(); return nil }
			case "late-parent-edit":
				before = "user edited\n"
				cp.capture = func(path string) error { return os.WriteFile(path, []byte(before), 0600) }
			case "worker-amends":
				want = "v2\n"
				put(t, worker, want)
			case "worker-withdraws":
				put(t, worker, before)
			case "finalize-error":
				cp.finalizeErr = errors.New("interrupted finalization")
			}
			wrote, err := lease.ApplyReviewedFiles(attempt, cp, PatchID(patch))
			if scenario == "finalize-error" {
				if !wrote || !errors.Is(err, cp.finalizeErr) || lease.Info.AppliedPatchID != PatchID(patch) {
					t.Fatalf("lost application state: %v %v", wrote, err)
				}
				before = want
			} else if wrote || err == nil || lease.Info.AppliedPatchID != "" {
				t.Fatalf("unexpected first write: %v %v", wrote, err)
			}
			if got, e := os.ReadFile(parent); e != nil || string(got) != before {
				t.Fatalf("after interrupted apply: %q %v", got, e)
			}
			current, err := lease.Diff(ctx)
			testutil.Check(t, err)
			retry := new(recordingApplyCheckpoint)
			wrote, err = lease.ApplyReviewedFiles(ctx, retry, PatchID(current))
			switch scenario {
			case "worker-withdraws":
				if wrote || err != nil || retry.begin != 0 || len(current) != 0 {
					t.Fatalf("withdrawn changes: %v %v", wrote, err)
				}
				want = before
			case "late-parent-edit", "finalize-error":
				if wrote || !errors.Is(err, ErrApplyCheck) || retry.begin != 0 {
					t.Fatalf("retry overwrote parent: %v %v", wrote, err)
				}
				want = before
			default:
				if !wrote || err != nil || retry.begin != 1 {
					t.Fatalf("retry failed: %v %v", wrote, err)
				}
			}
			if got, err := os.ReadFile(parent); err != nil || string(got) != want {
				t.Fatalf("after retry: %q %v, want %q", got, err, want)
			}
		})
	}
}

// Resume a task after only its independent file was delivered. A later
// review may deliver new work without replaying the old receipt or deletion.
func TestMergeResumeAfterPartialApply(t *testing.T) {
	for _, scenario := range []string{
		"unchanged", "parent-edits-draft", "parent-edits-receipt", "worker-edits-receipt",
		"withdraw-delete", "withdraw-receipt", "withdraw-both", "new-file-collision",
	} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			root := fixture(t)
			draft, receipt := filepath.Join(root, "same.txt"), filepath.Join(root, "receipt")
			wantDraft, wantReceipt := "local draft\n", "v1\n"
			put(t, draft, wantDraft)
			rawGit(t, root, "add", "same.txt")
			index := rawGit(t, root, "ls-files", "--stage")
			first, err := Acquire("parent", "partial")
			testutil.Check(t, err)
			info, err := first.OpenSnapshot(ctx, root, "partial")
			testutil.Check(t, err)
			source := filepath.Join(info.Path, "same.txt")
			prior := filepath.Join(info.Path, "receipt")
			testutil.Check(t, os.Remove(source))
			put(t, prior, wantReceipt)
			patch, err := first.Diff(ctx)
			testutil.Check(t, err)
			old := PatchID(patch)
			wrote, err := first.ApplyReviewedFiles(ctx, nil, old)
			if !wrote || !errors.Is(err, ErrApplyCheck) || first.Info.AppliedPatchID == old || first.Info.AppliedPatchID == "" {
				t.Fatalf("initial partial apply: %v %v %q", wrote, err, first.Info.AppliedPatchID)
			}
			testutil.Check(t, first.Close())
			task, err := AcquireExisting("parent", "partial")
			testutil.Check(t, err)
			defer testutil.Cleanup(t, task.Close)
			reopened, err := task.Open(ctx, root, "partial", true)
			testutil.Check(t, err)
			if !reopened.Snapshot || reopened.AppliedPatchID != first.Info.AppliedPatchID {
				t.Fatalf("lost snapshot or partial application record: %+v", reopened)
			}
			if stats, err := task.Summarize(ctx); err != nil || stats.State != "changed" {
				t.Fatalf("partial apply should remain reviewable: %+v %v", stats, err)
			}
			cp := new(recordingApplyCheckpoint)
			if wrote, err := task.ApplyReviewedFiles(ctx, cp, old); wrote || !errors.Is(err, ErrApplyCheck) || cp.begin != 0 {
				t.Fatalf("unexpected replay on resume: %v %v", wrote, err)
			}
			fresh := filepath.Join(root, "fresh")
			wantFresh := "v2\n"
			put(t, filepath.Join(info.Path, "fresh"), wantFresh)
			switch scenario {
			case "parent-edits-draft":
				wantDraft = "newer local draft\n"
				put(t, draft, wantDraft)
			case "parent-edits-receipt":
				wantReceipt = "user edited\n"
				put(t, receipt, wantReceipt)
			case "worker-edits-receipt":
				put(t, prior, "amended receipt\n")
			case "withdraw-delete":
				put(t, source, wantDraft)
			case "withdraw-receipt":
				testutil.Check(t, os.Remove(prior))
			case "withdraw-both":
				put(t, source, wantDraft)
				testutil.Check(t, os.Remove(prior))
			case "new-file-collision":
				wantFresh = "parent owned\n"
				put(t, fresh, wantFresh)
			}
			if wrote, err := task.ApplyReviewedFiles(ctx, cp, old); wrote || err == nil || errors.Is(err, ErrApplyCheck) || cp.begin != 0 {
				t.Fatalf("stale review was not rejected before integration: %v %v", wrote, err)
			}
			updated, err := task.Diff(ctx)
			testutil.Check(t, err)
			wrote, err = task.ApplyReviewedFiles(ctx, cp, PatchID(updated))
			if scenario == "withdraw-both" {
				testutil.Check(t, err)
				if task.Info.AppliedPatchID != PatchID(updated) {
					t.Fatal("clean revision missing its application record")
				}
			} else if !errors.Is(err, ErrApplyCheck) || task.Info.AppliedPatchID == PatchID(updated) {
				t.Fatalf("marked unresolved revision as applied: %v", err)
			}
			if scenario == "new-file-collision" {
				if wrote || cp.begin != 0 || task.Info.AppliedPatchID != reopened.AppliedPatchID {
					t.Fatal("all files conflicted but the application record or checkpoint changed")
				}
			} else if !wrote || cp.begin != 1 || !slices.Equal(cp.captured, []string{fresh}) || !slices.Equal(cp.finalized, cp.captured) {
				t.Fatalf("unexpected write or checkpoint: %v %+v", wrote, cp)
			}
			for path, want := range map[string]string{draft: wantDraft, receipt: wantReceipt, fresh: wantFresh} {
				if got, err := os.ReadFile(path); err != nil || string(got) != want {
					t.Fatalf("%s: got %q want %q: %v", path, got, want, err)
				}
			}
			if rawGit(t, root, "ls-files", "--stage") != index {
				t.Fatal("retry changed staging")
			}
		})
	}
}
