package indexer

import (
	"os"
	"path/filepath"
	"testing"

	"nekocode/internal/testutil"
	graphpkg "nekocode/tools/index/internal/graph"
)

func TestRestoreMetadataOnlyFile(t *testing.T) {
	for _, mode := range []string{"reload", "watcher"} {
		t.Run(mode, func(t *testing.T) {
			dir := setupTestProject(t)
			idx, err := NewIndexer(filepath.Join(t.TempDir(), "index.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer testutil.Cleanup(t, idx.Close)
			g, err := idx.IndexAll(dir)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "main.go")
			content := []byte("package main\nfunc Replacement() {}\n")
			if err := os.WriteFile(path, content, 0600); err != nil {
				t.Fatal(err)
			}
			if err := idx.UpsertFile(nil, dir, path, content); err != nil {
				t.Fatal(err)
			}
			if mode == "reload" {
				g, err = idx.LoadOrBuild(dir)
			} else {
				err = idx.UpsertFile(g, dir, path, content)
			}
			if err != nil {
				t.Fatal(err)
			}
			stored, err := idx.db.LoadGraph()
			if err != nil {
				t.Fatal(err)
			}
			for _, graph := range []*graphpkg.Graph{g, stored} {
				if len(graph.FindNodesByName("Replacement")) != 1 || len(graph.FindNodesByName("Handle")) == 0 {
					t.Fatal("restored graph must include symbols from both changed and unchanged files")
				}
			}
		})
	}
}

func TestUpsertWithoutGraphClearsPreviousSymbols(t *testing.T) {
	dir := t.TempDir()
	idx, err := NewIndexer(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, idx.Close)
	path := filepath.Join(dir, "a.go")
	g := graphpkg.NewGraph()
	if err := idx.UpsertFile(g, dir, path, []byte("package sample\nfunc Original() { External() }")); err != nil {
		t.Fatal(err)
	}
	if err := idx.UpsertFile(nil, dir, path, []byte("package sample\nfunc Replacement() {}")); err != nil {
		t.Fatal(err)
	}
	stored, err := idx.db.LoadGraph()
	if err != nil {
		t.Fatal(err)
	}
	if len(stored.Nodes) != 0 || len(stored.Edges) != 0 {
		t.Fatalf("upsert without graph retained stale symbols: nodes=%d edges=%d", len(stored.Nodes), len(stored.Edges))
	}
	if idx.db.GetFileHash(path) == "" || stored.FileCount() != 1 {
		t.Fatal("upsert without graph did not preserve updated file metadata")
	}
}
