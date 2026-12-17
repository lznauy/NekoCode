package filelock

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"nekocode/internal/cleanup"
	"nekocode/internal/fs"
)

var ErrWorkspaceBusy = errors.New("another operation is using the target path; retry after it finishes")

type workspaceKey struct{}

type workspacePath struct {
	name, object string
	aliasable    bool
}

// ObjectID identifies the filesystem object currently at path, or returns an
// empty ID if it is absent. Multiple names for one object have the same ID.
func ObjectID(path string) (string, error) {
	key, err := workspaceKeys(path)
	return key.object, err
}

// CheckFileReplacement checks that a locked existing regular file can be
// renamed over without separating it from a second hard-link name.
func CheckFileReplacement(path string) error {
	key, err := workspaceKeys(path)
	if err != nil {
		return err
	}
	if key.object == "" {
		return os.ErrNotExist
	}
	if key.aliasable {
		return errors.New("cannot atomically replace a directory or a file with multiple hard links")
	}
	return nil
}

type workspaceLock struct {
	file      *os.File
	exclusive bool
}

type WorkspaceLease struct {
	dir   string
	life  sync.RWMutex
	mu    sync.Mutex
	locks map[string]workspaceLock
}

func workspaceLockDir(state string) string {
	return filepath.Join(filepath.Dir(filepath.Dir(state)), fs.WorkspaceLocksDir)
}

