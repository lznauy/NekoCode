package syncer

import (
	"context"
	"errors"
	"fmt"
	"nekocode/logger"
	"nekocode/util/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/fsnotify/fsnotify"

	graphpkg "nekocode/bot/extension/tool/builtin/index/core/internal/graph"
	indexerpkg "nekocode/bot/extension/tool/builtin/index/core/internal/indexer"
)

// Syncer watches for file changes and updates the graph incrementally.
type Syncer struct {
	indexer *indexerpkg.Indexer
	graph   *graphpkg.Graph
	graphMu *sync.RWMutex
	watcher *fsnotify.Watcher
	// Owned by the watcher goroutine after Start; retain identities even
	// when fsnotify automatically removes a deleted directory's watch.
	watchDirs map[string]struct{}
	cwd       string
	mu        sync.Mutex
	ctx       context.Context
	cancel    context.CancelFunc
	doneCh    chan struct{}
	start     sync.Once
	stop      sync.Once
	stopErr   error
	healthMu  sync.RWMutex
	state     string
	lastErr   error
}

const (
	StateRunning  = "running"
	StateDegraded = "degraded"
	StateStopped  = "stopped"
)

var newWatcher = fsnotify.NewWatcher

// NewSyncer creates a new file syncer.
func NewSyncer(scanCtx context.Context, indexer *indexerpkg.Indexer, cwd string, graphMu *sync.RWMutex) (*Syncer, error) {
	ctx, cancel := context.WithCancel(context.Background())
	s := &Syncer{
		indexer: indexer,
		graphMu: graphMu,
		cwd:     cwd,
		ctx:     ctx, cancel: cancel,
		doneCh:    make(chan struct{}),
		state:     StateStopped,
		watchDirs: make(map[string]struct{}),
	}
	watcher, err := newWatcher()
	if err != nil {
		err = fmt.Errorf("create watcher: %w", err)
		s.degrade(err)
		return s, err
	}
	s.watcher = watcher

	// Add directories to watch
	if err := s.addWatchDirs(scanCtx, cwd, nil); err != nil {
		if closeErr := watcher.Close(); closeErr != nil {
			err = fmt.Errorf("%w (close watcher: %v)", err, closeErr)
		}
		s.watcher = nil
		s.degrade(err)
		return s, err
	}

	return s, nil
}

// Status returns the current watcher state and its most recent error.
func (s *Syncer) Status() (string, error) {
	s.healthMu.RLock()
	defer s.healthMu.RUnlock()
	return s.state, s.lastErr
}

func (s *Syncer) degrade(err error) {
	s.healthMu.Lock()
	s.state = StateDegraded
	s.lastErr = err
	s.healthMu.Unlock()
}

func (s *Syncer) setState(state string, err error) {
	s.healthMu.Lock()
	s.state = state
	if err != nil {
		s.lastErr = err
	}
	s.healthMu.Unlock()
}

func watchFile(path string) bool {
	return indexerpkg.SupportsFile(path) || indexerpkg.IsGoManifest(path)
}

// addWatchDirs recursively adds directories to the watcher.
func (s *Syncer) addWatchDirs(ctx context.Context, dir string, files map[string]fsnotify.Op) error {
	return filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			if path != s.cwd && os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if !entry.IsDir() {
			if path == s.cwd {
				return fmt.Errorf("watch root %s is not a directory", path)
			}
			if files != nil && watchFile(path) {
				files[path] |= fsnotify.Create
			}
			return nil
		}
		if indexerpkg.ShouldSkipDir(s.cwd, path) {
			return filepath.SkipDir
		}
		if err := s.watcher.Add(path); err != nil {
			if path != s.cwd && os.IsNotExist(err) {
				return nil
			}
			return err
		}
		s.watchDirs[path] = struct{}{}
		return nil
	})
}

// Start begins watching for file changes.
func (s *Syncer) Start() {
	s.start.Do(func() {
		if s.watcher == nil {
			return
		}
		s.setState(StateRunning, nil)
		go s.run()
	})
}

