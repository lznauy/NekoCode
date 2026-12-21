package toolpolicy

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nekocode/agent/contextmgr"
	"nekocode/agent/policy"
	"nekocode/agent/policy/builtin"
	"nekocode/internal/testutil"
	textutil "nekocode/internal/text"
	"nekocode/provider/types"
	"nekocode/tools"
	"nekocode/tools/core"
	"nekocode/tools/execution"
	runner "nekocode/tools/executor"
	"nekocode/tools/filesystem/edit"
	"nekocode/tools/filesystem/read"
	fstestutil "nekocode/tools/filesystem/testutil"
	"nekocode/tools/filesystem/write"
	"nekocode/tools/workspace"
)

func TestMain(m *testing.M) { testutil.RunWithTempHome(m) }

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

func TestObserveReadContextUsesActualPreview(t *testing.T) {
	state := execution.NewExecutionState()
	ctx := execution.WithExecutionState(context.Background(), state)
	id := state.Reads.Record("file", []byte("bytes"), "preview")
	for _, msg := range []types.Message{
		{Role: "tool", Content: "truncated", ReadID: id},
		{Role: "user", Content: "preview", ReadID: id},
		{Role: "tool", Content: "preview", ReadID: id, IsError: true},
	} {
		ObserveReadContext(ctx, []types.Message{msg})
		if state.Reads.Check("file", []byte("bytes")) == nil {
			t.Fatal("invalid delivery authorized mutation")
		}
	}
	ObserveReadContext(ctx, []types.Message{{Role: "tool", Content: "preview", ReadID: id}})
	if err := state.Reads.Check("file", []byte("bytes")); err != nil {
		t.Fatal(err)
	}
	ObserveReadContext(ctx, nil)
	if state.Reads.Check("file", []byte("bytes")) == nil {
		t.Fatal("absent context retained authorization")
	}
}

func TestOwnWriteReceiptSurvivesActualContextDelivery(t *testing.T) {
	root := fstestutil.SetupTemp(t)
	state := execution.NewExecutionState()
	state.OutputStore = core.NewOutputStore(filepath.Join(t.TempDir(), "outputs"))
	ctx := execution.WithExecutionState(fstestutil.Context(root), state)
	path := filepath.Join(root, "new.txt")
	content := strings.Repeat("model-authored-source\n", 1000)
	out, err := (&write.WriteTool{}).Execute(ctx, map[string]any{"path": path, "content": content})
	if err != nil {
		t.Fatal(err)
	}
	m := contextmgr.New(contextmgr.Config{ContextWindow: 10000})
	m.AddToolResultsBatch([]contextmgr.ToolResultMsg{{ToolName: "write", Message: types.Message{Content: out.Text, ToolOutput: out.Artifact, ToolCallID: "write-call", ReadID: out.ReadID}}})
	ObserveReadContext(ctx, m.Snapshot().Messages)
	if err := state.Reads.Check(path, []byte(content)); err != nil {
		t.Fatalf("actual delivered mutation lost its receipt: %v", err)
	}
	restored := contextmgr.New(contextmgr.Config{ContextWindow: 10000})
	restored.Restore(m.Snapshot())
	ObserveReadContext(ctx, restored.Snapshot().Messages)
	if state.Reads.Check(path, []byte(content)) == nil {
		t.Fatal("restored history revived authorization")
	}
}

