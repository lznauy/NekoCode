package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"golang.org/x/sync/semaphore"

	graphpkg "nekocode/bot/extension/tool/builtin/index/core/internal/graph"
	indexerpkg "nekocode/bot/extension/tool/builtin/index/core/internal/indexer"
	syncerpkg "nekocode/bot/extension/tool/builtin/index/core/internal/syncer"
	"nekocode/util/fs"
)

type Symbol struct {
	Name    string
	Kind    string
	File    string
	Line    int
	PkgPath string
}

type File struct {
	Path string
}

type SearchResult struct {
	Name string
	Kind string
	File string
	Line int
}

// CallRelation describes one resolved caller/callee relationship. Symbol is
// the symbol matched by the query; Related is its caller or callee.
type CallRelation struct {
	Symbol  Symbol
	Related Symbol
}

// Manager owns one workspace code index.
type Manager struct {
	mu               sync.RWMutex
	buildGate        *semaphore.Weighted
	lifetime         context.Context
	stop             context.CancelFunc
	indexer          *indexerpkg.Indexer
	syncer           *syncerpkg.Syncer
	graph            *graphpkg.Graph
	cwd              string
	root             string
	lease            *indexLease
	closeOnce        sync.Once
	closeErr         error
	databaseCloseErr error
	leaseOnce        sync.Once
	leaseErr         error
}

func NewManager(cwd string) (*Manager, error) {
	cwd, root, err := projectDirectories(cwd)
	if err != nil {
		return nil, err
	}
	if root == "" {
		return &Manager{cwd: cwd}, nil
	}

	lease, err := acquireIndexLease(root, false)
	if err != nil {
		return nil, err
	}
	manager, err := newManagerWithLease(cwd, root, lease)
	if err != nil {
		_ = lease.close()
	}
	return manager, err
}

func newManagerWithLease(cwd, root string, lease *indexLease) (*Manager, error) {
	idx, err := indexerpkg.NewIndexer(filepath.Join(root, ".nekocode", "index.db"))
	if err != nil {
		return nil, fmt.Errorf("open indexer: %w", err)
	}
	lifetime, stop := context.WithCancel(context.Background())
	return &Manager{indexer: idx, cwd: cwd, root: root, lease: lease, buildGate: semaphore.NewWeighted(1), lifetime: lifetime, stop: stop}, nil
}

func (m *Manager) Init() error { return m.InitContext(context.Background()) }

func (m *Manager) InitContext(ctx context.Context) error {
	if m.indexer == nil {
		return ctx.Err()
	}
	ctx, finish, err := m.beginBuild(ctx)
	if err != nil {
		return err
	}
	defer finish()
	if m.syncer != nil {
		return nil
	}
	// Register watches before reading the tree. Events for files already
	// scanned must reach the graph once its initial snapshot is ready.
	fileSyncer, watchErr := syncerpkg.NewSyncer(ctx, m.indexer, m.root, &m.mu)
	graph, err := m.indexer.LoadOrBuildContext(ctx, m.root)
	if err != nil {
		return errors.Join(fmt.Errorf("load or build: %w", err), fileSyncer.Stop())
	}
	if err := m.indexer.RecordSync(); err != nil {
		return errors.Join(err, fileSyncer.Stop())
	}
	m.mu.Lock()
	m.graph = graph
	m.syncer = fileSyncer
	m.mu.Unlock()
	if watchErr != nil {
		fmt.Fprintf(os.Stderr, "warning: could not start file syncer: %v\n", watchErr)
		return nil
	}
	fileSyncer.SetGraph(graph)
	fileSyncer.Start()
	return nil
}

func (m *Manager) Close() error {
	return m.close(true)
}

func (m *Manager) close(releaseLease bool) error {
	m.closeOnce.Do(func() {
		if m.stop != nil {
			m.stop()
			// Join initialization or a rebuild before closing its watcher and DB.
			_ = m.buildGate.Acquire(context.Background(), 1)
			defer m.buildGate.Release(1)
		}
		var syncErr error
		if m.syncer != nil {
			syncErr = m.syncer.Stop()
		}
		if m.indexer != nil {
			m.databaseCloseErr = m.indexer.Close()
		}
		m.closeErr = errors.Join(syncErr, m.databaseCloseErr)
	})
	var leaseErr error
	// Do not release database ownership if SQLite could not be closed.
	if releaseLease && m.databaseCloseErr == nil {
		leaseErr = m.releaseLease()
	}
	return errors.Join(m.closeErr, leaseErr)
}

func (m *Manager) releaseLease() error {
	m.leaseOnce.Do(func() {
		m.leaseErr = m.lease.close()
	})
	return m.leaseErr
}

// Serialize graph builds and let Close interrupt one waiting on another process.
func (m *Manager) beginBuild(ctx context.Context) (context.Context, func(), error) {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(m.lifetime, cancel)
	finish := func() { stop(); cancel() }
	if err := m.buildGate.Acquire(ctx, 1); err != nil {
		finish()
		return nil, nil, err
	}
	if err := m.lifetime.Err(); err != nil {
		m.buildGate.Release(1)
		finish()
		return nil, nil, err
	}
	return ctx, func() { m.buildGate.Release(1); finish() }, nil
}

