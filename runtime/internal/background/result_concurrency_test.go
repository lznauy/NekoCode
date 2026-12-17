package background

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/runtime/api"
	backgroundstate "nekocode/runtime/internal/background/state"
	"nekocode/runtime/internal/testsupport"
)

func TestBackgroundResultErrorsSnapshotConcurrentState(t *testing.T) {
	for _, pending := range []bool{true, false} {
		name := "uncommitted"
		if pending {
			name = "pending"
		}
		t.Run(name, func(t *testing.T) {
			rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), testsupport.Services(t.TempDir()))
			defer testutil.Cleanup(t, rt.Close)
			b := rt.background
			if err := b.load("session"); err != nil {
				t.Fatal(err)
			}
			status := "failed"
			if pending {
				status = "running"
			}
			b.mu.Lock()
			e := &backgroundEntry{Task: backgroundstate.Task{ID: "task", SessionID: "session", Status: status, ResultVersion: 1, Error: "commit failed"}}
			b.entries[e.ID] = e
			b.order = []string{e.ID}
			b.mu.Unlock()
			var wg sync.WaitGroup
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 100000 {
					b.mu.Lock()
					if pending {
						e.Status = "waiting_question"
					} else {
						e.Error = "another failure"
					}
					b.mu.Unlock()
					b.mu.Lock()
					e.Status, e.Error = status, "commit failed"
					b.mu.Unlock()
				}
			}()
			defer wg.Wait()
			for range 100000 {
				_, err := rt.background.ReadBackgroundResult(t.Context(), "session", protocol.ResultQuery{ID: "task", Limit: 1})
				if pending {
					var notReady *protocol.ResultNotReadyError
					if !errors.As(err, &notReady) || !protocol.TaskActive(notReady.Status) {
						t.Fatalf("invalid pending snapshot: %v", err)
					}
				} else if err == nil || !strings.HasPrefix(err.Error(), "background result was not committed: ") {
					t.Fatalf("invalid commit failure snapshot: %v", err)
				}
			}
		})
	}
}
