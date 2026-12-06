package indexer

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	graphpkg "nekocode/bot/extension/tool/builtin/index/core/internal/graph"
	"nekocode/util/fs"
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

func (i *Indexer) indexAllLocked(ctx context.Context, cwd string) (*graphpkg.Graph, error) {
	indexed, err := i.db.LoadFileHashes()
	if err != nil {
		return nil, err
	}
	g := graphpkg.NewGraph()
	err = walkIndexFiles(ctx, cwd, indexed, func(path, hash string, content []byte) {
		nodes, edges := i.parser.ParseFile(path, content)
		nodes, edges, lang := prepareFile(g, path, cwd, nodes, edges)
		publishFile(g, path, hash, lang, nodes, edges)
	})
	if err != nil {
		return nil, err
	}
	if err := i.db.ReplaceGraph(g, indexFormatVersion); err != nil {
		return nil, fmt.Errorf("save index: %w", err)
	}
	resolveReferences(g, cwd)
	return g, nil
}

func walkIndexFiles(ctx context.Context, cwd string, indexed map[string]string, visit func(path, hash string, content []byte)) error {
	filesSeen := 0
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
		if filesSeen >= indexMaxFiles {
			return filepath.SkipAll
		}
		if !SupportsFile(path) {
			return nil
		}
		content, err := ReadIndexFile(path)
		if errors.Is(err, fs.ErrNotRegular) {
			return nil
		}
		// A dangling link never included in the index is also skipped on
		// first build. Keep reporting incomplete reads of previously indexed
		// sources so a partial scan cannot erase committed records.
		if os.IsNotExist(err) && entry.Type()&os.ModeSymlink != 0 {
			if _, known := indexed[path]; !known {
				return nil
			}
		}
		if err != nil {
			return err
		}
		visit(path, fmt.Sprintf("%x", sha256.Sum256(content)), content)
		filesSeen++
		return nil
	})
	if err != nil {
		return fmt.Errorf("walk: %w", err)
	}
	return nil
}
