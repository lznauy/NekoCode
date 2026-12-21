package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"nekocode/internal/testutil"
)

// Each worker collides on one line, owns a separate file and makes a nearby
// edit in another shared file. The winner is intentionally unspecified.
func TestConcurrentSnapshotIntegration(t *testing.T) {
	ctx := t.Context()
	root := fixture(t)
	put(t, filepath.Join(root, "same.txt"), "staged\n")
	rawGit(t, root, "add", "same.txt")
	put(t, filepath.Join(root, "same.txt"), "local\n")
	index := rawGit(t, root, "ls-files", "--stage")
	const n = 5
	var lines []string
	for i := range n {
		lines = append(lines, fmt.Sprintf("key%d=0\n# anchor %d\n", i, i))
	}
	base := strings.Join(lines, "")
	put(t, filepath.Join(root, "settings"), base)
	type worker struct {
		lease   *Lease
		patch   []byte
		changed bool
		err     error
	}
	var jobs [n]worker
	for i := range jobs {
		id := fmt.Sprintf("owner%d", i)
		task, err := Acquire("parent", id)
		if err != nil {
			t.Fatal(err)
		}
		defer task.Close()
		info, err := task.OpenSnapshot(ctx, root, id)
		if err != nil {
			t.Fatal(err)
		}
		put(t, filepath.Join(info.Path, "same.txt"), id+"\n")
		put(t, filepath.Join(info.Path, id), "owned by "+id+"\n")
		put(t, filepath.Join(info.Path, "settings"), strings.Replace(base, fmt.Sprintf("key%d=0", i), fmt.Sprintf("key%d=1", i), 1))
		patch, err := task.Diff(ctx)
		if err != nil {
			t.Fatal(err)
		}
		jobs[i] = worker{lease: task, patch: patch}
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range jobs {
		wg.Go(func() {
			job := &jobs[i]
			<-start
			job.changed, job.err = job.lease.ApplyReviewedFiles(ctx, nil, PatchID(job.patch))
		})
	}
	close(start)
	wg.Wait()
	winner := ""
	for _, job := range jobs {
		id := job.lease.Info.TaskID
		if !job.changed {
			t.Fatalf("%s applied nothing: %v", id, job.err)
		}
		if job.err == nil {
			if winner != "" {
				t.Fatalf("two winners: %s and %s", winner, id)
			}
			winner = id
		} else if !errors.Is(job.err, ErrApplyCheck) || !strings.Contains(job.err.Error(), "same.txt") || strings.Contains(job.err.Error(), "settings") {
			t.Fatalf("%s unexpected conflicts: %v", id, job.err)
		}
		if got, err := job.lease.Diff(ctx); err != nil || !bytes.Equal(got, job.patch) {
			t.Fatalf("%s checkout changed: %v", id, err)
		}
		if got, err := os.ReadFile(filepath.Join(root, id)); err != nil || string(got) != "owned by "+id+"\n" {
			t.Fatalf("missing independent file %s: %q %v", id, got, err)
		}
	}
	if got, err := os.ReadFile(filepath.Join(root, "same.txt")); err != nil || winner == "" || string(got) != winner+"\n" {
		t.Fatalf("winning edit %s: %q %v", winner, got, err)
	}
	if got, err := os.ReadFile(filepath.Join(root, "settings")); err != nil || string(got) != strings.ReplaceAll(base, "=0", "=1") {
		t.Fatalf("lost edits: %q %v", got, err)
	}
	if index != rawGit(t, root, "ls-files", "--stage") {
		t.Fatal("parent index changed")
	}
}

func TestMergeWithCheckoutLineEndings(t *testing.T) {
	for _, scenario := range []string{"unchanged", "independent-edit", "overlap", "autocrlf", "raw-crlf", "late-edit", "sha256"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			if scenario == "sha256" {
				t.Setenv("GIT_DEFAULT_HASH", "sha256")
			}
			root := fixture(t)
			if scenario == "sha256" && len(rawGit(t, root, "rev-parse", "HEAD")) != 64 {
				t.Skip("Git did not initialize a SHA-256 repository")
			}
			switch scenario {
			case "autocrlf":
				rawGit(t, root, "config", "core.autocrlf", "true")
			case "raw-crlf":
				put(t, filepath.Join(root, ".gitattributes"), "same.txt -text\n")
			default:
				put(t, filepath.Join(root, ".gitattributes"), "same.txt text eol=crlf\n")
			}
			path := filepath.Join(root, "same.txt")
			const base = "first\r\nseparator\r\nlast\r\n"
			put(t, path, base)
			rawGit(t, root, "add", ".")
			rawGit(t, root, "commit", "-m", "CRLF checkout")
			task := openTask(t, ctx, root, "line-endings")
			put(t, filepath.Join(task.Info.Path, "same.txt"), strings.Replace(base, "last", "worker", 1))
			parent := base
			switch scenario {
			case "independent-edit", "autocrlf", "raw-crlf", "sha256":
				parent = strings.Replace(base, "first", "parent", 1)
			case "overlap":
				parent = strings.Replace(base, "last", "parent", 1)
			}
			put(t, path, parent)
			index := rawGit(t, root, "ls-files", "--stage")
			check, err := task.Verify(ctx)
			if err != nil || check.Forward != (scenario != "overlap") || check.Reverse {
				t.Errorf("verify: %+v %v", check, err)
			}
			cp := new(recordingApplyCheckpoint)
			if scenario == "late-edit" {
				// This changes the bytes on disk while preserving the Git blob.
				parent = strings.ReplaceAll(parent, "\r\n", "\n")
				cp.capture = func(path string) error { return os.WriteFile(path, []byte(parent), 0600) }
			}
			changed, err := task.Apply(ctx, cp)
			want := parent
			if scenario == "overlap" {
				if changed || !errors.Is(err, ErrApplyCheck) {
					t.Fatalf("expected conflict: %v %v", changed, err)
				}
			} else if scenario == "late-edit" {
				if changed || err == nil || !strings.Contains(err.Error(), "parent changed") {
					t.Fatalf("expected interrupted write: %v %v", changed, err)
				}
			} else if !changed || err != nil {
				t.Fatalf("unexpected conflict: %v %v", changed, err)
			} else {
				want = strings.Replace(parent, "last", "worker", 1)
				if after, err := task.Verify(ctx); err != nil || after.Forward || !after.Reverse {
					t.Fatalf("verify after apply: %+v %v", after, err)
				}
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != want {
				t.Fatalf("merged: %q %v, want %q", got, err, want)
			}
			if rawGit(t, root, "ls-files", "--stage") != index {
				t.Fatal("parent index changed")
			}
		})
	}
}

