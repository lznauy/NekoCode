package indexer

import (
	"context"
	"crypto/rand"
	"fmt"
	"sort"
	"sync"

	dbpkg "nekocode/bot/extension/tool/builtin/index/core/internal/db"
	graphpkg "nekocode/bot/extension/tool/builtin/index/core/internal/graph"
	parserpkg "nekocode/bot/extension/tool/builtin/index/core/internal/parser"
	"nekocode/util/filelock"
)

// Indexer orchestrates the indexing process.
type Indexer struct {
	parser       *parserpkg.Parser
	db           *dbpkg.DB
	mu           sync.Mutex
	writeLock    string
	writerID     string
	currentGraph *graphpkg.Graph
	root         string
}

// NewIndexer creates a new indexer.
func NewIndexer(dbPath string) (*Indexer, error) {
	db, err := dbpkg.OpenDB(dbPath)
	if err != nil {
		return nil, fmt.Errorf("open db: %w", err)
	}
	return &Indexer{
		parser:    parserpkg.NewParser(),
		db:        db,
		writeLock: dbPath + ".write.lock",
		writerID:  rand.Text(),
	}, nil
}

// Close closes the indexer and database.
func (i *Indexer) Close() error {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.parser.Close()
	return i.db.Close()
}

func (i *Indexer) RecordSync() error { return i.db.RecordSync() }

// IndexedFilePaths includes metadata-only files, even when no graph is loaded.
func (i *Indexer) IndexedFilePaths() ([]string, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	hashes, err := i.db.LoadFileHashes()
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(hashes))
	for path := range hashes {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return paths, nil
}

func (i *Indexer) Status() (dbpkg.Status, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.db.Status()
}

// AcquireWriter serializes graph ID allocation and SQLite commits across processes.
// Take it before any local graph lock so readers can use the last published graph.
func (i *Indexer) AcquireWriter(ctx context.Context) (func(), error) {
	return filelock.AcquireInExistingDirContext(ctx, i.writeLock)
}

// The caller holds the writer lease and i.mu.
// Each manager owns a local graph. On a writer handoff it must adopt the
// committed graph before skipping unchanged files or allocating any new IDs.
func (i *Indexer) prepareGraphWriter(g *graphpkg.Graph, cwd string) error {
	if cwd != "" {
		i.root = cwd
	}
	owner, err := i.db.Metadata("graph_writer")
	if err == nil && g != nil && (owner != i.writerID || g != i.currentGraph) {
		var committed *graphpkg.Graph
		committed, err = i.db.LoadGraph()
		if err == nil {
			resolveReferences(committed, i.root)
			*g = *committed
		}
	}
	if err == nil && owner != i.writerID {
		err = i.db.SetMetadata("graph_writer", i.writerID)
	}
	if err != nil {
		return err
	}
	i.currentGraph = g
	return nil
}
