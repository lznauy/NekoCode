package index

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"nekocode/internal/filelock"
	"nekocode/internal/testutil"
	"nekocode/tools/workspace"
)

// Wait for an actual SQLite open or rebuild backup before exercising cancellation.
func waitIndexPath(t *testing.T, pattern string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		paths, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		if len(paths) > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", pattern)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestIndexWriterWaitCancellation(t *testing.T) {
	for _, action := range []string{"cancel", "close", "rebuild"} {
		t.Run(action, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, "go.mod", "module example\n")
			writeFile(t, dir, "a.go", "package example\nfunc Hello(){}\n")
			ctx := workspace.WithManager(t.Context(), workspace.New(dir, nil))
			tool := NewIndexTool()
			defer testutil.Cleanup(t, tool.Close)
			query := func(ctx context.Context) error {
				result, err := tool.Execute(ctx, map[string]any{"query": "symbol:Hello"})
				if err == nil && !strings.Contains(result.Text, "func Hello") && !strings.Contains(result.Text, "function Hello") {
					return errors.New("expected Hello in index: " + result.Text)
				}
				return err
			}
			if action == "rebuild" {
				if err := query(ctx); err != nil {
					t.Fatal(err)
				}
			}
			database := filepath.Join(dir, ".nekocode", "index.db")
			release, err := filelock.Acquire(database + ".write.lock")
			if err != nil {
				t.Fatal(err)
			}
			release = sync.OnceFunc(release)
			defer release()
			opCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			first := make(chan error, 1)
			go func() {
				if action == "rebuild" {
					_, err := tool.Maintain(opCtx, "rebuild")
					first <- err
					return
				}
				first <- query(opCtx)
			}()
			if action == "rebuild" {
				waitIndexPath(t, filepath.Join(filepath.Dir(database), "index-backup-*", "index.db"))
			} else {
				waitIndexPath(t, database)
			}

			// A short-lived caller must leave even while the first query still owns initialization.
			other, stop := context.WithTimeout(ctx, 50*time.Millisecond)
			defer stop()
			second := make(chan error, 1)
			go func() { second <- query(other) }()
			select {
			case err := <-second:
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("waiting caller: %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("second query blocked behind initialization or maintenance")
			}

			if action == "close" {
				closed := make(chan error, 1)
				go func() { closed <- tool.Close() }()
				select {
				case err := <-closed:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("close waited for the external writer")
				}
			} else {
				cancel()
			}
			select {
			case err := <-first:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("interrupted operation: %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("operation waited for the external writer after cancellation")
			}
			release()
			if action == "close" {
				if err := query(ctx); err == nil {
					t.Fatal("closed tool admitted a new query")
				}
			} else if err := query(ctx); err != nil {
				t.Fatalf("retry after cancellation: %v", err)
			}
		})
	}
}

func TestIndexWatcherWaitLeavesQueriesAndCloseAvailable(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "go.mod", "module example\n")
	writeFile(t, dir, "a.go", "package example\nfunc Before(){}\n")
	ctx := workspace.WithManager(t.Context(), workspace.New(dir, nil))
	tool := NewIndexTool()
	defer testutil.Cleanup(t, tool.Close)
	query := func() error {
		result, err := tool.Execute(ctx, map[string]any{"query": "symbol:Before"})
		if err == nil && !strings.Contains(result.Text, "a.go:") {
			return errors.New("last published graph unavailable")
		}
		return err
	}
	if err := query(); err != nil {
		t.Fatal(err)
	}
	unlock, err := filelock.Acquire(filepath.Join(dir, ".nekocode", "index.db.write.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package example\nfunc After(){}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// The watcher's debounce is 500ms. Start the query while its batch is waiting.
	time.Sleep(time.Second)
	result := make(chan error, 1)
	go func() { result <- query() }()
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiting watcher blocked a reader of the committed graph")
	}
	go func() { result <- tool.Close() }()
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("watcher shutdown waited for the external writer")
	}
}
