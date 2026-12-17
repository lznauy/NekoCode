package foreground

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"testing"
	"time"

	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/testsupport"
)

func TestAllTasksPaginationAndDeletedProjection(t *testing.T) {
	deleted := false
	services := testsupport.Services(t.TempDir())
	services.Sessions.CurrentSessionID = func() string { return "two" }
	services.Sessions.ListSessions = func() []api.SessionMeta { return []api.SessionMeta{{ID: "two"}, {ID: "one"}} }
	services.Sessions.Subagents = func(parent string) ([]api.SubagentSummary, error) {
		items := []api.SubagentSummary{}
		for i := range 3 {
			if deleted && parent == "one" && i == 0 {
				continue
			}
			items = append(items, api.SubagentSummary{ID: fmt.Sprintf("%s-%d", parent, i), SessionID: parent, CreatedAt: time.Unix(int64(i), 0)})
		}
		return items, nil
	}
	services.Sessions.DeleteSubagent = func(parent, id string) error {
		if parent != "one" || id != "one-0" {
			return fmt.Errorf("wrong identity")
		}
		deleted = true
		return nil
	}
	services.Sessions.SubagentDeleted = func(parent, id string) bool { return deleted && parent == "one" && id == "one-0" }
	rt := New(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer testutil.Cleanup(t, rt.Close)
	if _, err := rt.Subagents(api.SubagentFilter{AllSessions: true, GroupID: "plan", Limit: 2}); err == nil {
		t.Fatal("group filter cannot span parent sessions")
	}
	focused, err := rt.Subagents(api.SubagentFilter{AllSessions: true, AttentionOnly: true, DetailTaskID: "two-1", DetailSessionID: "two", Limit: 1})
	if err != nil || focused.Total != 0 || focused.ResolvedDetail == nil || focused.ResolvedDetail.ID != "two-1" {
		t.Fatalf("resolved task across sessions: %+v %v", focused, err)
	}
	first, err := rt.Subagents(api.SubagentFilter{AllSessions: true, Limit: 2})
	if err != nil || first.Total != 6 || len(first.Items) != 2 || first.Items[0].SessionID != "one" || !first.HasMore {
		t.Fatalf("%+v %v", first, err)
	}
	next, err := rt.Subagents(api.SubagentFilter{AllSessions: true, Offset: 2, Limit: 2})
	if err != nil || next.Items[0].ID != "one-2" || next.Items[1].ID != "two-0" {
		t.Fatalf("%+v %v", next, err)
	}
	rt.publishStepForSession("old-run", protocol.StepEvent{Action: protocol.StepActionSubAgentStart, SubAgentID: "one-0", SubAgentStatus: "running"}, "one")
	rt.publishStepForSession("old-run", protocol.StepEvent{Action: protocol.StepActionSubAgentEnd, SubAgentID: "one-0", SubAgentStatus: "completed"}, "one")
	if err := rt.DeleteSubagent(t.Context(), "one", "one-0"); err != nil {
		t.Fatal(err)
	}
	page, err := rt.Subagents(api.SubagentFilter{SessionID: "one", Limit: 10})
	if err != nil || page.Total != 2 {
		t.Fatalf("deleted task resurrected: %+v %v", page, err)
	}
}

// A session-scoped menu may hold admission while it waits for input. Both
// task operations must honor their request deadline while that session is pinned.
func TestTaskMutationsRespectDeadlineWaitingForAdmission(t *testing.T) {
	rt := New(&testBot{}, testsupport.Services(t.TempDir()))
	defer testutil.Cleanup(t, rt.Close)
	rt.mutationMu.Lock()
	defer rt.mutationMu.Unlock()
	for name, operation := range map[string]func(context.Context) error{
		"delete": func(ctx context.Context) error { return rt.DeleteSubagent(ctx, "session", "task") },
		"resume": func(ctx context.Context) error { return rt.ResumeBackgroundDemand(ctx, "session", "demand") },
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- operation(ctx) }()
			select {
			case err := <-done:
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("waiting for admission returned %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("operation still waiting for admission after its deadline")
			}
		})
	}
}

