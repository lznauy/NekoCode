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

	"nekocode/util/fs"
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

// Caller holds l.mu or owns an unpublished lease. A short admission lock lets
// a child writer promote its existing shared ancestor lock on all platforms.
// Established writers continue running while another turn negotiates a grant.
func (l *WorkspaceLease) reserve(ctx context.Context, paths []string, write bool, commit func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if l.locks == nil {
		return os.ErrClosed
	}
	roots := make([]string, 0, len(paths))
	for _, name := range paths {
		path, err := fs.CanonicalPath(name)
		if err != nil {
			return err
		}
		roots = append(roots, path)
	}
	if write {
		roots = coalesceBatch(roots)
	}
	// An enclosing root can be listed after its checkpoint files.
	depth := func(p string) int { return strings.Count(strings.TrimRight(filepath.ToSlash(p), "/"), "/") }
	slices.SortFunc(roots, func(a, b string) int { return cmp.Compare(depth(a), depth(b)) })

	needed := make(map[string]bool)
	claim := func(key string, exclusive bool) {
		held := l.locks[key]
		if key != "" && !held.exclusive && (held.file == nil || exclusive) {
			needed[key] = needed[key] || exclusive
		}
	}
	cache := make(map[string]workspacePath)
	keys := func(path string) (workspacePath, error) {
		if key, ok := cache[path]; ok {
			return key, nil
		}
		key, err := workspaceKeys(path)
		cache[path] = key
		return key, err
	}
	for _, path := range roots {
		if err := ctx.Err(); err != nil {
			return err
		}
		var parents []string
		for p := path; ; p = filepath.Dir(p) {
			parents = append(parents, p)
			if p == filepath.Dir(p) {
				break
			}
		}
		var namespace string
		for _, p := range slices.Backward(parents) {
			key, err := keys(p)
			if err != nil {
				return err
			}
			if namespace == "" {
				namespace = key.name
			} else {
				// Case sensitivity can change at a mount point or directory.
				namespace = filepath.Join(namespace, filepath.Base(key.name))
			}
			exclusive := write && p == path
			if !exclusive && (needed[namespace] || l.locks[namespace].exclusive || needed[key.object] || l.locks[key.object].exclusive) {
				// The ancestor already protects names below it, including
				// replacement. Explicit directories and multiply linked files
				// can also be reached from a different filesystem path.
				leaf, err := keys(path)
				if err != nil {
					return err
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
	if len(needed) == 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		if commit != nil {
			return commit()
		}
		return nil
	}
	if err := os.MkdirAll(l.dir, 0700); err != nil {
		return err
	}
	dir, err := os.OpenRoot(l.dir)
	if err != nil {
		return err
	}
	defer dir.Close()
	gate, err := OpenInRoot(dir, "admission.lock")
	if err != nil {
		return err
	}
	defer gate.Close()
	// Admission runs under Runtime's mutation lock. Contended or stalled
	// administrative writes must yield to cancellation and scheduler retries.
	gateCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	err = wait(gateCtx, gate)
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

	added := make(map[string]workspaceLock)
	var promoted []string
	for _, p := range slices.Sorted(maps.Keys(needed)) {
		f := l.locks[p].file
		if f == nil {
			f, err = OpenInRoot(dir, fmt.Sprintf("%x.lock", sha256.Sum256([]byte(p))))
			if err != nil {
				break
			}
			added[p] = workspaceLock{f, needed[p]}
		} else {
			// Only an existing shared ancestor can need promotion. Keep the
			// descendant's exclusive lock in place throughout the conversion.
			if err = unlockFile(f); err != nil {
				break
			}
			promoted = append(promoted, p)
		}
		try := TryShared
		if needed[p] {
			try = TryLock
		}
		var ok bool
		ok, err = try(f)
		if err == nil && !ok {
			err = ErrWorkspaceBusy
		}
		if err != nil {
			break
		}
		if l.locks[p].file != nil {
			l.locks[p] = workspaceLock{f, true}
		}
	}
	if err == nil {
		err = ctx.Err()
	}
	if err == nil && commit != nil {
		err = commit()
	}
	if err == nil {
		maps.Copy(l.locks, added)
		return nil
	}
	for _, lock := range added {
		lock.file.Close()
	}
	for _, p := range promoted {
		lock := l.locks[p]
		if lock.exclusive {
			err = errors.Join(err, unlockFile(lock.file))
			l.locks[p] = workspaceLock{lock.file, false}
		}
		// Admissions remain serialized until the original shared claim
		// is restored. Other writers can only have a shared claim here.
		ok, restoreErr := TryShared(lock.file)
		if restoreErr != nil || !ok {
			err = errors.Join(err, fmt.Errorf("restore workspace lock for %s: acquired=%t: %v", p, ok, restoreErr))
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
		lock.file.Close()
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
