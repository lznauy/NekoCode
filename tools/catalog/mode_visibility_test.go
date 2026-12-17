package catalog

import (
	"os"
	"strings"
	"testing"

	"nekocode/agent/mode"
	"nekocode/tools/core"
	runner "nekocode/tools/executor"
	"nekocode/tools/workspace"
)

func TestBackgroundToolsAreCoordinatorOnly(t *testing.T) {
	box := NewToolboxWithConfig(ToolboxConfig{})
	t.Cleanup(func() { _ = box.Close() })
	for _, id := range []mode.ID{mode.Standard, mode.Plan, mode.SuperAgent} {
		t.Run(string(id), func(t *testing.T) {
			e := runner.NewExecutor(box.Registry)
			e.SetFullAccess(true)
			d, _ := mode.Resolve(id)
			if _, err := e.BindInteractionMode(d.Snapshot); err != nil {
				t.Fatal(err)
			}
			visible := map[string]bool{}
			for _, descriptor := range e.ToolDescriptors() {
				visible[descriptor.Name] = true
			}
			for _, name := range []string{"task_submit", "task_cancel"} {
				if visible[name] != (id == mode.SuperAgent) {
					t.Errorf("%s visible=%v", name, visible[name])
				}
				if err := e.CheckToolPolicy(name); (err == nil) != (id == mode.SuperAgent) {
					t.Errorf("%s policy: %v", name, err)
				}
				if id != mode.SuperAgent {
					result := e.ExecuteBatch(t.Context(), []core.ToolCallItem{{ID: name, Name: name}})[0]
					if result.NonExecution.Stage != "mode" {
						t.Errorf("%s bypassed mode boundary: %+v", name, result)
					}
				}
			}
			if visible["task_findings"] {
				t.Fatal("review workflow tool exposed by generic toolbox")
			}
			if !visible["task_result"] {
				t.Error("result reader hidden")
			}
			if id != mode.SuperAgent && (!visible["read"] || !visible["write"]) {
				t.Error("legacy Standard/Plan tool view changed")
			}
		})
	}
}

func TestTaskBatchOnlyInStandardMode(t *testing.T) {
	box := NewToolboxWithConfig(ToolboxConfig{})
	t.Cleanup(func() { _ = box.Close() })
	e := runner.NewExecutor(box.Registry)
	e.SetFullAccess(true)
	e.SetPlanTools("task_batch", "task")
	for _, id := range []mode.ID{mode.Standard, mode.Plan, mode.SuperAgent} {
		t.Run(string(id), func(t *testing.T) {
			d, _ := mode.Resolve(id)
			if _, err := e.BindInteractionMode(d.Snapshot); err != nil {
				t.Fatal(err)
			}
			visible := false
			for _, descriptor := range e.ToolDescriptors() {
				if descriptor.Name == "task_batch" {
					visible = true
				}
			}
			allowed := id == mode.Standard
			if visible != allowed {
				t.Errorf("visible=%v, want %v", visible, allowed)
			}
			if err := e.CheckToolPolicy("task_batch"); (err == nil) != allowed {
				t.Errorf("check=%v, want allowed=%v", err, allowed)
			}
			if !allowed {
				result := e.ExecuteBatch(t.Context(), []core.ToolCallItem{{ID: "batch", Name: "task_batch"}})[0]
				if result.NonExecution.Stage != "mode" {
					t.Errorf("batch reached the tool implementation: %+v", result)
				}
			}
		})
	}
}

func TestCoordinatorReadsKnownInputsWithoutOpeningExecutionTools(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	if err := os.WriteFile("input.txt", []byte("approved"), 0600); err != nil {
		t.Fatal(err)
	}
	manager := workspace.New(root, nil)
	box := NewToolboxWithConfig(ToolboxConfig{Workspace: manager})
	t.Cleanup(func() { _ = box.Close() })
	e := runner.NewExecutor(box.Registry)
	definition, _ := mode.Resolve(mode.SuperAgent)
	if _, err := e.BindInteractionMode(definition.Snapshot); err != nil {
		t.Fatal(err)
	}
	ctx := workspace.WithManager(t.Context(), manager)
	visible := map[string]bool{}
	for _, d := range e.ToolDescriptors() {
		visible[d.Name] = true
	}
	call := core.ToolCallItem{ID: "inspect", Name: "read", Args: map[string]any{"path": "input.txt"}}
	got := e.ExecuteBatch(ctx, []core.ToolCallItem{call})[0]
	if !visible["read"] || got.Error != "" || !strings.Contains(got.Output, "approved") {
		t.Fatalf("read failed: %+v", got)
	}
	outside := t.TempDir() + "/outside.txt"
	if err := os.WriteFile(outside, []byte("private sample"), 0600); err != nil {
		t.Fatal(err)
	}
	blocked := e.ExecuteBatch(ctx, []core.ToolCallItem{{ID: "outside", Name: "read", Args: map[string]any{"path": outside}}})[0]
	if blocked.Error == "" || strings.Contains(blocked.Output, "private sample") {
		t.Fatalf("read escaped workspace: %+v", blocked)
	}
	e.SetFullAccess(true)
	for _, name := range []string{"list", "tree", "glob", "grep", "diff", "shell", "process", "edit", "write", "task", "task_batch", "capability", "web_fetch"} {
		if visible[name] || e.CheckToolPolicy(name) == nil {
			t.Errorf("unexpected coordinator tool %s", name)
		}
	}
	e.RestrictToRole([]string{"task_submit"})
	if e.CheckToolPolicy("read") == nil {
		t.Fatal("coordinator bypassed role ceiling")
	}
}
