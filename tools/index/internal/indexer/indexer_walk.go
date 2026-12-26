package indexer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"

	"nekocode/internal/fs"
	graphpkg "nekocode/tools/index/internal/graph"
	parserpkg "nekocode/tools/index/internal/parser"
)

// IndexAll indexes all supported files in the given directory.
func (i *Indexer) IndexAll(cwd string) (*graphpkg.Graph, error) {
	ctx := context.Background()
	unlock, err := i.AcquireWriter(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	return i.IndexAllWithWriter(ctx, cwd)
}

// IndexAllWithWriter lets a live manager publish the replacement graph before
// the next watcher batch can update it. The caller owns the process writer lease.
func (i *Indexer) IndexAllWithWriter(ctx context.Context, cwd string) (*graphpkg.Graph, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if err := i.prepareGraphWriter(nil, cwd); err != nil {
		return nil, err
	}
	g, err := i.indexAllLocked(ctx, cwd)
	i.currentGraph = g
	return g, err
}

type walkCandidate struct {
	path      string
	isSymlink bool
}

type parsedFileResult struct {
	path    string
	hash    string
	mtimeNS int64
	size    int64
	nodes   []*graphpkg.Node
	edges   []*graphpkg.Edge
	skip    bool
	err     error
}

func (i *Indexer) indexAllLocked(ctx context.Context, cwd string) (*graphpkg.Graph, error) {
	indexed, err := i.db.LoadFileHashes()
	if err != nil {
		return nil, err
	}
	candidates, err := collectIndexCandidates(ctx, cwd)
	if err != nil {
		return nil, err
	}

	results := make([]parsedFileResult, len(candidates))
	workers := min(runtime.GOMAXPROCS(0), 8, max(len(candidates), 1))
	if workers <= 1 || len(candidates) < 4 {
		for idx, cand := range candidates {
			if err := ctx.Err(); err != nil {
				return nil, fmt.Errorf("walk: %w", err)
			}
			results[idx] = readAndParseCandidate(i.parser, cand, indexed)
			if results[idx].err != nil {
				return nil, fmt.Errorf("walk: %w", results[idx].err)
			}
		}
	} else {
		workCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		jobs := make(chan int, workers*2)
		var wg sync.WaitGroup
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				p := parserpkg.NewParser()
				defer p.Close()
				for idx := range jobs {
					if workCtx.Err() != nil {
						return
					}
					res := readAndParseCandidate(p, candidates[idx], indexed)
					results[idx] = res
					if res.err != nil {
						cancel()
						return
					}
				}
			}()
		}
	enqueue:
		for idx := range candidates {
			select {
			case <-workCtx.Done():
				break enqueue
			case jobs <- idx:
			}
		}
		close(jobs)
		wg.Wait()
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("walk: %w", err)
		}
		for _, res := range results {
			if res.err != nil {
				return nil, fmt.Errorf("walk: %w", res.err)
			}
		}
	}

	g := graphpkg.NewGraph()
	for _, res := range results {
		if res.skip {
			continue
		}
		nodes, edges, lang := prepareFile(g, res.path, cwd, res.nodes, res.edges)
		publishFileWithStat(g, res.path, res.hash, lang, res.mtimeNS, res.size, nodes, edges)
	}
	if err := i.db.ReplaceGraph(g, indexFormatVersion); err != nil {
		return nil, fmt.Errorf("save index: %w", err)
	}
	resolveReferences(g, cwd)
	return g, nil
}

func readAndParseCandidate(p *parserpkg.Parser, cand walkCandidate, indexed map[string]string) parsedFileResult {
	content, mtimeNS, size, err := ReadIndexFileWithStat(cand.path)
	if errors.Is(err, fs.ErrNotRegular) {
		return parsedFileResult{skip: true}
	}
	if os.IsNotExist(err) && cand.isSymlink {
		if _, known := indexed[cand.path]; !known {
			return parsedFileResult{skip: true}
		}
	}
	if err != nil {
		return parsedFileResult{path: cand.path, err: err}
	}
	sum := sha256.Sum256(content)
	nodes, edges := p.ParseFile(cand.path, content)
	return parsedFileResult{
		path:    cand.path,
		hash:    hex.EncodeToString(sum[:]),
		mtimeNS: mtimeNS,
		size:    size,
		nodes:   nodes,
		edges:   edges,
	}
}

func collectIndexCandidates(ctx context.Context, cwd string) ([]walkCandidate, error) {
	var candidates []walkCandidate
	err := filepath.WalkDir(cwd, func(path string, entry os.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		if path == cwd && !entry.IsDir() {
			return fmt.Errorf("index root %s is not a directory", path)
		}
		if entry.IsDir() {
			if ShouldSkipDir(cwd, path) {
				return filepath.SkipDir
			}
			return nil
		}
		if len(candidates) >= indexMaxFiles {
			return filepath.SkipAll
		}
		if !SupportsFile(path) {
			return nil
		}
		typ := entry.Type()
		if typ != 0 && !typ.IsRegular() && typ&os.ModeSymlink == 0 {
			return nil
		}
		candidates = append(candidates, walkCandidate{
			path:      path,
			isSymlink: typ&os.ModeSymlink != 0,
		})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk: %w", err)
	}
	return candidates, nil
}
