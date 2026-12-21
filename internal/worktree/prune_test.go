package worktree

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nekocode/internal/filelock"
	"nekocode/internal/fs"
	"nekocode/internal/testutil"
)

func TestPruneSnapshotBaseline(t *testing.T) {
	root := fixture(t)
	ctx := t.Context()
	put(t, filepath.Join(root, "same.txt"), "original index")
	rawGit(t, root, "add", "same.txt")
	put(t, filepath.Join(root, "same.txt"), "parent edit")
	put(t, filepath.Join(root, ".gitignore"), "private\n")
	put(t, filepath.Join(root, "new"), "inherited")
	paths := map[string]string{}
	for _, id := range []string{"unchanged", "ignored", "staged", "edited", "missing", "active", "locked", "legacy", "intent", "applied"} {
		l, err := Acquire("parent", id)
		if err != nil {
			t.Fatal(err)
		}
		if id == "intent" {
			put(t, filepath.Join(root, "empty"), "")
			rawGit(t, root, "add", "-N", "empty")
		}
		info, err := l.OpenSnapshot(ctx, root, id)
		if err != nil {
			t.Fatal(err)
		}
		paths[id] = info.Path
		switch id {
		case "intent":
			rawGit(t, info.Path, "add", "empty")
		case "applied":
			put(t, filepath.Join(info.Path, "delivered"), "done")
			if changed, err := l.Apply(ctx, nil); !changed || err != nil {
				t.Fatalf("apply %v %v", changed, err)
			}
		case "ignored":
			put(t, filepath.Join(info.Path, "private"), "keep")
		case "staged":
			rawGit(t, info.Path, "add", "same.txt")
		case "edited":
			put(t, filepath.Join(info.Path, "same.txt"), "worker edit")
		case "missing":
			if err := os.Remove(filepath.Join(info.Path, "new")); err != nil {
				t.Fatal(err)
			}
		case "locked":
			rawGit(t, root, "worktree", "lock", info.Path)
		case "active":
			defer testutil.Cleanup(t, l.Close)
			continue
		case "legacy":
			l.Info.IndexDigest = ""
			if err := l.save(); err != nil {
				t.Fatal(err)
			}
		}
		testutil.Cleanup(t, l.Close)
	}
	for _, execute := range []bool{false, true} {
		rows, err := Prune(ctx, root, "other", execute, "")
		if err != nil || len(rows) != len(paths) {
			t.Fatalf("prune: %+v %v", rows, err)
		}
		for _, r := range rows {
			want := "retained"
			if r.Task == "unchanged" {
				want = "eligible"
				if execute {
					want = "removed"
				}
			}
			if r.Status != want {
				t.Errorf("want %s got %+v", want, r)
			}
			if _, err := os.Stat(r.Path); os.IsNotExist(err) != (want == "removed") {
				t.Errorf("path state %+v: %v", r, err)
			}
		}
	}
	if refs := rawGit(t, root, "for-each-ref", "--format=%(refname)", "refs/nekocode/snapshots/parent"); strings.Contains(refs, "unchanged") {
		t.Fatalf("ref leaked %s", refs)
	}
	if _, err := Prune(ctx, root, "other", true, "parent/edited"); err == nil {
		t.Fatal("mixed bulk and force")
	}
	if _, err := Prune(ctx, root, "other", false, "parent/active"); err == nil {
		t.Fatal("discarded active task")
	}
	if rows, err := Prune(ctx, root, "other", false, "parent/edited"); err != nil || len(rows) != 1 || rows[0].Status != "removed" {
		t.Fatalf("discard %+v %v", rows, err)
	}
	if _, err := os.Stat(paths["staged"]); err != nil {
		t.Fatal(err)
	}
}

