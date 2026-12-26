package indexer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"runtime"
	"sync"

	dbpkg "nekocode/tools/index/internal/db"
	graphpkg "nekocode/tools/index/internal/graph"
	parserpkg "nekocode/tools/index/internal/parser"
)

// FileChange is the final state of one file in a watcher batch.
type FileChange struct {
	Path    string
	Content []byte
	Deleted bool
	hash    string // Set only for content already checked during the startup scan.
	mtimeNS int64
	size    int64
}

// DeleteFile removes a file from both persistent index storage and the graph.
func (i *Indexer) DeleteFile(g *graphpkg.Graph, path string) error {
	return i.ApplyChanges(g, "", []FileChange{{Path: path, Deleted: true}})
}

// UpsertFile updates one file and resolves references before returning.
func (i *Indexer) UpsertFile(g *graphpkg.Graph, cwd, path string, content []byte) error {
	return i.ApplyChanges(g, cwd, []FileChange{{Path: path, Content: content}})
}

// ApplyChanges commits files independently and resolves references once for the
// batch. Earlier successful updates remain usable if a later file fails.
// Callers must hold the graph's write lock throughout this operation.
func (i *Indexer) ApplyChanges(g *graphpkg.Graph, cwd string, changes []FileChange) error {
	unlock, err := i.AcquireWriter(context.Background())
	if err != nil {
		return err
	}
	defer unlock()
	return i.ApplyChangesWithWriter(g, cwd, changes)
}

// ApplyChangesWithWriter requires the process writer lease and the graph's write lock.
func (i *Indexer) ApplyChangesWithWriter(g *graphpkg.Graph, cwd string, changes []FileChange) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if err := i.prepareGraphWriter(g, cwd); err != nil {
		return err
	}
	if err := i.applyChangesLocked(g, cwd, changes); err != nil {
		return err
	}
	return i.db.RecordSync()
}

type preParsedChange struct {
	skip    bool
	hash    string
	mtimeNS int64
	size    int64
	nodes   []*graphpkg.Node
	edges   []*graphpkg.Edge
}

func (i *Indexer) applyChangesLocked(g *graphpkg.Graph, cwd string, changes []FileChange) (err error) {
	changed := false
	defer func() {
		if changed && g != nil {
			resolveReferences(g, i.root)
		}
	}()
	if len(changes) == 0 {
		return nil
	}

	// Precompute hashes and decide which changes need parsing in one sequential pass.
	// Track every path touched earlier in the same batch (including deletions) so
	// a delete+recreate sequence for the same path is never skipped.
	pre := make([]preParsedChange, len(changes))
	seenPath := make(map[string]bool, len(changes))
	var needParse []int
	hasWork := false
	for idx := range changes {
		c := &changes[idx]
		if IsGoManifest(c.Path) {
			hasWork = true
			continue
		}
		alreadyTouched := seenPath[c.Path]
		seenPath[c.Path] = true
		if c.Deleted {
			hasWork = true
			continue
		}
		hash := c.hash
		if hash == "" {
			sum := sha256.Sum256(c.Content)
			hash = hex.EncodeToString(sum[:])
		}
		pre[idx].hash = hash
		// Preserve caller-verified stat signatures only; never stat disk independently
		// of the supplied Content bytes to avoid TOCTOU stat-hash mismatch.
		pre[idx].mtimeNS = c.mtimeNS
		pre[idx].size = c.size
		if g == nil {
			hasWork = true
			continue
		}
		if c.hash == "" && !alreadyTouched {
			if fi := g.FileInfo(c.Path); fi != nil && fi.ContentHash == hash && g.HasFileNodes(c.Path) {
				pre[idx].skip = true
				continue
			}
		}
		hasWork = true
		needParse = append(needParse, idx)
	}
	if !hasWork {
		return nil
	}

	if len(needParse) >= 4 {
		workers := min(runtime.GOMAXPROCS(0), 8, len(needParse))
		jobs := make(chan int, workers*2)
		var wg sync.WaitGroup
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				p := parserpkg.NewParser()
				defer p.Close()
				for idx := range jobs {
					nodes, edges := p.ParseFile(changes[idx].Path, changes[idx].Content)
					pre[idx].nodes = nodes
					pre[idx].edges = edges
				}
			}()
		}
		for _, idx := range needParse {
			jobs <- idx
		}
		close(jobs)
		wg.Wait()
	} else {
		for _, idx := range needParse {
			nodes, edges := i.parser.ParseFile(changes[idx].Path, changes[idx].Content)
			pre[idx].nodes = nodes
			pre[idx].edges = edges
		}
	}

	// Commit the entire batch inside one outer SQLite transaction using per-file
	// savepoints so earlier successful files survive if a later file fails.
	// Buffer in-memory graph mutations and apply them only after SQLite COMMIT
	// succeeds so an outer COMMIT failure never leaves the in-memory graph diverged.
	type appliedFileOp struct {
		path    string
		deleted bool
		hash    string
		lang    string
		mtimeNS int64
		size    int64
		nodes   []*graphpkg.Node
		edges   []*graphpkg.Edge
	}
	var applied []appliedFileOp
	manifestChanged := false
	var nextNode, nextEdge int64
	if g != nil {
		nextNode, nextEdge = g.NextIDs()
	}

	committed, batchErr := i.db.RunBatch(func(tx *dbpkg.BatchTx) error {
		for idx, change := range changes {
			if IsGoManifest(change.Path) {
				manifestChanged = true
				continue
			}
			if change.Deleted {
				if err := tx.DeleteFile(change.Path); err != nil {
					return err
				}
				if g != nil {
					applied = append(applied, appliedFileOp{path: change.Path, deleted: true})
				}
				continue
			}
			if pre[idx].skip {
				continue
			}
			hash := pre[idx].hash
			if change.hash == "" && g == nil {
				// Metadata-only path: still check DB hash on the active batch connection.
				if tx.GetFileHash(change.Path) == hash {
					continue
				}
			}
			if g == nil {
				if err := tx.ReplaceFile(change.Path, hash, graphpkg.LanguageForFile(filepath.Ext(change.Path)), pre[idx].mtimeNS, pre[idx].size, nil, nil); err != nil {
					return err
				}
				continue
			}
			nodes, edges, lang, newNextNode, newNextEdge := prepareFileWithIDs(nextNode, nextEdge, change.Path, cwd, pre[idx].nodes, pre[idx].edges)
			if err := tx.ReplaceFile(change.Path, hash, lang, pre[idx].mtimeNS, pre[idx].size, nodes, edges); err != nil {
				return fmt.Errorf("index %s: %w", change.Path, err)
			}
			nextNode, nextEdge = newNextNode, newNextEdge
			applied = append(applied, appliedFileOp{
				path:    change.Path,
				hash:    hash,
				lang:    lang,
				mtimeNS: pre[idx].mtimeNS,
				size:    pre[idx].size,
				nodes:   nodes,
				edges:   edges,
			})
		}
		return nil
	})
	if committed && g != nil {
		for _, op := range applied {
			if op.deleted {
				g.DetachFileReferences(op.path)
				g.RemoveFileNodes(op.path)
			} else {
				publishFileWithStat(g, op.path, op.hash, op.lang, op.mtimeNS, op.size, op.nodes, op.edges)
			}
		}
		if len(applied) > 0 || manifestChanged {
			changed = true
		}
	}
	return batchErr
}

