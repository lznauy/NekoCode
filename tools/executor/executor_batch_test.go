package executor

import (
	"testing"

	"nekocode/tools"
	"nekocode/tools/core"
)

func TestStandaloneBatchAdmission(t *testing.T) {
	reg := tools.New(fakeTool{name: "first"}, fakeTool{name: "second"})
	reg.RegisterWithOptions(fakeTool{name: "alone"}, tools.RegistrationOptions{Standalone: true})
	e := NewExecutor(reg)
	e.SetFullAccess(true)
	ctx := t.Context()
	for _, names := range [][]string{{"first", "alone"}, {"alone", "unknown"}, {"alone", "alone"}} {
		calls := []core.ToolCallItem{{Name: names[0], ID: "a"}, {Name: names[1], ID: "b"}}
		b, blocked := e.AdmitBatch(ctx, calls)
		if b != nil || len(blocked) != 2 || blocked[0].ID != "a" || blocked[1].ID != "b" || blocked[1].NonExecution.Stage != "dispatch" {
			t.Fatalf("admitted %v or lost rejection: %+v", names, blocked)
		}
	}
	calls := []core.ToolCallItem{{Name: "first", ID: "a"}, {Name: "second", ID: "b"}}
	b, blocked := e.AdmitBatch(ctx, calls)
	if b == nil || blocked != nil {
		t.Fatal(blocked)
	}
	if r := b.Execute(ctx, calls[1:]); len(r) != 1 || r[0].Error != "" || r[0].ID != "b" {
		t.Fatal(r)
	}
	calls[1].Name = "alone"
	for _, r := range b.Execute(ctx, calls) {
		if r.NonExecution.Stage != "dispatch" || len(r.Evidence.Executions) != 0 {
			t.Fatal("substituted a tool after admission", r)
		}
	}
}
