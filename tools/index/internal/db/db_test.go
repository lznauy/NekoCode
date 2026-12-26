package db

import (
	"path/filepath"
	"sync"
	"testing"

	"zombiezen.com/go/sqlite"
	"zombiezen.com/go/sqlite/sqlitex"

	"nekocode/internal/testutil"
	graphpkg "nekocode/tools/index/internal/graph"
)

func openTestDB(t *testing.T) *DB {
	t.Helper()
	db, err := OpenDB(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Skipf("OpenDB failed (FTS5 may be unavailable): %v", err)
		return nil
	}
	t.Cleanup(func() { testutil.Cleanup(t, db.Close) })
	return db
}

func TestSaveNodeAndLoadGraph(t *testing.T) {
	db := openTestDB(t)

	n := &graphpkg.Node{ID: 1, Name: "foo", Kind: graphpkg.KindFunc, File: "a.go", Line: 10, EndLine: 20, PkgPath: "main", Signature: "func foo()", Doc: "// foo does stuff", Visibility: "public"}
	if err := db.SaveNode(n); err != nil {
		t.Fatalf("SaveNode: %v", err)
	}

	g, err := db.LoadGraph()
	if err != nil {
		t.Fatalf("LoadGraph: %v", err)
	}
	if len(g.Nodes) != 1 {
		t.Fatalf("len(Nodes) = %d, want 1", len(g.Nodes))
	}
	loaded := g.Nodes[1]
	if loaded.Name != "foo" || loaded.Kind != graphpkg.KindFunc || loaded.Line != 10 || loaded.PkgPath != "main" {
		t.Errorf("loaded node = %+v", loaded)
	}
}

func TestSaveNodeUpsert(t *testing.T) {
	db := openTestDB(t)

	n := &graphpkg.Node{ID: 1, Name: "foo", Kind: graphpkg.KindFunc, File: "a.go", Line: 1}
	testutil.Check(t, db.SaveNode(n))

	// Update same ID
	n2 := &graphpkg.Node{ID: 1, Name: "bar", Kind: graphpkg.KindStruct, File: "b.go", Line: 5}
	testutil.Check(t, db.SaveNode(n2))

	g, _ := db.LoadGraph()
	if len(g.Nodes) != 1 {
		t.Fatalf("len(Nodes) = %d, want 1 after upsert", len(g.Nodes))
	}
	if g.Nodes[1].Name != "bar" {
		t.Errorf("name after upsert = %q, want bar", g.Nodes[1].Name)
	}
}

func TestSaveEdgeAndLoadGraph(t *testing.T) {
	db := openTestDB(t)

	testutil.Check(t, db.SaveNode(&graphpkg.Node{ID: 1, Name: "a", Kind: graphpkg.KindFunc, File: "a.go", Line: 1}))
	testutil.Check(t, db.SaveNode(&graphpkg.Node{ID: 2, Name: "b", Kind: graphpkg.KindFunc, File: "a.go", Line: 5}))
	testutil.Check(t, db.SaveEdge(&graphpkg.Edge{ID: 1, FromID: 1, ToID: 2, Kind: graphpkg.EdgeCalls, File: "a.go", Line: 3}))

	g, err := db.LoadGraph()
	if err != nil {
		t.Fatalf("LoadGraph: %v", err)
	}
	if len(g.Edges) != 1 {
		t.Fatalf("len(Edges) = %d, want 1", len(g.Edges))
	}
	e := g.Edges[1]
	if e.FromID != 1 || e.ToID != 2 || e.Kind != graphpkg.EdgeCalls {
		t.Errorf("loaded edge = %+v", e)
	}
}

func TestSaveFileAndGetFileHash(t *testing.T) {
	db := openTestDB(t)

	if err := db.SaveFile("a.go", "abc123", "go"); err != nil {
		t.Fatalf("SaveFile: %v", err)
	}
	hash := db.GetFileHash("a.go")
	if hash != "abc123" {
		t.Errorf("GetFileHash = %q, want abc123", hash)
	}

	// Non-existent file
	hash = db.GetFileHash("nonexistent.go")
	if hash != "" {
		t.Errorf("GetFileHash(nonexistent) = %q, want empty", hash)
	}

	// Upsert
	testutil.Check(t, db.SaveFile("a.go", "def456", "go"))
	hash = db.GetFileHash("a.go")
	if hash != "def456" {
		t.Errorf("GetFileHash after upsert = %q, want def456", hash)
	}
}

