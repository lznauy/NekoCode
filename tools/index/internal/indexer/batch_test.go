package indexer

import (
	"os"
	"path/filepath"
	"testing"

	"nekocode/internal/testutil"
	graphpkg "nekocode/tools/index/internal/graph"
)

func TestBatchUpdateResolvesCrossFileCallsAndReload(t *testing.T) {
	dir := t.TempDir()
	idx, err := NewIndexer(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, idx.Close)
	caller := filepath.Join(dir, "a.go")
	callee := filepath.Join(dir, "b.go")
	changes := []FileChange{
		{Path: caller, Content: []byte("package sample\nfunc Caller() { Target() }")},
		{Path: callee, Content: []byte("package sample\nfunc Target() {}")},
	}
	g := graphpkg.NewGraph()
	for iteration := 0; iteration < 2; iteration++ {
		if iteration > 0 {
			for j := range changes {
				changes[j].Content = append(changes[j].Content, []byte("\n// updated")...)
			}
		}
		if err := idx.ApplyChanges(g, dir, changes); err != nil {
			t.Fatal(err)
		}
		assertBatchCall(t, g)
	}
	nodeID, edgeID := g.NextIDs()
	if err := idx.ApplyChanges(g, dir, changes); err != nil {
		t.Fatal(err)
	}
	nextNode, nextEdge := g.NextIDs()
	if nodeID != nextNode || edgeID != nextEdge {
		t.Fatal("unchanged files were reindexed")
	}
	for _, c := range changes {
		if err := os.WriteFile(c.Path, c.Content, 0600); err != nil {
			t.Fatal(err)
		}
	}
	loaded, err := idx.LoadOrBuild(dir)
	if err != nil {
		t.Fatal(err)
	}
	assertBatchCall(t, loaded)
}

func assertBatchCall(t *testing.T, g *graphpkg.Graph) {
	t.Helper()
	callers := g.FindNodesByName("Caller")
	targets := g.FindNodesByName("Target")
	if len(callers) != 1 || len(targets) != 1 {
		t.Fatalf("missing symbols: caller=%d target=%d", len(callers), len(targets))
	}
	callees := g.GetCallees(callers[0].ID)
	if len(callees) != 1 || callees[0].ID != targets[0].ID {
		t.Fatalf("cross-file call was lost: %+v", callees)
	}
}

func TestFailedBatchLeavesLiveFileUnchanged(t *testing.T) {
	dir := t.TempDir()
	idx, err := NewIndexer(filepath.Join(dir, "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	g := graphpkg.NewGraph()
	path := filepath.Join(dir, "a.go")
	if err := idx.UpsertFile(g, dir, path, []byte("package sample\nfunc Original() {}")); err != nil {
		t.Fatal(err)
	}
	if err := idx.Close(); err != nil {
		t.Fatal(err)
	}
	if err := idx.UpsertFile(g, dir, path, []byte("package sample\nfunc Replacement() {}")); err == nil {
		t.Fatal("closed database accepted update")
	}
	if len(g.FindNodesByName("Original")) != 1 || len(g.FindNodesByName("Replacement")) != 0 {
		t.Fatal("failed persistence mutated live graph")
	}
}

func TestIndexAllReloadKeepsCalls(t *testing.T) {
	dir := setupTestProject(t)
	idx, err := NewIndexer(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, idx.Close)
	initial, err := idx.IndexAll(dir)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := idx.LoadOrBuild(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range []*graphpkg.Graph{initial, loaded} {
		handles := g.FindNodesByName("Handle")
		var found bool
		for _, n := range handles {
			if n.Kind == graphpkg.KindFunc && n.Name == "Handle" {
				found = len(g.GetCallers(n.ID)) > 0
			}
		}
		if !found {
			t.Fatal("index reload lost cross-file callers")
		}
	}
}

func TestSharedIndexUpdatesRefreshIndependentGraphs(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(t.TempDir(), "index.db")
	open := func() (*Indexer, *graphpkg.Graph) {
		t.Helper()
		idx, err := NewIndexer(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = idx.Close() })
		graph, err := idx.LoadOrBuild(dir)
		if err != nil {
			t.Fatal(err)
		}
		return idx, graph
	}
	path := filepath.Join(dir, "a.go")
	if err := os.WriteFile(path, []byte("package sample\nfunc Old() {}"), 0600); err != nil {
		t.Fatal(err)
	}
	first, a := open()
	second, b := open()
	apply := func(idx *Indexer, graph *graphpkg.Graph, path, content string) {
		t.Helper()
		if err := idx.UpsertFile(graph, dir, path, []byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	const renamed = "package sample\nfunc Target() {}"
	apply(first, a, path, renamed)
	apply(second, b, path, renamed)
	if len(b.FindNodesByName("Old")) != 0 || len(b.FindNodesByName("Target")) != 1 {
		t.Fatal("second graph did not observe the committed rename")
	}
	apply(first, a, filepath.Join(dir, "c.go"), "package sample\nfunc Extra() {}")
	apply(second, b, filepath.Join(dir, "b.go"), "package sample\nfunc Caller() { Target() }")
	stored, err := second.db.LoadGraph()
	if err != nil {
		t.Fatal(err)
	}
	resolveReferences(stored, dir)
	for _, g := range []*graphpkg.Graph{b, stored} {
		if len(g.FindNodesByName("Extra")) != 1 {
			t.Fatal("other writer's symbol lost")
		}
		assertBatchCall(t, g)
	}
}

func TestIncrementalCallTargetsFollowAvailableDefinitions(t *testing.T) {
	dir := t.TempDir()
	idx, err := NewIndexer(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, idx.Close)
	g := graphpkg.NewGraph()
	put := func(path, source string) {
		t.Helper()
		if err := idx.UpsertFile(g, dir, filepath.Join(dir, path), []byte(source)); err != nil {
			t.Fatal(err)
		}
	}
	put("other/lib.js", "export function Target() {}")
	put("client/caller.ts", "export function Caller() { Target() }")
	var caller *graphpkg.Node
	for _, n := range g.FindNodesByName("Caller") {
		if n.Kind == graphpkg.KindFunc {
			caller = n
		}
	}
	if caller == nil {
		t.Fatal("missing Caller")
	}
	check := func(want string) {
		t.Helper()
		got := g.GetCallees(caller.ID)
		if want == "" && len(got) == 0 {
			return
		}
		if want == "" || len(got) != 1 || got[0].File != filepath.Join(dir, want) {
			t.Errorf("got call targets %v, want %q", got, want)
		}
	}
	check("other/lib.js")
	put("off/lib.ts", "export function Target() {}")
	check("")
	put("client/local.ts", "export function Target() {}")
	check("client/local.ts")
	for _, path := range []string{"client/local.ts", "off/lib.ts"} {
		if err := idx.DeleteFile(g, filepath.Join(dir, path)); err != nil {
			t.Fatal(err)
		}
	}
	check("other/lib.js")
}
