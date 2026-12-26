package indexer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nekocode/internal/testutil"
	graphpkg "nekocode/tools/index/internal/graph"
)

func TestLoadOrBuildInvalidatesOldParserResults(t *testing.T) {
	for _, oldVersion := range []string{"", "1", "2", "3", "4", "legacy", "6"} {
		t.Run("version="+oldVersion, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "methods.go")
			if err := os.WriteFile(path, []byte("package p\ntype A struct{}\ntype B struct{}\nfunc(A) Foo(){}\nfunc(B) Foo(){}\n"), 0600); err != nil {
				t.Fatal(err)
			}
			i, err := NewIndexer(filepath.Join(dir, "index.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer testutil.Cleanup(t, i.Close)
			if _, err := i.IndexAll(dir); err != nil {
				t.Fatal(err)
			}
			hashes, err := i.db.LoadFileHashes()
			if err != nil {
				t.Fatal(err)
			}
			// Simulate an older parser's incomplete graph with an unchanged
			// source hash. Hash-based stale detection alone cannot repair it.
			if err := i.db.ReplaceFile(path, hashes[path], "go", []*graphpkg.Node{{ID: 1, Name: "methods.go", Kind: graphpkg.KindFile, File: path}}, nil); err != nil {
				t.Fatal(err)
			}
			if err := i.db.SetIndexVersion(oldVersion); err != nil {
				t.Fatal(err)
			}
			g, err := i.LoadOrBuild(dir)
			if oldVersion == "legacy" || oldVersion == "6" {
				if err == nil || !strings.Contains(err.Error(), "/index rebuild") {
					t.Fatalf("incompatible graph accepted: %v", err)
				}
				if version, err := i.db.IndexVersion(); err != nil || version != oldVersion {
					t.Fatal("incompatible graph rewritten")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := len(g.FindNodesByName("Foo")); got != 2 {
				t.Fatalf("old parser graph was reused: Foo count=%d", got)
			}
			if version, err := i.db.IndexVersion(); err != nil || version == "" || version == oldVersion {
				t.Fatalf("index version not updated: %q, %v", version, err)
			}
		})
	}
}

func setupTestProject(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()

	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module myproject\n"), 0600); err != nil {
		t.Fatal(err)
	}

	// main.go — imports and calls handler
	testutil.Check(t, os.WriteFile(filepath.Join(dir, "main.go"), []byte(`package main

import "myproject/handler"

func main() {
	handler.Handle("hello")
	handler.Process("world")
}
`), 0644))

	// handler/handler.go — defines Handle and Process, calls util.Format
	testutil.Check(t, os.MkdirAll(filepath.Join(dir, "handler"), 0755))
	testutil.Check(t, os.WriteFile(filepath.Join(dir, "handler", "handler.go"), []byte(`package handler

import "myproject/util"

// Handle processes a request.
func Handle(name string) {
	util.Format(name)
}

// Process transforms data.
func Process(data string) {
	util.Format(data)
}
`), 0644))

	// util/util.go — defines Format
	testutil.Check(t, os.MkdirAll(filepath.Join(dir, "util"), 0755))
	testutil.Check(t, os.WriteFile(filepath.Join(dir, "util", "util.go"), []byte(`package util

// Format formats a string.
func Format(s string) string {
	return s
}
`), 0644))

	return dir
}

func TestIndexAll(t *testing.T) {
	dir := setupTestProject(t)

	dbPath := filepath.Join(dir, ".nekocode", "index.db")
	testutil.Check(t, os.MkdirAll(filepath.Dir(dbPath), 0755))

	indexer, err := NewIndexer(dbPath)
	if err != nil {
		t.Skipf("NewIndexer failed (FTS5 may be unavailable): %v", err)
	}
	defer testutil.Cleanup(t, indexer.Close)

	g, err := indexer.IndexAll(dir)
	if err != nil {
		t.Fatalf("IndexAll: %v", err)
	}

	// Should have nodes from all 3 files
	if len(g.Nodes) < 4 {
		t.Errorf("len(Nodes) = %d, want >= 4 (main, Handle, Process, Format)", len(g.Nodes))
	}

	// Check that files were recorded
	if g.FileCount() != 3 {
		t.Errorf("FileCount() = %d, want 3", g.FileCount())
	}

	// Check that we have call edges
	callEdges := 0
	for _, e := range g.Edges {
		if e.Kind == graphpkg.EdgeCalls {
			callEdges++
		}
	}
	if callEdges < 3 {
		t.Errorf("call edges = %d, want >= 3", callEdges)
	}

	// Import edges should be created (associated with file nodes)
	importEdges := 0
	for _, e := range g.Edges {
		if e.Kind == graphpkg.EdgeImports {
			importEdges++
		}
	}
	if importEdges < 2 {
		t.Errorf("import edges = %d, want >= 2", importEdges)
	}

	// File nodes should be created for each file
	fileNodes := 0
	for _, n := range g.Nodes {
		if n.Kind == "file" {
			fileNodes++
		}
	}
	if fileNodes != 3 {
		t.Errorf("file nodes = %d, want 3", fileNodes)
	}
}

func TestIndexAllResolveReferences(t *testing.T) {
	dir := setupTestProject(t)

	dbPath := filepath.Join(dir, ".nekocode", "index.db")
	testutil.Check(t, os.MkdirAll(filepath.Dir(dbPath), 0755))

	indexer, err := NewIndexer(dbPath)
	if err != nil {
		t.Skipf("NewIndexer failed (FTS5 may be unavailable): %v", err)
	}
	defer testutil.Cleanup(t, indexer.Close)

	g, err := indexer.IndexAll(dir)
	if err != nil {
		t.Fatalf("IndexAll: %v", err)
	}

	// Check that cross-file call edges are resolved (ToID != 0)
	unresolved := 0
	for _, e := range g.Edges {
		if e.Kind == graphpkg.EdgeCalls && e.ToID == 0 {
			unresolved++
		}
	}
	if unresolved > 0 {
		t.Errorf("unresolved call edges = %d, want 0", unresolved)
	}
}

func TestLoadOrBuild(t *testing.T) {
	dir := setupTestProject(t)

	dbPath := filepath.Join(dir, ".nekocode", "index.db")
	testutil.Check(t, os.MkdirAll(filepath.Dir(dbPath), 0755))

	indexer, err := NewIndexer(dbPath)
	if err != nil {
		t.Skipf("NewIndexer failed (FTS5 may be unavailable): %v", err)
	}
	defer testutil.Cleanup(t, indexer.Close)

	// First call: should build fresh
	g1, err := indexer.LoadOrBuild(dir)
	if err != nil {
		t.Fatalf("LoadOrBuild (first): %v", err)
	}
	if len(g1.Nodes) == 0 {
		t.Error("first LoadOrBuild should produce nodes")
	}

	// Second call: should load from DB
	g2, err := indexer.LoadOrBuild(dir)
	if err != nil {
		t.Fatalf("LoadOrBuild (second): %v", err)
	}
	if len(g2.Nodes) != len(g1.Nodes) {
		t.Errorf("second LoadOrBuild: %d nodes, want %d", len(g2.Nodes), len(g1.Nodes))
	}
}

func TestLoadOrBuildRebuildsStaleIndex(t *testing.T) {
	dir := setupTestProject(t)

	dbPath := filepath.Join(dir, ".nekocode", "index.db")
	testutil.Check(t, os.MkdirAll(filepath.Dir(dbPath), 0755))

	indexer, err := NewIndexer(dbPath)
	if err != nil {
		t.Skipf("NewIndexer failed (FTS5 may be unavailable): %v", err)
	}
	defer testutil.Cleanup(t, indexer.Close)

	if _, err := indexer.LoadOrBuild(dir); err != nil {
		t.Fatalf("LoadOrBuild initial: %v", err)
	}

	mainPath := filepath.Join(dir, "main.go")
	data, err := os.ReadFile(mainPath)
	if err != nil {
		t.Fatal(err)
	}
	updated := string(data) + "\nfunc AddedAfterIndex() {}\n"
	if err := os.WriteFile(mainPath, []byte(updated), 0644); err != nil {
		t.Fatal(err)
	}

	g, err := indexer.LoadOrBuild(dir)
	if err != nil {
		t.Fatalf("LoadOrBuild stale: %v", err)
	}
	if got := g.FindNodesByName("AddedAfterIndex"); len(got) != 1 {
		t.Fatalf("stale index was not rebuilt, got %d symbols", len(got))
	}
}

func TestQueryDepsEndToEnd(t *testing.T) {
	dir := setupTestProject(t)

	dbPath := filepath.Join(dir, ".nekocode", "index.db")
	testutil.Check(t, os.MkdirAll(filepath.Dir(dbPath), 0755))

	indexer, err := NewIndexer(dbPath)
	if err != nil {
		t.Skipf("NewIndexer failed (FTS5 may be unavailable): %v", err)
	}
	defer testutil.Cleanup(t, indexer.Close)

	g, err := indexer.IndexAll(dir)
	if err != nil {
		t.Fatalf("IndexAll: %v", err)
	}

	// main imports handler, handler imports util
	deps := g.QueryDeps("main")
	if len(deps) != 1 {
		t.Errorf("QueryDeps('main') = %d deps, want 1 (handler)", len(deps))
	}

	deps = g.QueryDeps("handler")
	if len(deps) != 1 {
		t.Errorf("QueryDeps('handler') = %d deps, want 1 (util)", len(deps))
	}

	deps = g.QueryDeps("util")
	if deps != nil {
		t.Errorf("QueryDeps('util') = %v, want nil (no deps)", deps)
	}
}

func TestResolveReferences(t *testing.T) {
	g := graphpkg.NewGraph()
	// Simulate two files: main calls handler.Handle
	mainFn := &graphpkg.Node{Name: "main", Kind: graphpkg.KindFunc, File: "main.go", Line: 1, PkgPath: "main"}
	handleFn := &graphpkg.Node{Name: "Handle", Kind: graphpkg.KindFunc, File: "handler.go", Line: 1, PkgPath: "handler"}
	g.AddNode(mainFn)
	g.AddNode(handleFn)

	// Unresolved call edge
	e := &graphpkg.Edge{FromID: mainFn.ID, ToID: 0, Kind: graphpkg.EdgeCalls, CalleeName: "Handle"}
	g.AddEdge(e)

	resolveReferences(g, "")

	if e.ToID != handleFn.ID {
		t.Errorf("ResolveReferences: ToID = %d, want %d", e.ToID, handleFn.ID)
	}
}

func TestResolveReferencesSamePackagePriority(t *testing.T) {
	g := graphpkg.NewGraph()
	// Two packages both have a function named "Process"
	mainFn := &graphpkg.Node{Name: "main", Kind: graphpkg.KindFunc, File: "main.go", Line: 1, PkgPath: "main"}
	processMain := &graphpkg.Node{Name: "Process", Kind: graphpkg.KindFunc, File: "main.go", Line: 10, PkgPath: "main"}
	processOther := &graphpkg.Node{Name: "Process", Kind: graphpkg.KindFunc, File: "other.go", Line: 1, PkgPath: "other"}
	g.AddNode(mainFn)
	g.AddNode(processMain)
	g.AddNode(processOther)

	e := &graphpkg.Edge{FromID: mainFn.ID, ToID: 0, Kind: graphpkg.EdgeCalls, CalleeName: "Process"}
	g.AddEdge(e)

	resolveReferences(g, "")

	// Should prefer same-package candidate
	if e.ToID != processMain.ID {
		t.Errorf("ResolveReferences: ToID = %d, want %d (same package)", e.ToID, processMain.ID)
	}
}

func TestIndexAllSkipsIgnoredDirs(t *testing.T) {
	dir := t.TempDir()

	// Normal file
	testutil.Check(t, os.WriteFile(filepath.Join(dir, "main.go"), []byte(`package main
func main() {}
`), 0644))

	// File in ignored directory
	testutil.Check(t, os.MkdirAll(filepath.Join(dir, "vendor", "lib"), 0755))
	testutil.Check(t, os.WriteFile(filepath.Join(dir, "vendor", "lib", "lib.go"), []byte(`package lib
func Lib() {}
`), 0644))

	// File in dot directory
	testutil.Check(t, os.MkdirAll(filepath.Join(dir, ".hidden"), 0755))
	testutil.Check(t, os.WriteFile(filepath.Join(dir, ".hidden", "secret.go"), []byte(`package secret
func Secret() {}
`), 0644))

	dbPath := filepath.Join(dir, ".nekocode", "index.db")
	testutil.Check(t, os.MkdirAll(filepath.Dir(dbPath), 0755))

	indexer, err := NewIndexer(dbPath)
	if err != nil {
		t.Skipf("NewIndexer failed (FTS5 may be unavailable): %v", err)
	}
	defer testutil.Cleanup(t, indexer.Close)

	g, err := indexer.IndexAll(dir)
	if err != nil {
		t.Fatalf("IndexAll: %v", err)
	}

	// Should only have nodes from main.go
	for _, n := range g.Nodes {
		if n.Name == "Lib" {
			t.Error("should not index vendor/ files")
		}
		if n.Name == "Secret" {
			t.Error("should not index .hidden/ files")
		}
	}
}

func TestIndexAllSkipsGeneratedGoFiles(t *testing.T) {
	dir := t.TempDir()

	testutil.Check(t, os.WriteFile(filepath.Join(dir, "main.go"), []byte(`package main
func main() {}
`), 0644))
	testutil.Check(t, os.WriteFile(filepath.Join(dir, "api.pb.go"), []byte(`package main
func Generated() {}
`), 0644))
	testutil.Check(t, os.WriteFile(filepath.Join(dir, "service.mock.go"), []byte(`package main
func Mock() {}
`), 0644))

	dbPath := filepath.Join(dir, ".nekocode", "index.db")
	testutil.Check(t, os.MkdirAll(filepath.Dir(dbPath), 0755))

	indexer, err := NewIndexer(dbPath)
	if err != nil {
		t.Skipf("NewIndexer failed (FTS5 may be unavailable): %v", err)
	}
	defer testutil.Cleanup(t, indexer.Close)

	g, err := indexer.IndexAll(dir)
	if err != nil {
		t.Fatalf("IndexAll: %v", err)
	}

	for _, n := range g.Nodes {
		if n.Name == "Generated" {
			t.Error("should not index .pb.go files")
		}
		if n.Name == "Mock" {
			t.Error("should not index .gen.go files")
		}
	}
}

func TestLoadOrBuildDetectsRacySameSizeEditAfterUnrelatedUpdate(t *testing.T) {
	dir := t.TempDir()
	aPath := filepath.Join(dir, "a.go")
	bPath := filepath.Join(dir, "b.go")
	origA := "package main\nfunc Alpha1() {}\n"
	editA := "package main\nfunc Alpha2() {}\n"
	testutil.Check(t, os.WriteFile(aPath, []byte(origA), 0644))
	testutil.Check(t, os.WriteFile(bPath, []byte("package main\nfunc Beta1() {}\n"), 0644))

	dbPath := filepath.Join(dir, ".nekocode", "index.db")
	testutil.Check(t, os.MkdirAll(filepath.Dir(dbPath), 0755))
	idx, err := NewIndexer(dbPath)
	if err != nil {
		t.Skipf("NewIndexer failed (FTS5 may be unavailable): %v", err)
	}
	defer testutil.Cleanup(t, idx.Close)

	g, err := idx.IndexAll(dir)
	if err != nil {
		t.Fatalf("IndexAll: %v", err)
	}

	// Simulate same-tick same-size edit to a.go (restoring exact mtime), then an
	// unrelated ApplyChanges on b.go that records a newer sync timestamp.
	info, err := os.Stat(aPath)
	if err != nil {
		t.Fatal(err)
	}
	testutil.Check(t, os.WriteFile(aPath, []byte(editA), 0644))
	testutil.Check(t, os.Chtimes(aPath, info.ModTime(), info.ModTime()))
	newB := []byte("package main\nfunc Beta2() {}\n")
	testutil.Check(t, os.WriteFile(bPath, newB, 0644))
	if err := idx.UpsertFile(g, dir, bPath, newB); err != nil {
		t.Fatalf("UpsertFile b.go: %v", err)
	}

	reloaded, err := idx.LoadOrBuild(dir)
	if err != nil {
		t.Fatalf("LoadOrBuild: %v", err)
	}
	if got := reloaded.FindNodesByName("Alpha2"); len(got) != 1 {
		t.Fatalf("racy same-size edit to a.go was missed: Alpha2 count = %d", len(got))
	}
	if got := reloaded.FindNodesByName("Alpha1"); len(got) != 0 {
		t.Fatalf("stale Alpha1 remained after reload: count = %d", len(got))
	}
}