func TestDraftRecoveryRequiresReadAndOriginalActorAndPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "catalog")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	manager := workspace.New(filepath.Dir(path), nil)
	gov := policy.New()
	builtin.Register(gov)
	var drafts WriteDrafts
	proposal := core.ToolCallItem{Name: "write", Args: map[string]any{"path": path, "content": "replacement"}}
	rejected := drafts.Check(t.Context(), gov, manager, &proposal)
	if len(drafts.recent) != 1 || !strings.Contains(rejected.Reason, drafts.recent[0].id) {
		t.Fatalf("missing recovery instruction: %+v", rejected)
	}
	ref := drafts.recent[0].id
	retry := func(owner *WriteDrafts, target string) (policy.Outcome, core.ToolCallItem) {
		call := core.ToolCallItem{Name: "write", Args: map[string]any{"path": target, "reuse": ref}}
		return owner.Check(t.Context(), gov, manager, &call), call
	}
	if d, _ := retry(&drafts, path); !strings.Contains(d.Reason, ref) || len(drafts.recent) != 1 {
		t.Fatalf("premature retry: %+v", d)
	}
	gov.RecordTool(policy.ToolResult{Name: "read", Args: map[string]any{"path": path}})
	if d, _ := retry(&WriteDrafts{}, path); d.Action != policy.Reject || d.Reason == "" {
		t.Fatal("cross-run reuse allowed")
	}
	if d, _ := retry(&drafts, path+".other"); d.Action != policy.Reject || d.Reason == "" {
		t.Fatal("wrong path allowed")
	}
	d, recovered := retry(&drafts, path)
	if d.Action != policy.Continue || d.Reason != "" || recovered.Args["content"] != "replacement" || recovered.Args["_existing_draft"] != true {
		t.Fatalf("recovery failed: %+v %+v", d, recovered)
	}
	state := execution.NewExecutionState()
	ctx := execution.WithExecutionState(fstestutil.Context(filepath.Dir(path)), state)
	writer := &write.WriteTool{}
	if _, err := writer.Execute(ctx, recovered.Args); err == nil {
		t.Fatal("governance ledger alone authorized draft")
	}
	out, err := (&read.ReadTool{}).Execute(ctx, map[string]any{"path": path})
	if err != nil {
		t.Fatal(err)
	}
	state.Reads.Observe(map[string]string{out.ReadID: textutil.NormalizeTerminalOutput(out.Render())})
	if _, err := writer.Execute(ctx, recovered.Args); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "replacement" {
		t.Fatalf("draft output %q: %v", data, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Execute(ctx, recovered.Args); err == nil {
		t.Fatal("draft recreated deleted target")
	}
}

func TestWriteDraftsIgnoreBlankMutualFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "draft.txt")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	manager := workspace.New(filepath.Dir(path), nil)
	gov := policy.New()
	builtin.Register(gov)
	var drafts WriteDrafts
	proposal := core.ToolCallItem{Name: "write", Args: map[string]any{"path": path, "content": "replacement"}}
	rejected := drafts.Check(t.Context(), gov, manager, &proposal)
	if !strings.Contains(rejected.Reason, "省略 content") || !strings.Contains(rejected.Reason, "省略 reuse") {
		t.Fatalf("unexpected draft hint: %q", rejected.Reason)
	}
	ref := drafts.recent[0].id
	gov.RecordTool(policy.ToolResult{Name: "read", Args: map[string]any{"path": path}})

	// Blank/nil reuse should be ignored so normal content writes succeed.
	for _, blank := range []any{"", "   ", nil} {
		call := core.ToolCallItem{Name: "write", Args: map[string]any{"path": path, "content": "updated", "reuse": blank}}
		d := drafts.Check(t.Context(), gov, manager, &call)
		if d.Action != policy.Continue || call.Args["content"] != "updated" {
			t.Fatalf("blank reuse=%#v blocked: %+v %+v", blank, d, call.Args)
		}
		if _, exists := call.Args["reuse"]; exists {
			t.Fatalf("blank reuse=%#v was not stripped: %+v", blank, call.Args)
		}
	}

	// nil content paired with a valid draft ID should reuse the draft.
	reused := core.ToolCallItem{Name: "write", Args: map[string]any{"path": path, "content": nil, "reuse": ref}}
	if d := drafts.Check(t.Context(), gov, manager, &reused); d.Action != policy.Continue || reused.Args["content"] != "replacement" {
		t.Fatalf("nil content + reuse failed: %+v %+v", d, reused.Args)
	}

	// Empty string content is intentional (clear file) and must still conflict with reuse.
	conflict := core.ToolCallItem{Name: "write", Args: map[string]any{"path": path, "content": "", "reuse": ref}}
	if d := drafts.Check(t.Context(), gov, manager, &conflict); d.Action != policy.Reject || !strings.Contains(d.Reason, "omit reuse") || !strings.Contains(d.Reason, "omit content") {
		t.Fatalf("expected conflict for empty string content + reuse: %+v", d)
	}
}

func TestOtherRejectionsDoNotOfferDraftReuse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "existing")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	manager := workspace.New(filepath.Dir(path), nil)
	gov := policy.New()
	builtin.Register(gov)
	testutil.Check(t, gov.Register(policy.Hook{Name: "additional_guard", Point: policy.PreToolUse, Run: func(context.Context, policy.State) (*policy.Result, error) {
		return &policy.Result{Decision: &policy.Decision{Action: policy.Reject, Reason: "blocked by another guard"}}, nil
	}}))
	var drafts WriteDrafts
	call := core.ToolCallItem{Name: "write", Args: map[string]any{"path": path, "content": "new"}}
	decision := drafts.Check(t.Context(), gov, manager, &call)
	if decision.Reason == "" || len(drafts.recent) != 0 {
		t.Fatalf("unexpected decision or saved draft: %+v", decision)
	}
}

func TestCheckHonorsCurrentReadEvidenceAcrossRunReset(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tasks.js")
	original := []byte("export const x = 1\n")
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	manager := workspace.New(dir, nil)
	gov := policy.New()
	builtin.Register(gov)

	state := execution.NewExecutionState()
	ctx := execution.WithExecutionState(t.Context(), state)
	preview := "1:export const x = 1"
	readID := state.Reads.Record(path, original, preview)
	ObserveReadContext(ctx, []types.Message{{Role: "tool", ReadID: readID, Content: preview}})

	// Simulate starting a follow-up user turn ("继续"), which clears ledger.ReadFiles.
	gov.ResetRun()
	call := core.ToolCallItem{Name: "edit", Args: map[string]any{"path": "tasks.js"}}
	if got := Check(ctx, gov, manager, call); got.Action != policy.Continue {
		t.Fatalf("unchanged file with visible ReadEvidence should pass after ResetRun, got %+v", got)
	}

	// If the file changes on disk, the prior read hash no longer matches and must be rejected.
	if err := os.WriteFile(path, []byte("export const x = 2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := Check(ctx, gov, manager, call); got.Action != policy.Reject {
		t.Fatalf("modified file must be rejected after ResetRun, got %+v", got)
	}
}