// A missing path and a zero-byte file have different meanings in a patch.
func TestMergeConflictMatrix(t *testing.T) {
	const missing = "<absent>"
	for _, tc := range []struct{ name, base, parent, worker string }{
		{"both-add", missing, "parent\n", "worker\n"},
		{"identical-add", missing, "same\n", "same\n"},
		{"both-add-empty", missing, "", ""},
		{"add-over-empty", missing, "", "worker\n"},
		{"edit-after-delete", "old\n", missing, "worker\n"},
		{"delete-after-edit", "old\n", "parent\n", missing},
		{"delete-after-truncate", "old\n", "", missing},
		{"both-delete", "old\n", missing, missing},
		{"binary", "\x00old", "\x00parent", "\x00worker"},
		{"same-line-no-final-newline", "old", "parent", "worker"},
		{"adjacent-lines", "one\ntwo\nthree\n", "A\ntwo\nthree\n", "one\nB\nthree\n"},
		{"same-position-insert", "one\ntwo\n", "one\nA\ntwo\n", "one\nB\ntwo\n"},
		{"matching-changes", "old\n", "same\n", "same\n"},
		{"overlap-and-independent-hunk", "a\n1\n2\n3\n4\n5\n6\n7\nz\n", "A\n1\n2\n3\n4\n5\n6\n7\nz\n", "B\n1\n2\n3\n4\n5\n6\n7\nZ\n"},
		{"delete-versus-edit-section", "top\nsection\nbottom\n", "top\nbottom\n", "top\nnew section\nbottom\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			root := fixture(t)
			const shared = "shared.txt"
			const extra = "独立 file.txt"
			set := func(dir, data string) {
				t.Helper()
				path := filepath.Join(dir, shared)
				if data == missing {
					if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
						t.Fatal(err)
					}
					return
				}
				put(t, path, data)
			}
			set(root, tc.base)
			rawGit(t, root, "add", ".")
			rawGit(t, root, "commit", "--allow-empty", "-m", "merge baseline")
			task := openTask(t, ctx, root, "matrix")
			set(task.Info.Path, tc.worker)
			put(t, filepath.Join(task.Info.Path, extra), "new\n")
			patch, err := task.Diff(ctx)
			if err != nil {
				t.Fatal(err)
			}
			set(root, tc.parent)
			before := rawGit(t, root, "ls-files", "--stage")
			cp := new(recordingApplyCheckpoint)
			changed, err := task.ApplyReviewedFiles(ctx, cp, PatchID(patch))
			if !changed || !errors.Is(err, ErrApplyCheck) || !strings.Contains(err.Error(), shared) {
				t.Fatalf("partial application: %t %v", changed, err)
			}
			if len(cp.captured) != 1 || cp.captured[0] != filepath.Join(root, extra) || len(cp.finalized) != 1 {
				t.Fatalf("checkpoint: %+v", cp)
			}
			// Replaying the exact reviewed inputs must not write or open a checkpoint.
			retry := new(recordingApplyCheckpoint)
			if wrote, e := task.ApplyReviewedFiles(ctx, retry, PatchID(patch)); wrote || !errors.Is(e, ErrApplyCheck) || retry.begin != 0 {
				t.Fatalf("replay: %t %v %+v", wrote, e, retry)
			}
			got, e := os.ReadFile(filepath.Join(root, shared))
			if tc.parent == missing {
				if !os.IsNotExist(e) {
					t.Fatalf("resurrected path: %q %v", got, e)
				}
			} else if e != nil || string(got) != tc.parent {
				t.Fatalf("parent changed: %q %v", got, e)
			}
			if got, e := os.ReadFile(filepath.Join(root, extra)); e != nil || string(got) != "new\n" {
				t.Fatalf("independent output: %q %v", got, e)
			}
			if got, e := task.Diff(ctx); e != nil || !bytes.Equal(got, patch) {
				t.Fatalf("worker changed: %q %v", got, e)
			}
			if before != rawGit(t, root, "ls-files", "--stage") {
				t.Fatal("staging changed")
			}
		})
	}
}

