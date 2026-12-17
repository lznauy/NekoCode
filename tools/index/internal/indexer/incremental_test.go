package indexer

import (
	"os"
	"path/filepath"
	"testing"

	"nekocode/internal/testutil"
	graphpkg "nekocode/tools/index/internal/graph"
)

func TestImportResolutionPrefersExactAndLongestPackagePath(t *testing.T) {
	g := graphpkg.NewGraph()
	g.AddNode(&graphpkg.Node{ID: 1, Name: "Short", PkgPath: "util"})
	g.AddNode(&graphpkg.Node{ID: 2, Name: "Long", PkgPath: "team/util"})
	g.AddNode(&graphpkg.Node{ID: 3, Name: "Other", PkgPath: "team/util"})
	for j, path := range []string{"team/util", "module/team/util", "module/util", "module/notutil", "external/missing"} {
		g.AddEdge(&graphpkg.Edge{ID: int64(j + 1), FromID: 1, Kind: graphpkg.EdgeImports, ImportPath: path})
	}
	resolveReferences(g, "")
	for j, want := range []int64{2, 2, 1, 0, 0} {
		if got := g.Edges[int64(j+1)].ToID; got != want {
			t.Fatalf("import %q target = %d, want %d", g.Edges[int64(j+1)].ImportPath, got, want)
		}
	}
	if g.EdgeToCount(2) != 2 || g.EdgeToCount(1) != 1 || g.EdgeToCount(0) != 2 {
		t.Fatal("incoming edge index was not updated")
	}
}

func TestStartupUpdatesOnlyChangedFilesAndPreservesCallers(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(t.TempDir(), "index.db")
	write := func(name, code string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(code), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("a.go", "package sample\nfunc Caller() { Target() }")
	write("b.go", "package sample\nfunc Target() {}")
	idx, err := NewIndexer(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	g, err := idx.IndexAll(dir)
	if err != nil {
		t.Fatal(err)
	}
	callerID := g.FindNodesByName("Caller")[0].ID
	targetID := g.FindNodesByName("Target")[0].ID
	if err := idx.Close(); err != nil {
		t.Fatal(err)
	}
	write("b.go", "package sample\nfunc Target() {}\nfunc Added() {}")
	idx, err = NewIndexer(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, idx.Close)
	g, err = idx.LoadOrBuild(dir)
	if err != nil {
		t.Fatal(err)
	}
	if g.FindNodesByName("Caller")[0].ID != callerID {
		t.Fatal("unchanged caller was reindexed")
	}
	if g.FindNodesByName("Target")[0].ID == targetID {
		t.Fatal("modified target was not reindexed")
	}
	assertBatchCall(t, g)
	if g.FileCount() != 2 {
		t.Fatalf("loaded file metadata count = %d", g.FileCount())
	}
	// Deletion and recreation must keep the unchanged caller's named reference.
	if err := os.Remove(filepath.Join(dir, "b.go")); err != nil {
		t.Fatal(err)
	}
	g, err = idx.LoadOrBuild(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(g.FindNodesByName("Target")) != 0 || g.FileCount() != 1 {
		t.Fatal("deleted target was retained")
	}
	write("c.go", "package sample\nfunc Target() {}")
	g, err = idx.LoadOrBuild(dir)
	if err != nil {
		t.Fatal(err)
	}
	assertBatchCall(t, g)
	if g.FindNodesByName("Caller")[0].ID != callerID {
		t.Fatal("rename reindexed unchanged caller")
	}
	// The same contract applies to an already resolved live graph.
	if err := idx.UpsertFile(g, dir, filepath.Join(dir, "c.go"), []byte("package sample\nfunc Target() {}\n// live edit")); err != nil {
		t.Fatal(err)
	}
	assertBatchCall(t, g)
}

func TestIncompleteStartupScanDoesNotDeleteCachedFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.go")
	if err := os.WriteFile(path, []byte("package sample\nfunc Kept() {}"), 0600); err != nil {
		t.Fatal(err)
	}
	idx, err := NewIndexer(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, idx.Close)
	if _, err := idx.IndexAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "missing"), path); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := idx.LoadOrBuild(dir); err == nil {
		t.Fatal("incomplete scan was accepted")
	}
	stored, err := idx.db.LoadGraph()
	if err != nil {
		t.Fatal(err)
	}
	if len(stored.FindNodesByName("Kept")) != 1 || stored.FileCount() != 1 {
		t.Fatal("scan error removed cached file")
	}
}

func TestLoadOrBuildSkipsUnindexedDanglingLink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "generated.txt")
	link := filepath.Join(dir, "client.go")
	if err := os.Symlink(filepath.Base(target), link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "other.go"), []byte("package sample\nfunc Kept() {}"), 0600); err != nil {
		t.Fatal(err)
	}
	idx, err := NewIndexer(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, idx.Close)
	for range 2 {
		g, err := idx.LoadOrBuild(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(g.FindNodesByName("Kept")) != 1 || g.HasFileInfo(link) {
			t.Fatal("dangling link interfered with the index")
		}
	}
	if err := os.WriteFile(target, []byte("package sample\nfunc Generated() {}"), 0600); err != nil {
		t.Fatal(err)
	}
	g, err := idx.LoadOrBuild(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(g.FindNodesByName("Generated")) != 1 || !g.HasFileInfo(link) {
		t.Fatal("newly available link target was not indexed")
	}
}

func TestIncompleteRebuildPreservesCommittedIndex(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "a.go")
	write := func(name string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("package sample\nfunc "+name+"() {}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("Original")
	idx, err := NewIndexer(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, idx.Close)
	if _, err := idx.IndexAll(root); err != nil {
		t.Fatal(err)
	}
	write("Replacement")
	assertFailed := func(dir string) {
		t.Helper()
		if _, err := idx.IndexAll(dir); err == nil {
			t.Errorf("accepted incomplete rebuild of %s", dir)
		}
		rows, err := idx.db.SearchFTS("Original", 10)
		if err != nil || len(rows) != 1 || idx.db.FileCount() != 1 {
			t.Fatalf("expected original index after failure, matches = %v, error = %v", rows, err)
		}
		if version, err := idx.db.IndexVersion(); err != nil || version != indexFormatVersion {
			t.Fatalf("version after failure = %q, error = %v", version, err)
		}
	}
	assertFailed(filepath.Join(root, "missing"))
	assertFailed(path)
	link := filepath.Join(root, "z.go")
	if err := os.Symlink("z.go", link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	assertFailed(root)
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	g, err := idx.IndexAll(root)
	if err != nil || len(g.FindNodesByName("Replacement")) != 1 {
		t.Fatalf("retry did not publish replacement: %v", err)
	}
}

func TestRebuildAfterMoveDoesNotRecreateWorkspace(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "project")
	state := filepath.Join(root, ".nekocode")
	if err := os.MkdirAll(state, 0700); err != nil {
		t.Fatal(err)
	}
	idx, err := NewIndexer(filepath.Join(state, "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, idx.Close)
	if _, err := idx.IndexAll(root); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(root, filepath.Join(parent, "moved")); err != nil {
		t.Skipf("cannot move an open database on this filesystem: %v", err)
	}
	if _, err := idx.IndexAll(root); err == nil {
		t.Error("rebuild accepted a missing workspace")
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("writer recreated a moved workspace: stat error = %v", err)
	}
}
