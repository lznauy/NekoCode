package execution

import (
	"context"
	"math/rand"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestFileLockConcurrentChaosAndNoLeak(t *testing.T) {
	target := filepath.Join(t.TempDir(), "contended.txt")

	var activeReaders atomic.Int32
	var activeWriters atomic.Int32
	var maxReaders atomic.Int32
	var totalAcquired atomic.Int32

	const workers = 24
	const iters = 60

	var wg sync.WaitGroup
	for id := range workers {
		wg.Add(1)
		go func(seed int64) {
			defer wg.Done()
			rng := rand.New(rand.NewSource(seed))
			for range iters {
				write := rng.Intn(4) == 0 // 25% writers, 75% readers
				ctx := context.Background()
				var cancel context.CancelFunc
				if rng.Intn(3) == 0 {
					// Mix in tight timeouts to stress cancellation while queued or waking.
					ctx, cancel = context.WithTimeout(ctx, time.Duration(rng.Intn(400)+50)*time.Microsecond)
				}
				var unlock func()
				var err error
				if write {
					unlock, err = LockFile(ctx, target)
				} else {
					unlock, err = RLockFile(ctx, target)
				}
				if cancel != nil {
					cancel()
				}
				if err != nil {
					continue
				}
				totalAcquired.Add(1)
				if write {
					w := activeWriters.Add(1)
					r := activeReaders.Load()
					if w != 1 || r != 0 {
						t.Errorf("writer exclusivity violated: writers=%d readers=%d", w, r)
					}
					time.Sleep(time.Duration(rng.Intn(150)) * time.Microsecond)
					activeWriters.Add(-1)
				} else {
					r := activeReaders.Add(1)
					if w := activeWriters.Load(); w != 0 {
						t.Errorf("reader overlapped active writer: writers=%d readers=%d", w, r)
					}
					for {
						prev := maxReaders.Load()
						if r <= prev || maxReaders.CompareAndSwap(prev, r) {
							break
						}
					}
					time.Sleep(time.Duration(rng.Intn(200)) * time.Microsecond)
					activeReaders.Add(-1)
				}
				// Verify unlock is idempotent.
				unlock()
				unlock()
			}
		}(int64(id + 1))
	}
	wg.Wait()

	if totalAcquired.Load() == 0 {
		t.Fatal("expected locks to be acquired during chaos test")
	}
	if maxReaders.Load() < 2 {
		t.Errorf("expected concurrent readers to overlap, maxReaders=%d", maxReaders.Load())
	}

	key := normalizePath(target)
	fileLocks.Lock()
	_, leaked := fileLocks.entries[key]
	fileLocks.Unlock()
	if leaked {
		t.Fatalf("fileLock entry leaked after all goroutines released %s", key)
	}
}