// A conflict on one path must leave both sides of a move intact and must
// not prevent unrelated outputs from being integrated.
func TestMergePathCollisions(t *testing.T) {
	for _, scenario := range []string{"rename-onto-file", "rename-onto-directory", "directory-onto-file", "file-onto-directory", "both-rename"} {
		t.Run(scenario, func(t *testing.T) {
			root := fixture(t)
			ctx := t.Context()
			task := openTask(t, ctx, root, "collision")
			source := filepath.Join(root, "same.txt")
			target := filepath.Join(root, "out")
			worker := filepath.Join(task.Info.Path, "out")
			makeDir := func(path string) {
				t.Helper()
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
				put(t, filepath.Join(path, "nested"), "existing child\n")
			}
			rename := func(from, to string) {
				t.Helper()
				if err := os.Rename(from, to); err != nil {
					t.Fatal(err)
				}
			}
			switch scenario {
			case "directory-onto-file":
				put(t, target, "local\n")
				makeDir(worker)
			case "file-onto-directory":
				makeDir(target)
				put(t, worker, "worker\n")
			default:
				rename(filepath.Join(task.Info.Path, "same.txt"), worker)
				switch scenario {
				case "rename-onto-directory":
					makeDir(target)
				case "rename-onto-file":
					put(t, target, "local\n")
				case "both-rename":
					rename(source, filepath.Join(root, "original"))
				}
			}
			put(t, filepath.Join(task.Info.Path, "receipt"), "ok\n")
			patch, err := task.Diff(ctx)
			if err != nil {
				t.Fatal(err)
			}
			changed, err := task.ApplyReviewedFiles(ctx, nil, PatchID(patch))
			if !changed || !errors.Is(err, ErrApplyCheck) || !strings.Contains(err.Error(), "out") {
				t.Fatalf("expected partial result: %v %v", changed, err)
			}
			require := func(path, value string) {
				t.Helper()
				if got, e := os.ReadFile(path); e != nil || string(got) != value {
					t.Fatalf("%s: %q %v", path, got, e)
				}
			}
			require(filepath.Join(root, "receipt"), "ok\n")
			if scenario == "both-rename" {
				for _, path := range []string{source, target} {
					if _, e := os.Lstat(path); !os.IsNotExist(e) {
						t.Fatalf("unexpected path %q: %v", path, e)
					}
				}
				require(filepath.Join(root, "original"), "base\n")
			} else {
				require(source, "base\n")
				if strings.HasSuffix(scenario, "-directory") {
					require(filepath.Join(target, "nested"), "existing child\n")
				} else {
					require(target, "local\n")
				}
			}
		})
	}
}