func TestDeleteFile(t *testing.T) {
	db := openTestDB(t)

	testutil.Check(t, db.SaveNode(&graphpkg.Node{ID: 1, Name: "a", Kind: graphpkg.KindFunc, File: "a.go", Line: 1}))
	testutil.Check(t, db.SaveNode(&graphpkg.Node{ID: 2, Name: "b", Kind: graphpkg.KindFunc, File: "a.go", Line: 5}))
	testutil.Check(t, db.SaveNode(&graphpkg.Node{ID: 3, Name: "c", Kind: graphpkg.KindFunc, File: "b.go", Line: 1}))
	testutil.Check(t, db.SaveEdge(&graphpkg.Edge{ID: 1, FromID: 1, ToID: 2, Kind: graphpkg.EdgeCalls, File: "a.go", Line: 3}))
	testutil.Check(t, db.SaveEdge(&graphpkg.Edge{ID: 2, FromID: 1, ToID: 3, Kind: graphpkg.EdgeCalls, File: "a.go", Line: 4}))
	testutil.Check(t, db.SaveFile("a.go", "hash1", "go"))
	testutil.Check(t, db.SaveFile("b.go", "hash2", "go"))

	if err := db.DeleteFile("a.go"); err != nil {
		t.Fatalf("DeleteFile: %v", err)
	}

	g, _ := db.LoadGraph()
	if len(g.Nodes) != 1 {
		t.Errorf("len(Nodes) = %d, want 1 (only b.go)", len(g.Nodes))
	}
	if len(g.Edges) != 0 {
		t.Errorf("len(Edges) = %d, want 0", len(g.Edges))
	}
	if db.GetFileHash("a.go") != "" {
		t.Error("file hash should be deleted")
	}
}

func TestClear(t *testing.T) {
	db := openTestDB(t)

	testutil.Check(t, db.SaveNode(&graphpkg.Node{ID: 1, Name: "a", Kind: graphpkg.KindFunc, File: "a.go", Line: 1}))
	testutil.Check(t, db.SaveEdge(&graphpkg.Edge{ID: 1, FromID: 1, ToID: 1, Kind: graphpkg.EdgeCalls}))
	testutil.Check(t, db.SaveFile("a.go", "hash", "go"))

	if err := db.Clear(); err != nil {
		t.Fatalf("Clear: %v", err)
	}

	g, _ := db.LoadGraph()
	if len(g.Nodes) != 0 || len(g.Edges) != 0 {
		t.Error("graph should be empty after Clear")
	}
	if db.FileCount() != 0 {
		t.Error("FileCount should be 0 after Clear")
	}
}

func TestFileCountNodeCount(t *testing.T) {
	db := openTestDB(t)

	testutil.Check(t, db.SaveNode(&graphpkg.Node{ID: 1, Name: "a", Kind: graphpkg.KindFunc, File: "a.go", Line: 1}))
	testutil.Check(t, db.SaveNode(&graphpkg.Node{ID: 2, Name: "b", Kind: graphpkg.KindFunc, File: "b.go", Line: 1}))
	testutil.Check(t, db.SaveFile("a.go", "h1", "go"))
	testutil.Check(t, db.SaveFile("b.go", "h2", "go"))

	if db.NodeCount() != 2 {
		t.Errorf("NodeCount = %d, want 2", db.NodeCount())
	}
	if db.FileCount() != 2 {
		t.Errorf("FileCount = %d, want 2", db.FileCount())
	}
}

func TestSearchFTS(t *testing.T) {
	db := openTestDB(t)

	testutil.Check(t, db.SaveNode(&graphpkg.Node{ID: 1, Name: "handleRequest", Kind: graphpkg.KindFunc, File: "a.go", Line: 1, Signature: "func HandleRequest(w http.ResponseWriter, r *http.Request)", Doc: "// HandleRequest processes incoming HTTP requests"}))
	testutil.Check(t, db.SaveNode(&graphpkg.Node{ID: 2, Name: "processData", Kind: graphpkg.KindFunc, File: "b.go", Line: 1, Signature: "func processData(data []byte)", Doc: "// processData transforms raw bytes"}))
	testutil.Check(t, db.SaveNode(&graphpkg.Node{ID: 3, Name: "MyStruct", Kind: graphpkg.KindStruct, File: "c.go", Line: 1}))

	// Search by name
	nodes, err := db.SearchFTS("handleRequest", 10)
	if err != nil {
		t.Fatalf("SearchFTS: %v", err)
	}
	if len(nodes) != 1 || nodes[0].Name != "handleRequest" {
		t.Errorf("search 'handleRequest': got %d results", len(nodes))
	}

	// Search by signature
	nodes, err = db.SearchFTS("ResponseWriter", 10)
	if err != nil {
		t.Fatalf("SearchFTS: %v", err)
	}
	if len(nodes) != 1 {
		t.Errorf("search 'ResponseWriter': got %d results, want 1", len(nodes))
	}

	// Search by doc
	nodes, err = db.SearchFTS("processes", 10)
	if err != nil {
		t.Fatalf("SearchFTS: %v", err)
	}
	if len(nodes) != 1 {
		t.Errorf("search 'processes': got %d results, want 1", len(nodes))
	}

	// No results
	nodes, err = db.SearchFTS("nonexistent", 10)
	if err != nil {
		t.Fatalf("SearchFTS: %v", err)
	}
	if len(nodes) != 0 {
		t.Errorf("search 'nonexistent': got %d results, want 0", len(nodes))
	}
}

