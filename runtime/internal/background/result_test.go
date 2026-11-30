package background

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"nekocode/mode"
	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/testsupport"
)

func TestBackgroundCanonicalReportSurvivesPreviewRestartAndResume(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	services.Sessions.DeleteSubagent = func(string, string) error { return nil }
	services.Modes.Current = func() mode.ID { return mode.Standard }
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	report := cleanReviewFixture()
	report.Evidence = []string{strings.Repeat("完整证据;", 12000)}
	report.Risks = []string{"preserve this risk"}
	_, err := rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: "task", SessionID: "session", ReadOnly: true, Run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		// Deliberately supply no formatted copy of the structured evidence.
		return protocol.BackgroundResult{Text: "unrelated display text", Review: &report}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	waitBackgroundStatus(t, rt, "task", "completed")
	tasks, _ := rt.BackgroundTasks("session")
	ref, attempt := tasks[0].ResultRef, tasks[0].AttemptID
	if err := rt.background.load("session"); err != nil {
		t.Fatal(err)
	}
	rt.background.mu.Lock()
	notice := rt.background.reviewLocked("session", "", []string{"task"}, protocol.TaskRoleScope{}).Results[0]
	rt.background.mu.Unlock()
	if notice.ReviewComplete || notice.ResultComplete || notice.ReadResult == nil || notice.ReadResult.Ref != ref {
		t.Fatalf("oversized evidence lost its exact read reference: %+v", notice)
	}
	state, err := os.ReadFile(services.Sessions.BackgroundStatePath("session"))
	if err != nil {
		t.Fatal(err)
	}
	if len(state) > 40<<10 {
		t.Fatalf("full report duplicated into mutable state: %d", len(state))
	}
	if err := rt.Close(); err != nil {
		t.Fatal(err)
	}
	recovered := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer recovered.Close()
	var text strings.Builder
	q := protocol.ResultQuery{ID: "task", AttemptID: attempt, Ref: ref, Limit: 2000}
	for {
		page, err := recovered.background.ReadBackgroundResult(t.Context(), "session", q)
		if err != nil {
			t.Fatal(err)
		}
		text.WriteString(page.Content)
		if !page.HasMore {
			break
		}
		q.Offset = page.NextOffset
	}
	var got protocol.TaskReview
	if err := json.Unmarshal([]byte(text.String()), &got); err != nil {
		t.Fatal(err)
	}
	if got.Evidence[0] != report.Evidence[0] || got.Risks[0] != report.Risks[0] || !reflect.DeepEqual(got.Checks, report.Checks) {
		t.Fatal("canonical evidence changed")
	}
	if err := recovered.background.load("session"); err != nil {
		t.Fatal(err)
	}
	recovered.background.mu.Lock()
	recovered.background.entries["task"].Notified = true
	recovered.background.entries["task"].Delivery = "delivered"
	recovered.background.mu.Unlock()
	// A new attempt never overwrites a previously issued evidence reference.
	_, err = recovered.background.Submit(t.Context(), protocol.BackgroundWork{ID: "task", SessionID: "session", ReadOnly: true, Run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		return protocol.BackgroundResult{Text: "new attempt"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	waitBackgroundStatus(t, recovered, "task", "completed")
	if _, err := recovered.background.ReadBackgroundResult(t.Context(), "session", protocol.ResultQuery{ID: "task", AttemptID: attempt, Limit: 20}); err != nil {
		t.Fatal("historical attempt lookup:", err)
	}
	// Scheduler receipt eviction does not revoke evidence or require a child session.
	recovered.background.mu.Lock()
	delete(recovered.background.entries, "task")
	recovered.background.order = nil
	recovered.background.mu.Unlock()
	if _, err := recovered.background.ReadBackgroundResult(t.Context(), "session", protocol.ResultQuery{Ref: ref, Limit: 20}); err != nil {
		t.Fatal("evicted receipt invalidated report:", err)
	}
	if _, err := recovered.background.ReadBackgroundResult(t.Context(), "session", protocol.ResultQuery{ID: "task", AttemptID: attempt, Limit: 20}); err != nil {
		t.Fatal("evicted receipt invalidated attempt lookup:", err)
	}
	if _, err := recovered.background.ReadBackgroundResult(t.Context(), "other-parent", protocol.ResultQuery{Ref: ref, Limit: 20}); err == nil {
		t.Fatal("cross-parent reference accepted")
	}
	if err := recovered.DeleteSubagent(t.Context(), "session", "task"); err != nil {
		t.Fatal(err)
	}
	if _, err := recovered.background.ReadBackgroundResult(t.Context(), "session", protocol.ResultQuery{Ref: ref, Limit: 20}); err == nil {
		t.Fatal("explicit deletion retained canonical evidence")
	}
}

func TestBackgroundResultCommitFailureCannotCompleteDependencies(t *testing.T) {
	root := t.TempDir()
	services := testsupport.Services(root)
	services.Modes.Current = func() mode.ID { return mode.Standard }
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer rt.Close()
	if err := rt.background.load("session"); err != nil {
		t.Fatal(err)
	}
	// Prevent creation of the canonical result directory while state remains writable.
	if err := os.WriteFile(filepath.Join(root, "session", "background-results"), []byte("blocked"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: "task", SessionID: "session", ReadOnly: true, Run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		report := cleanReviewFixture()
		return protocol.BackgroundResult{Review: &report}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	waitBackgroundStatus(t, rt, "task", "failed")
	tasks, _ := rt.BackgroundTasks("session")
	if _, err := rt.background.ReadBackgroundResult(t.Context(), "session", protocol.ResultQuery{ID: "task", Limit: 20}); err == nil || errors.Is(err, protocol.ErrBackgroundResultNotFound) {
		t.Fatalf("commit failure allowed legacy fallback: %v", err)
	}
	if tasks[0].ResultRef != "" || !strings.Contains(tasks[0].Error, "persist background result") {
		t.Fatalf("failed commit reported success: %+v", tasks[0])
	}
}

func TestPendingBackgroundResultCannotFallBackToEarlierText(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	services.Modes.Current = func() mode.ID { return mode.Standard }
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer rt.Close()
	ready := make(chan struct{})
	_, err := rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: "task", SessionID: "session", ReadOnly: true, Run: func(ctx context.Context, _ protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		close(ready)
		<-ctx.Done()
		return protocol.BackgroundResult{}, ctx.Err()
	}})
	if err != nil {
		t.Fatal(err)
	}
	testsupport.Await(t, ready)
	_, err = rt.background.ReadBackgroundResult(t.Context(), "session", protocol.ResultQuery{ID: "task", Limit: 20})
	var pending *protocol.ResultNotReadyError
	if !errors.As(err, &pending) {
		t.Fatalf("active result permitted fallback or became a read failure: %v", err)
	}
}

func TestReceiptPersistenceFailureDoesNotRewriteCommittedOutcome(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	services.Modes.Current = func() mode.ID { return mode.Standard }
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer rt.Close()
	_, err := rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: "task", SessionID: "session", ReadOnly: true, Run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		// Keep the canonical result directory writable, but prevent replacement of
		// the mutable receipt. The execution itself still has a durable result.
		path := services.Sessions.BackgroundStatePath("session")
		if err := os.Remove(path); err != nil {
			return protocol.BackgroundResult{}, err
		}
		if err := os.Mkdir(path, 0700); err != nil {
			return protocol.BackgroundResult{}, err
		}
		return protocol.BackgroundResult{Text: "committed evidence"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	waitBackgroundStatus(t, rt, "task", "completed")
	tasks, _ := rt.BackgroundTasks("session")
	if tasks[0].Delivery != "failed" || tasks[0].ResultRef == "" || !strings.Contains(tasks[0].DeliveryError, "receipt persistence failed") {
		t.Fatalf("receipt failure changed outcome or disappeared: %+v", tasks[0])
	}
	attempt := tasks[0].AttemptID
	rt.background.mu.Lock()
	delete(rt.background.entries, "task")
	rt.background.order = nil
	rt.background.mu.Unlock()
	page, err := rt.background.ReadBackgroundResult(t.Context(), "session", protocol.ResultQuery{ID: "task", AttemptID: attempt, Limit: 100})
	if err != nil || page.Status != "completed" || page.Content != "committed evidence" {
		t.Fatalf("committed outcome changed after receipt eviction: %+v %v", page, err)
	}
}

func TestBackgroundTaskOwnerSurvivesRestartAndGatesListingAndReports(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	services.Modes.Current = func() mode.ID { return mode.Standard }
	services.Sessions.Subagents = func(string) ([]api.SubagentSummary, error) {
		return []api.SubagentSummary{
			{ID: "child", Owner: protocol.RoleIdentity{ID: "a", Revision: "1"}, Prompt: "owner"},
			{ID: "other", Owner: protocol.RoleIdentity{ID: "b", Revision: "2"}, Prompt: "foreign"},
			{ID: "old", Prompt: "legacy"},
		}, nil
	}
	runner := api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil })
	owner := protocol.TaskRoleScope{Role: protocol.RoleIdentity{ID: "a", Revision: "1"}, Mixed: true}
	other := protocol.TaskRoleScope{Role: protocol.RoleIdentity{ID: "b", Revision: "2"}, Mixed: true}
	ctx := protocol.WithTaskRole(t.Context(), owner)
	foreign := protocol.WithTaskRole(t.Context(), other)
	rt := newTestRuntime(runner, services)
	_, err := rt.background.Submit(ctx, protocol.BackgroundWork{ID: "finished", SessionID: "session", GroupID: "g", ReadOnly: true, Run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		return protocol.BackgroundResult{Text: "owned background result"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	waitBackgroundStatus(t, rt, "finished", "completed")
	rows, err := rt.BackgroundTasks("session")
	if err != nil || len(rows) != 1 || rows[0].Owner != owner.Role {
		t.Fatalf("ownership: %#v %v", rows, err)
	}
	rt.Close()
	rt = newTestRuntime(runner, services)
	defer rt.Close()
	page, err := rt.background.ReadBackgroundResult(ctx, "session", protocol.ResultQuery{Ref: rows[0].ResultRef, Limit: 10})
	if err != nil || page.Content != "owned back" {
		t.Fatalf("owner result: %+v %v", page, err)
	}
	for _, q := range []protocol.ResultQuery{{ID: "finished", Limit: 5}, {Ref: rows[0].ResultRef, Limit: 5}} {
		if _, err := rt.background.ReadBackgroundResult(foreign, "session", q); err == nil {
			t.Fatal("foreign background result readable")
		}
	}
	for _, scope := range []protocol.TaskRoleScope{owner, other} {
		want := 1
		if scope == owner {
			want++ // The committed scheduler-only task is also visible to its owner.
		}
		list, err := rt.Subagents(api.SubagentFilter{SessionID: "session", RoleScope: scope, Limit: 5})
		if err != nil || list.Total != want || len(list.Items) != want {
			t.Fatalf("scoped list: %+v %v", list, err)
		}
		for _, item := range list.Items {
			if item.Owner != scope.Role {
				t.Fatalf("foreign task in scoped list: %+v", item)
			}
		}
	}
	b, done, err := rt.background.observation("session")
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	b.mu.Lock()
	defer b.mu.Unlock()
	ids, _ := b.reviewIDsLocked("session", other)
	if len(ids) != 0 {
		t.Fatal("foreign automatic completion")
	}
	if got := b.reviewLocked("session", "g", []string{"finished"}, other); len(got.GroupTasks) != 0 || len(got.Results) != 0 {
		t.Fatal("foreign completion inventory")
	}
}

func TestWorkerResultReaderKeepsAdmissionScope(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	services.Modes.Current = func() mode.ID { return mode.Standard }
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer rt.Close()
	owner := protocol.TaskRoleScope{Role: protocol.RoleIdentity{ID: "editor", Revision: "one"}, Mixed: true}
	other := protocol.TaskRoleScope{Role: protocol.RoleIdentity{ID: "reviewer"}, Mixed: true}

	for _, seed := range []struct {
		id    string
		scope protocol.TaskRoleScope
	}{{"own", owner}, {"foreign", other}, {"legacy", protocol.TaskRoleScope{}}} {
		_, err := rt.background.Submit(protocol.WithTaskRole(t.Context(), seed.scope), protocol.BackgroundWork{
			ID: seed.id, SessionID: "session", ReadOnly: true,
			Run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
				return protocol.BackgroundResult{Text: "saved"}, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		waitBackgroundStatus(t, rt, seed.id, "completed")
	}
	_, err := rt.background.Submit(protocol.WithTaskRole(t.Context(), owner), protocol.BackgroundWork{
		ID: "worker", SessionID: "session", ReadOnly: true,
		Run: func(ctx context.Context, _ protocol.BackgroundHost) (protocol.BackgroundResult, error) {
			if got := protocol.TaskRoleFromContext(ctx); got != owner {
				t.Errorf("worker scope = %+v, want %+v", got, owner)
			}
			reader, ok := protocol.BackgroundResultReaderFromContext(ctx)
			if !ok {
				t.Error("missing result reader")
				return protocol.BackgroundResult{}, nil
			}
			if _, exposesScheduler := reader.(interface{ Close() }); exposesScheduler {
				t.Error("result reader exposes scheduler shutdown")
			}
			for _, tc := range []struct {
				session, id string
				ctx         context.Context
				allowed     bool
			}{
				{"session", "own", ctx, true},
				{"session", "own", context.Background(), true},
				{"session", "foreign", context.Background(), false},
				{"session", "legacy", context.Background(), false},
				{"session", "own", protocol.WithTaskRole(ctx, other), false},
				{"another-session", "missing", ctx, false},
			} {
				page, err := reader.ReadBackgroundResult(tc.ctx, tc.session, protocol.ResultQuery{ID: tc.id, Limit: 20})
				if tc.allowed {
					if err != nil || page.Content != "saved" {
						t.Errorf("read %s: %+v, %v", tc.id, page, err)
					}
				} else if err == nil || errors.Is(err, protocol.ErrBackgroundResultNotFound) {
					t.Errorf("expected access denial for %s/%s, got %v", tc.session, tc.id, err)
				}
			}
			return protocol.BackgroundResult{}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	waitBackgroundStatus(t, rt, "worker", "completed")
}
