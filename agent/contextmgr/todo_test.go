package contextmgr

import (
	"errors"
	"fmt"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"nekocode/protocol"
)

func TestTodoSaveFailureRollsBackOnlyPlanState(t *testing.T) {
	m := New(Config{})
	m.SelectTodoGroup("A")
	first, err := m.ApplyTodos(protocol.TodoUpdate{Items: []protocol.TodoItem{{Content: "work", Status: "pending"}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	before := m.Snapshot()
	failure := errors.New("disk full")
	changed := append([]protocol.TodoItem(nil), first.Items...)
	changed[0].Status = "completed"
	changed[0].Result = "done"
	_, err = m.ApplyTodos(protocol.TodoUpdate{Items: changed}, func() error {
		if !m.Status().TasksDone {
			t.Fatal("persistence did not observe new plan")
		}
		m.Add("user", "independent history fact")
		return failure
	})
	if !errors.Is(err, failure) || !reflect.DeepEqual(before.TodoPlans, m.Snapshot().TodoPlans) || m.Status().TasksDone {
		t.Fatalf("failed plan commit leaked: %v", err)
	}
	if m.Len() != 1 {
		t.Fatal("rollback erased unrelated context")
	}
}
func TestTodoUpdatesSerializeAndCannotEraseEachOther(t *testing.T) {
	m := New(Config{})
	m.SelectTodoGroup("A")
	var wg sync.WaitGroup
	var success atomic.Int32
	for _, content := range []string{"first", "second"} {
		wg.Go(func() {
			_, err := m.ApplyTodos(protocol.TodoUpdate{Items: []protocol.TodoItem{{Content: content, Status: "pending"}}}, nil)
			if err == nil {
				success.Add(1)
			}
		})
	}
	wg.Wait()
	if success.Load() != 1 || len(m.Todos()) != 1 {
		t.Fatal("concurrent replacement lost unfinished work")
	}
}
func TestTodoResumeSelectsSavedPlanWithoutChangingOtherDemand(t *testing.T) {
	m := New(Config{})
	m.SelectTodoGroup("A")
	plan, err := m.ApplyTodos(protocol.TodoUpdate{Items: []protocol.TodoItem{{Content: "A work", Status: "pending"}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	m.SelectTodoGroup("B")
	if m.Status().HasTasks {
		t.Fatal("new demand inherited A")
	}
	resumed, err := m.ApplyTodos(protocol.TodoUpdate{PlanID: "A", SelectOnly: true}, nil)
	if err != nil || !reflect.DeepEqual(resumed, plan) {
		t.Fatalf("saved plan not restored: %+v %v", resumed, err)
	}
	if _, err = m.ApplyTodos(protocol.TodoUpdate{PlanID: "unknown", SelectOnly: true}, nil); err == nil {
		t.Fatal("unknown plan selected")
	}
}

func TestTodoFailedSaveCannotResurrectPlanAfterResetOrRestore(t *testing.T) {
	for _, restore := range []bool{false, true} {
		t.Run(fmt.Sprint(restore), func(t *testing.T) {
			m := New(Config{})
			m.SelectTodoGroup("old")
			entered, release, updated, reset := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
			go func() {
				defer close(updated)
				_, _ = m.ApplyTodos(protocol.TodoUpdate{Items: []protocol.TodoItem{{Content: "old work", Status: "pending"}}}, func() error {
					close(entered)
					<-release
					return errors.New("disk full")
				})
			}()
			<-entered
			go func() {
				defer close(reset)
				if restore {
					m.Restore(ManagerSnapshot{TodoGroup: "new", Todos: []protocol.TodoItem{{Content: "new work", Status: "pending"}}})
				} else {
					m.Reset()
				}
			}()
			// The lifecycle operation must wait for the plan transaction.
			select {
			case <-reset:
				close(release)
				<-updated
				t.Fatal("lifecycle changed during an uncommitted save")
			case <-time.After(20 * time.Millisecond):
			}
			close(release)
			<-updated
			<-reset
			if restore {
				if m.ActiveTodoPlanID() != "new" || m.Todos()[0].Content != "new work" {
					t.Fatal("failed save replaced restored plan")
				}
			} else if m.Status().HasTasks || m.ActiveTodoPlanID() != "" {
				t.Fatal("failed save resurrected reset plan")
			}
		})
	}
}

func TestSequentialPlanRollbackAndBlockedHead(t *testing.T) {
	m := New(Config{})
	m.SelectTodoGroup("first")
	sequential := true
	create := protocol.TodoUpdate{Patch: true, Sequential: &sequential, Items: []protocol.TodoItem{{Content: "one", Status: "pending"}, {Content: "two", Status: "pending"}}}
	if _, err := m.ApplyTodos(create, func() error { return errors.New("save failed") }); err == nil || m.Snapshot().SequentialPlans["first"] {
		t.Fatal("failed creation leaked sequential mode")
	}
	if _, err := m.ApplyTodos(create, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ApplyTodos(protocol.TodoUpdate{Patch: true, Items: []protocol.TodoItem{{Step: 1, Status: "blocked", Reason: "needs input"}}}, nil); err != nil || m.Status().TasksActionable {
		t.Fatalf("queued step after a blocker became actionable: %v", err)
	}
	if _, err := m.ApplyTodos(protocol.TodoUpdate{Patch: true, Items: []protocol.TodoItem{{Step: 2, Status: "completed", Result: "done"}}}, nil); err == nil {
		t.Fatal("completion skipped the blocked step")
	}
	if items := m.Todos(); items[0].Status != "blocked" || items[1].Status != "pending" {
		t.Fatalf("rejected update changed the plan: %+v", items)
	}
	m.SelectTodoGroup("other")
	sequential = false
	if _, err := m.ApplyTodos(create, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ApplyTodos(protocol.TodoUpdate{Patch: true, Items: []protocol.TodoItem{{Step: 2, Status: "completed", Result: "done"}}}, nil); err != nil {
		t.Fatal("ordering leaked across plans", err)
	}
}

func TestTodoPatchPersistenceFailureDoesNotLoseOtherSteps(t *testing.T) {
	m := New(Config{})
	plan, err := m.ApplyTodos(protocol.TodoUpdate{Items: []protocol.TodoItem{{Content: "a", Status: "pending"}, {Content: "b", Status: "pending"}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	update := protocol.TodoUpdate{Patch: true, Items: []protocol.TodoItem{{ID: plan.Items[0].ID, Status: "completed", Result: "verified"}}}
	failure := errors.New("disk full")
	if _, err = m.ApplyTodos(update, func() error { return failure }); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	restored, err := m.ApplyTodos(protocol.TodoUpdate{PlanID: plan.ID, SelectOnly: true}, nil)
	if err != nil || len(restored.Items) != 2 || restored.Items[0].Status != "pending" {
		t.Fatalf("failed patch leaked: %+v, %v", restored, err)
	}
	updated, err := m.ApplyTodos(update, nil)
	if err != nil || len(updated.Items) != 2 || updated.Items[1].ID != plan.Items[1].ID {
		t.Fatalf("patch retry lost work: %+v, %v", updated, err)
	}
}

func TestRestoredTodoWithoutIDRejected(t *testing.T) {
	for _, update := range []protocol.TodoUpdate{{Patch: true, Items: []protocol.TodoItem{{Content: "new", Status: "pending"}}}, {SelectOnly: true}} {
		m := New(Config{})
		m.Restore(ManagerSnapshot{Todos: []protocol.TodoItem{{Content: "old", Status: "pending"}}})
		if _, err := m.ApplyTodos(update, func() error { t.Fatal("persisted incompatible plan"); return nil }); err == nil {
			t.Fatal("accepted saved todo without ID")
		}
	}
}

func TestInvalidTodoUpdateIsAtomic(t *testing.T) {
	for _, tc := range []struct {
		name             string
		patch, duplicate bool
	}{
		{"replace unknown ID", false, false}, {"patch unknown ID", true, false},
		{"replace duplicate", false, true}, {"patch duplicate", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := New(Config{})
			pending := protocol.TodoItem{Content: "inspect", Status: "pending"}
			plan, err := m.ApplyTodos(protocol.TodoUpdate{Items: []protocol.TodoItem{pending}}, nil)
			if err != nil {
				t.Fatal(err)
			}
			original := plan.Items[0]
			// An explicit step takes precedence in patches. Exercise ID lookup alone.
			items := []protocol.TodoItem{{ID: "invented", Content: "inspect", Status: "completed", Result: "checked"}}
			if tc.duplicate {
				completed := original
				completed.Status, completed.Result = "completed", "verified"
				items = []protocol.TodoItem{completed, pending}
			}
			persisted := false
			_, err = m.ApplyTodos(protocol.TodoUpdate{Patch: tc.patch, Items: items}, func() error { persisted = true; return nil })
			if err == nil || persisted {
				t.Fatal("invalid update accepted or persisted")
			}
			restored, err := m.ApplyTodos(protocol.TodoUpdate{PlanID: plan.ID, SelectOnly: true}, nil)
			if err != nil || restored.ID != plan.ID || len(restored.Items) != 1 || restored.Items[0] != original {
				t.Fatalf("invalid update changed plan: %+v %v", restored, err)
			}
		})
	}
}