func TestMergeRetryAfterCheckpointInterruption(t *testing.T) {
	root := fixture(t)
	ctx := t.Context()
	task := openTask(t, ctx, root, "retry")
	put(t, filepath.Join(root, "same.txt"), "parent\n")
	put(t, filepath.Join(task.Info.Path, "same.txt"), "conflict\n")
	put(t, filepath.Join(task.Info.Path, "independent"), "worker\n")
	patch, err := task.Diff(ctx)
	if err != nil {
		t.Fatal(err)
	}
	id := PatchID(patch)
	stop := errors.New("interrupted checkpoint")
	cp := &recordingApplyCheckpoint{capture: func(string) error { return stop }}
	if changed, err := task.ApplyReviewedFiles(ctx, cp, id); changed || !errors.Is(err, stop) || errors.Is(err, ErrApplyCheck) || task.Info.AppliedPatchID != "" {
		t.Fatalf("failed checkpoint reported as integrated: %v %v", changed, err)
	}
	if _, err := os.Lstat(filepath.Join(root, "independent")); !os.IsNotExist(err) {
		t.Fatalf("unexpected file: %v", err)
	}
	cp = new(recordingApplyCheckpoint)
	if changed, err := task.ApplyReviewedFiles(ctx, cp, id); !changed || !errors.Is(err, ErrApplyCheck) || cp.begin != 1 {
		t.Fatalf("retry failed: %v %v", changed, err)
	}
	if got, err := os.ReadFile(filepath.Join(root, "same.txt")); err != nil || string(got) != "parent\n" {
		t.Fatalf("lost parent data: %q %v", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(root, "independent")); err != nil || string(got) != "worker\n" {
		t.Fatalf("missing output: %q %v", got, err)
	}
	if leftovers, err := filepath.Glob(filepath.Join(task.dir, "integration-*")); err != nil || len(leftovers) != 0 {
		t.Fatalf("stale scratch directories: %v %v", leftovers, err)
	}
}

func TestMergeProtectsLocalAdditions(t *testing.T) {
	root := fixture(t)
	ctx := t.Context()
	for _, name := range []string{"local", "staged", "moved"} {
		put(t, filepath.Join(root, name), name+"\n")
	}
	rawGit(t, root, "add", "staged")
	index := rawGit(t, root, "ls-files", "--stage")
	task, err := Acquire("parent", "protected")
	if err != nil {
		t.Fatal(err)
	}
	defer task.Close()
	info, err := task.OpenSnapshot(ctx, root, "protected")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"same.txt", "staged", "local"} {
		if err := os.Remove(filepath.Join(info.Path, path)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Rename(filepath.Join(info.Path, "moved"), filepath.Join(info.Path, "renamed")); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(info.Path, "receipt"), "ok\n")
	patch, err := task.Diff(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cp := new(recordingApplyCheckpoint)
	changed, err := task.ApplyReviewedFiles(ctx, cp, PatchID(patch))
	if !changed || !errors.Is(err, ErrApplyCheck) {
		t.Fatalf("expected partial application: %v %v", changed, err)
	}
	for _, name := range []string{"local", "staged", "moved"} {
		got, e := os.ReadFile(filepath.Join(root, name))
		if !strings.Contains(err.Error(), name) || e != nil || string(got) != name+"\n" {
			t.Fatalf("snapshot addition %s: %q %v, conflicts: %v", name, got, e, err)
		}
	}
	if !strings.Contains(err.Error(), "renamed") || rawGit(t, root, "ls-files", "--stage") != index {
		t.Fatalf("rename or staging protection failed: %v", err)
	}
	for _, name := range []string{"same.txt", "renamed"} {
		if _, e := os.Lstat(filepath.Join(root, name)); !os.IsNotExist(e) {
			t.Fatalf("expected %s to be absent: %v", name, e)
		}
	}
	if got, e := os.ReadFile(filepath.Join(root, "receipt")); e != nil || string(got) != "ok\n" {
		t.Fatalf("missing independent output: %q %v", got, e)
	}
	want := []string{filepath.Join(root, "receipt"), filepath.Join(root, "same.txt")}
	if !slices.Equal(cp.captured, want) || !slices.Equal(cp.finalized, want) {
		t.Fatalf("wrong checkpoint scope: %+v", cp)
	}
}

func TestSnapshotProtectsTrackedDraftFromDeletion(t *testing.T) {
	for _, scenario := range []string{"unstaged", "staged", "staged-and-edited"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			root := fixture(t)
			path := filepath.Join(root, "same.txt")
			if scenario != "unstaged" {
				put(t, path, "staged\n")
				rawGit(t, root, "add", "same.txt")
			}
			if scenario != "staged" {
				put(t, path, "local draft\n")
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			index := rawGit(t, root, "ls-files", "--stage")
			task, err := Acquire("parent", "delete")
			if err != nil {
				t.Fatal(err)
			}
			defer task.Close()
			info, err := task.OpenSnapshot(ctx, root, "delete")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(info.Path, "same.txt")); err != nil {
				t.Fatal(err)
			}
			patch, err := task.Diff(ctx)
			if err != nil {
				t.Fatal(err)
			}
			cp := new(recordingApplyCheckpoint)
			wrote, err := task.ApplyReviewedFiles(ctx, cp, PatchID(patch))
			got, readErr := os.ReadFile(path)
			if wrote || !errors.Is(err, ErrApplyCheck) || cp.begin != 0 || readErr != nil || !bytes.Equal(before, got) {
				t.Fatalf("automatic deletion: wrote=%t err=%v, draft=%q read=%v", wrote, err, got, readErr)
			}
			// An explicit manual review can still authorize this deletion.
			if wrote, err := task.ApplyReviewed(ctx, cp, PatchID(patch)); !wrote || err != nil {
				t.Fatalf("manual deletion: %v %v", wrote, err)
			}
			if _, err := os.Lstat(path); !os.IsNotExist(err) || rawGit(t, root, "ls-files", "--stage") != index {
				t.Fatalf("manual removal or staging mismatch: %v", err)
			}
		})
	}
}

