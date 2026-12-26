package indexer

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"nekocode/internal/testutil"
	dbpkg "nekocode/tools/index/internal/db"
	graphpkg "nekocode/tools/index/internal/graph"
)

func TestReplaceGraphRollbackPreservesTriggersAndEmptyClearsFTS(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "index.db")
	d, err := dbpkg.OpenDB(dbPath)
	if err != nil {
		t.Skipf("OpenDB failed: %v", err)
	}
	defer testutil.Cleanup(t, d.Close)

	g1 := graphpkg.NewGraph()
	g1.AddNode(&graphpkg.Node{ID: 1, Name: "InitialSymbol", Kind: graphpkg.KindFunc, File: "a.go", Line: 1})
	g1.SetFileInfo("a.go", "h1", "go")
	if err := d.ReplaceGraph(g1, indexFormatVersion); err != nil {
		t.Fatalf("initial ReplaceGraph: %v", err)
	}

	// Build a graph whose edge violates foreign key (FromID=999 does not exist)
	// so ReplaceGraph fails mid-transaction after dropping triggers & indexes.
	bad := graphpkg.NewGraph()
	bad.AddNode(&graphpkg.Node{ID: 1, Name: "ShouldRollback", Kind: graphpkg.KindFunc, File: "a.go", Line: 1})
	bad.AddEdge(&graphpkg.Edge{ID: 1, FromID: 999, ToID: 1, Kind: graphpkg.EdgeCalls})
	if err := d.ReplaceGraph(bad, indexFormatVersion); err == nil {
		t.Fatal("expected FK failure in ReplaceGraph")
	}

	// Original data, FTS index, and triggers must all be intact after rollback.
	hits, err := d.SearchFTS("InitialSymbol", 10)
	if err != nil || len(hits) != 1 {
		t.Fatalf("FTS broken after failed ReplaceGraph rollback: hits=%d err=%v", len(hits), err)
	}
	// Verify nodes_ai trigger was restored by inserting a new node and searching FTS.
	if err := d.SaveNode(&graphpkg.Node{ID: 2, Name: "PostRollbackTriggerCheck", Kind: graphpkg.KindFunc, File: "b.go", Line: 1}); err != nil {
		t.Fatalf("SaveNode after rollback: %v", err)
	}
	hits, err = d.SearchFTS("PostRollbackTriggerCheck", 10)
	if err != nil || len(hits) != 1 {
		t.Fatalf("nodes_ai trigger missing after failed ReplaceGraph rollback: hits=%d err=%v", len(hits), err)
	}

	// Replacing with an empty graph must clear FTS5 cleanly.
	empty := graphpkg.NewGraph()
	if err := d.ReplaceGraph(empty, indexFormatVersion); err != nil {
		t.Fatalf("empty ReplaceGraph: %v", err)
	}
	hits, err = d.SearchFTS("InitialSymbol", 10)
	if err != nil || len(hits) != 0 {
		t.Fatalf("stale FTS hit after empty ReplaceGraph: hits=%d err=%v", len(hits), err)
	}
}

func TestApplyChangesComplexBatchMatchesReloadedDB(t *testing.T) {
	dir := t.TempDir()
	aPath := filepath.Join(dir, "a.go")
	bPath := filepath.Join(dir, "b.go")
	cPath := filepath.Join(dir, "c.go")
	origA := []byte("package main\nfunc FuncA() { FuncB() }\n")
	origB := []byte("package main\nfunc FuncB() {}\n")
	origC := []byte("package main\nfunc FuncC() {}\n")
	testutil.Check(t, os.WriteFile(aPath, origA, 0644))
	testutil.Check(t, os.WriteFile(bPath, origB, 0644))
	testutil.Check(t, os.WriteFile(cPath, origC, 0644))

	dbPath := filepath.Join(dir, ".nekocode", "index.db")
	testutil.Check(t, os.MkdirAll(filepath.Dir(dbPath), 0755))
	idx, err := NewIndexer(dbPath)
	if err != nil {
		t.Skipf("NewIndexer failed: %v", err)
	}
	defer testutil.Cleanup(t, idx.Close)

	g, err := idx.IndexAll(dir)
	if err != nil {
		t.Fatalf("IndexAll: %v", err)
	}

	// Single batch with: delete A, recreate A with same content, edit A, delete B, unchanged C, manifest.
	finalA := []byte("package main\nfunc FuncAEdited() { FuncC() }\n")
	testutil.Check(t, os.WriteFile(aPath, finalA, 0644))
	testutil.Check(t, os.Remove(bPath))
	err = idx.ApplyChanges(g, dir, []FileChange{
		{Path: aPath, Deleted: true},
		{Path: aPath, Content: origA},
		{Path: aPath, Content: finalA},
		{Path: bPath, Deleted: true},
		{Path: cPath, Content: origC}, // unchanged
		{Path: filepath.Join(dir, "go.mod")},
	})
	if err != nil {
		t.Fatalf("ApplyChanges: %v", err)
	}

	// Verify in-memory graph matches freshly reloaded graph from SQLite.
	reloaded, err := idx.LoadOrBuild(dir)
	if err != nil {
		t.Fatalf("LoadOrBuild: %v", err)
	}
	for label, gr := range map[string]*graphpkg.Graph{"memory": g, "reloaded": reloaded} {
		if len(gr.FindNodesByName("FuncAEdited")) != 1 {
			t.Errorf("%s: missing FuncAEdited", label)
		}
		if len(gr.FindNodesByName("FuncB")) != 0 {
			t.Errorf("%s: deleted FuncB still present", label)
		}
		if len(gr.FindNodesByName("FuncC")) != 1 {
			t.Errorf("%s: missing unchanged FuncC", label)
		}
		funcC := gr.FindNodesByName("FuncC")[0]
		if callers := gr.GetCallers(funcC.ID); len(callers) != 1 || callers[0].Name != "FuncAEdited" {
			t.Errorf("%s: FuncC callers = %v, want [FuncAEdited]", label, callers)
		}
		if files := gr.QueryFile("b.go"); len(files) != 0 {
			t.Errorf("%s: deleted b.go remained in QueryFile: %v", label, files)
		}
	}
}