func TestAllTasksUsesOneSnapshotPerSession(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	services.Sessions.CurrentSessionID = func() string { return "later" }
	services.Sessions.ListSessions = func() []api.SessionMeta { return []api.SessionMeta{{ID: "later"}, {ID: "first"}} }
	calls := make(map[string]int)
	services.Sessions.Subagents = func(parent string) ([]api.SubagentSummary, error) {
		calls[parent]++
		if parent == "later" {
			return []api.SubagentSummary{{ID: "next", SessionID: parent}}, nil
		}
		// The next storage read can legitimately see a deletion. Combining pages
		// from those two snapshots would drop a task at the 1000-row boundary.
		n := 1001
		if calls[parent] > 1 {
			n--
		}
		items := make([]api.SubagentSummary, n)
		for i := range items {
			items[i] = api.SubagentSummary{ID: fmt.Sprintf("task-%04d", i), SessionID: parent}
		}
		return items, nil
	}
	rt := New(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer testutil.Cleanup(t, rt.Close)
	page, err := rt.Subagents(api.SubagentFilter{AllSessions: true, Offset: 1000, Limit: 2})
	if err != nil || page.Total != 1002 || len(page.Items) != 2 || page.Items[0].ID != "task-1000" || page.Items[1].ID != "next" || page.HasMore || calls["first"] != 1 {
		t.Fatalf("page=%+v, reads=%v, err=%v", page, calls, err)
	}
}

func TestExpiredTaskOffsetsReportCurrentCount(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	services.Sessions.CurrentSessionID = func() string { return "parent" }
	services.Sessions.ListSessions = func() []api.SessionMeta { return []api.SessionMeta{{ID: "parent"}} }
	services.Sessions.Subagents = func(string) ([]api.SubagentSummary, error) {
		return []api.SubagentSummary{{ID: "remaining", SessionID: "parent"}}, nil
	}
	rt := New(&testBot{}, services)
	defer testutil.Cleanup(t, rt.Close)
	for _, all := range []bool{false, true} {
		page, err := rt.Subagents(api.SubagentFilter{SessionID: "parent", AllSessions: all, Offset: math.MaxInt, Limit: 50})
		if !errors.Is(err, api.ErrTaskPagePastEnd) || page.Total != 1 || page.NextOffset != 1 || len(page.Items) != 0 || page.HasMore {
			t.Errorf("all=%t returned %+v, %v", all, page, err)
		}
	}
}

func TestAllTasksHonorsPriorityWithinSession(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	services.Sessions.CurrentSessionID = func() string { return "z" }
	services.Sessions.ListSessions = func() []api.SessionMeta { return []api.SessionMeta{{ID: "z"}, {ID: "a"}} }
	services.Sessions.Subagents = func(parent string) ([]api.SubagentSummary, error) {
		return []api.SubagentSummary{{ID: "done", SessionID: parent, Status: "completed"}, {ID: "running", SessionID: parent, Status: "running"}}, nil
	}
	rt := New(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer testutil.Cleanup(t, rt.Close)
	page, err := rt.Subagents(api.SubagentFilter{AllSessions: true, PrioritizeActive: true, Limit: 1})
	if err != nil || page.Total != 4 || len(page.Items) != 1 || page.Items[0].ID != "running" || page.Items[0].SessionID != "a" {
		t.Fatalf("page=%+v, err=%v", page, err)
	}
}

func TestAllTasksIncludesActiveSessionBeforeFirstSave(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	services.Sessions.Subagents = func(parent string) ([]api.SubagentSummary, error) {
		return []api.SubagentSummary{{ID: "child", SessionID: parent}}, nil
	}
	rt := New(&testBot{}, services)
	defer testutil.Cleanup(t, rt.Close)
	page, err := rt.Subagents(api.SubagentFilter{AllSessions: true, Limit: 10})
	if err != nil || page.Total != 1 || len(page.Items) != 1 || page.Items[0].SessionID != rt.CurrentSessionID() {
		t.Fatalf("unsaved active session: %+v, %v", page, err)
	}
}

func TestShellProcessPageBoundsAndErrors(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	failure := errors.New("history unavailable")
	var got [][2]int
	services.Tools.ShellProcessPage = func(session, detail string, offset, limit int) (protocol.ShellProcessPage, error) {
		if session != "parent" || detail != "run" {
			t.Errorf("scope=%s/%s", session, detail)
		}
		got = append(got, [2]int{offset, limit})
		return protocol.ShellProcessPage{}, failure
	}
	rt := New(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer testutil.Cleanup(t, rt.Close)
	for _, bounds := range [][2]int{{-1, 0}, {20, 50}, {10, math.MaxInt}} {
		if _, err := rt.ShellProcessPage("parent", "run", bounds[0], bounds[1]); !errors.Is(err, failure) {
			t.Fatalf("page error=%v", err)
		}
	}
	if !slices.Equal(got, [][2]int{{0, 1}, {20, 50}, {10, 1000}}) {
		t.Errorf("requested pages=%v", got)
	}
}
