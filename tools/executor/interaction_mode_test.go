package executor

import (
	"context"
	"slices"
	"testing"

	"nekocode/agent/mode"
	"nekocode/protocol"
	"nekocode/tools"
	"nekocode/tools/core"
)

func bindTestPlan(t *testing.T, e *Executor) func() {
	t.Helper()
	plan, _ := mode.Resolve(mode.Plan)
	restore, err := e.BindInteractionMode(plan.Snapshot)
	if err != nil {
		t.Fatal(err)
	}
	return restore
}

func TestInteractionModeCeilingSurvivesFullAccess(t *testing.T) {
	registry := tools.New()
	registry.RegisterWithOptions(fakeTool{name: "read-test"}, tools.RegistrationOptions{PlanAllowed: true})
	for _, name := range []string{"shell", "write", "task", "mcp_mutation"} {
		registry.Register(fakeTool{name: name})
	}
	e := NewExecutor(registry)
	e.SetFullAccess(true)
	plan, _ := mode.Resolve(mode.Plan)
	restore := bindTestPlan(t, e)
	for _, name := range []string{"shell", "write", "task", "mcp_mutation"} {
		result := e.ExecuteBatch(context.Background(), []core.ToolCallItem{{ID: name, Name: name}})[0]
		if result.Error == "" {
			t.Fatalf("plan/full executed %s", name)
		}
	}
	if result := e.ExecuteBatch(context.Background(), []core.ToolCallItem{{ID: "read", Name: "read-test"}})[0]; result.Error != "" {
		t.Fatal(result.Error)
	}
	invalid := plan.Snapshot
	invalid.ToolPolicy = mode.AllTools
	if _, err := e.BindInteractionMode(invalid); err == nil || !e.AccessObservation().PlanMode {
		t.Fatal("invalid policy relaxed plan")
	}
	coordinator, _ := mode.Resolve(mode.SuperAgent)
	leaveCoordinator, err := e.BindInteractionMode(coordinator.Snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if e.CheckToolPolicy("read-test") == nil {
		t.Fatal("nested coordinator retained outer plan policy")
	}
	leaveCoordinator()
	if e.CheckToolPolicy("read-test") != nil || e.CheckToolPolicy("write") == nil || !e.AccessObservation().PlanMode {
		t.Fatal("restoring a nested policy lost the outer plan restrictions")
	}
	restore()
	if result := e.ExecuteBatch(context.Background(), []core.ToolCallItem{{ID: "write", Name: "write"}})[0]; result.Error != "" {
		t.Fatalf("standard retained plan ceiling: %s", result.Error)
	}
}

func TestToolNamesFollowDescriptorVisibility(t *testing.T) {
	registry := tools.New(fakeTool{name: "ordinary"}, fakeTool{name: "unlisted"})
	registry.RegisterWithOptions(fakeTool{name: "coord"}, tools.RegistrationOptions{CoordinatorOnly: true, CoordinatorAllowed: true})
	registry.RegisterWithOptions(fakeTool{name: "role"}, tools.RegistrationOptions{ExplicitRoleOnly: true, PlanAllowed: true})
	registry.RegisterWithOptions(fakeTool{name: "standard"}, tools.RegistrationOptions{StandardOnly: true})
	for _, tc := range []struct {
		id                  mode.ID
		general, restricted []string
	}{
		{mode.Standard, []string{"ordinary", "standard", "unlisted"}, []string{"ordinary", "role", "standard"}},
		{mode.Plan, []string{"ordinary", "unlisted"}, []string{"ordinary", "role"}},
		{mode.SuperAgent, []string{"coord"}, []string{"coord"}},
	} {
		e := NewExecutor(registry)
		def, _ := mode.Resolve(tc.id)
		if _, err := e.BindInteractionMode(def.Snapshot); err != nil {
			t.Fatal(err)
		}
		for i, want := range [][]string{tc.general, tc.restricted} {
			if i == 1 {
				e.RestrictToRole([]string{"ordinary", "role", "standard", "coord"})
			}
			var described []string
			for _, d := range e.ToolDescriptors() {
				described = append(described, d.Name)
			}
			if got := e.ToolNames(); !slices.Equal(got, want) || !slices.Equal(described, want) {
				t.Errorf("%s role=%v: names=%v descriptors=%v want=%v", tc.id, i == 1, got, described, want)
			}
		}
	}
}

type rebindTool struct {
	fakeTool
	rebind func()
}

func (t rebindTool) Description() string {
	t.rebind()
	return "test"
}

func TestCatalogUsesOneRoleSnapshot(t *testing.T) {
	registry := tools.New()
	e := NewExecutor(registry)
	e.RestrictToRole([]string{"first", "second"})
	registry.Register(rebindTool{
		fakeTool: fakeTool{name: "first", mode: core.ModeParallel},
		rebind:   func() { e.RestrictToRole([]string{"first"}) },
	})
	registry.RegisterWithOptions(fakeTool{name: "second"}, tools.RegistrationOptions{ExplicitRoleOnly: true})
	if got := e.ToolDescriptors(); len(got) != 2 || got[1].Name != "second" {
		t.Fatalf("catalog mixed role revisions: %+v", got)
	}
	if got := e.ToolNames(); !slices.Equal(got, []string{"first"}) || e.CheckToolPolicy("second") == nil {
		t.Fatalf("subsequent catalog or dispatch kept previous role: %v", got)
	}
}

func TestCoordinatorPolicyAndWorkerPermissions(t *testing.T) {
	registry := tools.New(fakeTool{name: "read"}, fakeTool{name: "write"}, fakeTool{name: "shell"}, fakeTool{name: "capability"})
	registry.RegisterWithOptions(fakeTool{name: "coordinate"}, tools.RegistrationOptions{CoordinatorAllowed: true})
	parent := NewExecutor(registry)
	parent.SetFullAccess(true)
	definition, _ := mode.Resolve(mode.SuperAgent)
	if _, err := parent.BindInteractionMode(definition.Snapshot); err != nil {
		t.Fatal(err)
	}
	descriptors := parent.ToolDescriptors()
	if len(descriptors) != 1 || descriptors[0].Name != "coordinate" {
		t.Fatalf("tool view: %+v", descriptors)
	}
	for _, name := range []string{"read", "write", "shell", "capability"} {
		result := parent.ExecuteBatch(t.Context(), []core.ToolCallItem{{ID: name, Name: name}})[0]
		if result.Error == "" {
			t.Fatalf("coordinator executed %s under FULL", name)
		}
	}
	child := NewExecutor(registry)
	parent.ChildPermissions()(child)
	if result := child.ExecuteBatch(t.Context(), []core.ToolCallItem{{ID: "write", Name: "write"}})[0]; result.Error != "" {
		t.Fatalf("worker inherited coordinator ceiling: %s", result.Error)
	}
	parent.SetFullAccess(false)
	if child.AccessObservation().Mode == "full" {
		t.Fatal("worker lost live permission inheritance")
	}
	// Replacement must not inherit trusted coordination metadata.
	registry.Register(fakeTool{name: "coordinate"})
	if len(parent.ToolDescriptors()) != 0 {
		t.Fatal("replacement retained coordinator capability")
	}
	if result := parent.ExecuteBatch(t.Context(), []core.ToolCallItem{{ID: "replacement", Name: "coordinate"}})[0]; result.Error == "" {
		t.Fatal("replacement bypassed policy")
	}
}

func TestCoordinatorBlocksPreviewEntryPoints(t *testing.T) {
	for _, entryPoint := range []string{"prepare", "sequential"} {
		t.Run(entryPoint, func(t *testing.T) {
			previews, emitted := 0, 0
			e := previewRuleExecutor(t, t.TempDir(), fakeTool{name: "forbidden"}, func(context.Context, map[string]any) string { previews++; return "private content" })
			e.SetFullAccess(true)
			d, _ := mode.Resolve(mode.SuperAgent)
			if _, err := e.BindInteractionMode(d.Snapshot); err != nil {
				t.Fatal(err)
			}
			e.SetPreviewDecisionFn(func(protocol.StepEvent) { emitted++ })
			call := core.ToolCallItem{ID: "forbidden", Name: "forbidden", Args: map[string]any{"_preview": "stale"}}
			if entryPoint == "prepare" {
				calls := []core.ToolCallItem{call}
				e.PreparePreviewsContext(t.Context(), calls)
				if calls[0].Args["_preview"] != nil {
					t.Error("blocked preview cached")
				}
			} else {
				results := make([]core.ToolCallResult, 1)
				e.executeSequential(t.Context(), []indexedCall{{idx: 0, call: call}}, results)
				if results[0].Error == "" {
					t.Fatal("blocked tool executed")
				}
			}
			if previews != 0 || emitted != 0 {
				t.Fatalf("blocked tool produced previews: generated=%d emitted=%d", previews, emitted)
			}
		})
	}
}

func TestCoordinatorOnlyMetadataCannotBeRelaxedByPlanOverrides(t *testing.T) {
	registry := tools.New()
	registry.RegisterWithOptions(fakeTool{name: "private-control"}, tools.RegistrationOptions{CoordinatorOnly: true, CoordinatorAllowed: true, PlanAllowed: true})
	e := NewExecutor(registry)
	e.SetFullAccess(true)
	e.SetPlanTools("private-control")
	for _, id := range []mode.ID{mode.Standard, mode.Plan} {
		d, _ := mode.Resolve(id)
		if _, err := e.BindInteractionMode(d.Snapshot); err != nil {
			t.Fatal(err)
		}
		if err := e.CheckToolPolicy("private-control"); err == nil {
			t.Fatalf("%s relaxed coordinator-only metadata", id)
		}
		if len(e.ToolDescriptors()) != 0 {
			t.Fatalf("%s exposed coordinator-only schema", id)
		}
	}
	registry.Register(fakeTool{name: "private-control"})
	d, _ := mode.Resolve(mode.Standard)
	if _, err := e.BindInteractionMode(d.Snapshot); err != nil {
		t.Fatal(err)
	}
	if err := e.CheckToolPolicy("private-control"); err != nil {
		t.Fatalf("replacement retained restriction: %v", err)
	}
	if len(e.ToolDescriptors()) != 1 {
		t.Fatal("replacement retained schema restriction")
	}
}