func TestMergeKeepsLocalLineEndingEdits(t *testing.T) {
	for _, tc := range []struct{ name, eol, base, local string }{
		{"mixed", "crlf", "first\r\nseparator\r\nlast\r\n", "first\r\nseparator\nlast\r\n"},
		{"local-crlf", "lf", "first\nseparator\nlast\n", "first\r\nseparator\r\nlast\r\n"},
		{"local-lf", "crlf", "first\r\nseparator\r\nlast\r\n", "first\nseparator\nlast\n"},
		{"strict", "lf", "first\nseparator\nlast\n", "first\r\nseparator\r\nlast\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := fixture(t)
			ctx := t.Context()
			path := filepath.Join(root, "same.txt")
			put(t, filepath.Join(root, ".gitattributes"), "same.txt text eol="+tc.eol+"\n")
			put(t, path, tc.base)
			rawGit(t, root, "add", ".")
			rawGit(t, root, "commit", "-m", "checkout EOL")
			task := openTask(t, ctx, root, "line-endings")
			put(t, filepath.Join(task.Info.Path, "same.txt"), strings.Replace(tc.base, "last", "worker", 1))
			put(t, filepath.Join(task.Info.Path, "receipt"), "ok\n")
			patch, err := task.Diff(ctx)
			if err != nil {
				t.Fatal(err)
			}
			put(t, path, tc.local)
			if tc.name == "strict" {
				rawGit(t, root, "config", "core.safecrlf", "true")
			}
			wrote, err := task.ApplyReviewedFiles(ctx, nil, PatchID(patch))
			got, readErr := os.ReadFile(path)
			if !wrote || !errors.Is(err, ErrApplyCheck) || readErr != nil || string(got) != tc.local {
				t.Fatalf("parent line endings: got %q want %q, wrote=%v err=%v", got, tc.local, wrote, err)
			}
			if receipt, err := os.ReadFile(filepath.Join(root, "receipt")); err != nil || string(receipt) != "ok\n" {
				t.Fatalf("missing independent result: %q %v", receipt, err)
			}
		})
	}
}