// prepareFile assigns graph IDs to parsed symbols without changing the graph.
func prepareFile(g *graphpkg.Graph, path, cwd string, nodes []*graphpkg.Node, edges []*graphpkg.Edge) ([]*graphpkg.Node, []*graphpkg.Edge, string) {
	nextNode, nextEdge := g.NextIDs()
	allNodes, validEdges, lang, _, _ := prepareFileWithIDs(nextNode, nextEdge, path, cwd, nodes, edges)
	return allNodes, validEdges, lang
}

func prepareFileWithIDs(nextNode, nextEdge int64, path, cwd string, nodes []*graphpkg.Node, edges []*graphpkg.Edge) ([]*graphpkg.Node, []*graphpkg.Edge, string, int64, int64) {
	ext := filepath.Ext(path)
	lang := graphpkg.LanguageForFile(ext)
	pkgPath, _ := filepath.Rel(cwd, filepath.Dir(path))
	pkgPath = filepath.ToSlash(pkgPath)
	if ext == ".go" && pkgPath == "." && len(nodes) > 0 {
		pkgPath = nodes[0].PkgPath
	}
	fileNode := &graphpkg.Node{ID: nextNode, Name: filepath.Base(path), Kind: graphpkg.KindFile, File: path, PkgPath: pkgPath}
	nextNode++
	allNodes := make([]*graphpkg.Node, 0, len(nodes)+1)
	allNodes = append(allNodes, fileNode)
	parserIDs := make(map[int64]int64, len(nodes))
	for idx, n := range nodes {
		n.ID = nextNode
		nextNode++
		n.PkgPath = pkgPath
		parserIDs[-int64(idx+1)] = n.ID
		allNodes = append(allNodes, n)
	}
	validEdges := make([]*graphpkg.Edge, 0, len(edges))
	for _, e := range edges {
		if e.FromID < 0 {
			id, ok := parserIDs[e.FromID]
			if !ok {
				continue
			}
			e.FromID = id
		}
		if e.FromID == 0 {
			if e.Kind != graphpkg.EdgeImports {
				continue
			}
			e.FromID = fileNode.ID
		}
		e.ID = nextEdge
		nextEdge++
		validEdges = append(validEdges, e)
	}
	return allNodes, validEdges, lang, nextNode, nextEdge
}

func publishFile(g *graphpkg.Graph, path, hash, lang string, nodes []*graphpkg.Node, edges []*graphpkg.Edge) {
	publishFileWithStat(g, path, hash, lang, 0, 0, nodes, edges)
}

func publishFileWithStat(g *graphpkg.Graph, path, hash, lang string, mtimeNS, size int64, nodes []*graphpkg.Node, edges []*graphpkg.Edge) {
	g.DetachFileReferences(path)
	g.RemoveFileNodes(path)
	for _, n := range nodes {
		g.AddNode(n)
	}
	for _, e := range edges {
		g.AddEdge(e)
	}
	g.SetFileInfoWithStat(path, hash, lang, mtimeNS, size)
}
