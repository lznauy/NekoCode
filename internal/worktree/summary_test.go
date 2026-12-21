package worktree

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHandoffRetainsAppliedCheckouts(t *testing.T) {
	for _, scenario := range []string{"redundant", "parent-edited", "resumed", "staged", "ignored"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			root := fixture(t)
			put(t, filepath.Join(root, "inherited"), "original user edits")
			put(t, filepath.Join(root, ".gitignore"), "ignored\n")
			l, err := Acquire("parent", "task")
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			if _, err = l.OpenSnapshot(ctx, root, "task"); err != nil {
				t.Fatal(err)
			}
			path := l.Info.Path
			if s, err := l.Summarize(ctx); err != nil || s.State != "none" || s.Files != 0 {
				t.Fatalf("snapshot %+v %v", s, err)
			}
			put(t, filepath.Join(path, "same.txt"), "changed\n")
			put(t, filepath.Join(path, "binary file"), "a\x00b")
			s, err := l.Summarize(ctx)
			if err != nil || s.State != "changed" || s.Files != 2 || s.Binary != 1 || s.Added != 1 || s.Deleted != 1 {
				t.Fatalf("handoff %+v %v", s, err)
			}
			if changed, err := l.Apply(ctx, nil); !changed || err != nil {
				t.Fatalf("apply %v %v", changed, err)
			}
			if s, err = l.Summarize(ctx); err != nil || s.State != "applied" {
				t.Fatalf("application %+v %v", s, err)
			}
			switch scenario {
			case "parent-edited":
				put(t, filepath.Join(root, "same.txt"), "new parent edit")
			case "resumed":
				put(t, filepath.Join(path, "same.txt"), "more work")
				if s, err = l.Summarize(ctx); err != nil || s.State != "changed" {
					t.Fatalf("resume %+v %v", s, err)
				}
			case "staged":
				rawGit(t, path, "add", "same.txt")
			case "ignored":
				put(t, filepath.Join(path, "ignored"), "local")
			}
			if err := l.Close(); err != nil {
				t.Fatal(err)
			}
			err = ReclaimDeletedTask(ctx, root, "parent", "task")
			_, stat := os.Stat(path)
			if err == nil || stat != nil {
				t.Fatalf("unsafe reclaim %v stat %v", err, stat)
			}
		})
	}
}

func TestReclaimDeletedTaskFromSubdirectory(t *testing.T) {
	root := fixture(t)
	subdir := filepath.Join(root, "app")
	if err := os.Mkdir(subdir, 0700); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(subdir, "file"), "tracked")
	rawGit(t, root, "add", ".")
	rawGit(t, root, "commit", "-m", "subproject")
	l := openTask(t, t.Context(), subdir, "subdir")
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if err := ReclaimDeletedTask(t.Context(), subdir, "parent", "subdir"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(l.Info.Path); !os.IsNotExist(err) {
		t.Fatalf("checkout not reclaimed: %v", err)
	}
}

func TestRetainAppliedNestedDeletion(t *testing.T) {
	for _, scenario := range []string{"removed", "recreated", "dangling-link"} {
		t.Run(scenario, func(t *testing.T) {
			root := fixture(t)
			dir := filepath.Join(root, "package", "nested")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			name := filepath.Join(dir, "last")
			put(t, name, "last file")
			rawGit(t, root, "add", ".")
			rawGit(t, root, "commit", "-m", "nested")
			l := openTask(t, t.Context(), root, "delete")
			if err := os.Remove(filepath.Join(l.Info.Path, "package", "nested", "last")); err != nil {
				t.Fatal(err)
			}
			if changed, err := l.Apply(t.Context(), nil); !changed || err != nil {
				t.Fatalf("apply: %v %v", changed, err)
			}
			if err := l.Close(); err != nil {
				t.Fatal(err)
			}
			if scenario == "dangling-link" {
				if err := os.Symlink("missing", filepath.Join(root, "package")); err != nil {
					t.Skip(err)
				}
			}
			if scenario == "recreated" {
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				put(t, name, "restored")
			}
			err := ReclaimDeletedTask(t.Context(), root, "parent", "delete")
			if err == nil {
				t.Fatal("applied checkout was reclaimed")
			}
			if _, stat := os.Stat(l.Info.Path); stat != nil {
				t.Fatalf("unexpected checkout state %v", stat)
			}
		})
	}
}

func TestResumedHandoffAfterParentUndo(t *testing.T) {
	ctx := t.Context()
	root := fixture(t)
	l := openTask(t, ctx, root, "resume")
	put(t, filepath.Join(l.Info.Path, "same.txt"), "delivered\n")
	if changed, err := l.Apply(ctx, nil); !changed || err != nil {
		t.Fatalf("apply %v %v", changed, err)
	}
	recorded := l.Info.AppliedPatchID
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(root, "same.txt"), "base\n")
	resumed, err := AcquireExisting("parent", "resume")
	if err != nil {
		t.Fatal(err)
	}
	defer resumed.Close()
	if _, err = resumed.Open(ctx, root, "resume", true); err != nil {
		t.Fatal(err)
	}
	if s, err := resumed.Summarize(ctx); err != nil || s.State != "changed" || resumed.Info.AppliedPatchID != recorded {
		t.Fatalf("undo: %+v %v", s, err)
	}
	put(t, filepath.Join(root, "same.txt"), "different\n")
	if s, err := resumed.Summarize(ctx); err != nil || s.State != "unknown" {
		t.Fatalf("divergence: %+v %v", s, err)
	}
}

func TestSummaryCountsEmptyFileWithoutPatch(t *testing.T) {
	ctx := t.Context()
	root := fixture(t)
	l, err := Acquire("parent", "task")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, err = l.OpenSnapshot(ctx, root, "task"); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(l.Info.Path, "empty"), "")
	s, err := l.Summarize(ctx)
	if err != nil || s.State != "changed" || s.Files != 1 || s.Added != 0 || s.Deleted != 0 {
		t.Fatalf("empty file summary %+v %v", s, err)
	}
}

func TestListLegacyHandoffDoesNotImplyDelivery(t *testing.T) {
	l := openTask(t, t.Context(), fixture(t), "legacy")
	l.Info.Changes.State = "pending"
	l.Info.Changes.Files = 1
	if err := l.save(); err != nil {
		t.Fatal(err)
	}
	rows, err := List("parent")
	if err != nil || len(rows) != 1 || rows[0].Changes.State != "changed" || rows[0].Changes.Files != 1 || rows[0].AppliedPatchID != "" {
		t.Fatalf("legacy summary: %+v %v", rows, err)
	}
}
