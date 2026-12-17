package worktree

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"testing"
)

func TestParseNumstat(t *testing.T) {
	added, deleted := parseNumstat([]byte("12\t3\ta.go\x00-\t-\tasset.bin\x004\t8\tb.go\x00"))
	if added != 16 || deleted != 11 {
		t.Fatalf("parseNumstat = +%d -%d, want +16 -11", added, deleted)
	}
}

func TestWorkspaceChangesDisablesFsmonitor(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script probe")
	}
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git: %v: %s", err, out)
		}
	}
	run("init", "-q")
	marker := filepath.Join(dir, "executed")
	script := filepath.Join(dir, "monitor")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntouch '"+marker+"'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	run("config", "core.fsmonitor", script)
	if got := Changes(dir); !got.Available {
		t.Fatal("workspace changes unavailable")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("fsmonitor executed: %v", err)
	}
}
func TestWorkspaceGitIgnoresInheritedGitDirectory(t *testing.T) {
	dir := t.TempDir()
	other := t.TempDir()
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git: %v: %s", err, out)
	}
	t.Setenv("GIT_DIR", filepath.Join(other, "missing"))
	if err := os.WriteFile(filepath.Join(dir, "untracked file"), []byte("local"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := Changes(dir); !got.Available || got.Untracked != 1 {
		t.Fatalf("wrong repository: %+v", got)
	}
}

func TestWorkspaceChangesDisablesCleanFilters(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script probe")
	}
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git: %v: %s", err, out)
		}
	}
	run("init", "-q")
	file := filepath.Join(dir, "tracked.txt")
	if err := os.WriteFile(file, []byte("before\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run("add", "tracked.txt")
	run("-c", "user.name=test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "-c", "core.hooksPath="+os.DevNull, "commit", "-qm", "baseline")
	marker := filepath.Join(t.TempDir(), "executed")
	run("config", "filter.evil.clean", "touch '"+marker+"'; cat")
	run("config", "filter.evil.required", "true")
	if err := os.WriteFile(filepath.Join(dir, ".gitattributes"), []byte("tracked.txt filter=evil\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("after and longer\n"), 0600); err != nil {
		t.Fatal(err)
	}
	got := Changes(dir)
	if !got.Available || got.Added != 1 || got.Deleted != 1 {
		t.Fatalf("unexpected changes: %+v", got)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("clean filter executed: %v", err)
	}
}

func TestWorkspaceChangesBeforeFirstCommit(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			dir := t.TempDir()
			if out, err := exec.Command("git", "-C", dir, "init", "-q", "--object-format="+format).CombinedOutput(); err != nil {
				if format == "sha256" {
					t.Skipf("Git cannot initialize SHA-256: %s", out)
				}
				t.Fatal(err)
			}
			tracked := filepath.Join(dir, "tracked")
			put(t, tracked, "original\n")
			rawGit(t, dir, "add", "tracked")
			put(t, tracked, "replacement\nsecond line\n")
			put(t, filepath.Join(dir, "untracked"), "new file\n")
			if got := Changes(dir); !got.Available || got.Added != 2 || got.Deleted != 0 || got.Untracked != 1 {
				t.Fatalf("edited after staging: %+v", got)
			}
			if err := os.Remove(tracked); err != nil {
				t.Fatal(err)
			}
			if got := Changes(dir); !got.Available || got.Added != 0 || got.Deleted != 0 || got.Untracked != 1 {
				t.Fatalf("removed after staging: %+v", got)
			}
		})
	}
}

func TestWorkspaceChangesUsesWholeRepositoryFromSubdirectory(t *testing.T) {
	root := fixture(t)
	for _, dir := range []string{"app", "other"} {
		path := filepath.Join(root, dir)
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		put(t, filepath.Join(path, "tracked"), "first\n")
	}
	rawGit(t, root, "add", ".")
	rawGit(t, root, "commit", "-qm", "two packages")
	rawGit(t, root, "config", "diff.relative", "true")
	for _, dir := range []string{"app", "other"} {
		put(t, filepath.Join(root, dir, "tracked"), "first\nextra\n")
		put(t, filepath.Join(root, dir, "new"), "untracked\n")
	}
	for _, cwd := range []string{root, filepath.Join(root, "app")} {
		if got := Changes(cwd); !got.Available || got.Added != 2 || got.Deleted != 0 || got.Untracked != 2 {
			t.Fatalf("%s: %+v", cwd, got)
		}
	}
}