func (m *Manager) Rebuild() error {
	if m.indexer == nil {
		return nil
	}
	ctx, finish, err := m.beginBuild(context.Background())
	if err != nil {
		return err
	}
	defer finish()
	unlock, err := m.indexer.AcquireWriter(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	graph, err := m.indexer.IndexAllWithWriter(ctx, m.root)
	if err != nil {
		return fmt.Errorf("rebuild: %w", err)
	}
	m.mu.Lock()
	m.graph = graph
	m.mu.Unlock()
	if m.syncer != nil {
		m.syncer.SetGraph(graph)
	}
	return nil
}

// Available reports whether the manager has a successfully loaded code graph.
// An empty graph is available; a workspace without a project root is not.
func (m *Manager) Available() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.graph != nil
}

func (m *Manager) Skeleton() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.graph == nil {
		return "Project index not available for this workspace."
	}
	return m.graph.FormatSkeleton(m.root)
}

// DisplayPath returns a path that tools can use from this manager's working directory.
func (m *Manager) DisplayPath(path string) string {
	if filepath.IsAbs(path) {
		if rel, err := filepath.Rel(m.cwd, path); err == nil {
			path = rel
		}
	}
	return filepath.ToSlash(path)
}

func (m *Manager) QuerySymbol(name string) []Symbol {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.graph == nil {
		return nil
	}
	symbols := m.graph.FindNodesByName(name)
	out := make([]Symbol, 0, len(symbols))
	for _, s := range symbols {
		if s.Kind != graphpkg.KindFile {
			out = append(out, symbolFromNode(s))
		}
	}
	return out
}

// QueryCallers returns the distinct symbols that call symbols matching name.
func (m *Manager) QueryCallers(name string) []CallRelation {
	return m.queryCalls(name, true)
}

// QueryCallees returns the distinct symbols called by symbols matching name.
func (m *Manager) QueryCallees(name string) []CallRelation {
	return m.queryCalls(name, false)
}

func (m *Manager) queryCalls(name string, callers bool) []CallRelation {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.graph == nil {
		return nil
	}

	var out []CallRelation
	seen := make(map[[2]int64]bool)
	for _, node := range m.graph.FindNodesByName(name) {
		related := m.graph.GetCallees(node.ID)
		if callers {
			related = m.graph.GetCallers(node.ID)
		}
		for _, other := range related {
			key := [2]int64{node.ID, other.ID}
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, CallRelation{
				Symbol:  symbolFromNode(node),
				Related: symbolFromNode(other),
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		left, right := out[i], out[j]
		if left.Symbol.File != right.Symbol.File {
			return left.Symbol.File < right.Symbol.File
		}
		if left.Symbol.Line != right.Symbol.Line {
			return left.Symbol.Line < right.Symbol.Line
		}
		if left.Symbol.Name != right.Symbol.Name {
			return left.Symbol.Name < right.Symbol.Name
		}
		if left.Related.File != right.Related.File {
			return left.Related.File < right.Related.File
		}
		if left.Related.Line != right.Related.Line {
			return left.Related.Line < right.Related.Line
		}
		return left.Related.Name < right.Related.Name
	})
	return out
}

func symbolFromNode(node *graphpkg.Node) Symbol {
	return Symbol{
		Name: node.Name, Kind: string(node.Kind), File: node.File,
		Line: node.Line, PkgPath: node.PkgPath,
	}
}

func (m *Manager) QueryDeps(pkgPath string) []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.graph == nil {
		return nil
	}
	return m.graph.QueryDeps(pkgPath)
}

func (m *Manager) QueryFile(name string) []File {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.graph == nil {
		return nil
	}
	// A dot-prefixed path refers to the caller's working directory. Other
	// names retain the usual case-insensitive fragment matching.
	name = filepath.ToSlash(name)
	if strings.HasPrefix(name, "./") || strings.HasPrefix(name, "../") {
		name = filepath.ToSlash(filepath.Join(m.cwd, filepath.FromSlash(name)))
	}
	files := m.graph.QueryFile(name)
	out := make([]File, 0, len(files))
	for _, f := range files {
		out = append(out, File{Path: f.Path})
	}
	return out
}

func (m *Manager) Search(term string, limit int) ([]SearchResult, error) {
	if m.indexer == nil {
		return nil, nil
	}
	nodes, err := m.indexer.SearchFTS(term, limit)
	if err != nil {
		return nil, err
	}
	out := make([]SearchResult, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, SearchResult{
			Name: n.Name,
			Kind: string(n.Kind),
			File: n.File,
			Line: n.Line,
		})
	}
	return out, nil
}

var projectMarkers = []string{
	".git",
	"go.mod",
	"go.work",
	"package.json",
	"Cargo.toml",
	"pyproject.toml",
	"setup.py",
	"pom.xml",
	"build.gradle",
	".svn",
	".hg",
}

// Keep the walker, watcher, stored paths and relative display paths in the
// same namespace when a workspace is opened through a directory symlink.
func projectDirectories(dir string) (cwd, root string, err error) {
	cwd, err = fs.CanonicalPath(dir)
	if err != nil {
		return "", "", err
	}
	for root = cwd; ; root = filepath.Dir(root) {
		for _, marker := range projectMarkers {
			if _, err := os.Stat(filepath.Join(root, marker)); err == nil {
				return cwd, root, nil
			}
		}
		if filepath.Dir(root) == root {
			return cwd, "", nil
		}
	}
}
