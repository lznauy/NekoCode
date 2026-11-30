package core

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"nekocode/bot/extension/tool/runtime/permission"
	"nekocode/bot/prompt"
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
	worker, err := worktreeWorkspace(checkout)
	if err != nil {
		t.Fatal(err)
	}
	other, err := worktreeWorkspace(sibling)
	if err != nil {
		t.Fatal(err)
	}
	env := workerEnvironment(worker, "")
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