func TestPruneRequiresMissingSessionAndIdleCheckout(t *testing.T) {
	root := fixture(t)
	ctx := t.Context()
	l := openTask(t, ctx, root, "task")
	testutil.Cleanup(t, l.Close)
	dir := filepath.Join(fs.NekocodeDataDir("sessions"), "parent")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	skip := func(current string) {
		t.Helper()
		if rows, err := Prune(ctx, root, current, true, ""); err != nil || len(rows) > 0 {
			t.Fatalf("not orphan: %+v %v", rows, err)
		}
		if _, err := Prune(ctx, root, current, false, "parent/task"); err == nil {
			t.Fatal("discard ignored session guard")
		}
	}
	skip("other")
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	skip("parent")
	lock, err := filelock.SessionActivity(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	skip("other")
	testutil.Cleanup(t, lock.Close)
	if rows, err := Prune(ctx, root, "other", true, ""); err != nil || len(rows) != 1 || rows[0].Status != "removed" {
		t.Fatalf("cleanup: %+v %v", rows, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("session directory recreated")
	}
}

func TestPruneRemovedMetadata(t *testing.T) {
	root := fixture(t)
	ctx := t.Context()
	l := openTask(t, ctx, root, "gone")
	if err := l.Remove(ctx, true); err != nil {
		t.Fatal(err)
	}
	check := func(execute bool, want string) {
		t.Helper()
		rows, err := Prune(ctx, root, "other", execute, "")
		if err != nil || len(rows) != 1 || rows[0].Status != want {
			t.Fatalf("prune: %+v %v", rows, err)
		}
	}
	check(true, "retained")
	testutil.Cleanup(t, l.Close)
	check(false, "eligible")
	put(t, l.Info.Path, "reappeared")
	check(true, "retained")
	if err := os.Remove(l.Info.Path); err != nil {
		t.Fatal(err)
	}
	check(true, "removed")
	if _, err := os.Stat(l.dir); !os.IsNotExist(err) {
		t.Fatalf("task directory remains: %v", err)
	}
}

func TestPruneAfterTaskRenamedWorkingDirectory(t *testing.T) {
	root := fixture(t)
	sub := filepath.Join(root, "module")
	if err := os.Mkdir(sub, 0700); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(sub, "file"), "base")
	rawGit(t, root, "add", "module")
	rawGit(t, root, "commit", "-m", "module")
	l := openTask(t, t.Context(), sub, "rename")
	if err := os.Rename(l.Info.Cwd, filepath.Join(l.Info.Path, "renamed")); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Open(t.Context(), sub, "rename", true); err == nil {
		t.Fatal("resume accepted missing working directory")
	}
	testutil.Cleanup(t, l.Close)
	if rows, err := Prune(t.Context(), root, "other", true, ""); err != nil || len(rows) != 1 || rows[0].Status != "retained" {
		t.Fatalf("automatic prune: %+v %v", rows, err)
	}
	if rows, err := Prune(t.Context(), root, "other", false, "parent/rename"); err != nil || len(rows) != 1 || rows[0].Status != "removed" {
		t.Fatalf("explicit discard: %+v %v", rows, err)
	}
}

// Git stores both of these checkouts with LF blobs. Reclaim only copies
// whose bytes still match what Git produced when the task was created.
func TestPruneCheckoutBytes(t *testing.T) {
	for _, kind := range []string{"snapshot", "worktree"} {
		for _, scenario := range []string{"unchanged", "lf", "mixed", "attributes-changed", "legacy"} {
			t.Run(kind+"-"+scenario, func(t *testing.T) {
				root := fixture(t)
				ctx := t.Context()
				const original = "first\r\nlast\r\n"
				put(t, filepath.Join(root, ".gitattributes"), "same.txt text eol=crlf\n")
				put(t, filepath.Join(root, "same.txt"), original)
				rawGit(t, root, "add", ".")
				rawGit(t, root, "commit", "-m", "CRLF checkout")
				l, err := Acquire("parent", "eol")
				testutil.Check(t, err)
				if kind == "snapshot" {
					_, err = l.OpenSnapshot(ctx, root, "eol")
				} else {
					_, err = l.Open(ctx, root, "eol", false)
				}
				testutil.Check(t, err)
				path := filepath.Join(l.Info.Path, "same.txt")
				if got, err := os.ReadFile(path); err != nil || string(got) != original {
					t.Fatalf("initial checkout: %q %v", got, err)
				}
				want := original
				switch scenario {
				case "legacy":
					l.Info.CheckoutDigest = ""
					testutil.Check(t, l.save())
				case "attributes-changed":
					put(t, filepath.Join(root, ".git", "info", "attributes"), "same.txt text eol=lf\n")
					fallthrough
				case "lf":
					want = "first\nlast\n"
				case "mixed":
					want = "first\r\nlast\n"
				}
				if want != original {
					put(t, path, want)
					// Refresh Git's stat cache without changing the normalized blob.
					rawGit(t, l.Info.Path, "add", "same.txt")
					if status := rawGit(t, l.Info.Path, "status", "--porcelain"); status != "" {
						t.Fatalf("expected Git to report a clean checkout, got %q", status)
					}
					if err := l.Remove(ctx, false); err == nil {
						t.Fatal("ordinary removal discarded a checkout-only edit")
					}
				}
				testutil.Check(t, l.Close())
				for _, apply := range []bool{false, true} {
					rows, err := Prune(ctx, root, "other", apply, "")
					testutil.Check(t, err)
					status := "retained"
					if scenario == "unchanged" {
						status = "eligible"
						if apply {
							status = "removed"
						}
					}
					if len(rows) != 1 || rows[0].Status != status {
						t.Fatalf("apply=%v: want %s, got %+v", apply, status, rows)
					}
					got, err := os.ReadFile(path)
					if status == "removed" {
						if !os.IsNotExist(err) {
							t.Fatalf("checkout not removed: %v", err)
						}
					} else if err != nil || string(got) != want {
						t.Fatalf("prune changed file: %q %v", got, err)
					}
				}
			})
		}
	}
}
