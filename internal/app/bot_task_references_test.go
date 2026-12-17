package app

import (
	"context"
	"errors"
	"testing"

	"nekocode/protocol"
	"nekocode/session"
	"nekocode/tools/catalog"
	"nekocode/tools/taskbridge"
)

func newTaskReferenceBot(t *testing.T) *Bot {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{})
	t.Cleanup(func() { _ = box.Close() })
	return &Bot{toolbox: box, sessions: sessionState{store: session.New(t.TempDir())}}
}

func TestTaskReferencesUseCurrentParentAndOwnerAttempts(t *testing.T) {
	b := newTaskReferenceBot(t)
	parent := b.sessions.store.CurrentID()
	attempt := "old-attempt"
	beforeAttempt := false
	b.WireTaskLister(func(ctx context.Context, filter taskbridge.TaskListFilter) (taskbridge.TaskPage, error) {
		if filter.SessionID != parent || !filter.PrioritizeActive || filter.Limit != 16 || filter.Offset != 0 {
			t.Fatalf("unbounded or unscoped read: %+v", filter)
		}
		status := "running"
		if beforeAttempt {
			status = "queued"
		}
		return taskbridge.TaskPage{SessionID: parent, Total: 1000, Items: []taskbridge.TaskSummary{{ID: "task", Status: status, BeforeAttempt: beforeAttempt, LatestAttempt: &taskbridge.TaskAttemptSummary{ID: attempt, Seq: 2}}}}, nil
	})
	for _, id := range []string{"old-attempt", "resumed-attempt"} {
		attempt = id
		refs := b.taskReferences(t.Context(), parent)
		if refs.Unavailable || refs.Total != 1000 || len(refs.Items) != 1 || refs.Items[0].AttemptID != id {
			t.Fatalf("wrong owner projection: %+v", refs)
		}
	}
	beforeAttempt = true
	if refs := b.taskReferences(t.Context(), parent); len(refs.Items) != 1 || refs.Items[0].AttemptID != "" || refs.Items[0].AttemptSeq != 0 {
		t.Fatalf("previous attempt presented as current: %+v", refs)
	}
	b.WireTaskLister(func(context.Context, taskbridge.TaskListFilter) (taskbridge.TaskPage, error) {
		return taskbridge.TaskPage{SessionID: "different-parent", Items: []taskbridge.TaskSummary{{ID: "private-task"}}}, nil
	})
	refs := b.taskReferences(t.Context(), parent)
	if !refs.Unavailable || len(refs.Items) != 0 {
		t.Fatal("cross-session task leaked")
	}
	b.WireTaskLister(func(context.Context, taskbridge.TaskListFilter) (taskbridge.TaskPage, error) {
		return taskbridge.TaskPage{}, errors.New("sensitive store error")
	})
	refs = b.taskReferences(t.Context(), parent)
	if !refs.Unavailable || len(refs.Items) != 0 {
		t.Fatal("read failure invented task state")
	}
}

func TestReviewTaskReferencesStayWithNotifyingGroup(t *testing.T) {
	b := newTaskReferenceBot(t)
	parent := b.sessions.store.CurrentID()
	var filters []string
	b.WireTaskLister(func(_ context.Context, f taskbridge.TaskListFilter) (taskbridge.TaskPage, error) {
		filters = append(filters, f.GroupID)
		return taskbridge.TaskPage{SessionID: parent, Total: 1, Items: []taskbridge.TaskSummary{{ID: "task", GroupID: "A"}}}, nil
	})
	review := func(group string) context.Context {
		return protocol.WithCoordination(t.Context(), protocol.Coordination{GroupID: group, Notification: true})
	}
	if refs := b.taskReferences(review("A"), parent); refs.GroupID != "A" || len(refs.Items) != 1 {
		t.Fatal(refs)
	}
	if refs := b.taskReferences(review("B"), parent); !refs.Unavailable || len(refs.Items) != 0 {
		t.Fatal(refs)
	}
	if refs := b.taskReferences(review(""), parent); len(refs.Items) != 0 {
		t.Fatal(refs)
	}
	if refs := b.taskReferences(t.Context(), parent); refs.GroupID != "" || len(refs.Items) != 1 {
		t.Fatal(refs)
	}
	if len(filters) != 3 || filters[0] != "A" || filters[1] != "B" || filters[2] != "" {
		t.Fatal(filters)
	}
}

func TestQueuedReferenceIgnoresHistoricalAttemptWithoutFlag(t *testing.T) {
	b := newTaskReferenceBot(t)
	id := b.sessions.store.CurrentID()
	b.WireTaskLister(func(context.Context, taskbridge.TaskListFilter) (taskbridge.TaskPage, error) {
		return taskbridge.TaskPage{SessionID: id, Total: 1, Items: []taskbridge.TaskSummary{{ID: "task", Status: "waiting_dependencies", LatestAttempt: &taskbridge.TaskAttemptSummary{ID: "old", Seq: 3}}}}, nil
	})
	refs := b.taskReferences(t.Context(), id)
	if len(refs.Items) != 1 || refs.Items[0].AttemptID != "" || refs.Items[0].AttemptSeq != 0 {
		t.Fatalf("stale attempt: %+v", refs)
	}
}

func TestTaskReferencesUseOnlyTheRegisteredList(t *testing.T) {
	b := newTaskReferenceBot(t)
	id := b.sessions.store.CurrentID()
	b.WireTaskLister(func(context.Context, taskbridge.TaskListFilter) (taskbridge.TaskPage, error) {
		t.Fatal("reference used a retired task list")
		return taskbridge.TaskPage{}, nil
	})
	b.toolbox.WireTaskLister(func(context.Context, taskbridge.TaskListFilter) (taskbridge.TaskPage, error) {
		return taskbridge.TaskPage{SessionID: id, Total: 8}, nil
	})
	if refs := b.taskReferences(t.Context(), id); refs.Total != 8 {
		t.Fatalf("references missed newly bound provider: %+v", refs)
	}
	b.toolbox.Registry.Unregister("task_list")
	if refs := b.taskReferences(t.Context(), id); refs.SessionID != "" {
		t.Fatalf("references survived missing tool: %+v", refs)
	}
	other := newTaskReferenceBot(t)
	replacement, err := other.toolbox.Registry.Get("task_list")
	if err != nil {
		t.Fatal(err)
	}
	b.RegisterExtraTools(replacement)
	if refs := b.taskReferences(t.Context(), id); refs.SessionID != "" {
		t.Fatalf("host replacement inherited the builtin source: %+v", refs)
	}
}