func (s *Syncer) run() {
	defer close(s.doneCh)
	var debounceTimer *time.Timer
	var debounce <-chan time.Time
	pendingChanges := make(map[string]fsnotify.Op)
	defer func() {
		if debounceTimer != nil {
			debounceTimer.Stop()
		}
	}()

	for {
		select {
		case <-s.ctx.Done():
			return
		case event, ok := <-s.watcher.Events:
			if !ok {
				select {
				case <-s.ctx.Done():
					return
				default:
				}
				s.degrade(fmt.Errorf("watcher events channel closed"))
				return
			}
			if event.Op&(fsnotify.Write|fsnotify.Create|fsnotify.Remove|fsnotify.Rename) == 0 {
				continue
			}
			// Watches on moved directory inodes can keep reporting their old
			// paths. Remove them before registering the destination tree.
			removedDirectory := false
			if event.Op&(fsnotify.Remove|fsnotify.Rename) != 0 {
				if event.Name == s.cwd {
					s.degrade(fmt.Errorf("project root removed or renamed: %s", s.cwd))
					_ = s.watcher.Close()
					return
				}
				prefix := strings.TrimSuffix(event.Name, string(filepath.Separator)) + string(filepath.Separator)
				for watched := range s.watchDirs {
					if watched == event.Name || strings.HasPrefix(watched, prefix) {
						removedDirectory = true
						delete(s.watchDirs, watched)
						if err := s.watcher.Remove(watched); err != nil && !errors.Is(err, fsnotify.ErrNonExistentWatch) {
							s.degrade(fmt.Errorf("remove moved directory watch: %w", err))
						}
					}
				}
			}

			isDirectory := false
			if event.Op&fsnotify.Create != 0 {
				if info, err := os.Stat(event.Name); err == nil && info.IsDir() {
					isDirectory = true
					before := len(pendingChanges)
					if err := s.addWatchDirs(s.ctx, event.Name, pendingChanges); err != nil {
						s.degrade(fmt.Errorf("watch new directory: %w", err))
					}
					if len(pendingChanges) == before {
						continue // Empty or ignored directories do not delay a pending batch.
					}
				}
			}
			if !isDirectory {
				if !watchFile(event.Name) && !removedDirectory {
					continue
				}
				pendingChanges[event.Name] |= event.Op
			}
			if len(pendingChanges) == 0 {
				continue
			}
			if debounceTimer == nil {
				debounceTimer = time.NewTimer(500 * time.Millisecond)
			} else {
				if !debounceTimer.Stop() {
					select {
					case <-debounceTimer.C:
					default:
					}
				}
				debounceTimer.Reset(500 * time.Millisecond)
			}
			debounce = debounceTimer.C

		case <-debounce:
			changes := pendingChanges
			pendingChanges = make(map[string]fsnotify.Op)
			debounce = nil
			s.handleFileChanges(s.ctx, changes)

		case err, ok := <-s.watcher.Errors:
			if !ok {
				select {
				case <-s.ctx.Done():
					return
				default:
				}
				s.degrade(fmt.Errorf("watcher errors channel closed"))
				return
			}
			s.degrade(err)
		}
	}
}

// handleFileChanges reads the final file states before taking the graph lock.
// One batch performs reference resolution only after all updates are published.
func (s *Syncer) handleFileChanges(ctx context.Context, events map[string]fsnotify.Op) {
	// Only read file contents and indexed descendants after an earlier writer
	// commits. Its batch may have already indexed a newer version.
	unlock, err := s.indexer.AcquireWriter(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.degrade(fmt.Errorf("wait for index writer: %w", err))
		}
		return
	}
	defer unlock()
	var removed []string
	for path, op := range events {
		if op&(fsnotify.Remove|fsnotify.Rename) != 0 {
			removed = append(removed, path)
		}
	}
	if len(removed) > 0 {
		indexed, err := s.indexer.IndexedFilePaths()
		if err != nil {
			s.degrade(fmt.Errorf("list removed index paths: %w", err))
			return
		}
		// Include descendants of moved directories, then read their final
		// states below so a recreated path is updated rather than deleted.
		for _, path := range indexed {
			for _, root := range removed {
				prefix := strings.TrimSuffix(root, string(filepath.Separator)) + string(filepath.Separator)
				if path == root || strings.HasPrefix(path, prefix) {
					events[path] |= fsnotify.Remove
					break
				}
			}
		}
	}
	paths := make([]string, 0, len(events))
	for path := range events {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	changes := make([]indexerpkg.FileChange, 0, len(paths))
	for _, path := range paths {
		if !watchFile(path) {
			continue
		}
		if indexerpkg.IsGoManifest(path) {
			changes = append(changes, indexerpkg.FileChange{Path: path})
			continue
		}
		content, err := indexerpkg.ReadIndexFile(path)
		if err != nil {
			// A former source can now be a directory, or one of its ancestors
			// can now be a file. In either case its old symbols are obsolete.
			_, statErr := os.Stat(path)
			if os.IsNotExist(statErr) || errors.Is(statErr, syscall.ENOTDIR) || errors.Is(err, fs.ErrNotRegular) {
				changes = append(changes, indexerpkg.FileChange{Path: path, Deleted: true})
				continue
			}
			s.degrade(fmt.Errorf("read changed file %s: %w", path, err))
			continue
		}
		changes = append(changes, indexerpkg.FileChange{Path: path, Content: content})
	}
	// Another watcher may already have deleted this directory's rows. A
	// removal still needs the writer handoff to refresh our local graph.
	if len(changes) == 0 && len(removed) == 0 {
		return
	}
	if s.graphMu != nil {
		s.graphMu.Lock()
		defer s.graphMu.Unlock()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.indexer.ApplyChangesWithWriter(s.graph, s.cwd, changes); err != nil {
		s.degrade(fmt.Errorf("update files: %w", err))
		logger.Log("index: update files: %v", err)
	}
}

// Stop stops the syncer and waits for the background goroutine to exit.
func (s *Syncer) Stop() error {
	s.stop.Do(func() {
		// An initial scan may have failed before there was a graph to update.
		s.start.Do(func() { close(s.doneCh) })
		s.cancel()
		if s.watcher != nil {
			s.stopErr = s.watcher.Close()
			<-s.doneCh
		}
		s.setState(StateStopped, s.stopErr)
	})
	return s.stopErr
}

// SetGraph updates the graph reference.
func (s *Syncer) SetGraph(g *graphpkg.Graph) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.graph = g
}
