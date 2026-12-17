package filelock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWorkspaceWriterCoordinatesOverlappingDirectories(t *testing.T) {
	root := t.TempDir()
	a := filepath.Join(root, "a")
	b := filepath.Join(root, "b")
	for _, dir := range []string{a, b} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	state := filepath.Join(t.TempDir(), "session", "background.json")
	lock := func(path string) *WorkspaceLease {
		t.Helper()
		l, err := WorkspaceWriter(state, path)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	busy := func(path string) {
		t.Helper()
		l, err := WorkspaceWriter(state, path)
		if l != nil {
			l.Close()
		}
		if !errors.Is(err, ErrWorkspaceBusy) {
			t.Fatalf("expected %s busy, got %v", path, err)
		}
	}
	parent := lock(root)
	busy(a)
	parent.Close()
	first := lock(a)
	second := lock(b)
	busy(root)
	first.Close()
	busy(root)
	second.Close()
	parent = lock(root)
	parent.Close()
}

func TestWorkspaceGrantPromotesAncestorWithoutLosingExistingClaims(t *testing.T) {
	root := t.TempDir()
	a, b := filepath.Join(root, "a"), filepath.Join(root, "b")
	state := filepath.Join(t.TempDir(), "session", "background.json")
	first, err := WorkspaceWriter(state, a)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	ctx := first.Context(t.Context())
	second, err := WorkspaceWriter(state, b)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	called := false
	commit := func() error { called = true; return nil }
	if err := WithWorkspaceWriteGrant(ctx, root, commit); !errors.Is(err, ErrWorkspaceBusy) || called {
		t.Fatalf("ancestor grant despite sibling writer: %v, called %t", err, called)
	}
	second.Close()
	failure := errors.New("save failed")
	if err := WithWorkspaceWriteGrant(ctx, root, func() error { return failure }); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	// A panic from a host callback must roll back the same promotion and
	// still propagate to the host's recovery boundary.
	func() {
		defer func() {
			if got := recover(); got != failure {
				t.Fatalf("grant callback panic = %v", got)
			}
		}()
		_ = WithWorkspaceWriteGrant(ctx, root, func() error { panic(failure) })
	}()
	second, err = WorkspaceWriter(state, b)
	if err != nil {
		t.Fatalf("failed grant kept sibling locked: %v", err)
	}
	second.Close()
	if other, err := WorkspaceWriter(state, a); !errors.Is(err, ErrWorkspaceBusy) {
		if other != nil {
			other.Close()
		}
		t.Fatalf("failed grant dropped primary lock: %v", err)
	}
	if err := WithWorkspaceWriteGrant(ctx, root, commit); err != nil || !called {
		t.Fatalf("retry did not extend writer: %v", err)
	}
	if other, err := WorkspaceWriter(state, b); !errors.Is(err, ErrWorkspaceBusy) {
		if other != nil {
			other.Close()
		}
		t.Fatalf("promoted writer did not protect sibling: %v", err)
	}
	first.Close()
	all, err := WorkspaceWriter(state, root)
	if err != nil {
		t.Fatal(err)
	}
	all.Close()
}

func TestWorkspaceAdmissionYieldsToCancellationAndRetry(t *testing.T) {
	state := filepath.Join(t.TempDir(), "session", "background.json")
	root := t.TempDir()
	unlock, err := Acquire(filepath.Join(workspaceLockDir(state), "admission.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := WorkspaceWriterContext(ctx, state, root); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("admission ignored caller deadline: %v", err)
	}
	if _, err := WorkspaceWriterContext(t.Context(), state, root); !errors.Is(err, ErrWorkspaceBusy) {
		t.Fatalf("stalled admission should yield a retry: %v", err)
	}
}

func TestWorkspaceLeaseTracksAliasesCreationAndReplacement(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(t.TempDir(), "session", "background.json")
	path := filepath.Join(dir, "Nested", "file")
	initial, err := WorkspaceWriter(state, path)
	if err != nil {
		t.Fatal(err)
	}
	defer initial.Close()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	assertBusy := func(name string) {
		t.Helper()
		l, err := WorkspaceWriter(state, name)
		if l != nil {
			l.Close()
		}
		if !errors.Is(err, ErrWorkspaceBusy) {
			t.Fatalf("admitted second lease for %s: %v", name, err)
		}
	}
	assertBusy(path)
	if _, err := os.Stat(filepath.Join(dir, "nested")); err == nil {
		assertBusy(filepath.Join(dir, "nested", "FILE"))
	}
	initial.Close()
	writer, err := WorkspaceWriter(state, path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	alias := filepath.Join(dir, "same-file")
	if err := os.Link(path, alias); err != nil {
		t.Fatal(err)
	}
	assertBusy(alias)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	assertBusy(path)
}

func TestWorkspaceLeaseUsesVolumeCaseRulesForFutureRoots(t *testing.T) {
	dir := t.TempDir()
	probe := filepath.Join(dir, "CaseProbe")
	if err := os.WriteFile(probe, nil, 0600); err != nil {
		t.Fatal(err)
	}
	_, statErr := os.Stat(filepath.Join(dir, "caseprobe"))
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		t.Fatal(statErr)
	}
	state := filepath.Join(t.TempDir(), "session", "background.json")
	first, err := WorkspaceWriter(state, filepath.Join(dir, "NewTree", "Leaf"))
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	other, err := WorkspaceWriter(state, filepath.Join(dir, "newtree", "leaf"))
	if other != nil {
		defer other.Close()
	}
	if statErr == nil && !errors.Is(err, ErrWorkspaceBusy) {
		t.Fatalf("future aliases admitted: %v", err)
	}
	if statErr != nil && err != nil {
		t.Fatalf("distinct case-sensitive roots blocked: %v", err)
	}
}

func TestWorkspaceLeaseCoalescesLargeFileBatches(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(t.TempDir(), "session", "background.json")
	initial, err := WorkspaceWriter(state, root)
	if err != nil {
		t.Fatal(err)
	}
	baseLocks := len(initial.locks)
	var paths []string
	for i := 0; i < 128; i++ {
		dir := filepath.Join(root, fmt.Sprintf("group-%d", i/16))
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, fmt.Sprintf("file-%d", i))
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	alias := filepath.Join(t.TempDir(), "linked")
	if err := os.Link(paths[0], alias); err != nil {
		t.Fatal(err)
	}
	for _, nested := range []bool{true, false} {
		l := initial
		if nested {
			_, release, err := UseWorkspaceWriter(l.Context(t.Context()), state, paths)
			if err != nil {
				t.Fatal(err)
			}
			release()
		} else {
			l, err = WorkspaceWriter(state, paths...)
			if err != nil {
				t.Fatal(err)
			}
		}
		// The directory covers ordinary children and replacements. Only
		// the file with another directory entry needs an extra claim.
		if got := len(l.locks); got != baseLocks+1 {
			l.Close()
			t.Fatalf("nested=%t: held %d locks, want %d", nested, got, baseLocks+1)
		}
		for _, path := range []string{paths[1], alias} {
			other, err := WorkspaceWriter(state, path)
			if other != nil {
				other.Close()
			}
			if !errors.Is(err, ErrWorkspaceBusy) {
				l.Close()
				t.Fatalf("covered path %q admitted: %v", path, err)
			}
		}
		l.Close()
	}
}

func TestWorkspaceLeaseCoalescesDeepIndependentPaths(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(t.TempDir(), "session", "background.json")
	var paths []string
	for i := range 24 {
		dir := filepath.Join(root, fmt.Sprintf("package-%d", i), "src", "main", "resources", "templates")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "source.go")
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	parent, err := WorkspaceWriter(state, root)
	if err != nil {
		t.Fatal(err)
	}
	want := len(parent.locks)
	parent.Close()
	l, err := WorkspaceWriter(state, paths...)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if got := len(l.locks); got != want {
		t.Fatalf("deep branch reservation holds %d descriptors; directory reservation holds %d", got, want)
	}
}