func TestFTSTriggers(t *testing.T) {
	db := openTestDB(t)

	// INSERT
	testutil.Check(t, db.SaveNode(&graphpkg.Node{ID: 1, Name: "alpha", Kind: graphpkg.KindFunc, File: "a.go", Line: 1, Doc: "// alpha function"}))
	nodes, _ := db.SearchFTS("alpha", 10)
	if len(nodes) != 1 {
		t.Fatalf("FTS after INSERT: got %d, want 1", len(nodes))
	}

	// UPDATE
	testutil.Check(t, db.SaveNode(&graphpkg.Node{ID: 1, Name: "beta", Kind: graphpkg.KindFunc, File: "a.go", Line: 1, Doc: "// beta function"}))
	nodes, _ = db.SearchFTS("alpha", 10)
	if len(nodes) != 0 {
		t.Error("FTS should not find old name after UPDATE")
	}
	nodes, _ = db.SearchFTS("beta", 10)
	if len(nodes) != 1 {
		t.Errorf("FTS after UPDATE: got %d, want 1", len(nodes))
	}

	// DELETE (via Clear)
	testutil.Check(t, db.Clear())
	nodes, _ = db.SearchFTS("beta", 10)
	if len(nodes) != 0 {
		t.Error("FTS should be empty after Clear")
	}
}

func TestOpenDBConcurrentFileStatMigration(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy.db")
	first, err := OpenDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate an older v1 database without mtime_ns/size columns.
	if err := first.writeTransaction(func(conn *sqlite.Conn) error {
		return sqlitex.ExecScript(conn, `
			DROP TABLE files;
			CREATE TABLE files (
				path TEXT PRIMARY KEY,
				content_hash TEXT NOT NULL,
				language TEXT,
				indexed_at DATETIME DEFAULT CURRENT_TIMESTAMP
			);
		`)
	}); err != nil {
		t.Fatal(err)
	}
	testutil.Check(t, first.Close())

	const openers = 6
	errs := make(chan error, openers)
	var wg sync.WaitGroup
	for range openers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			opened, err := OpenDB(dbPath)
			if err != nil {
				errs <- err
				return
			}
			errs <- opened.Close()
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent OpenDB migration failed: %v", err)
		}
	}
}

func TestDBOperationsReturnErrorInsteadOfPanicOnBrokenSchema(t *testing.T) {
	d := openTestDB(t)
	// Drop tables to simulate a corrupted schema after opening.
	if err := d.writeTransaction(func(conn *sqlite.Conn) error {
		return sqlitex.ExecScript(conn, `
			DROP TABLE edges;
			DROP TABLE nodes;
			DROP TABLE files;
		`)
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.SaveNode(&graphpkg.Node{ID: 1, Name: "a", Kind: graphpkg.KindFunc, File: "a.go", Line: 1}); err == nil {
		t.Fatal("expected SaveNode error on dropped table")
	}
	if err := d.SaveEdge(&graphpkg.Edge{ID: 1, FromID: 1, ToID: 1, Kind: graphpkg.EdgeCalls}); err == nil {
		t.Fatal("expected SaveEdge error on dropped table")
	}
	if err := d.SaveFile("a.go", "h", "go"); err == nil {
		t.Fatal("expected SaveFile error on dropped table")
	}
	if err := d.ReplaceFile("a.go", "h", "go", nil, nil); err == nil {
		t.Fatal("expected ReplaceFile error on dropped table")
	}
}
