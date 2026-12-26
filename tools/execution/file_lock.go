package execution

import (
	"context"
	"sync"
)

type lockWaiter struct {
	write bool
	ready chan struct{}
}

type fileLock struct {
	mu      sync.Mutex
	readers int
	writing bool
	waiters []*lockWaiter
	users   int
}

var fileLocks = struct {
	sync.Mutex
	entries map[string]*fileLock
}{entries: make(map[string]*fileLock)}

// LockFile acquires an exclusive lock on a resolved target for write/edit operations.
// Waiters are cancellable and unused entries are removed immediately.
func LockFile(ctx context.Context, path string) (func(), error) {
	return lockFileMode(ctx, path, true)
}

// RLockFile acquires a shared read lock on a resolved target so concurrent reads
// of the same file do not serialize behind each other while still synchronizing
// with writes and edits.
func RLockFile(ctx context.Context, path string) (func(), error) {
	return lockFileMode(ctx, path, false)
}

func lockFileMode(ctx context.Context, path string, write bool) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key := normalizePath(path)
	fileLocks.Lock()
	entry := fileLocks.entries[key]
	if entry == nil {
		entry = &fileLock{}
		fileLocks.entries[key] = entry
	}
	entry.users++
	fileLocks.Unlock()

	releaseReference := func() {
		fileLocks.Lock()
		entry.users--
		if entry.users == 0 {
			delete(fileLocks.entries, key)
		}
		fileLocks.Unlock()
	}

	entry.mu.Lock()
	canAcquire := false
	if write {
		canAcquire = !entry.writing && entry.readers == 0 && len(entry.waiters) == 0
	} else {
		// Writer-preferring: don't bypass queued writers.
		canAcquire = !entry.writing && len(entry.waiters) == 0
	}
	if canAcquire {
		if write {
			entry.writing = true
		} else {
			entry.readers++
		}
		entry.mu.Unlock()
		return makeUnlock(entry, write, releaseReference), nil
	}

	w := &lockWaiter{write: write, ready: make(chan struct{})}
	entry.waiters = append(entry.waiters, w)
	entry.mu.Unlock()

	select {
	case <-w.ready:
		if err := ctx.Err(); err != nil {
			makeUnlock(entry, write, releaseReference)()
			return nil, err
		}
		return makeUnlock(entry, write, releaseReference), nil
	case <-ctx.Done():
		entry.mu.Lock()
		// Check if already granted before cancellation.
		select {
		case <-w.ready:
			entry.mu.Unlock()
			makeUnlock(entry, write, releaseReference)()
			return nil, ctx.Err()
		default:
			for i, item := range entry.waiters {
				if item == w {
					copy(entry.waiters[i:], entry.waiters[i+1:])
					entry.waiters[len(entry.waiters)-1] = nil
					entry.waiters = entry.waiters[:len(entry.waiters)-1]
					if len(entry.waiters) == 0 {
						entry.waiters = nil
					}
					break
				}
			}
			entry.wakeLocked()
			entry.mu.Unlock()
			releaseReference()
			return nil, ctx.Err()
		}
	}
}

func makeUnlock(entry *fileLock, write bool, releaseReference func()) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			entry.mu.Lock()
			if write {
				entry.writing = false
			} else {
				entry.readers--
			}
			entry.wakeLocked()
			entry.mu.Unlock()
			releaseReference()
		})
	}
}

func (l *fileLock) wakeLocked() {
	for len(l.waiters) > 0 {
		next := l.waiters[0]
		if next.write {
			if l.writing || l.readers > 0 {
				return
			}
			l.waiters[0] = nil
			l.waiters = l.waiters[1:]
			if len(l.waiters) == 0 {
				l.waiters = nil
			}
			l.writing = true
			close(next.ready)
			return
		}
		if l.writing {
			return
		}
		l.waiters[0] = nil
		l.waiters = l.waiters[1:]
		if len(l.waiters) == 0 {
			l.waiters = nil
		}
		l.readers++
		close(next.ready)
	}
}
