package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"nekocode/agent/prompt"
	"nekocode/internal/testutil"
	"nekocode/internal/worktree"
	"nekocode/tools/permission"
)

func TestNewAtPinsIndependentProjectsWithoutChdir(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	before, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{t.TempDir(), t.TempDir()} {
		bot, err := NewAt(root)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := bot.Close(); err != nil {
				t.Error(err)
			}
		})
		if bot.cwd != root || bot.toolbox.Workspace().Primary() != root {
			t.Fatalf("bot escaped project %q", root)
		}
		path, _, allowed, err := bot.toolbox.Workspace().CheckWrite("file.txt")
		if err != nil || !allowed || path != filepath.Join(root, "file.txt") {
			t.Fatalf("path=%q allowed=%v err=%v", path, allowed, err)
		}
	}
	after, err := os.Getwd()
	if err != nil || after != before {
		t.Fatalf("cwd changed: %q -> %q err=%v", before, after, err)
	}
}

func TestRestoredWorktreeRootsAuthorizeOnlyItsOwnWritableTargets(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	checkout, sibling, extra := t.TempDir(), t.TempDir(), t.TempDir()
	if err := permission.NewStore(checkout).RememberWorkspaceRoot(permission.WorkspaceRoot{Path: extra, Access: "read-write"}); err != nil {
		t.Fatal(err)
	}
	worker, err := worktreeWorkspace(worktree.Info{Cwd: checkout})
	if err != nil {
		t.Fatal(err)
	}
	other, err := worktreeWorkspace(worktree.Info{Cwd: sibling})
	if err != nil {
		t.Fatal(err)
	}
	env := workspaceEnvironment(worker, "")
	if !slices.ContainsFunc(env.Roots, func(root prompt.Root) bool { return root.Path == extra && root.Access == "read-write" }) {
		t.Fatalf("restored scope missing from worker prompt: %+v", env)
	}
	path := filepath.Join(extra, "report.txt")
	if _, _, allowed, err := worker.CheckWrite(path); err != nil || !allowed {
		t.Fatalf("checkout failed to restore grant: %v", err)
	}
	if _, _, allowed, err := other.CheckWrite(path); err != nil || allowed {
		t.Fatalf("sibling has unexpected authority: allowed=%t err=%v", allowed, err)
	}

}

func TestTemporaryWorktreeGitMetadataReadOnly(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	parent, err := os.MkdirTemp("/tmp", "neko-linked-")
	if err != nil {
		t.Skipf("temporary workspace unavailable: %v", err)
	}
	t.Cleanup(func() { testutil.Check(t, os.RemoveAll(parent)) })
	common := filepath.Join(parent, ".git")
	if err := os.Mkdir(common, 0700); err != nil {
		t.Fatal(err)
	}
	info := worktree.Info{Cwd: t.TempDir(), Repository: parent, CommonDir: common}
	worker, err := worktreeWorkspace(info)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok, err := worker.CheckRead(filepath.Join(common, "HEAD")); err != nil || !ok {
		t.Fatalf("missing metadata read grant: %v, %v", ok, err)
	}
	if _, _, ok, _ := worker.CheckWrite(filepath.Join(common, "index")); ok {
		t.Fatal("worker can modify parent index")
	}
	for _, root := range worker.Snapshot() {
		if root.Path == parent {
			t.Fatal("parent working tree exposed")
		}
	}
	info.CommonDir = filepath.Join(parent, "unrelated")
	other, err := worktreeWorkspace(info)
	if err != nil {
		t.Fatal(err)
	}
	if len(other.Snapshot()) != 1 {
		t.Fatalf("unrelated directory included: %+v", other.Snapshot())
	}
}

func TestCheckoutPromptWarnsOnDirtyParentForHeadWorktree(t *testing.T) {
	repo := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s %v", args, out, err)
		}
	}
	run("init", "-q")
	testutil.Check(t, os.WriteFile(filepath.Join(repo, "a.txt"), []byte("base\n"), 0600))
	run("add", "a.txt")
	run("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "base")
	testutil.Check(t, os.WriteFile(filepath.Join(repo, "untracked.js"), []byte("new\n"), 0600))

	headPrompt := checkoutPrompt(worktree.Info{Cwd: "/wt", Base: "deadbeef", Repository: repo, Snapshot: false}, "task")
	if !strings.Contains(headPrompt, "1 untracked") || !strings.Contains(headPrompt, `isolation="snapshot"`) {
		t.Fatalf("missing dirty parent notice for HEAD worktree: %s", headPrompt)
	}
	snapPrompt := checkoutPrompt(worktree.Info{Cwd: "/wt", Base: "deadbeef", Repository: repo, Snapshot: true}, "task")
	if strings.Contains(snapPrompt, "Parent workspace notice") {
		t.Fatalf("unexpected dirty parent notice for snapshot worktree: %s", snapPrompt)
	}
}

func TestNewWithOptionsReadOnlyRoots(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	attDir := t.TempDir()
	note := filepath.Join(attDir, "01-note.txt")
	if err := os.WriteFile(note, []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	bot, err := NewWithOptions(Options{Cwd: root, ReadOnlyRoots: []string{attDir}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testutil.Check(t, bot.Close()) })
	plain, err := NewAt(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testutil.Check(t, plain.Close()) })

	if bot.historyRole() != plain.historyRole() {
		t.Fatalf("read-only host root altered role revision: with=%+v without=%+v", bot.historyRole(), plain.historyRole())
	}

	if _, _, allowed, err := bot.toolbox.Workspace().CheckRead(note); err != nil || !allowed {
		t.Fatalf("read-only root denied read: allowed=%v err=%v", allowed, err)
	}
	if _, _, allowed, err := bot.toolbox.Workspace().CheckWrite(note); err != nil || allowed {
		t.Fatalf("read-only root permitted write: allowed=%v err=%v", allowed, err)
	}
	for _, w := range bot.WorkspaceWriteRoots() {
		if w == attDir {
			t.Fatalf("read-only root leaked into write roots: %v", bot.WorkspaceWriteRoots())
		}
	}
}