func TestMergeFileDirectoryReplacement(t *testing.T) {
	for _, scenario := range []string{"file-to-directory", "directory-to-file"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			root := fixture(t)
			dir := scenario == "directory-to-file"
			original := "item"
			if dir {
				original = "item/nested"
			}
			create := func(root string, directory bool, value string) {
				t.Helper()
				path := filepath.Join(root, "item")
				if directory {
					if err := os.Mkdir(path, 0700); err != nil {
						t.Fatal(err)
					}
					path = filepath.Join(path, "nested")
				}
				put(t, path, value)
			}
			create(root, dir, "original\n")
			rawGit(t, root, "add", "item")
			rawGit(t, root, "commit", "-m", "before replacement")
			task := openTask(t, ctx, root, "replace")
			rawGit(t, task.Info.Path, "rm", "-r", "item")
			create(task.Info.Path, !dir, "replacement\n")
			put(t, filepath.Join(task.Info.Path, "receipt"), "ok\n")
			checks := 0
			task.CheckWrites = func(_ context.Context, paths []string) error {
				checks++
				if len(paths) != 1 || paths[0] != filepath.Join(root, "receipt") {
					t.Fatalf("unsafe write set: %v", paths)
				}
				return nil
			}
			patch, err := task.PreflightDiff(ctx)
			if err != nil {
				t.Fatal(err)
			}
			cp := new(recordingApplyCheckpoint)
			changed, err := task.ApplyReviewedFiles(ctx, cp, PatchID(patch))
			if !changed || !errors.Is(err, ErrApplyCheck) || !strings.Contains(err.Error(), "item/nested") || checks != 2 {
				t.Fatalf("unexpected application: %v %v (%d checks)", changed, err, checks)
			}
			if got, e := os.ReadFile(filepath.Join(root, original)); e != nil || string(got) != "original\n" {
				t.Fatalf("partial deletion: %q %v", got, e)
			}
			if got, e := os.ReadFile(filepath.Join(root, "receipt")); e != nil || string(got) != "ok\n" {
				t.Fatalf("missing independent output: %q %v", got, e)
			}
		})
	}
}

// A path absent from a dirty snapshot may be a user deletion or the old
// side of a local rename. Protect it, including moves back onto that path.
func TestSnapshotPreservesLocalDeletion(t *testing.T) {
	for _, scenario := range []string{"unstaged", "staged", "moved", "moved-staged", "rename-onto-deleted"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			root := fixture(t)
			deleted := filepath.Join(root, "same.txt")
			other := filepath.Join(root, "other.txt")
			put(t, other, "other\n")
			rawGit(t, root, "add", "other.txt")
			rawGit(t, root, "commit", "-m", "rename source")
			moved := filepath.Join(root, "moved.txt")
			if strings.HasPrefix(scenario, "moved") {
				testutil.Check(t, os.Rename(deleted, moved))
			} else {
				testutil.Check(t, os.Remove(deleted))
			}
			if scenario == "staged" || scenario == "moved-staged" {
				rawGit(t, root, "add", "-A")
			}
			index := rawGit(t, root, "ls-files", "--stage")
			task, err := Acquire("parent", "recreate")
			testutil.Check(t, err)
			defer testutil.Cleanup(t, task.Close)
			info, err := task.OpenSnapshot(ctx, root, "recreate")
			testutil.Check(t, err)
			target := filepath.Join(info.Path, "same.txt")
			want := "new file\n"
			if scenario == "rename-onto-deleted" {
				testutil.Check(t, os.Rename(filepath.Join(info.Path, "other.txt"), target))
				want = "other\n"
			} else {
				put(t, target, want)
			}
			receipt := filepath.Join(info.Path, "receipt")
			put(t, receipt, "ok\n")
			patch, err := task.Diff(ctx)
			testutil.Check(t, err)
			cp := new(recordingApplyCheckpoint)
			wrote, err := task.ApplyReviewedFiles(ctx, cp, PatchID(patch))
			if !wrote || !errors.Is(err, ErrApplyCheck) || !strings.Contains(err.Error(), "same.txt") {
				t.Fatalf("expected partial application: %v %v", wrote, err)
			}
			if _, err := os.Lstat(deleted); !os.IsNotExist(err) {
				t.Fatalf("restored locally deleted path: %v", err)
			}
			output := filepath.Join(root, "receipt")
			if !slices.Equal(cp.captured, []string{output}) || !slices.Equal(cp.captured, cp.finalized) {
				t.Fatalf("unexpected checkpoint: %+v", cp)
			}
			expected := map[string]string{other: "other\n", output: "ok\n"}
			if strings.HasPrefix(scenario, "moved") {
				expected[moved] = "base\n"
			}
			for path, content := range expected {
				if got, err := os.ReadFile(path); err != nil || string(got) != content {
					t.Fatalf("%s: %q %v", path, got, err)
				}
			}
			// The user can still explicitly review and restore this path.
			testutil.Check(t, os.Remove(receipt))
			patch, err = task.Diff(ctx)
			testutil.Check(t, err)
			if wrote, err := task.ApplyReviewed(ctx, nil, PatchID(patch)); !wrote || err != nil {
				t.Fatalf("manual restore: %v %v", wrote, err)
			}
			if got, err := os.ReadFile(deleted); err != nil || string(got) != want || rawGit(t, root, "ls-files", "--stage") != index {
				t.Fatalf("manual restore or staging: %q %v", got, err)
			}
		})
	}
}