func TestLoadOrBuildDetectsRetargetedOldSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink test requires POSIX")
	}
	dir := t.TempDir()
	extDir := t.TempDir()
	t1 := filepath.Join(extDir, "t1.go")
	t2 := filepath.Join(extDir, "t2.go")
	c1 := []byte("package main\nfunc SymlinkOne() {}\n")
	c2 := []byte("package main\nfunc SymlinkTwo() {}\n")
	testutil.Check(t, os.WriteFile(t1, c1, 0644))
	testutil.Check(t, os.WriteFile(t2, c2, 0644))
	// Give both targets identical old mtime (> racyStatWindow) and identical size!
	oldTime := time.Now().Add(-10 * time.Second).Truncate(time.Second)
	testutil.Check(t, os.Chtimes(t1, oldTime, oldTime))
	testutil.Check(t, os.Chtimes(t2, oldTime, oldTime))

	linkPath := filepath.Join(dir, "link.go")
	testutil.Check(t, os.Symlink(t1, linkPath))

	dbPath := filepath.Join(dir, ".nekocode", "index.db")
	testutil.Check(t, os.MkdirAll(filepath.Dir(dbPath), 0755))
	idx, err := NewIndexer(dbPath)
	if err != nil {
		t.Skipf("NewIndexer failed: %v", err)
	}
	defer testutil.Cleanup(t, idx.Close)

	g, err := idx.IndexAll(dir)
	if err != nil {
		t.Fatalf("IndexAll: %v", err)
	}
	if len(g.FindNodesByName("SymlinkOne")) != 1 {
		t.Fatal("initial symlink target not indexed")
	}

	// Retarget symlink to t2 (same size, exact same old mtime!).
	testutil.Check(t, os.Remove(linkPath))
	testutil.Check(t, os.Symlink(t2, linkPath))

	reloaded, err := idx.LoadOrBuild(dir)
	if err != nil {
		t.Fatalf("LoadOrBuild after symlink retarget: %v", err)
	}
	if len(reloaded.FindNodesByName("SymlinkTwo")) != 1 || len(reloaded.FindNodesByName("SymlinkOne")) != 0 {
		t.Fatalf("retargeted symlink with identical mtime/size was missed")
	}
}

func TestIndexAllCancellationClean(t *testing.T) {
	dir := t.TempDir()
	for i := range 20 {
		p := filepath.Join(dir, filepath.Base(t.Name())+string(rune('a'+i))+".go")
		testutil.Check(t, os.WriteFile(p, []byte("package main\nfunc F() {}\n"), 0644))
	}
	dbPath := filepath.Join(dir, ".nekocode", "index.db")
	testutil.Check(t, os.MkdirAll(filepath.Dir(dbPath), 0755))
	idx, err := NewIndexer(dbPath)
	if err != nil {
		t.Skipf("NewIndexer failed: %v", err)
	}
	defer testutil.Cleanup(t, idx.Close)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	unlock, err := idx.AcquireWriter(context.Background())
	if err != nil {
		t.Fatalf("AcquireWriter: %v", err)
	}
	_, err = idx.IndexAllWithWriter(ctx, dir)
	unlock()
	if err == nil {
		t.Fatal("expected error from canceled IndexAllWithWriter")
	}
	// Subsequent healthy IndexAll must succeed cleanly.
	g, err := idx.IndexAll(dir)
	if err != nil || g.FileCount() != 20 {
		t.Fatalf("IndexAll after canceled run failed: files=%d err=%v", g.FileCount(), err)
	}
}
