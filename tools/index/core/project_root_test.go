package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"nekocode/internal/filelock"
	"nekocode/internal/testutil"
)

func TestProjectIndexSharesCanonicalWorkspacePaths(t *testing.T) {
	root := t.TempDir()
	alias := filepath.Join(t.TempDir(), "my-project")
	if err := os.Symlink(root, alias); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	write := func(path, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, path), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module sample\n")
	write("code.go", "package sample\nfunc InitialName(){}\n")
	open := func(path string) *Manager {
		t.Helper()
		m, err := NewManager(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = m.Close() })
		if err := m.Init(); err != nil {
			t.Fatal(err)
		}
		return m
	}
	direct, indirect := open(root), open(alias)
	if len(indirect.QuerySymbol("InitialName")) != 1 || direct.Skeleton() != indirect.Skeleton() {
		t.Fatal("opening the same project through a link changed its index")
	}
	write("code.go", "package sample\nfunc ChangedName() {}\n")
	for _, m := range []*Manager{direct, indirect} {
		deadline := time.Now().Add(3 * time.Second)
		for len(m.QuerySymbol("ChangedName")) != 1 && time.Now().Before(deadline) {
			time.Sleep(25 * time.Millisecond)
		}
		if len(m.QuerySymbol("InitialName")) != 0 || len(m.QuerySymbol("ChangedName")) != 1 {
			t.Fatalf("stale graph for %s", m.cwd)
		}
	}
	rows, err := direct.Search("ChangedName", 10)
	if err != nil || len(rows) != 1 || rows[0].File != indirect.QuerySymbol("ChangedName")[0].File {
		t.Fatalf("expected one shared path: rows=%+v, error=%v", rows, err)
	}
}

func TestProjectIndexMigratesStoredAliasPaths(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "project")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"go.mod": "module sample\n", "code.go": "package sample\nfunc StoredName() {}\n"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	aliasParent := filepath.Join(t.TempDir(), "projects")
	if err := os.Symlink(parent, aliasParent); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	legacyRoot := filepath.Join(aliasParent, "project")
	m, err := NewManager(legacyRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, m.Close)
	// Previous versions could persist paths containing an intermediate
	// directory symlink, even though a symlink at the walk root was skipped.
	if _, err := m.indexer.IndexAll(legacyRoot); err != nil {
		t.Fatal(err)
	}
	if err := m.Init(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := BackupDatabase(root); err == nil {
		t.Fatal("the alias and real path did not share a database lease")
	}
	rows, err := m.Search("StoredName", 10)
	if err != nil || len(rows) != 1 || rows[0].File != filepath.Join(m.root, "code.go") {
		t.Fatalf("legacy paths were not reconciled: %+v, %v", rows, err)
	}
}

func TestEditsDuringInitialIndexBuildReachWatcher(t *testing.T) {
	root := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module sample\n")
	write("a.go", "package sample\nfunc EarlyOld() {}\n")
	m, err := NewManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, m.Close)
	// Stop publication of the in-memory graph until after the already
	// indexed file is edited; DB searches remain available independently.
	m.mu.Lock()
	built := make(chan struct{})
	var buildErr error
	go func() { defer close(built); buildErr = m.Init() }()
	locked := true
	defer func() {
		if locked {
			m.mu.Unlock()
		}
		<-built
	}()
	for deadline := time.Now().Add(5 * time.Second); ; {
		rows, err := m.Search("EarlyOld", 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("initial file not indexed")
		}
		time.Sleep(5 * time.Millisecond)
	}
	write("a.go", "package sample\nfunc EarlyNew() {}\n")
	m.mu.Unlock()
	locked = false
	<-built
	if buildErr != nil {
		t.Fatal(buildErr)
	}
	for deadline := time.Now().Add(3 * time.Second); ; {
		if len(m.QuerySymbol("EarlyNew")) == 1 && len(m.QuerySymbol("EarlyOld")) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("edit during startup did not reach the live index")
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func TestManagerCloseJoinsBuildWaitingForWriter(t *testing.T) {
	for _, method := range []string{"init", "rebuild"} {
		t.Run(method, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example\n"), 0600); err != nil {
				t.Fatal(err)
			}
			m, err := NewManager(root)
			if err != nil {
				t.Fatal(err)
			}
			defer testutil.Cleanup(t, m.Close)
			unlock, err := filelock.Acquire(filepath.Join(root, ".nekocode", "index.db.write.lock"))
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			pending := make(chan error, 1)
			go func() {
				if method == "init" {
					pending <- m.Init()
				} else {
					pending <- m.Rebuild()
				}
			}()
			deadline := time.Now().Add(2 * time.Second)
			for m.buildGate.TryAcquire(1) {
				m.buildGate.Release(1)
				if time.Now().After(deadline) {
					t.Fatal("build did not start")
				}
				time.Sleep(time.Millisecond)
			}
			done := make(chan error, 1)
			go func() { done <- m.Close() }()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("manager close blocked behind another instance")
			}
			if err := <-pending; !errors.Is(err, context.Canceled) {
				t.Fatalf("build error = %v", err)
			}
			if err := m.Init(); !errors.Is(err, context.Canceled) {
				t.Fatalf("closed manager initialized: %v", err)
			}
		})
	}
}
