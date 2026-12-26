package search

import (
	"context"
	"nekocode/tools/core"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"nekocode/tools/filesystem/testutil"
)

func TestGrepTool(t *testing.T) {
	td := testutil.SetupTemp(t)
	g := &GrepTool{}

	out, err := g.Execute(testutil.Context(td), map[string]any{"pattern": "func", "path": td})
	if err != nil {
		t.Fatalf("grep: %v", err)
	}
	if out.Render() == "" {
		t.Error("expected matches for 'func'")
	}

	_, err = g.Execute(context.Background(), nil)
	if err == nil {
		t.Error("expected error for missing pattern")
	}
}

func TestGrepCapsOutputWhileSearching(t *testing.T) {
	td := t.TempDir()
	source := filepath.Join(td, "huge.txt")
	if err := os.WriteFile(source, []byte(strings.Repeat("needle ", 2*core.MaxCapturedOutputBytes/7)), 0600); err != nil {
		t.Fatal(err)
	}
	store := core.NewOutputStore(filepath.Join(td, "results"))
	ctx := core.WithOutputStore(testutil.Context(td), store)
	output, err := (&GrepTool{}).Execute(ctx, map[string]any{"pattern": "needle", "path": source})
	if err != nil {
		t.Fatal(err)
	}
	if len(output.Render()) > core.MaxOutputBytes || !strings.Contains(output.Render(), "incomplete") {
		t.Fatalf("unbounded or unlabeled output: %d bytes", len(output.Render()))
	}
	path := output.Artifact.Path
	info, err := os.Stat(path)
	if err != nil || info.Size() > core.MaxCapturedOutputBytes {
		t.Fatalf("unbounded artifact: %v", err)
	}
}

func TestGrepPreservesNoMatchAndCancellation(t *testing.T) {
	td := testutil.SetupTemp(t)
	output, err := (&GrepTool{}).Execute(testutil.Context(td), map[string]any{"pattern": "not-present-at-all", "path": td})
	if err != nil || output.Render() != "No matches found" {
		t.Fatalf("no match: %q %v", output.Render(), err)
	}
	ctx, cancel := context.WithCancel(testutil.Context(td))
	cancel()
	if _, err := (&GrepTool{}).Execute(ctx, map[string]any{"pattern": "func", "path": td}); err == nil {
		t.Fatal("cancellation was swallowed")
	}
}

func TestGrepRejectsInjectedContextOptions(t *testing.T) {
	td := testutil.SetupTemp(t)
	for _, value := range []string{"2", "-A 1", "--pre=echo", "--pre-glob=*", "-A1 --pre=echo", "-1", "-C-1", "-A", "1 2"} {
		t.Run(value, func(t *testing.T) {
			_, err := (&GrepTool{}).Execute(testutil.Context(td), map[string]any{"pattern": "func", "path": td, "context_lines": value})
			if err == nil || !strings.Contains(err.Error(), "context_lines") {
				t.Fatalf("expected context_lines validation error, got %v", err)
			}
		})
	}
}
func TestGrepKeepsNoMatchDiagnostic(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX command fixture")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "rg"), []byte("#!/bin/sh\necho 'No files were searched' >&2\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	out, err := (&GrepTool{}).Execute(testutil.Context(dir), map[string]any{"path": dir, "pattern": "needle"})
	if err != nil || !strings.Contains(out.Text, "No files were searched") {
		t.Fatalf("lost diagnostic: %q %v", out.Text, err)
	}
}

func TestGrepRecoversWhenCachedRGRemoved(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX command fixture")
	}
	binDir := t.TempDir()
	fakeRG := filepath.Join(binDir, "rg")
	if err := os.WriteFile(fakeRG, []byte("#!/bin/sh\necho 'from-fake-rg'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	td := testutil.SetupTemp(t)
	g := &GrepTool{}
	out, err := g.Execute(testutil.Context(td), map[string]any{"path": td, "pattern": "func"})
	if err != nil || !strings.Contains(out.Text, "from-fake-rg") {
		t.Fatalf("expected cached fake rg first: %q %v", out.Text, err)
	}
	// Remove the cached rg binary; grep should invalidate the cache and recover.
	if err := os.Remove(fakeRG); err != nil {
		t.Fatal(err)
	}
	out, err = g.Execute(testutil.Context(td), map[string]any{"path": td, "pattern": "func"})
	if err != nil || strings.Contains(out.Text, "from-fake-rg") || out.Text == "" {
		t.Fatalf("expected recovery after cached rg removal: %q %v", out.Text, err)
	}
}
