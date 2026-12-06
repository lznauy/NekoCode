package toolpolicy

import (
	"context"
	"path/filepath"
	"testing"

	tools "nekocode/bot/extension/tool"
	"nekocode/bot/extension/tool/builtin/filesystem/edit"
	"nekocode/bot/extension/tool/builtin/filesystem/write"
	"nekocode/bot/extension/tool/runtime/core"
	"nekocode/bot/extension/tool/runtime/runner"
	"nekocode/bot/extension/tool/runtime/workspace"
	"nekocode/bot/policy"
)

func TestFileChangedObservesCommittedContent(t *testing.T) {
	for _, actor := range []string{"main", "child"} {
		t.Run(actor, func(t *testing.T) {
			root := t.TempDir()
			registry := tools.New(&write.WriteTool{}, &edit.EditTool{})
			registry.SetWorkspace(workspace.New(root, nil))
			executor := runner.NewExecutor(registry)
			executor.SetFullAccess(true)
			gov := policy.New()
			var events []policy.Facts
			if err := gov.Register(policy.Hook{Name: "observe", Point: policy.FileChanged, Run: func(_ context.Context, state policy.State) (*policy.Result, error) {
				events = append(events, state.Facts())
				return nil, nil
			}}); err != nil {
				t.Fatal(err)
			}
			ObserveExecutor(executor, gov, actor)
			for _, tc := range []struct {
				id, tool               string
				args                   map[string]any
				wantEvent, wantFailure bool
			}{
				{"create-empty", "write", map[string]any{"content": ""}, true, false},
				{"same-empty", "write", map[string]any{"content": ""}, false, false},
				{"change", "write", map[string]any{"content": "one"}, true, false},
				{"noop-edit", "edit", map[string]any{"oldString": "one", "newString": "one"}, false, false},
				{"edit", "edit", map[string]any{"oldString": "one", "newString": "two"}, true, false},
				{"bad-edit", "edit", map[string]any{"oldString": "absent", "newString": "three"}, false, true},
			} {
				events = nil
				tc.args["path"] = "file.txt"
				r := executor.ExecuteBatch(t.Context(), []core.ToolCallItem{{ID: tc.id, Name: tc.tool, Args: tc.args}})[0]
				if r.Evidence.FileChanged != tc.wantEvent {
					t.Errorf("%s: recorded file change = %v, want %v", tc.id, r.Evidence.FileChanged, tc.wantEvent)
				}
				if (r.Error != "") != tc.wantFailure || len(events) > 1 || (len(events) == 1) != tc.wantEvent {
					t.Fatalf("%s: error=%q events=%+v", tc.id, r.Error, events)
				}
				if tc.wantEvent {
					f := events[0]
					if f.ActorID != actor || f.Tool.Args["call_id"] != tc.id || f.Tool.Name != tc.tool || f.Tool.Args["path"] != filepath.Join(root, "file.txt") {
						t.Fatalf("wrong change identity: %+v", f)
					}
				}
				executor.ExecutionState().Reads.Observe(map[string]string{r.ReadID: r.Output})
			}
		})
	}
}
