package indexer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"sort"

	"nekocode/internal/fs"
	graphpkg "nekocode/tools/index/internal/graph"
)

// Bump whenever parser queries or graph construction semantics change so
// unchanged source files cannot keep results produced by an older parser.
const indexFormatVersion = "5"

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
	switch version {
	case "", "1", "2", "3", "4":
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
	indexed := make(map[string]*graphpkg.FileInfo, g.FileCount())
	for file := range g.Files() {
		indexed[file.Path] = file
	}
	candidates, err := collectIndexCandidates(ctx, cwd)
	if err != nil {
		return nil, err
	}
	var changes []FileChange
	for _, cand := range candidates {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("walk: %w", err)
		}
		stored := indexed[cand.path]
		info, statErr := os.Stat(cand.path)
		if statErr == nil && !info.Mode().IsRegular() {
			continue
		}
		if !cand.isSymlink && statErr == nil && stored != nil && stored.MtimeNS > 0 &&
			info.ModTime().UnixNano() == stored.MtimeNS &&
			info.Size() == stored.Size &&
			g.HasFileNodes(cand.path) {
			delete(indexed, cand.path)
			continue
		}
		content, mtimeNS, size, err := ReadIndexFileWithStat(cand.path)
		if errors.Is(err, fs.ErrNotRegular) {
			continue
		}
		if os.IsNotExist(err) && cand.isSymlink && stored == nil {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("walk: %w", err)
		}
		sum := sha256.Sum256(content)
		hash := hex.EncodeToString(sum[:])
		if stored == nil || stored.ContentHash != hash || !g.HasFileNodes(cand.path) {
			changes = append(changes, FileChange{
				Path:    cand.path,
				Content: content,
				hash:    hash,
				mtimeNS: mtimeNS,
				size:    size,
			})
		}
		delete(indexed, cand.path)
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
