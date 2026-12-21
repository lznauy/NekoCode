package todo

import (
	"fmt"
	"strings"
	"testing"

	"nekocode/agent/contextmgr"
	"nekocode/protocol"
)

func TestPlanProgress(t *testing.T) {
	for _, sequential := range []bool{true, false} {
		t.Run(fmt.Sprint(sequential), func(t *testing.T) {
			m := contextmgr.New(contextmgr.Config{})
			tool := &UpdateTool{}
			saves := 0
			tool.SetApplyFn(func(u protocol.TodoUpdate) (protocol.TodoPlan, error) {
				return m.ApplyTodos(u, func() error { saves++; return nil })
			})
			create := &CreateTool{tool}
			titles := []any{}
			for i := 1; i <= 8; i++ {
				titles = append(titles, fmt.Sprintf("Check %d", i))
			}
			out, err := create.Execute(t.Context(), map[string]any{"titles": titles, "sequential": sequential})
			if err != nil || strings.Count(out.Text, "· pending") != 8 {
				t.Fatalf("create: %q %v", out.Text, err)
			}
			restored := contextmgr.New(contextmgr.Config{})
			restored.Restore(m.Snapshot())
			m = restored
			update := func(steps ...int) (string, error) {
				var rows []any
				for _, step := range steps {
					rows = append(rows, map[string]any{"step": step, "status": "completed", "result": "checked"})
				}
				out, err := tool.Execute(t.Context(), map[string]any{"updates": rows})
				return out.Text, err
			}
			if sequential {
				for _, steps := range [][]int{{1, 2, 4}, {2}, {1, 1}} {
					if _, err := update(steps...); err == nil || saves != 1 || protocol.CountCompleted(m.Todos()) != 0 {
						t.Fatal("invalid update committed", steps, err)
					}
				}
				if _, err := create.Execute(t.Context(), map[string]any{"titles": []any{"extra"}, "sequential": false}); err == nil {
					t.Fatal("changed plan ordering")
				}
				for i := 1; i <= 8; i++ {
					text, err := update(i)
					if err != nil || strings.Count(text, "\n") != 1 || !strings.Contains(text, fmt.Sprintf("%d/8 completed", i)) {
						t.Fatalf("step %d: %q %v", i, text, err)
					}
				}
				if saves != 9 {
					t.Fatal("expected one create and eight separate updates", saves)
				}
			} else {
				if _, err := update(1, 42); err == nil || saves != 1 {
					t.Fatal("partial batch applied")
				}
				out, err := update(2, 1)
				if err != nil || !strings.Contains(out, "2/8 completed, open: 3, 4, 5, 6, 7, 8") || strings.Count(out, "\n") != 2 {
					t.Fatal(out, err)
				}
			}
			if _, err := create.Execute(t.Context(), map[string]any{"titles": []any{"Append"}, "sequential": sequential}); err != nil || m.Todos()[8].Step != 9 {
				t.Fatal("append", err)
			}
			reopened, err := tool.Execute(t.Context(), map[string]any{"plan_id": m.ActiveTodoPlanID()})
			if err != nil || strings.Count(reopened.Text, "\n") != 9 {
				t.Fatal("reopen", err)
			}
		})
	}
}

func TestPlanRecordsStartsAndHandoffs(t *testing.T) {
	for _, sequential := range []bool{true, false} {
		t.Run(fmt.Sprint(sequential), func(t *testing.T) {
			manager := contextmgr.New(contextmgr.Config{})
			tool := &UpdateTool{}
			tool.SetApplyFn(func(u protocol.TodoUpdate) (protocol.TodoPlan, error) { return manager.ApplyTodos(u, nil) })
			create := &CreateTool{tool}
			out, err := create.Execute(t.Context(), map[string]any{"titles": []any{"inspect", "verify"}, "sequential": sequential})
			if err != nil || !strings.Contains(out.Text, "status=in_progress") {
				t.Fatalf("create: %v, %s", err, out.Text)
			}
			start := func(step int) any { return map[string]any{"step": step, "status": "in_progress"} }
			done := func(step int) any { return map[string]any{"step": step, "status": "completed", "result": "verified"} }
			update := func(rows ...any) {
				t.Helper()
				if _, err := tool.Execute(t.Context(), map[string]any{"updates": rows}); err != nil {
					t.Fatal(err)
				}
			}
			if sequential {
				update(start(1))
				update(done(1), start(2))
				steps := manager.Todos()
				if steps[0].Status != "completed" || steps[1].Status != "in_progress" {
					t.Fatal(steps)
				}
				update(done(2))
			} else {
				update(start(1), start(2))
				for _, item := range manager.Todos() {
					if item.Status != "in_progress" {
						t.Fatal(item)
					}
				}
				update(done(1), done(2))
			}
			if protocol.CountCompleted(manager.Todos()) != 2 {
				t.Fatal(manager.Todos())
			}
		})
	}
}

func TestMalformedTodoCalls(t *testing.T) {
	tool := &UpdateTool{}
	tool.SetApplyFn(func(protocol.TodoUpdate) (protocol.TodoPlan, error) {
		t.Fatal("invalid call reached store")
		return protocol.TodoPlan{}, nil
	})
	for _, args := range []map[string]any{nil, {"todos": []any{}}, {"updates": []any{}}, {"updates": []any{map[string]any{"step": 1}}}, {"updates": []any{map[string]any{"step": 1.5, "status": "completed"}}}, {"updates": []any{map[string]any{"step": 1, "id": "other"}}}} {
		if _, err := tool.Execute(t.Context(), args); err == nil {
			t.Fatal(args)
		}
	}
	create := &CreateTool{tool}
	for _, args := range []map[string]any{{"titles": []any{"a"}}, {"titles": []any{}, "sequential": true}, {"titles": []any{" "}, "sequential": true}} {
		if _, err := create.Execute(t.Context(), args); err == nil {
			t.Fatal(args)
		}
	}
}

func TestSequentialBatchCanStartNextStep(t *testing.T) {
	m := contextmgr.New(contextmgr.Config{})
	m.SelectTodoGroup("ordered")
	tool := &UpdateTool{}
	tool.SetApplyFn(func(u protocol.TodoUpdate) (protocol.TodoPlan, error) {
		return m.ApplyTodos(u, nil)
	})
	create := &CreateTool{tool}
	if _, err := create.Execute(t.Context(), map[string]any{"titles": []any{"inspect", "merge", "verify"}, "sequential": true}); err != nil {
		t.Fatal(err)
	}
	var sequential bool
	for _, msg := range m.BuildRequest(contextmgr.ModelRequest{}) {
		sequential = sequential || strings.Contains(msg.Content, "Complete consecutive steps in order")
	}
	if !sequential {
		t.Fatal("request must describe ordered batches")
	}
	_, err := tool.Execute(t.Context(), map[string]any{"updates": []any{
		map[string]any{"step": 1, "status": "completed", "result": "inspected"},
		map[string]any{"step": 2, "status": "completed", "result": "merged"},
		map[string]any{"step": 3, "status": "in_progress"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if items := m.Todos(); len(items) != 3 || protocol.CountCompleted(items) != 2 || items[2].Status != "in_progress" {
		t.Fatalf("unexpected plan: %+v", items)
	}
}
