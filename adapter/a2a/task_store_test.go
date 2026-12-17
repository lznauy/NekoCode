package a2aapi

import (
	"context"
	"encoding/base64"
	"errors"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
)

func TestRetainedTaskStoreEvictsOldestTerminalTask(t *testing.T) {
	store := newRetainedTaskStore(2, func(context.Context) (string, error) { return "test-user", nil })
	ctx := context.Background()
	for _, id := range []a2a.TaskID{"task_1", "task_2"} {
		if _, err := store.Create(ctx, storedTaskForTest(id, a2a.TaskStateCompleted)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.Create(ctx, storedTaskForTest("task_3", a2a.TaskStateSubmitted)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(ctx, "task_1"); !errors.Is(err, a2a.ErrTaskNotFound) {
		t.Fatalf("oldest task error = %v, want task not found", err)
	}
	for _, id := range []a2a.TaskID{"task_2", "task_3"} {
		if _, err := store.Get(ctx, id); err != nil {
			t.Fatalf("retained task %s: %v", id, err)
		}
	}
}

func TestRetainedTaskStoreDoesNotEvictActiveTask(t *testing.T) {
	store := newRetainedTaskStore(1, func(context.Context) (string, error) { return "test-user", nil })
	ctx := context.Background()
	if _, err := store.Create(ctx, storedTaskForTest("active", a2a.TaskStateWorking)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create(ctx, storedTaskForTest("next", a2a.TaskStateSubmitted)); !errors.Is(err, a2a.ErrServerError) {
		t.Fatalf("create error = %v, want server error", err)
	}
}

func TestRetainedTaskStoreCreateDoesNotEvictWhenBudgetCannotBeSatisfied(t *testing.T) {
	auth := func(context.Context) (string, error) { return "test-user", nil }
	store := newRetainedTaskStoreWithBudget(10, maxRetainedStoreBytes, auth)
	ctx := context.Background()
	terminal := storedTaskForTest("terminal", a2a.TaskStateCompleted)
	active := storedTaskForTest("active", a2a.TaskStateWorking)
	if _, err := store.Create(ctx, terminal); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create(ctx, active); err != nil {
		t.Fatal(err)
	}
	incoming := storedTaskForTest("incoming", a2a.TaskStateSubmitted)
	incomingSize, err := boundRetainedTask(incoming)
	if err != nil {
		t.Fatal(err)
	}
	store.maxBytes = store.tasks["active"].size + incomingSize - 1
	if _, err := store.Create(ctx, incoming); !errors.Is(err, a2a.ErrServerError) {
		t.Fatalf("create error = %v, want server error", err)
	}
	if _, err := store.Get(ctx, "terminal"); err != nil {
		t.Fatalf("failed create evicted terminal task: %v", err)
	}
}

func TestRetainedTaskListPropagatesReadFailureAndCancellation(t *testing.T) {
	readFailure := errors.New("identity lookup unavailable")
	calls := 0
	store := newRetainedTaskStore(2, func(context.Context) (string, error) {
		calls++
		if calls == 2 {
			return "", readFailure
		}
		return "owner", nil
	})
	if _, err := store.Create(t.Context(), storedTaskForTest("task", a2a.TaskStateCompleted)); err != nil {
		t.Fatal(err)
	}
	calls = 0
	if page, err := store.List(t.Context(), &a2a.ListTasksRequest{}); !errors.Is(err, readFailure) || page != nil {
		t.Errorf("list with failed identity lookup = %v, %v", page, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if page, err := store.List(ctx, &a2a.ListTasksRequest{}); !errors.Is(err, context.Canceled) || page != nil {
		t.Errorf("canceled list = %v, %v", page, err)
	}
}

func TestRetainedTaskStoreListReportsRequestedPageSize(t *testing.T) {
	store := newRetainedTaskStore(10, func(context.Context) (string, error) { return "test-user", nil })
	ctx := context.Background()
	if _, err := store.Create(ctx, storedTaskForTest("task_1", a2a.TaskStateCompleted)); err != nil {
		t.Fatal(err)
	}
	response, err := store.List(ctx, &a2a.ListTasksRequest{PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	if response.PageSize != 10 || len(response.Tasks) != 1 {
		t.Fatalf("page size = %d, task count = %d", response.PageSize, len(response.Tasks))
	}
}

func TestBoundRetainedTaskTrimsHistory(t *testing.T) {
	task := storedTaskForTest("task", a2a.TaskStateCompleted)
	for range maxTaskHistoryEntries + 1 {
		task.History = append(task.History, a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hello")))
	}
	if _, err := boundRetainedTask(task); err != nil {
		t.Fatal(err)
	}
	if len(task.History) != maxTaskHistoryEntries {
		t.Fatalf("history length = %d", len(task.History))
	}
}

func TestBoundRetainedTaskRejectsOversizedSingleRecord(t *testing.T) {
	task := storedTaskForTest("task", a2a.TaskStateCompleted)
	task.Metadata = map[string]any{"payload": make([]byte, maxRetainedTaskBytes)}
	if _, err := boundRetainedTask(task); !errors.Is(err, a2a.ErrInvalidParams) {
		t.Fatalf("error = %v, want invalid params", err)
	}
}

func TestRetainedTaskStoreEnforcesGlobalByteBudget(t *testing.T) {
	auth := func(context.Context) (string, error) { return "test-user", nil }
	first := storedTaskForTest("task_1", a2a.TaskStateCompleted)
	first.Metadata = map[string]any{"payload": "some retained data"}
	size, err := boundRetainedTask(first)
	if err != nil {
		t.Fatal(err)
	}
	store := newRetainedTaskStoreWithBudget(10, size*2, auth)
	ctx := context.Background()
	if _, err := store.Create(ctx, first); err != nil {
		t.Fatal(err)
	}
	for _, id := range []a2a.TaskID{"task_2", "task_3"} {
		task := storedTaskForTest(id, a2a.TaskStateCompleted)
		task.Metadata = map[string]any{"payload": "some retained data"}
		if _, err := store.Create(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.Get(ctx, "task_1"); !errors.Is(err, a2a.ErrTaskNotFound) {
		t.Fatalf("oldest task error = %v, want task not found", err)
	}
	if store.totalBytes > store.maxBytes {
		t.Fatalf("retained bytes = %d, budget = %d", store.totalBytes, store.maxBytes)
	}
}

func TestRetainedTaskStoreUpdateEvictsOnlyAfterSuccessfulUpdate(t *testing.T) {
	auth := func(context.Context) (string, error) { return "test-user", nil }
	store := newRetainedTaskStoreWithBudget(10, maxRetainedStoreBytes, auth)
	ctx := context.Background()
	terminal := storedTaskForTest("terminal", a2a.TaskStateCompleted)
	active := storedTaskForTest("active", a2a.TaskStateWorking)
	if _, err := store.Create(ctx, terminal); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create(ctx, active); err != nil {
		t.Fatal(err)
	}
	updated := storedTaskForTest("active", a2a.TaskStateWorking)
	updated.Metadata = map[string]any{"payload": "larger retained data"}
	updatedSize, err := boundRetainedTask(updated)
	if err != nil {
		t.Fatal(err)
	}
	store.maxBytes = store.totalBytes - store.tasks["terminal"].size - store.tasks["active"].size + updatedSize

	if _, err := store.Update(ctx, &taskstore.UpdateRequest{Task: updated, PrevVersion: 99}); !errors.Is(err, taskstore.ErrConcurrentModification) {
		t.Fatalf("stale update error = %v, want concurrent modification", err)
	}
	if _, err := store.Get(ctx, "terminal"); err != nil {
		t.Fatalf("failed update evicted terminal task: %v", err)
	}
	if _, err := store.Update(ctx, &taskstore.UpdateRequest{Task: updated, PrevVersion: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(ctx, "terminal"); !errors.Is(err, a2a.ErrTaskNotFound) {
		t.Fatalf("successful update did not evict terminal task: %v", err)
	}
	if store.totalBytes > store.maxBytes {
		t.Fatalf("retained bytes = %d, budget = %d", store.totalBytes, store.maxBytes)
	}
}

func storedTaskForTest(id a2a.TaskID, state a2a.TaskState) *a2a.Task {
	return &a2a.Task{ID: id, ContextID: "context_1", Status: a2a.TaskStatus{State: state}}
}

var _ taskstore.Store = (*retainedTaskStore)(nil)

func TestPageCursorSurvivesTaskUpdate(t *testing.T) {
	ctx := context.Background()
	store := newRetainedTaskStore(10, func(context.Context) (string, error) { return "owner", nil })
	for _, id := range []a2a.TaskID{"task_1", "task_2"} {
		if _, err := store.Create(ctx, storedTaskForTest(id, a2a.TaskStateWorking)); err != nil {
			t.Fatal(err)
		}
	}
	first, err := store.List(ctx, &a2a.ListTasksRequest{PageSize: 1})
	if err != nil {
		t.Fatal(err)
	}
	if first.NextPageToken == "" {
		t.Fatal("test has no next page")
	}
	cursorID := first.Tasks[0].ID
	current, err := store.Get(ctx, cursorID)
	if err != nil {
		t.Fatal(err)
	}
	current.Task.Metadata = map[string]any{"delta": "new output"}
	if _, err := store.Update(ctx, &taskstore.UpdateRequest{Task: current.Task, PrevVersion: current.Version}); err != nil {
		t.Fatal(err)
	}
	next, err := store.List(ctx, &a2a.ListTasksRequest{PageSize: 1, PageToken: first.NextPageToken})
	if err != nil {
		t.Fatalf("valid next page token invalidated by normal task update: %v", err)
	}
	if len(next.Tasks) != 1 || next.Tasks[0].ID == cursorID {
		t.Fatalf("wrong next page: %#v", next)
	}
}

func TestRetainedTaskStoreKeepsCallerHistory(t *testing.T) {
	store := newRetainedTaskStore(4, func(context.Context) (string, error) { return "owner", nil })
	task := storedTaskForTest("long", a2a.TaskStateWorking)
	for range maxTaskHistoryEntries + 2 {
		task.History = append(task.History, a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("note")))
	}
	update := *task
	version, err := store.Create(t.Context(), task)
	if err != nil {
		t.Fatal(err)
	}
	if len(task.History) != maxTaskHistoryEntries+2 {
		t.Error("create modified caller history")
	}
	if _, err := store.Update(t.Context(), &taskstore.UpdateRequest{Task: &update, PrevVersion: version + 1}); !errors.Is(err, taskstore.ErrConcurrentModification) {
		t.Fatal(err)
	}
	if len(update.History) != maxTaskHistoryEntries+2 {
		t.Error("rejected update modified caller history")
	}
	stored, err := store.Get(t.Context(), task.ID)
	if err != nil || len(stored.Task.History) != maxTaskHistoryEntries {
		t.Fatalf("retained history: %v, %v", stored, err)
	}
}

func TestRetainedTaskListRejectsIncompleteCursor(t *testing.T) {
	store := newRetainedTaskStore(4, func(context.Context) (string, error) { return "owner", nil })
	valid := base64.RawURLEncoding.EncodeToString([]byte(`{"updated":12,"taskId":"task"}`))
	for _, token := range []string{" ", "\t", valid[:4] + "\r\n" + valid[4:]} {
		if _, err := store.List(t.Context(), &a2a.ListTasksRequest{PageToken: token}); !errors.Is(err, a2a.ErrInvalidRequest) {
			t.Errorf("accepted whitespace in cursor %q: %v", token, err)
		}
	}
	for _, jsonToken := range []string{"null", "{}", `{"taskId":"task"}`, `{"updated":12}`} {
		token := base64.RawURLEncoding.EncodeToString([]byte(jsonToken))
		if _, err := store.List(t.Context(), &a2a.ListTasksRequest{PageToken: token}); !errors.Is(err, a2a.ErrInvalidRequest) {
			t.Errorf("accepted %s: %v", jsonToken, err)
		}
	}
}

func TestRetainedTaskStoreRejectsEmptyID(t *testing.T) {
	store := newRetainedTaskStore(1, func(context.Context) (string, error) { return "user", nil })
	task := storedTaskForTest("", a2a.TaskStateCompleted)
	if _, err := store.Create(context.Background(), task); !errors.Is(err, a2a.ErrInvalidParams) {
		t.Errorf("create error = %v", err)
	}
	if _, err := store.Update(context.Background(), &taskstore.UpdateRequest{Task: task}); !errors.Is(err, a2a.ErrInvalidParams) {
		t.Errorf("update error = %v", err)
	}
	if len(store.tasks) != 0 {
		t.Fatal("invalid task retained")
	}
}

func TestCancelledTaskWritesPreserveRetainedState(t *testing.T) {
	for _, op := range []string{"update", "create"} {
		t.Run(op, func(t *testing.T) {
			store := newRetainedTaskStore(1, func(context.Context) (string, error) { return "user", nil })
			original := storedTaskForTest("keep", a2a.TaskStateCompleted)
			version, err := store.Create(t.Context(), original)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if op == "create" {
				_, err = store.Create(ctx, storedTaskForTest("new", a2a.TaskStateSubmitted))
			} else {
				_, err = store.Update(ctx, &taskstore.UpdateRequest{Task: storedTaskForTest("keep", a2a.TaskStateWorking), PrevVersion: version})
			}
			if !errors.Is(err, context.Canceled) {
				t.Errorf("canceled write returned %v", err)
			}
			got, err := store.Get(t.Context(), "keep")
			if err != nil || got.Version != version || got.Task.Status.State != a2a.TaskStateCompleted {
				t.Fatalf("original task after cancellation = %v, %v", got, err)
			}
		})
	}
}
