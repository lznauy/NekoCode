package syncer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"

	graphpkg "nekocode/bot/extension/tool/builtin/index/core/internal/graph"
	indexerpkg "nekocode/bot/extension/tool/builtin/index/core/internal/indexer"
)

func TestSyncerIndexesAndRemovesSupportedFileEvents(t *testing.T) {
	cwd := t.TempDir()
	idx, err := indexerpkg.NewIndexer(filepath.Join(cwd, "index.db"))
	if err != nil {
		t.Fatalf("NewIndexer() error = %v", err)
	}
	t.Cleanup(func() {
		if err := idx.Close(); err != nil {
			t.Fatalf("Close() error = %v", err)
		}
	})

	var graphMu sync.RWMutex
	g := graphpkg.NewGraph()
	s, err := NewSyncer(t.Context(), idx, cwd, &graphMu)
	if err != nil {
		t.Fatalf("NewSyncer() error = %v", err)
	}
	s.SetGraph(g)
	s.Start()
	t.Cleanup(func() {
		if err := s.Stop(); err != nil {
			t.Errorf("stop syncer: %v", err)
		}
	})

	path := filepath.Join(cwd, "main.go")
	if err := os.WriteFile(path, []byte("package main\n\nfunc Hello() {}\n"), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	waitForGraph(t, &graphMu, g, func(g *graphpkg.Graph) bool {
		return len(g.FindNodesByFile("main.go")) > 0
	})

	if err := os.Remove(path); err != nil {
		t.Fatalf("Remove() error = %v", err)
	}

	waitForGraph(t, &graphMu, g, func(g *graphpkg.Graph) bool {
		return len(g.FindNodesByFile("main.go")) == 0
	})
}

func TestSyncerRemovesRenamedPaths(t *testing.T) {
	for _, mode := range []string{"file", "directory", "directory_moved_out"} {
		t.Run(mode, func(t *testing.T) {
			cwd := t.TempDir()
			old := filepath.Join(cwd, "old")
			next := filepath.Join(cwd, "next")
			oldFile, nextFile := filepath.Join(old, "nested", "source.go"), filepath.Join(next, "nested", "source.go")
			if mode == "file" {
				old, next = old+".go", next+".go"
				oldFile, nextFile = old, next
			}
			if mode == "directory_moved_out" {
				next = filepath.Join(t.TempDir(), "moved")
			}
			if err := os.MkdirAll(filepath.Dir(oldFile), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(oldFile, []byte("package sample\nfunc Original() {}\n"), 0600); err != nil {
				t.Fatal(err)
			}
			idx, err := indexerpkg.NewIndexer(filepath.Join(t.TempDir(), "index.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer idx.Close()
			var mu sync.RWMutex
			g := graphpkg.NewGraph()
			s, err := NewSyncer(t.Context(), idx, cwd, &mu)
			if err != nil {
				t.Fatal(err)
			}
			s.SetGraph(g)
			s.handleFileChanges(t.Context(), map[string]fsnotify.Op{oldFile: fsnotify.Create})
			s.Start()
			defer s.Stop()
			if err := os.Rename(old, next); err != nil {
				t.Fatal(err)
			}
			waitForGraph(t, &mu, g, func(g *graphpkg.Graph) bool {
				return !g.HasFileInfo(oldFile) && (mode == "directory_moved_out" || g.HasFileInfo(nextFile))
			})
			if mode != "directory_moved_out" {
				if err := os.WriteFile(nextFile, []byte("package sample\nfunc Updated() {}\n"), 0600); err != nil {
					t.Fatal(err)
				}
				waitForGraph(t, &mu, g, func(g *graphpkg.Graph) bool {
					return len(g.FindNodesByName("Updated")) == 1 && len(g.FindNodesByName("Original")) == 0
				})
			}
		})
	}
}

func TestRemovedDirectoryPreservesSiblingIndex(t *testing.T) {
	for _, metadataOnly := range []bool{false, true} {
		cwd := t.TempDir()
		idx, err := indexerpkg.NewIndexer(filepath.Join(t.TempDir(), "index.db"))
		if err != nil {
			t.Fatal(err)
		}
		var g *graphpkg.Graph
		if !metadataOnly {
			g = graphpkg.NewGraph()
		}
		removed := filepath.Join(cwd, "old", "source.go")
		sibling := filepath.Join(cwd, "old-sibling", "source.go")
		for _, path := range []string{removed, sibling} {
			if err := idx.UpsertFile(g, cwd, path, []byte("package sample\nfunc Example() {}\n")); err != nil {
				t.Fatal(err)
			}
		}
		s := &Syncer{indexer: idx, graph: g, cwd: cwd}
		s.handleFileChanges(t.Context(), map[string]fsnotify.Op{filepath.Join(cwd, "old"): fsnotify.Rename})
		paths, err := idx.IndexedFilePaths()
		if err != nil || len(paths) != 1 || paths[0] != sibling {
			t.Fatalf("metadataOnly=%v paths=%v err=%v", metadataOnly, paths, err)
		}
		if err := idx.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestUnsupportedRemovalsDoNotDelayPendingIndexUpdate(t *testing.T) {
	cwd := t.TempDir()
	ignored := filepath.Join(cwd, ".ignored")
	if err := os.Mkdir(ignored, 0700); err != nil {
		t.Fatal(err)
	}
	idx, err := indexerpkg.NewIndexer(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()
	var mu sync.RWMutex
	g := graphpkg.NewGraph()
	s, err := NewSyncer(t.Context(), idx, cwd, &mu)
	if err != nil {
		t.Fatal(err)
	}
	s.SetGraph(g)
	s.Start()
	defer s.Stop()
	if err := os.WriteFile(filepath.Join(cwd, "source.go"), []byte("package sample\nfunc Ready() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case <-tick.C:
			mu.RLock()
			ready := len(g.FindNodesByName("Ready")) == 1
			mu.RUnlock()
			if ready {
				return
			}
			s.watcher.Events <- fsnotify.Event{Name: filepath.Join(cwd, "ignored.tmp"), Op: fsnotify.Remove}
			s.watcher.Events <- fsnotify.Event{Name: ignored, Op: fsnotify.Create}
		case <-deadline:
			t.Fatal("unrelated removals starved the supported file update")
		}
	}
}

func TestSyncerIgnoresUnsupportedFiles(t *testing.T) {
	cwd := t.TempDir()
	idx, err := indexerpkg.NewIndexer(filepath.Join(cwd, "index.db"))
	if err != nil {
		t.Fatalf("NewIndexer() error = %v", err)
	}
	t.Cleanup(func() {
		if err := idx.Close(); err != nil {
			t.Fatalf("Close() error = %v", err)
		}
	})

	var graphMu sync.RWMutex
	g := graphpkg.NewGraph()
	s, err := NewSyncer(t.Context(), idx, cwd, &graphMu)
	if err != nil {
		t.Fatalf("NewSyncer() error = %v", err)
	}
	s.SetGraph(g)
	s.Start()
	t.Cleanup(func() {
		if err := s.Stop(); err != nil {
			t.Errorf("stop syncer: %v", err)
		}
	})

	if err := os.WriteFile(filepath.Join(cwd, "notes.txt"), []byte("ignore me"), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	time.Sleep(700 * time.Millisecond)
	graphMu.RLock()
	defer graphMu.RUnlock()
	if got := len(g.FindNodesByFile("notes.txt")); got != 0 {
		t.Fatalf("unsupported file indexed %d nodes", got)
	}
}

func TestNewSyncerFailureRetainsDegradedStatus(t *testing.T) {
	originalNewWatcher := newWatcher
	t.Cleanup(func() { newWatcher = originalNewWatcher })
	injected := errors.New("injected watcher creation failure")
	newWatcher = func() (*fsnotify.Watcher, error) { return nil, injected }

	s, err := NewSyncer(t.Context(), nil, t.TempDir(), nil)
	if !errors.Is(err, injected) {
		t.Fatalf("NewSyncer() error = %v", err)
	}
	if s == nil {
		t.Fatal("NewSyncer() discarded failed watcher status")
	}
	state, lastErr := s.Status()
	if state != StateDegraded || !errors.Is(lastErr, injected) {
		t.Fatalf("Status() = %q, %v", state, lastErr)
	}
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
}

func TestSyncerStatusRunningAndStopped(t *testing.T) {
	s, err := NewSyncer(t.Context(), nil, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	s.Start()
	if state, lastErr := s.Status(); state != StateRunning || lastErr != nil {
		t.Fatalf("running Status() = %q, %v", state, lastErr)
	}
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
	if state, lastErr := s.Status(); state != StateStopped || lastErr != nil {
		t.Fatalf("stopped Status() = %q, %v", state, lastErr)
	}
}

func waitForGraph(t *testing.T, graphMu *sync.RWMutex, g *graphpkg.Graph, ok func(*graphpkg.Graph) bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		graphMu.RLock()
		matched := ok(g)
		graphMu.RUnlock()
		if matched {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	graphMu.RLock()
	defer graphMu.RUnlock()
	t.Fatalf("graph condition was not met before timeout; nodes=%d edges=%d", len(g.Nodes), len(g.Edges))
}

func TestBatchUsesFinalStateForRemoveAndCreate(t *testing.T) {
	cwd := t.TempDir()
	idx, err := indexerpkg.NewIndexer(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()
	g := graphpkg.NewGraph()
	s := &Syncer{indexer: idx, graph: g, cwd: cwd}
	path := filepath.Join(cwd, "a.go")
	if err := idx.UpsertFile(g, cwd, path, []byte("package sample\nfunc Original() {}")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("package sample\nfunc Replacement() {}"), 0600); err != nil {
		t.Fatal(err)
	}
	s.handleFileChanges(t.Context(), map[string]fsnotify.Op{path: fsnotify.Remove | fsnotify.Create | fsnotify.Write})
	if len(g.FindNodesByName("Replacement")) != 1 || len(g.FindNodesByName("Original")) != 0 {
		t.Fatal("recreated file was treated as deleted")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	s.handleFileChanges(t.Context(), map[string]fsnotify.Op{path: fsnotify.Remove})
	if g.FileCount() != 0 || len(g.Nodes) != 0 {
		t.Fatal("removed file retained in graph")
	}
}

func TestIndexRemovesOldSymbolsWhenFileAndDirectoryExchange(t *testing.T) {
	cwd := t.TempDir()
	entry := filepath.Join(cwd, "feature.ts")
	nested := filepath.Join(entry, "index.ts")
	idx, err := indexerpkg.NewIndexer(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()
	s := &Syncer{indexer: idx, cwd: cwd, graph: graphpkg.NewGraph()}
	save := func(path, symbol string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("export function "+symbol+"() {}\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(path, present, absent string) {
		t.Helper()
		paths, err := idx.IndexedFilePaths()
		if err != nil || len(paths) != 1 || paths[0] != path || len(s.graph.FindNodesByName(present)) != 1 || len(s.graph.FindNodesByName(absent)) != 0 {
			t.Errorf("expected only %s in %s, got indexed files %v, error %v", present, path, paths, err)
		}
	}
	save(entry, "Original")
	s.handleFileChanges(t.Context(), map[string]fsnotify.Op{entry: fsnotify.Create})
	if err := os.Remove(entry); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(entry, 0700); err != nil {
		t.Fatal(err)
	}
	save(nested, "Nested")
	s.handleFileChanges(t.Context(), map[string]fsnotify.Op{entry: fsnotify.Remove | fsnotify.Create, nested: fsnotify.Create})
	check(nested, "Nested", "Original")
	if err := os.Rename(entry, filepath.Join(t.TempDir(), "archive")); err != nil {
		t.Fatal(err)
	}
	save(entry, "Restored")
	s.handleFileChanges(t.Context(), map[string]fsnotify.Op{entry: fsnotify.Rename | fsnotify.Create})
	check(entry, "Restored", "Nested")
	if state, err := s.Status(); state == StateDegraded || err != nil {
		t.Errorf("ordinary path replacement degraded the watcher: %s %v", state, err)
	}
}

func TestSharedIndexWatchersRemoveMovedDirectory(t *testing.T) {
	cwd := t.TempDir()
	dir := filepath.Join(cwd, "sub")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "code.go"), []byte("package sample\nfunc MovedAway() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(t.TempDir(), "index.db")
	open := func() *Syncer {
		t.Helper()
		idx, err := indexerpkg.NewIndexer(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = idx.Close() })
		g, err := idx.LoadOrBuild(cwd)
		if err != nil {
			t.Fatal(err)
		}
		s, err := NewSyncer(t.Context(), idx, cwd, new(sync.RWMutex))
		if err != nil {
			t.Fatal(err)
		}
		s.SetGraph(g)
		t.Cleanup(func() { _ = s.Stop() })
		return s
	}
	first, second := open(), open()
	first.Start()
	if err := os.Rename(dir, filepath.Join(t.TempDir(), "moved")); err != nil {
		t.Fatal(err)
	}
	gone := func(g *graphpkg.Graph) bool { return len(g.FindNodesByName("MovedAway")) == 0 }
	waitForGraph(t, first.graphMu, first.graph, gone)
	// Both watchers subscribed before the move. Deliver the second watcher's
	// queued event after the first has removed the shared database rows.
	second.Start()
	waitForGraph(t, second.graphMu, second.graph, gone)
}

func TestWatcherRejectsInvalidRoot(t *testing.T) {
	parent := t.TempDir()
	file := filepath.Join(parent, "file.go")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{filepath.Join(parent, "missing"), file} {
		t.Run(filepath.Base(root), func(t *testing.T) {
			s, err := NewSyncer(t.Context(), nil, root, nil)
			defer s.Stop()
			s.Start()
			state, cause := s.Status()
			if err == nil || state != StateDegraded || cause == nil {
				t.Fatalf("initialization error = %v, state = %s, cause = %v", err, state, cause)
			}
		})
	}
}

func TestWatcherReportsRemovedProjectRoot(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "project")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	idx, err := indexerpkg.NewIndexer(filepath.Join(parent, "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()
	g, err := idx.IndexAll(root)
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewSyncer(t.Context(), idx, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.SetGraph(g)
	s.Start()
	defer s.Stop()
	if err := os.Remove(root); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		if state, cause := s.Status(); state == StateDegraded && cause != nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("watcher still reports healthy after its root was removed")
}

func TestUnreadableDirectoriesRespectIndexExclusions(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "node_modules")
	if err := os.Mkdir(dir, 0000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
	if _, err := os.ReadDir(dir); !os.IsPermission(err) {
		t.Skip("directory permissions are not enforced")
	}
	idx, err := indexerpkg.NewIndexer(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()
	check := func(wantError bool) {
		t.Helper()
		s, err := NewSyncer(t.Context(), idx, root, nil)
		defer s.Stop()
		if (err != nil) != wantError {
			t.Errorf("watch registration error = %v, want error = %v", err, wantError)
		}
		if _, err := idx.IndexAll(root); (err != nil) != wantError {
			t.Errorf("full scan error = %v, want error = %v", err, wantError)
		}
	}
	check(false)
	sourceDir := filepath.Join(root, "src")
	if err := os.Rename(dir, sourceDir); err != nil {
		t.Fatal(err)
	}
	dir = sourceDir
	check(true)
}

type waitingForWriter struct {
	context.Context
	reached chan struct{}
	once    sync.Once
}

func (c *waitingForWriter) Done() <-chan struct{} {
	c.once.Do(func() { close(c.reached) })
	return c.Context.Done()
}

func TestWatcherReadsFileAfterPreviousWriterCommits(t *testing.T) {
	root := t.TempDir()
	dbPath := filepath.Join(t.TempDir(), "index.db")
	open := func() *indexerpkg.Indexer {
		idx, err := indexerpkg.NewIndexer(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := idx.Close(); err != nil {
				t.Error(err)
			}
		})
		return idx
	}
	first, second := open(), open()
	path := filepath.Join(root, "a.go")
	if err := os.WriteFile(path, []byte("package p\nfunc Old() {}"), 0600); err != nil {
		t.Fatal(err)
	}
	unlock, err := first.AcquireWriter(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	unlock = sync.OnceFunc(unlock)
	defer unlock()

	s := &Syncer{indexer: second, cwd: root, graph: graphpkg.NewGraph()}
	waiter := &waitingForWriter{Context: t.Context(), reached: make(chan struct{})}
	done := make(chan struct{})
	go func() { defer close(done); s.handleFileChanges(waiter, map[string]fsnotify.Op{path: fsnotify.Write}) }()
	select {
	case <-waiter.reached:
	case <-time.After(2 * time.Second):
		t.Fatal("watcher did not reach the writer lease")
	}
	latest := []byte("package p\nfunc Latest() {}")
	if err := os.WriteFile(path, latest, 0600); err != nil {
		t.Fatal(err)
	}
	if err := first.ApplyChangesWithWriter(graphpkg.NewGraph(), root, []indexerpkg.FileChange{{Path: path, Content: latest}}); err != nil {
		t.Fatal(err)
	}
	unlock()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("second watcher did not publish")
	}
	matches, err := second.SearchFTS("Latest", 1)
	if err != nil || len(matches) != 1 || len(s.graph.FindNodesByName("Latest")) != 1 || len(s.graph.FindNodesByName("Old")) != 0 {
		t.Fatalf("stale batch replaced the committed source: latest=%v, err=%v", matches, err)
	}
}
