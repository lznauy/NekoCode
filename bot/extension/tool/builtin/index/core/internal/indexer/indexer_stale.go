package indexer

import (
	"context"
	"fmt"
	"sort"

	graphpkg "nekocode/bot/extension/tool/builtin/index/core/internal/graph"
)

// Bump whenever parser queries or graph construction semantics change so
// unchanged source files cannot keep results produced by an older parser.
const indexFormatVersion = "4"

// LoadOrBuild loads the graph from database or builds it fresh.
func (i *Indexer) LoadOrBuild(cwd string) (*graphpkg.Graph, error) {
	return i.LoadOrBuildContext(context.Background(), cwd)
}

func (i *Indexer) LoadOrBuildContext(ctx context.Context, cwd string) (*graphpkg.Graph, error) {
	unlock, err := i.AcquireWriter(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	i.mu.Lock()
	defer i.mu.Unlock()
	if err := i.prepareGraphWriter(nil, cwd); err != nil {
		return nil, err
	}
	g, err := i.loadOrBuildLocked(ctx, cwd)
	i.currentGraph = g
	return g, err
}

func (i *Indexer) loadOrBuildLocked(ctx context.Context, cwd string) (*graphpkg.Graph, error) {
	version, err := i.db.IndexVersion()
	if err != nil {
		return nil, err
	}
	if version == "" || version == "1" || version == "2" || version == "3" {
		return i.indexAllLocked(ctx, cwd) // New, interrupted, or a known older graph.
	}
	if version != indexFormatVersion {
		return nil, fmt.Errorf("unsupported graph format %q; run /index rebuild", version)
	}
	g, err := i.db.LoadGraph()
	if err != nil {
		return nil, err
	}
	if len(g.Nodes) == 0 {
		return i.indexAllLocked(ctx, cwd)
	}
	indexed := make(map[string]string, g.FileCount())
	for file := range g.Files() {
		indexed[file.Path] = file.ContentHash
	}
	var changes []FileChange
	err = walkIndexFiles(ctx, cwd, indexed, func(path, hash string, content []byte) {
		if indexed[path] != hash || !g.HasFileNodes(path) {
			changes = append(changes, FileChange{Path: path, Content: content, hash: hash})
		}
		delete(indexed, path)
	})
	if err != nil {
		return nil, err
	}
	for path := range indexed {
		changes = append(changes, FileChange{Path: path, Deleted: true})
	}
	sort.Slice(changes, func(a, b int) bool { return changes[a].Path < changes[b].Path })
	if len(changes) > 0 {
		if err := i.applyChangesLocked(g, cwd, changes); err != nil {
			return nil, err
		}
	} else {
		resolveReferences(g, cwd)
	}
	return g, nil
}
