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

var ErrWorkspaceBusy = errors.New("another foreground turn or background task is writing to this workspace; wait for it to finish")

type workspaceKey struct{}

type workspacePath struct {
	name, object string
	aliasable    bool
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
	return filepath.Join(filepath.Dir(filepath.Dir(state)), ".workspace-locks")
}

// WorkspaceWriter locks each writable root exclusively and its ancestors in
// shared mode. Disjoint subtrees remain independent, including across sessions.
func WorkspaceWriter(state string, paths ...string) (*WorkspaceLease, error) {
	return WorkspaceWriterContext(context.Background(), state, paths...)
}

func WorkspaceWriterContext(ctx context.Context, state string, paths ...string) (*WorkspaceLease, error) {
	l := &WorkspaceLease{dir: workspaceLockDir(state), locks: make(map[string]workspaceLock)}
	if err := l.reserve(ctx, paths, nil); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

// Caller holds l.mu or owns an unpublished lease. A short admission lock lets
// a child writer promote its existing shared ancestor lock on all platforms.
// Established writers continue running while another turn negotiates a grant.
func (l *WorkspaceLease) reserve(ctx context.Context, paths []string, commit func() error) error {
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
			exclusive := p == path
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
		return l.reserve(ctx, []string{path}, commit)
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
		err := held.reserve(ctx, paths, nil)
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
