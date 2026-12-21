package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"nekocode/internal/filelock"
	"nekocode/internal/fs"
	"nekocode/internal/testutil"
)

func fixture(t *testing.T) string {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	root := t.TempDir()
	for _, args := range [][]string{{"init"}, {"config", "user.email", "test@example.invalid"}, {"config", "user.name", "Fixture"}} {
		rawGit(t, root, args...)
	}
	put(t, filepath.Join(root, "same.txt"), "base\n")
	rawGit(t, root, "add", ".")
	rawGit(t, root, "commit", "-m", "base")
	return root
}
func rawGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %s %v", args, out, err)
	}
	return strings.TrimSpace(string(out))
}
func put(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}
func openTask(t *testing.T, ctx context.Context, root, id string) *Lease {
	t.Helper()
	l, e := Acquire("parent", id)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { testutil.Cleanup(t, l.Close) })
	if _, e = l.Open(ctx, root, id, false); e != nil {
		t.Fatal(e)
	}
	return l
}

func TestApplyReservesTargetsOutsideOriginalSubdirectory(t *testing.T) {
	root := fixture(t)
	for _, dir := range []string{"app", "library", "docs"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
		put(t, filepath.Join(root, dir, "file"), "base\n")
	}
	rawGit(t, root, "add", ".")
	rawGit(t, root, "commit", "-m", "subprojects")
	task := openTask(t, t.Context(), filepath.Join(root, "app"), "integration")
	put(t, filepath.Join(task.Info.Path, "library", "file"), "reviewed\n")
	state := filepath.Join(fs.NekocodeDataDir("sessions"), "parent", "background.json")
	own, err := filelock.WorkspaceWriter(state, filepath.Join(root, "app"))
	if err != nil {
		t.Fatal(err)
	}
	defer own.Close()
	ctx := own.Context(t.Context())
	competing, err := filelock.WorkspaceWriter(state, filepath.Join(root, "library"))
	if err != nil {
		t.Fatal(err)
	}
	defer competing.Close()
	cp := new(recordingApplyCheckpoint)
	if changed, err := task.Apply(ctx, cp); !errors.Is(err, filelock.ErrWorkspaceBusy) || changed || cp.begin != 0 {
		t.Fatalf("apply reached busy sibling or checkpoint: changed=%v checkpoint=%d err=%v", changed, cp.begin, err)
	}
	if data, err := os.ReadFile(filepath.Join(root, "library", "file")); err != nil || string(data) != "base\n" {
		t.Fatalf("busy apply changed source: %q, %v", data, err)
	}
	competing.Close()
	unrelated, err := filelock.WorkspaceWriter(state, filepath.Join(root, "library", "different-file"))
	if err != nil {
		t.Fatal(err)
	}
	defer unrelated.Close()
	if changed, err := task.Apply(ctx, cp); err != nil || !changed || cp.begin != 1 {
		t.Fatalf("apply after release: changed=%v checkpoint=%d err=%v", changed, cp.begin, err)
	}
}

