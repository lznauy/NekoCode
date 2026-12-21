package catalog

import (
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"

	"nekocode/agent/mode"
	"nekocode/protocol"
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

func TestCoordinatorIntegratesFilesAndChecksOffline(t *testing.T) {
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
	missing := e.ExecuteBatch(ctx, []core.ToolCallItem{{ID: "check-new", Name: "read", Args: map[string]any{"path": "new.txt"}}})[0]
	e.ExecutionState().Reads.Observe(map[string]string{got.ReadID: got.Output, missing.ReadID: missing.Output})
	outside := t.TempDir() + "/outside.txt"
	if err := os.WriteFile(outside, []byte("private sample"), 0600); err != nil {
		t.Fatal(err)
	}
	blocked := e.ExecuteBatch(ctx, []core.ToolCallItem{{ID: "outside", Name: "read", Args: map[string]any{"path": outside}}})[0]
	if blocked.Error == "" || strings.Contains(blocked.Output, "private sample") {
		t.Fatalf("read escaped workspace: %+v", blocked)
	}
	for _, name := range []string{"edit", "write"} {
		if !visible[name] || e.CheckToolPolicy(name) != nil {
			t.Fatalf("missing integration tool %s", name)
		}
	}
	blocked = e.ExecuteBatch(ctx, []core.ToolCallItem{{ID: "outside-write", Name: "write", Args: map[string]any{"path": outside, "content": "overwritten"}}})[0]
	if data, err := os.ReadFile(outside); blocked.Error == "" || err != nil || string(data) != "private sample" {
		t.Fatalf("write escaped workspace: %+v %v", blocked, err)
	}
	e.SetFullAccess(true)
	for _, item := range []core.ToolCallItem{
		{ID: "merge", Name: "edit", Args: map[string]any{"path": "input.txt", "oldString": "approved", "newString": "approved merged"}},
		{ID: "add", Name: "write", Args: map[string]any{"path": "new.txt", "content": "added"}},
	} {
		if result := e.ExecuteBatch(ctx, []core.ToolCallItem{item})[0]; result.Error != "" {
			t.Fatalf("integration failed: %+v", result)
		}
	}
	for path, want := range map[string]string{"input.txt": "approved merged", "new.txt": "added"} {
		if data, err := os.ReadFile(path); err != nil || string(data) != want {
			t.Fatalf("%s = %q, %v", path, data, err)
		}
	}
	for _, name := range []string{"list", "tree", "glob", "grep", "diff", "process", "task", "task_batch", "capability", "web_fetch"} {
		if visible[name] || e.CheckToolPolicy(name) == nil {
			t.Errorf("unexpected coordinator tool %s", name)
		}
	}
	e.RestrictToRole([]string{"task_submit"})
	if e.CheckToolPolicy("shell") == nil || e.CheckToolPolicy("read") == nil || e.CheckToolPolicy("write") == nil || e.CheckToolPolicy("edit") == nil {
		t.Fatal("coordinator bypassed role ceiling")
	}
}

func TestCoordinatorShellScope(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	box := NewToolboxWithConfig(ToolboxConfig{Workspace: workspace.New(root, nil)})
	t.Cleanup(func() { _ = box.Close() })
	e := runner.NewExecutor(box.Registry)
	params := func() string {
		for _, d := range e.ToolDescriptors() {
			if d.Name == "shell" {
				var keys []string
				for _, p := range d.Parameters {
					keys = append(keys, p.Name)
				}
				return strings.Join(keys, ",")
			}
		}
		return ""
	}
	original := params()
	def, _ := mode.Resolve(mode.SuperAgent)
	restore, err := e.BindInteractionMode(def.Snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if got := params(); got != "command,timeout_ms,verify" || !strings.Contains(original, "sandbox_mode") {
		t.Fatalf("schemas: coordinator=%s standard=%s", got, original)
	}
	run := func(args map[string]any) core.ToolCallResult {
		return e.ExecuteBatch(t.Context(), []core.ToolCallItem{{ID: "test", Name: "shell", Args: args}})[0]
	}
	asked := false
	e.SetConfirmFn(func(req protocol.ConfirmRequest) protocol.ConfirmReply {
		asked = req.ToolName == "shell"
		return protocol.ConfirmReply{}
	})
	if got := run(map[string]any{"command": "echo refused"}); !asked || !got.PermissionDenied {
		t.Fatalf("missed permission denial: %+v", got)
	}
	e.SetFullAccess(true)
	for _, args := range []map[string]any{
		{"sandbox_mode": "host"}, {"sandbox_mode": "workspace-write"}, {"network": true}, {"outbound_domains": []any{"example.com"}}, {"writable_roots": []any{root}},
	} {
		args["command"] = "true"
		if got := run(args); !strings.Contains(got.Error, "offline read-only sandbox") {
			t.Errorf("unsafe request %v: %+v", args, got)
		}
	}
	t.Run("native", func(t *testing.T) {
		if runtime.GOOS != "linux" || os.Getenv("NEKOCODE_DISABLE_NATIVE_SANDBOX") != "" || exec.Command("unshare", "--user", "--map-root-user", "true").Run() != nil {
			t.Skip("native Linux sandbox unavailable")
		}
		if err := os.WriteFile("integrated", []byte("merged"), 0600); err != nil {
			t.Fatal(err)
		}
		// Run past the standard shell’s two-second handoff to process control.
		got := run(map[string]any{"command": `sleep 2.1 && test "$(cat integrated)" = merged && ! (echo changed > integrated) && echo ok > "$TMPDIR/check" && cat "$TMPDIR/check"`})
		if got.Error != "" || !strings.Contains(got.Output, "ok") || !strings.Contains(got.Output, "exit_code: 0\n") {
			t.Fatalf("verification failed: %+v", got)
		}
		failed := run(map[string]any{"command": "echo diagnostic; (exit 7); echo masked"})
		if !failed.Process.FailedExit() || !strings.Contains(failed.Output, "exit_code: 7\n") || !strings.Contains(failed.Output, "diagnostic") || strings.Contains(failed.Output, "masked") {
			t.Fatalf("missing command failure: %+v", failed)
		}
		if data, err := os.ReadFile("integrated"); err != nil || string(data) != "merged" {
			t.Fatalf("workspace changed: %q %v", data, err)
		}
	})
	restore()
	if params() != original || box.Shell().InspectOnly {
		t.Fatal("coordinator inspection leaked into standard mode")
	}
}