// LockToolPath coordinates short file operations with rewind and Git operations.
// Readers share the leaf lock. Return a retryable conflict for a long-lived
// reservation (including one held by an older client).
func LockToolPath(ctx context.Context, path string, write bool) (func(), error) {
	dir := filepath.Join(fs.NekocodeDataDir("sessions"), fs.WorkspaceLocksDir)
	deadline := time.Now().Add(2 * time.Second)
	for {
		l := &WorkspaceLease{dir: dir, locks: make(map[string]workspaceLock)}
		err := l.reserve(ctx, []string{path}, write, nil)
		if err == nil {
			return l.Close, nil
		}
		l.Close()
		if !errors.Is(err, ErrWorkspaceBusy) || time.Now().After(deadline) {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// WorkspaceWriter locks each writable root exclusively and its ancestors in
// shared mode. Disjoint subtrees remain independent, including across sessions.
func WorkspaceWriter(state string, paths ...string) (*WorkspaceLease, error) {
	return WorkspaceWriterContext(context.Background(), state, paths...)
}

func WorkspaceWriterContext(ctx context.Context, state string, paths ...string) (*WorkspaceLease, error) {
	l := &WorkspaceLease{dir: workspaceLockDir(state), locks: make(map[string]workspaceLock)}
	if err := l.reserve(ctx, paths, true, nil); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

// NamespaceKey returns the same spelling used by path locks for an absolute,
// canonical path. Each component follows its own directory's case rules.
func NamespaceKey(path string) string {
	parent := filepath.Dir(path)
	if parent == path {
		return workspaceName(path)
	}
	return filepath.Join(NamespaceKey(parent), filepath.Base(workspaceName(path)))
}

// A distinct path component can cost both a namespace and an object lock.
// Count shared ancestors once and cover branching subtrees before the number
// of descriptors grows large. Keep the leaves for hard-link alias protection.
func coalesceBatch(paths []string) []string {
	const keyBudget = 64
	if len(paths) < 2 {
		return paths
	}
	cost := make(map[string]int)
	children := make(map[string]int)
	for _, path := range paths {
		for dir := path; ; dir = filepath.Dir(dir) {
			if _, seen := cost[dir]; seen {
				break
			}
			cost[dir] = 2
			parent := filepath.Dir(dir)
			if dir == parent {
				break
			}
			children[parent]++
		}
	}
	if 2*len(cost) < keyBudget {
		return paths
	}
	dirs := slices.Sorted(maps.Keys(cost))
	covered := make(map[string]bool)
	for _, dir := range slices.Backward(dirs) {
		parent := filepath.Dir(dir)
		if dir == parent {
			continue
		}
		n := cost[dir]
		if n >= keyBudget && children[dir] > 1 {
			covered[dir] = true
			n = 2
		}
		cost[parent] += n
	}
	// An enclosing group already covers narrower groups. Only caller-supplied
	// directories require additional object locks for directory aliases.
	for _, dir := range dirs {
		if covered[filepath.Dir(dir)] {
			covered[dir] = true
		} else if covered[dir] {
			paths = append(paths, dir)
		}
	}
	return paths
}

// Resolve enclosing roots first. A planned exclusive ancestor covers its
// descendants even if a checkpoint enumerated the files before the directory.
func workspaceRoots(ctx context.Context, paths []string, write bool) ([]string, error) {
	roots := make([]string, 0, len(paths))
	for _, name := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		path, err := fs.CanonicalPath(name)
		if err != nil {
			return nil, err
		}
		roots = append(roots, path)
	}
	if write {
		roots = coalesceBatch(roots)
	}
	depth := func(p string) int { return strings.Count(strings.TrimRight(filepath.ToSlash(p), "/"), "/") }
	slices.SortFunc(roots, func(a, b string) int { return cmp.Compare(depth(a), depth(b)) })
	return roots, nil
}

func (l *WorkspaceLease) requiredLocks(ctx context.Context, paths []string, write bool) (map[string]workspaceLock, error) {
	roots, err := workspaceRoots(ctx, paths, write)
	if err != nil {
		return nil, err
	}
	needed := make(map[string]workspaceLock)
	claim := func(key string, exclusive bool) {
		held := l.locks[key]
		if key != "" && !held.exclusive && (held.file == nil || exclusive) {
			needed[key] = workspaceLock{exclusive: needed[key].exclusive || exclusive}
		}
	}
	covered := func(key string) bool { return needed[key].exclusive || l.locks[key].exclusive }
	cache := make(map[string]workspacePath)
	var parents []string
	for _, path := range roots {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		parents = parents[:0]
		for p := path; ; p = filepath.Dir(p) {
			parents = append(parents, p)
			if p == filepath.Dir(p) {
				break
			}
		}
		var namespace string
		for _, p := range slices.Backward(parents) {
			key, ok := cache[p]
			if !ok {
				key, err = workspaceKeys(p)
				if err != nil {
					return nil, err
				}
				// Each component follows its directory's case rules. Cache
				// the full name to avoid rejoining ancestors for every leaf.
				if namespace != "" {
					key.name = filepath.Join(namespace, filepath.Base(key.name))
				}
				cache[p] = key
			}
			namespace = key.name
			exclusive := write && p == path
			if !exclusive && (covered(namespace) || covered(key.object)) {
				// An explicitly listed directory or hard-linked file can
				// still be reached through another name.
				leaf, ok := cache[path]
				if !ok {
					leaf, err = workspaceKeys(path)
					if err != nil {
						return nil, err
					}
				}
				if leaf.aliasable {
					claim(leaf.object, true)
				}
				break
			}
			claim(namespace, exclusive)
			claim(key.object, exclusive)
		}
	}
	return needed, nil
}

// Caller holds l.mu or owns an unpublished lease. The admission gate covers
// promotion, commit and rollback. Established writers keep running.
func (l *WorkspaceLease) reserve(ctx context.Context, paths []string, write bool, commit func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if l.locks == nil {
		return os.ErrClosed
	}
	needed, err := l.requiredLocks(ctx, paths, write)
	if err != nil {
		return err
	}
	if len(needed) == 0 {
		return commitWorkspace(ctx, commit)
	}
	if err := os.MkdirAll(l.dir, 0700); err != nil {
		return err
	}
	dir, err := os.OpenRoot(l.dir)
	if err != nil {
		return err
	}
	defer cleanup.Close(dir)
	gate, err := OpenInRoot(dir, "admission.lock")
	if err != nil {
		return err
	}
	defer cleanup.Close(gate)
	// Runtime holds its mutation lock here. Yield promptly to cancellation
	// and scheduler retries if another writer stalls during admission.
	gateCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	err = wait(gateCtx, gate, false)
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return ErrWorkspaceBusy
		}
		return err
	}
	return l.acquire(ctx, dir, needed, commit)
}

func commitWorkspace(ctx context.Context, commit func() error) error {
	if err := ctx.Err(); err != nil || commit == nil {
		return err
	}
	return commit()
}

// Keep l.locks unchanged until the host publishes the grant. A failed try,
// cancelled request or panicking callback must restore every prior claim.
func (l *WorkspaceLease) acquire(ctx context.Context, dir *os.Root, pending map[string]workspaceLock, commit func() error) (err error) {
	defer func() {
		if pending != nil {
			if rollbackErr := l.restore(pending); rollbackErr != nil {
				err = errors.Join(err, rollbackErr)
			}
		}
	}()
	for _, key := range slices.Sorted(maps.Keys(pending)) {
		if err := ctx.Err(); err != nil {
			return err
		}
		f := l.locks[key].file
		if f == nil {
			f, err = OpenInRoot(dir, fmt.Sprintf("%x.lock", sha256.Sum256([]byte(key))))
			if err != nil {
				return err
			}
		} else if err := unlockFile(f); err != nil {
			return err
		}
		// The plan doubles as the rollback log. Record the handle now,
		// but set exclusive only after the lock actually succeeds.
		exclusive := pending[key].exclusive
		pending[key] = workspaceLock{file: f}
		try := TryShared
		if exclusive {
			try = TryLock
		}
		ok, err := try(f)
		if err != nil {
			return err
		}
		if !ok {
			return ErrWorkspaceBusy
		}
		pending[key] = workspaceLock{f, exclusive}
	}
	if err := commitWorkspace(ctx, commit); err != nil {
		return err
	}
	maps.Copy(l.locks, pending)
	pending = nil
	return nil
}

func (l *WorkspaceLease) restore(pending map[string]workspaceLock) error {
	var err error
	for key, lock := range pending {
		if lock.file == nil {
			continue
		}
		if l.locks[key].file == nil {
			cleanup.Close(lock.file)
			continue
		}
		// Only a shared ancestor can be promoted. Other admissions remain
		// blocked by the gate until its original shared lock is restored.
		if lock.exclusive {
			err = errors.Join(err, unlockFile(lock.file))
		}
		ok, restoreErr := TryShared(lock.file)
		if restoreErr != nil || !ok {
			err = errors.Join(err, fmt.Errorf("restore workspace lock for %s: acquired=%t: %v", key, ok, restoreErr))
		}
	}
	return err
}

func (l *WorkspaceLease) Close() {
	l.life.Lock()
	defer l.life.Unlock()
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, lock := range l.locks {
		_ = lock.file.Close()
	}
	l.locks = nil
}

func (l *WorkspaceLease) Context(ctx context.Context) context.Context {
	if l == nil {
		return ctx
	}
	return context.WithValue(ctx, workspaceKey{}, l)
}

// WithWorkspaceWriteGrant reserves a newly writable root before publishing its
// approval. A rejected grant leaves the turn's previous locks in place.
func WithWorkspaceWriteGrant(ctx context.Context, path string, commit func() error) error {
	if l, _ := ctx.Value(workspaceKey{}).(*WorkspaceLease); l != nil {
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.reserve(ctx, []string{path}, true, commit)
	}
	return commit()
}

// UseWorkspaceWriter extends a live turn or starts a lease for a standalone
// operation. The returned context carries it to nested tools and the release
// function keeps it alive through the last operation using these directories.
func UseWorkspaceWriter(ctx context.Context, state string, paths []string) (context.Context, func(), error) {
	if held, _ := ctx.Value(workspaceKey{}).(*WorkspaceLease); held != nil && held.dir == workspaceLockDir(state) {
		held.life.RLock()
		held.mu.Lock()
		err := held.reserve(ctx, paths, true, nil)
		held.mu.Unlock()
		if err != nil {
			held.life.RUnlock()
			return ctx, nil, err
		}
		return ctx, held.life.RUnlock, nil
	}
	l, err := WorkspaceWriterContext(ctx, state, paths...)
	if err != nil {
		return ctx, nil, err
	}
	return l.Context(ctx), l.Close, nil
}