func TestRemoveHonorsActiveFileTool(t *testing.T) {
	root := fixture(t)
	ctx := t.Context()
	task := openTask(t, ctx, root, "remove-busy")
	path := filepath.Join(task.Info.Path, "same.txt")
	release, err := filelock.LockToolPath(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := task.Remove(ctx, true); !errors.Is(err, filelock.ErrWorkspaceBusy) {
		t.Fatalf("remove during active file write: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	release()
	if err := task.Remove(ctx, true); err != nil {
		t.Fatal(err)
	}
}

func TestWorktreePatchWaitsForCompletedSourceWrite(t *testing.T) {
	root := fixture(t)
	ctx := t.Context()
	task := openTask(t, ctx, root, "integration")
	source := filepath.Join(task.Info.Path, "same.txt")
	release, err := filelock.LockToolPath(ctx, source, true)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	put(t, source, "partial")
	if patch, err := task.Diff(ctx); !errors.Is(err, filelock.ErrWorkspaceBusy) || len(patch) != 0 {
		t.Errorf("diff during checkout write: %q, %v", patch, err)
	}
	cp := new(recordingApplyCheckpoint)
	if changed, err := task.Apply(ctx, cp); !errors.Is(err, filelock.ErrWorkspaceBusy) || changed || cp.begin != 0 {
		t.Errorf("apply during checkout write: changed=%v begun=%d err=%v", changed, cp.begin, err)
	}
	target := filepath.Join(root, "same.txt")
	if data, err := os.ReadFile(target); err != nil || string(data) != "base\n" {
		t.Fatalf("parent received incomplete edit: %q, %v", data, err)
	}
	put(t, source, "completed\n")
	release()
	if changed, err := task.Apply(ctx, cp); err != nil || !changed {
		t.Fatalf("apply after release: changed=%v err=%v", changed, err)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "completed\n" {
		t.Fatalf("parent after completed write: %q, %v", data, err)
	}
}

func TestIsolatedConcurrentEditsResumeAndConflict(t *testing.T) {
	root := fixture(t)
	ctx := t.Context()
	put(t, filepath.Join(root, "same.txt"), "parent dirty\n")
	put(t, filepath.Join(root, "private.txt"), "parent untracked")
	a := openTask(t, ctx, root, "first")
	b := openTask(t, ctx, root, "second")
	if a.Info.Path == b.Info.Path {
		t.Fatal("shared worktrees")
	}
	for _, l := range []*Lease{a, b} {
		data, _ := os.ReadFile(filepath.Join(l.Info.Path, "same.txt"))
		if string(data) != "base\n" {
			t.Fatalf("copied dirty parent: %q", data)
		}
		if _, e := os.Stat(filepath.Join(l.Info.Path, "private.txt")); !os.IsNotExist(e) {
			t.Fatal("copied untracked file")
		}
	}
	var wg sync.WaitGroup
	for _, l := range []*Lease{a, b} {
		wg.Go(func() { put(t, filepath.Join(l.Info.Path, "same.txt"), l.Info.TaskID+"\n") })
	}
	wg.Wait()
	patch, e := a.Diff(ctx)
	if e != nil || !strings.Contains(string(patch), "+first") {
		t.Fatalf("diff: %s %v", patch, e)
	}
	if _, e = a.Apply(ctx, nil); e == nil {
		t.Fatal("overwrote conflicting parent")
	}
	data, _ := os.ReadFile(filepath.Join(root, "same.txt"))
	if string(data) != "parent dirty\n" {
		t.Fatal("parent changed on conflict")
	}
	if _, e = Acquire("parent", "first"); e == nil {
		t.Fatal("allowed active task")
	}
	path := a.Info.Path
	testutil.Cleanup(t, a.Close)
	resumed, e := Acquire("parent", "first")
	if e != nil {
		t.Fatal(e)
	}
	defer testutil.Cleanup(t, resumed.Close)
	info, e := resumed.Open(ctx, root, "first", true)
	if e != nil || info.Path != path {
		t.Fatalf("resume: %+v %v", info, e)
	}
	put(t, filepath.Join(root, "same.txt"), "base\n")
	put(t, filepath.Join(info.Path, "new.txt"), "new\n")
	if _, e = resumed.Apply(ctx, nil); e != nil {
		t.Fatal(e)
	}
	for name, want := range map[string]string{"same.txt": "first\n", "new.txt": "new\n"} {
		got, _ := os.ReadFile(filepath.Join(root, name))
		if string(got) != want {
			t.Errorf("%s=%q", name, got)
		}
	}
	if e = resumed.Remove(ctx, false); e == nil {
		t.Fatal("discarded modifications")
	}
	if e = resumed.Remove(ctx, true); e != nil {
		t.Fatal(e)
	}
	if _, e = resumed.Open(ctx, root, "first", true); e == nil {
		t.Fatal("resurrected removed worktree")
	}
}
func TestSafeManagementAndTemporaryIndex(t *testing.T) {
	root := fixture(t)
	ctx := t.Context()
	marker := filepath.Join(t.TempDir(), "executed")
	hooks := filepath.Join(root, ".git", "hooks")
	put(t, filepath.Join(hooks, "post-checkout"), "#!/bin/sh\ntouch '"+marker+"'\n")
	testutil.Check(t, os.Chmod(filepath.Join(hooks, "post-checkout"), 0700))
	rawGit(t, root, "config", "filter.evil.smudge", "touch '"+marker+"'")
	rawGit(t, root, "config", "filter.evil.clean", "touch '"+marker+"'")
	rawGit(t, root, "config", "filter.evil.required", "true")
	put(t, filepath.Join(root, ".gitattributes"), "same.txt filter=evil\n")
	// Add attributes with filters disabled to establish the test fixture safely.
	rawGit(t, root, "-c", "filter.evil.clean=", "-c", "filter.evil.required=false", "add", ".gitattributes")
	rawGit(t, root, "-c", "core.hooksPath="+os.DevNull, "-c", "filter.evil.clean=", "-c", "filter.evil.required=false", "commit", "-m", "attributes")
	if _, e := os.Stat(marker); !os.IsNotExist(e) {
		t.Fatal("fixture executed filter")
	}
	t.Setenv("GIT_DIR", "/missing/repository")
	l := openTask(t, ctx, root, "safe")
	put(t, filepath.Join(l.Info.Path, "same.txt"), "changed\n")
	put(t, filepath.Join(l.Info.Path, "new.txt"), "new file\n")
	before, e := output(ctx, l.Info.Path, "diff", "--cached", "--name-only")
	if e != nil {
		t.Fatal(e)
	}
	patch, e := l.Diff(ctx)
	if e != nil || !strings.Contains(string(patch), "new file") {
		t.Fatalf("diff: %s %v", patch, e)
	}
	after, e := output(ctx, l.Info.Path, "diff", "--cached", "--name-only")
	if e != nil || after != before {
		t.Fatalf("staging state changed %q -> %q: %v", before, after, e)
	}
	if _, e = os.Stat(marker); !os.IsNotExist(e) {
		t.Fatal("management executed repository hook or filter")
	}
}
func TestResumeRejectsWorkingDirectoryReplacedByFile(t *testing.T) {
	root := fixture(t)
	sub := filepath.Join(root, "module")
	if err := os.Mkdir(sub, 0700); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(sub, "source"), "content")
	rawGit(t, root, "add", "module")
	rawGit(t, root, "commit", "-m", "module")
	task := openTask(t, t.Context(), sub, "moved")
	if err := os.Rename(task.Info.Cwd, filepath.Join(task.Info.Path, "renamed")); err != nil {
		t.Fatal(err)
	}
	put(t, task.Info.Cwd, "replacement")
	if _, err := task.Load(t.Context(), sub, "moved"); err == nil {
		t.Fatal("resumed a worker with a regular file as its working directory")
	}
	if _, err := task.LoadForReview(t.Context(), sub, "moved"); err != nil {
		t.Fatal(err)
	}
}

func TestMissingRepositoryAndMissingWorktree(t *testing.T) {
	root := fixture(t)
	l, e := Acquire("parent", "missing")
	if e != nil {
		t.Fatal(e)
	}
	defer testutil.Cleanup(t, l.Close)
	if _, e = l.Open(t.Context(), t.TempDir(), "missing", false); e == nil {
		t.Fatal("accepted nonrepository")
	}
	if _, e = l.Open(t.Context(), root, "missing", true); e == nil {
		t.Fatal("recreated missing task")
	}
	if _, e = Acquire("../escape", "x"); e == nil {
		t.Fatal("accepted path traversal")
	}
}
func TestDiffIncludesCommitsAndDeletedFiles(t *testing.T) {
	root := fixture(t)
	l := openTask(t, t.Context(), root, "commit")
	rawGit(t, l.Info.Path, "rm", "same.txt")
	rawGit(t, l.Info.Path, "commit", "-m", "delete")
	patch, e := l.Diff(t.Context())
	if e != nil || !strings.Contains(string(patch), "deleted file mode") {
		t.Fatalf("lost committed diff: %s %v", patch, e)
	}
	if _, e = l.Apply(t.Context(), nil); e != nil {
		t.Fatal(e)
	}
	if _, e = os.Stat(filepath.Join(root, "same.txt")); !os.IsNotExist(e) {
		t.Fatal("deletion was not applied")
	}
}

func TestConditionalWorktreeFiltersNeverExecute(t *testing.T) {
	root := fixture(t)
	marker := filepath.Join(t.TempDir(), "executed")
	config := filepath.Join(t.TempDir(), "filters")
	put(t, config, "[filter \"conditional\"]\n smudge = touch '"+marker+"'; cat\n clean = touch '"+marker+"'; cat\n required = true\n")
	put(t, filepath.Join(root, ".gitattributes"), "same.txt filter=conditional\n")
	rawGit(t, root, "add", ".gitattributes")
	rawGit(t, root, "commit", "-m", "attributes")
	rawGit(t, root, "config", "includeIf.gitdir:**/worktrees/**.path", config)
	l := openTask(t, t.Context(), root, "conditional")
	put(t, filepath.Join(l.Info.Path, "same.txt"), "changed\n")
	if _, e := l.Diff(t.Context()); e != nil {
		t.Fatal(e)
	}
	if _, e := os.Stat(marker); !os.IsNotExist(e) {
		t.Fatal("conditional worktree filter executed")
	}
}

func TestInterruptedCreationCanBeDiscarded(t *testing.T) {
	root := fixture(t)
	// This directory exists only in the parent's uncommitted working tree.
	cwd := filepath.Join(root, "uncommitted-dir")
	if e := os.Mkdir(cwd, 0700); e != nil {
		t.Fatal(e)
	}
	l, e := Acquire("parent", "orphan")
	if e != nil {
		t.Fatal(e)
	}
	defer testutil.Cleanup(t, l.Close)
	if _, e = l.Open(t.Context(), cwd, "orphan", false); e == nil {
		t.Fatal("expected missing cwd in HEAD")
	}
	if _, e = l.Load(t.Context(), cwd, "orphan"); e == nil {
		t.Fatal("resumed partial creation")
	}
	if _, e = os.Stat(filepath.Join(l.dir, "meta.json")); !errors.Is(e, os.ErrNotExist) {
		t.Fatalf("failed creation manifest retained: %v", e)
	}
	if _, e = os.Stat(filepath.Join(l.dir, "tree")); !errors.Is(e, os.ErrNotExist) {
		t.Fatalf("failed creation tree retained: %v", e)
	}
	if _, e = l.Open(t.Context(), root, "orphan", false); e != nil {
		t.Fatalf("same task cannot retry creation: %v", e)
	}
	// Also cover a crash between manifest persistence and git worktree add.
	p, e := Acquire("parent", "precreation")
	if e != nil {
		t.Fatal(e)
	}
	defer testutil.Cleanup(t, p.Close)
	p.Info = l.Info
	p.Info.TaskID = "precreation"
	p.Info.Path = filepath.Join(p.dir, "tree")
	p.Info.Removed = false
	if e = p.save(); e != nil {
		t.Fatal(e)
	}
	if _, e = p.LoadForRemoval(t.Context(), root, "precreation"); e != nil {
		t.Fatal(e)
	}
	if e = p.Remove(t.Context(), true); e != nil {
		t.Fatal(e)
	}
}
func TestParallelApplyPreservesBothChanges(t *testing.T) {
	root := fixture(t)
	base := strings.Repeat("unchanged line\n", 10000)
	put(t, filepath.Join(root, "same.txt"), base)
	rawGit(t, root, "add", ".")
	rawGit(t, root, "commit", "-m", "large file")
	a := openTask(t, t.Context(), root, "apply-first")
	b := openTask(t, t.Context(), root, "apply-second")
	put(t, filepath.Join(a.Info.Path, "same.txt"), "first\n"+strings.TrimPrefix(base, "unchanged line\n"))
	put(t, filepath.Join(b.Info.Path, "same.txt"), strings.TrimSuffix(base, "unchanged line\n")+"second\n")
	var wg sync.WaitGroup
	for _, l := range []*Lease{a, b} {
		wg.Go(func() {
			if _, e := l.Apply(t.Context(), nil); e != nil {
				t.Error(e)
			}
		})
	}
	wg.Wait()
	data, e := os.ReadFile(filepath.Join(root, "same.txt"))
	if e != nil || !strings.HasPrefix(string(data), "first\n") || !strings.HasSuffix(string(data), "second\n") {
		t.Fatal("parallel apply lost changes", e)
	}
}
func TestRemoveRetainsIgnoredArtifactsByDefault(t *testing.T) {
	root := fixture(t)
	put(t, filepath.Join(root, ".gitignore"), "artifact\n")
	rawGit(t, root, "add", ".")
	rawGit(t, root, "commit", "-m", "ignore")
	l := openTask(t, t.Context(), root, "ignored")
	put(t, filepath.Join(l.Info.Path, "artifact"), "build output")
	if e := l.Remove(t.Context(), false); e == nil {
		t.Fatal("discarded ignored file without opt-in")
	}
	if e := l.Remove(t.Context(), true); e != nil {
		t.Fatal(e)
	}
}

func TestDiffPreservesNewIgnoredTrackedFiles(t *testing.T) {
	for _, committed := range []bool{false, true} {
		t.Run(fmt.Sprintf("committed=%v", committed), func(t *testing.T) {
			root := fixture(t)
			put(t, filepath.Join(root, ".gitignore"), "result.txt\nartifact\n")
			rawGit(t, root, "add", ".")
			rawGit(t, root, "commit", "-m", "ignore")
			l := openTask(t, t.Context(), root, "tracked-ignored")
			put(t, filepath.Join(l.Info.Path, "result.txt"), "task result\n")
			put(t, filepath.Join(l.Info.Path, "artifact"), "ignored build output\n")
			rawGit(t, l.Info.Path, "add", "-f", "result.txt")
			if committed {
				rawGit(t, l.Info.Path, "commit", "-m", "result")
			}
			before := rawGit(t, l.Info.Path, "ls-files", "--stage")
			patch, e := l.Diff(t.Context())
			if e != nil || !strings.Contains(string(patch), "+task result") {
				t.Fatalf("lost tracked ignored result: %s %v", patch, e)
			}
			if strings.Contains(string(patch), "ignored build output") {
				t.Fatal("included untracked ignored build output")
			}
			if after := rawGit(t, l.Info.Path, "ls-files", "--stage"); after != before {
				t.Fatal("changed real staging state")
			}
			if _, e = l.Apply(t.Context(), nil); e != nil {
				t.Fatal(e)
			}
			if data, e := os.ReadFile(filepath.Join(root, "result.txt")); e != nil || string(data) != "task result\n" {
				t.Fatalf("result not applied: %q %v", data, e)
			}
			// Remove unrelated ignored output so the result itself must protect cleanup.
			if e = os.Remove(filepath.Join(l.Info.Path, "artifact")); e != nil {
				t.Fatal(e)
			}
			if e = l.Remove(t.Context(), false); e == nil {
				t.Fatal("default cleanup discarded task result")
			}
		})
	}
}

type recordingApplyCheckpoint struct {
	begin       int
	captured    []string
	finalized   []string
	capture     func(string) error
	finalizeErr error
}

func (c *recordingApplyCheckpoint) Begin() error { c.begin++; return nil }
func (c *recordingApplyCheckpoint) Capture(path string) error {
	if c.capture != nil {
		if err := c.capture(path); err != nil {
			return err
		}
	}
	c.captured = append(c.captured, path)
	return nil
}
func (c *recordingApplyCheckpoint) Finalize(path string) error {
	c.finalized = append(c.finalized, path)
	return c.finalizeErr
}

func TestApplyCheckpointPathsAndFileChanges(t *testing.T) {
	root := fixture(t)
	put(t, filepath.Join(root, "delete.txt"), "delete\n")
	put(t, filepath.Join(root, "mode.sh"), "#!/bin/sh\n")
	put(t, filepath.Join(root, "old name.txt"), "rename me\n")
	rawGit(t, root, "add", ".")
	rawGit(t, root, "commit", "-m", "apply fixtures")
	l := openTask(t, t.Context(), root, "checkpoint-paths")
	put(t, filepath.Join(l.Info.Path, "same.txt"), "modified\n")
	if err := os.Remove(filepath.Join(l.Info.Path, "delete.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(l.Info.Path, "mode.sh"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(l.Info.Path, "dir"), 0700); err != nil {
		t.Fatal(err)
	}
	renamed := filepath.Join("dir", "new \t\n-name.txt")
	if err := os.Rename(filepath.Join(l.Info.Path, "old name.txt"), filepath.Join(l.Info.Path, renamed)); err != nil {
		t.Fatal(err)
	}
	created := "new \t\n-file.bin"
	binary := []byte{0, 1, 2, 0, 255}
	if err := os.WriteFile(filepath.Join(l.Info.Path, created), binary, 0600); err != nil {
		t.Fatal(err)
	}
	cp := new(recordingApplyCheckpoint)
	changed, err := l.Apply(t.Context(), cp)
	if err != nil || !changed {
		t.Fatalf("apply changed=%v err=%v", changed, err)
	}
	if cp.begin != 1 {
		t.Fatalf("Begin calls = %d", cp.begin)
	}
	expected := map[string]bool{}
	for _, name := range []string{"same.txt", "delete.txt", "mode.sh", "old name.txt", renamed, created} {
		expected[filepath.Join(root, name)] = true
	}
	if len(cp.captured) != len(expected) {
		t.Fatalf("captured paths = %q, want %d", cp.captured, len(expected))
	}
	for _, path := range cp.captured {
		if !expected[path] {
			t.Errorf("unexpected captured path %q", path)
		}
		delete(expected, path)
	}
	for path := range expected {
		t.Errorf("missing captured path %q", path)
	}
	if len(cp.finalized) != len(cp.captured) {
		t.Fatalf("finalized = %q, captured = %q", cp.finalized, cp.captured)
	}
	for i := range cp.captured {
		if cp.finalized[i] != cp.captured[i] {
			t.Errorf("Finalize[%d] = %q, want %q", i, cp.finalized[i], cp.captured[i])
		}
	}
	if data, err := os.ReadFile(filepath.Join(root, "same.txt")); err != nil || string(data) != "modified\n" {
		t.Fatalf("modified file = %q, %v", data, err)
	}
	for _, name := range []string{"delete.txt", "old name.txt"} {
		if _, err := os.Lstat(filepath.Join(root, name)); !os.IsNotExist(err) {
			t.Errorf("%s still exists: %v", name, err)
		}
	}
	if info, err := os.Stat(filepath.Join(root, "mode.sh")); err != nil || info.Mode().Perm()&0100 == 0 {
		t.Errorf("executable mode not applied: %v %v", info, err)
	}
	if data, err := os.ReadFile(filepath.Join(root, renamed)); err != nil || string(data) != "rename me\n" {
		t.Errorf("renamed file = %q, %v", data, err)
	}
	if data, err := os.ReadFile(filepath.Join(root, created)); err != nil || !bytes.Equal(data, binary) {
		t.Errorf("created binary = %v, %v", data, err)
	}
}

func TestApplyCheckpointSkippedForEmptyConflictAndUnsupportedType(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		root := fixture(t)
		l := openTask(t, t.Context(), root, "empty")
		cp := new(recordingApplyCheckpoint)
		changed, err := l.Apply(t.Context(), cp)
		if err != nil || changed || cp.begin != 0 {
			t.Fatalf("changed=%v begin=%d err=%v", changed, cp.begin, err)
		}
	})
	t.Run("conflict", func(t *testing.T) {
		root := fixture(t)
		l := openTask(t, t.Context(), root, "conflict")
		put(t, filepath.Join(l.Info.Path, "same.txt"), "task\n")
		put(t, filepath.Join(root, "same.txt"), "parent\n")
		cp := new(recordingApplyCheckpoint)
		changed, err := l.Apply(t.Context(), cp)
		if err == nil || changed || cp.begin != 0 {
			t.Fatalf("changed=%v begin=%d err=%v", changed, cp.begin, err)
		}
	})
	t.Run("symlink", func(t *testing.T) {
		root := fixture(t)
		l := openTask(t, t.Context(), root, "symlink")
		if err := os.Symlink("same.txt", filepath.Join(l.Info.Path, "link")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		cp := new(recordingApplyCheckpoint)
		changed, err := l.Apply(t.Context(), cp)
		if err == nil || changed || cp.begin != 0 || !strings.Contains(err.Error(), "checkpoint does not support") {
			t.Fatalf("changed=%v begin=%d err=%v", changed, cp.begin, err)
		}
		if _, err := os.Lstat(filepath.Join(root, "link")); !os.IsNotExist(err) {
			t.Fatalf("symlink was applied: %v", err)
		}
		changed, err = l.Apply(t.Context(), nil)
		if err != nil || !changed {
			t.Fatalf("apply without checkpoint changed=%v err=%v", changed, err)
		}
		if target, err := os.Readlink(filepath.Join(root, "link")); err != nil || target != "same.txt" {
			t.Fatalf("symlink without checkpoint = %q, %v", target, err)
		}
	})
}

func TestCheckpointPathsRejectGitlink(t *testing.T) {
	raw := []byte(":160000 160000 1111111 2222222 M\x00submodule\x00")
	if _, err := parseChanges(raw, true); err == nil || !strings.Contains(err.Error(), "checkpoint does not support") {
		t.Fatalf("gitlink plan err=%v", err)
	}
}

func TestApplyCheckpointCaptureFailurePreventsWrites(t *testing.T) {
	root := fixture(t)
	l := openTask(t, t.Context(), root, "capture-failure")
	put(t, filepath.Join(l.Info.Path, "same.txt"), "modified\n")
	put(t, filepath.Join(l.Info.Path, "new.txt"), "new\n")
	captureErr := errors.New("capture failed")
	cp := &recordingApplyCheckpoint{finalizeErr: errors.New("finalize failed")}
	cp.capture = func(string) error {
		if len(cp.captured) == 1 {
			return captureErr
		}
		return nil
	}
	changed, err := l.Apply(t.Context(), cp)
	if changed || !errors.Is(err, captureErr) || !errors.Is(err, cp.finalizeErr) {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	if data, readErr := os.ReadFile(filepath.Join(root, "same.txt")); readErr != nil || string(data) != "base\n" {
		t.Fatalf("file written after Capture failure: %q %v", data, readErr)
	}
	if _, statErr := os.Stat(filepath.Join(root, "new.txt")); !os.IsNotExist(statErr) {
		t.Fatalf("new file written after Capture failure: %v", statErr)
	}
	if len(cp.captured) != 1 || len(cp.finalized) != 1 || cp.finalized[0] != cp.captured[0] {
		t.Fatalf("captured=%q finalized=%q", cp.captured, cp.finalized)
	}
}

func TestApplyCheckpointFinalizesAfterApplyError(t *testing.T) {
	root := fixture(t)
	l := openTask(t, t.Context(), root, "apply-error")
	put(t, filepath.Join(l.Info.Path, "same.txt"), "modified\n")
	cp := &recordingApplyCheckpoint{}
	cp.capture = func(path string) error {
		// The preflight has already passed. Simulate an external write before
		// git's real apply to exercise its error cleanup path.
		return os.WriteFile(path, []byte("external\n"), 0600)
	}
	changed, err := l.Apply(t.Context(), cp)
	if err == nil || changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	if len(cp.captured) != 1 || len(cp.finalized) != 1 || cp.finalized[0] != cp.captured[0] {
		t.Fatalf("captured=%q finalized=%q", cp.captured, cp.finalized)
	}
	if data, readErr := os.ReadFile(filepath.Join(root, "same.txt")); readErr != nil || string(data) != "external\n" {
		t.Fatalf("unexpected parent state: %q %v", data, readErr)
	}
}

func TestWorktreePreservesTrailingSpaceInRepositoryPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows normalizes trailing spaces in directory names")
	}
	root := fixture(t)
	moved := filepath.Join(t.TempDir(), "project ")
	if err := os.Rename(root, moved); err != nil {
		t.Fatal(err)
	}
	l := openTask(t, t.Context(), moved, "space")
	want, err := canonical(moved)
	if err != nil || l.Info.Repository != want {
		t.Fatalf("repository=%q want=%q err=%v", l.Info.Repository, want, err)
	}
}

func TestInventoryReportsOrphansAndChanges(t *testing.T) {
	repo := fixture(t)
	task := openTask(t, t.Context(), repo, "review")
	check := func(reg, changes string) {
		t.Helper()
		rows, err := Inventory(t.Context())
		if err != nil || len(rows) != 1 || rows[0].Parent != "parent" || rows[0].Task != "review" || rows[0].Session != "missing" || rows[0].Registration != reg || rows[0].Changes != changes {
			t.Fatalf("inventory = %+v, %v", rows, err)
		}
	}
	check("registered", "clean-at-base")
	put(t, filepath.Join(task.Info.Path, "new.txt"), "retain")
	check("registered", "working-copy-changed")
	admin := rawGit(t, task.Info.Path, "rev-parse", "--absolute-git-dir")
	if err := os.Rename(admin, admin+".missing"); err != nil {
		t.Fatal(err)
	}
	check("missing", "unknown")
}

func TestMissingTaskLookupLeavesNoFilesAndOldLocksStayHidden(t *testing.T) {
	fixture(t)
	if _, err := AcquireExisting("parent", "mistyped"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing lookup: %v", err)
	}
	if _, err := os.Stat(fs.NekocodeDataDir("worktrees")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("lookup created worktree storage: %v", err)
	}
	// Older clients left a permanent lock on a failed lookup.
	l, err := Acquire("parent", "mistyped")
	if err != nil {
		t.Fatal(err)
	}
	testutil.Cleanup(t, l.Close)
	rows, err := Inventory(t.Context())
	if err != nil || len(rows) != 0 {
		t.Fatalf("read-only lookup added worktree: %+v, %v", rows, err)
	}
	put(t, filepath.Join(l.dir, "recovery.txt"), "retained data")
	rows, err = Inventory(t.Context())
	if err != nil || len(rows) != 1 || rows[0].Task != "mistyped" || rows[0].Registration != "unknown" {
		t.Fatalf("unknown working data omitted: %+v, %v", rows, err)
	}
}

func TestAcquireExistingRecoversLostLockForRetainedWorktree(t *testing.T) {
	repo := fixture(t)
	l := openTask(t, t.Context(), repo, "retained")
	testutil.Cleanup(t, l.Close)
	if err := os.Remove(filepath.Join(l.dir, "active.lock")); err != nil {
		t.Fatal(err)
	}
	l, err := AcquireExisting("parent", "retained")
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, l.Close)
	if _, err := l.Load(t.Context(), repo, "retained"); err != nil {
		t.Fatal(err)
	}
	other, err := AcquireExisting("parent", "retained")
	if other != nil {
		testutil.Cleanup(t, other.Close)
	}
	if err == nil {
		t.Fatal("second reader admitted while retained checkout locked")
	}
}

func TestRemovalProtectsDetachedHeadEvenForAnEmptyPatch(t *testing.T) {
	for _, retry := range []bool{false, true} {
		t.Run(fmt.Sprintf("retry-%t", retry), func(t *testing.T) {
			root := fixture(t)
			l := openTask(t, t.Context(), root, "detached")
			if retry {
				rawGit(t, root, "worktree", "lock", l.Info.Path)
				if err := l.Remove(t.Context(), false); err == nil || !l.Info.Removing {
					t.Fatalf("setup interrupted removal: %v", err)
				}
				rawGit(t, root, "worktree", "unlock", l.Info.Path)
			}
			rawGit(t, l.Info.Path, "commit", "--allow-empty", "-m", "private milestone")
			head := rawGit(t, l.Info.Path, "rev-parse", "HEAD")
			if err := l.Remove(t.Context(), false); err == nil || !strings.Contains(err.Error(), "HEAD") {
				t.Fatalf("removed unique commit: %v", err)
			}
			if retry {
				rawGit(t, root, "tag", "saved-milestone", head)
				if err := l.Remove(t.Context(), false); err != nil {
					t.Fatal(err)
				}
			} else if err := l.Remove(t.Context(), true); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRemovalProtectsInitialHeadWhenOriginalRefIsGone(t *testing.T) {
	root := fixture(t)
	base := rawGit(t, root, "rev-parse", "HEAD")
	rawGit(t, root, "commit", "--allow-empty", "-m", "milestone")
	l := openTask(t, t.Context(), root, "milestone")
	rawGit(t, root, "reset", "--hard", base)
	if err := l.Remove(t.Context(), false); err == nil {
		t.Fatal("removed last checkout pointing at original milestone")
	}
}

func TestWorktreeInventoryReportsHiddenIndexChanges(t *testing.T) {
	for _, flag := range []string{"--assume-unchanged", "--skip-worktree"} {
		t.Run(flag, func(t *testing.T) {
			root := fixture(t)
			l := openTask(t, t.Context(), root, "flags")
			rawGit(t, l.Info.Path, "update-index", flag, "same.txt")
			put(t, filepath.Join(l.Info.Path, "same.txt"), "local edit\n")
			rows, err := Inventory(t.Context())
			if err != nil || len(rows) != 1 || rows[0].Changes != "index-flags-not-checked" {
				t.Fatalf("inventory rows=%+v err=%v", rows, err)
			}
			if err := l.Remove(t.Context(), false); err == nil {
				t.Fatal("removed hidden changes")
			}
		})
	}
}

func TestRemovalRetryProtectsHeadOfMissingCheckout(t *testing.T) {
	root := fixture(t)
	l := openTask(t, t.Context(), root, "pending")
	rawGit(t, root, "worktree", "lock", l.Info.Path)
	if err := l.Remove(t.Context(), false); err == nil || !l.Info.Removing {
		t.Fatalf("expected pending removal: %v", err)
	}
	rawGit(t, root, "worktree", "unlock", l.Info.Path)
	rawGit(t, l.Info.Path, "commit", "--allow-empty", "-m", "work after interruption")
	if err := os.Rename(l.Info.Path, filepath.Join(t.TempDir(), "moved")); err != nil {
		t.Fatal(err)
	}
	if err := l.Remove(t.Context(), false); err == nil || !strings.Contains(err.Error(), "HEAD") {
		t.Fatalf("missing checkout registration lost: %v", err)
	}
	if !strings.Contains(rawGit(t, root, "worktree", "list", "--porcelain"), l.Info.Path) {
		t.Fatal("registered HEAD lost")
	}
}

func TestInventoryUsesSourceHeadForFreshSnapshot(t *testing.T) {
	root := fixture(t)
	l, err := Acquire("parent", "snapshot")
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, l.Close)
	if _, err = l.OpenSnapshot(t.Context(), root, "snapshot"); err != nil {
		t.Fatal(err)
	}
	rows, err := Inventory(t.Context())
	if err != nil || len(rows) != 1 || rows[0].Changes != "clean-at-base" {
		t.Fatalf("fresh snapshot: %+v %v", rows, err)
	}
}

func TestRemovalDoesNotRelyOnAnotherLinkedWorktree(t *testing.T) {
	root := fixture(t)
	first := openTask(t, t.Context(), root, "first")
	second := openTask(t, t.Context(), root, "second")
	rawGit(t, first.Info.Path, "commit", "--allow-empty", "-m", "task-only milestone")
	head := rawGit(t, first.Info.Path, "rev-parse", "HEAD")
	rawGit(t, second.Info.Path, "checkout", "--detach", head)
	start := make(chan struct{})
	done := make(chan error, 2)
	for _, l := range []*Lease{first, second} {
		go func() { <-start; done <- l.Remove(t.Context(), false) }()
	}
	close(start)
	for range 2 {
		if err := <-done; err == nil || !strings.Contains(err.Error(), "HEAD") {
			t.Errorf("removal relied on another task: %v", err)
		}
	}
	if t.Failed() {
		return
	}
	// The other registration no longer even has a checkout.
	if err := os.Rename(second.Info.Path, filepath.Join(t.TempDir(), "moved")); err != nil {
		t.Fatal(err)
	}
	if err := first.Remove(t.Context(), false); err == nil || !strings.Contains(err.Error(), "HEAD") {
		t.Fatalf("removal accepted a prunable worktree: %v", err)
	}
	// An unbranched commit held by the main worktree is retained.
	rawGit(t, root, "checkout", "--detach", head)
	if err := first.Remove(t.Context(), false); err != nil {
		t.Fatalf("commit retained by main worktree: %v", err)
	}
}

func TestRemovalPreservesPopulatedSubmodule(t *testing.T) {
	root := fixture(t)
	module := t.TempDir()
	rawGit(t, module, "init")
	rawGit(t, module, "config", "user.email", "fixture@example.invalid")
	rawGit(t, module, "config", "user.name", "Fixture")
	put(t, filepath.Join(module, "doc"), "base\n")
	put(t, filepath.Join(module, ".gitignore"), "local\n")
	rawGit(t, module, "add", ".")
	rawGit(t, module, "commit", "-m", "fixture")
	rawGit(t, root, "-c", "protocol.file.allow=always", "submodule", "add", module, "library")
	rawGit(t, root, "config", "-f", ".gitmodules", "submodule.library.ignore", "dirty")
	rawGit(t, root, "add", ".")
	rawGit(t, root, "commit", "-m", "add library")
	untouched := openTask(t, t.Context(), root, "unpopulated")
	if err := untouched.Remove(t.Context(), false); err != nil {
		t.Fatalf("unpopulated submodule: %v", err)
	}
	task := openTask(t, t.Context(), root, "edited")
	rawGit(t, task.Info.Path, "-c", "protocol.file.allow=always", "submodule", "update", "--init")
	checkout := filepath.Join(task.Info.Path, "library")
	for _, name := range []string{"doc", "local"} {
		file := filepath.Join(checkout, name)
		put(t, file, "keep\n")
		if err := task.Remove(t.Context(), false); err == nil {
			t.Fatal("ordinary removal accepted populated submodule")
		}
		if _, err := task.Load(t.Context(), root, "edited"); err != nil {
			t.Fatalf("checkout no longer accessible for review: %v", err)
		}
		if data, err := os.ReadFile(file); err != nil || string(data) != "keep\n" {
			t.Fatalf("submodule change missing: %q %v", data, err)
		}
		if name == "doc" {
			rawGit(t, checkout, "restore", "doc")
		}
	}
	if err := task.Remove(t.Context(), true); err != nil {
		t.Fatalf("explicit discard: %v", err)
	}
}

func TestPatchUnaffectedByDiffContextPreference(t *testing.T) {
	ctx := t.Context()
	root := fixture(t)
	put(t, filepath.Join(root, "same.txt"), "first\nsecond\nthird\n")
	rawGit(t, root, "commit", "-am", "three lines")
	l := openTask(t, ctx, root, "context")
	put(t, filepath.Join(l.Info.Path, "same.txt"), "first\nchanged\nthird\n")
	patch, err := l.Diff(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rawGit(t, root, "config", "diff.context", "0")
	if s, err := l.Verify(ctx); err != nil || !s.Forward || s.Reverse {
		t.Fatalf("clean parent: %+v %v", s, err)
	}
	if changed, err := l.ApplyReviewed(ctx, nil, PatchID(patch)); !changed || err != nil {
		t.Fatalf("apply: %v %v", changed, err)
	}
	if s, err := l.Verify(ctx); err != nil || s.Forward || !s.Reverse {
		t.Fatalf("after apply: %+v %v", s, err)
	}
}

func TestApplyPreservesConcurrentWhitespaceChanges(t *testing.T) {
	ctx := t.Context()
	root := fixture(t)
	path := filepath.Join(root, "same.txt")
	put(t, path, "first\nlabel = 'a b'\nlast\n")
	rawGit(t, root, "commit", "-am", "label")
	rawGit(t, root, "config", "apply.ignoreWhitespace", "change")
	l := openTask(t, ctx, root, "whitespace")
	put(t, filepath.Join(l.Info.Path, "same.txt"), "first\nlabel = 'new'\nlast\n")
	patch, err := l.Diff(ctx)
	if err != nil {
		t.Fatal(err)
	}
	local := "first\nlabel = 'a  b'\nlast\n"
	put(t, path, local)
	if s, err := l.Verify(ctx); err != nil || s.Forward {
		t.Errorf("unexpected verification: %+v %v", s, err)
	}
	cp := new(recordingApplyCheckpoint)
	if changed, err := l.ApplyReviewed(ctx, cp, PatchID(patch)); changed || !errors.Is(err, ErrApplyCheck) || cp.begin != 0 {
		t.Errorf("unexpected apply: %v %v, checkpoint %d", changed, err, cp.begin)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != local {
		t.Fatalf("parent changed: %q %v", got, err)
	}
}
