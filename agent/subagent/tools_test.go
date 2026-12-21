package subagent

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nekocode/agent/internal/toolpolicy"
	"nekocode/agent/policy"
	"nekocode/agent/policy/builtin"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools"
	"nekocode/tools/contextrefs"
	"nekocode/tools/core"
	"nekocode/tools/execution"
	runner "nekocode/tools/executor"
	"nekocode/tools/filesystem/read"
	"nekocode/tools/permission"
	"nekocode/tools/workspace"
)

func TestMain(m *testing.M) { testutil.RunWithTempHome(m) }

func newTestRun(t *testing.T, engine *Engine, cfg RunConfig) *engineRun {
	t.Helper()
	exec, cleanup := engine.newExecutor(cfg)
	t.Cleanup(cleanup)
	return &engineRun{engine: engine, ctx: t.Context(), cfg: cfg, ctxMgr: engine.newContextManager(cfg),
		executor: exec, state: newRunState(), phase: phaseReporter(cfg), log: func(string, ...any) {}}
}

func TestExecuteToolBatchRejectsToolOutsideProfile(t *testing.T) {
	registry := tools.New()
	engine := &Engine{toolRegistry: registry}
	var events []protocol.StepEvent
	cfg := RunConfig{
		Profile: Profile{Name: "explore", Tools: []string{"read"}},
		OnToolCall: func(ev protocol.StepEvent) {
			events = append(events, ev)
		},
	}
	testutil.Check(t, newTestRun(t, engine, cfg).executeToolBatch([]core.ToolCallItem{{
		ID: "1", Name: "write", Args: map[string]any{"path": "blocked.txt"},
	}}))

	if len(events) != 1 || events[0].Action != protocol.StepActionToolBlocked {
		t.Fatalf("events = %+v, want one blocked event", events)
	}
	if !strings.Contains(events[0].Output, `profile "explore"`) {
		t.Fatalf("blocked reason = %q", events[0].Output)
	}
}

func TestTerminatingGuardStopsEntireBatch(t *testing.T) {
	inspect := &countingTool{name: "inspect"}
	guard := policy.New()
	testutil.Check(t, guard.Register(policy.Hook{Name: "stop", Point: policy.PreToolUse, Run: func(_ context.Context, s policy.State) (*policy.Result, error) {
		if s.Facts().Tool.Name == "halt" {
			return &policy.Result{Decision: &policy.Decision{Action: policy.Terminate, Reason: "stop batch"}}, nil
		}
		return nil, nil
	}}))
	var events []protocol.StepEvent
	run := newTestRun(t, New(Config{Tools: tools.New(inspect, &countingTool{name: "halt"})}), RunConfig{
		Profile: Profile{Tools: []string{"inspect", "halt"}}, guard: guard,
		OnToolCall: func(ev protocol.StepEvent) { events = append(events, ev) },
	})
	calls := []core.ToolCallItem{{ID: "first", Name: "inspect"}, {ID: "stop", Name: "halt"}, {ID: "last", Name: "inspect"}}
	err := run.executeToolBatch(calls)
	if err == nil || !strings.Contains(err.Error(), "stop batch") || inspect.calls != 0 || len(events) != len(calls) {
		t.Fatalf("err=%v inspections=%d events=%v", err, inspect.calls, events)
	}
	for i, ev := range events {
		if ev.Action != protocol.StepActionToolBlocked || ev.ToolBatchIndex != i || ev.CallID != calls[i].ID || ev.NonExecution.Stage != "governance" {
			t.Fatalf("event %d: %+v", i, ev)
		}
	}
}

func TestExecuteToolBatchRequiresAndReportsEffectiveTarget(t *testing.T) {
	registry := tools.New()
	registry.RegisterWithOptions(testProxyTool{name: "capability"}, tools.RegistrationOptions{
		ResolveTarget: func(args map[string]any) (tools.CallTarget, bool) {
			return tools.CallTarget{Name: "mcp__demo__lookup", Args: args}, true
		},
	})
	engine := &Engine{toolRegistry: registry}
	call := core.ToolCallItem{ID: "1", Name: "capability", Args: map[string]any{"query": "x"}}

	var denied []protocol.StepEvent
	deniedCfg := RunConfig{
		Profile:    Profile{Name: "limited", Tools: []string{"capability"}},
		OnToolCall: func(ev protocol.StepEvent) { denied = append(denied, ev) },
	}
	testutil.Check(t, newTestRun(t, engine, deniedCfg).executeToolBatch([]core.ToolCallItem{call}))
	if len(denied) != 1 || denied[0].Action != protocol.StepActionToolBlocked || denied[0].ToolName != "mcp__demo__lookup" {
		t.Fatalf("denied events = %+v", denied)
	}

	var allowed []protocol.StepEvent
	allowedCfg := RunConfig{
		Profile:    Profile{Name: "limited", Tools: []string{"capability", "mcp__demo__lookup"}},
		OnToolCall: func(ev protocol.StepEvent) { allowed = append(allowed, ev) },
	}
	testutil.Check(t, newTestRun(t, engine, allowedCfg).executeToolBatch([]core.ToolCallItem{call}))
	if len(allowed) != 2 || allowed[0].ToolName != "mcp__demo__lookup" || allowed[1].ToolName != "mcp__demo__lookup" {
		t.Fatalf("allowed events = %+v", allowed)
	}
}

func TestExecuteToolBatchReadIsolation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		local bool
	}{
		{"shared audit read", false},
		{"own read", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "existing.go")
			if err := os.WriteFile(path, []byte("package existing\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			shared, guard := newRunGuard(), newRunGuard()
			reader := shared
			if tc.local {
				reader = guard
			}
			reader.RecordTool(policy.ToolResult{Name: "read", Args: map[string]any{"path": path}, Output: "ok"})
			registry := tools.New()
			registry.Register(testProxyTool{name: "edit"})
			engine := &Engine{toolRegistry: registry}
			var events []protocol.StepEvent
			cfg := RunConfig{
				Profile: Profile{Name: "coder", Tools: []string{"edit"}},
				Policy:  shared, guard: guard,
				OnToolCall: func(ev protocol.StepEvent) { events = append(events, ev) },
			}
			testutil.Check(t, newTestRun(t, engine, cfg).executeToolBatch(
				[]core.ToolCallItem{{ID: "1", Name: "edit", Args: map[string]any{"path": path}}}))
			if !tc.local {
				if len(events) != 1 || events[0].Action != protocol.StepActionToolBlocked || !strings.Contains(events[0].Output, "请先 Read") {
					t.Fatalf("expected actor-local read-before-write block, got %+v", events)
				}
				return
			}
			if len(events) != 2 || events[0].Action != protocol.StepActionToolStart || events[1].Action != protocol.StepActionExecuteTool {
				t.Fatalf("expected own read to allow edit, got %+v", events)
			}
			if snapshot := shared.Snapshot(); len(snapshot.ReadFiles) != 0 || snapshot.ToolEventCount != 1 {
				t.Fatalf("shared audit snapshot = %+v", snapshot)
			}
		})
	}
}

func TestSubagentPolicyBlockRequiresReadBeforeEdit(t *testing.T) {
	dir := t.TempDir()
	const path = "existing.go"
	if err := os.WriteFile(filepath.Join(dir, path), []byte("package existing\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gov := policy.New()
	builtin.Register(gov)
	call := core.ToolCallItem{Name: "edit", Args: map[string]any{"path": path}}
	manager := workspace.New(dir, nil)
	if out := toolpolicy.Check(t.Context(), gov, manager, call); out.Action != policy.Reject || !strings.Contains(out.Reason, "请先 Read") {
		t.Fatalf("decision = %+v, want read-before-write block", out)
	}
	gov.RecordTool(policy.ToolResult{Name: "read", Args: map[string]any{"path": path}, Output: "ok"})
	if out := toolpolicy.Check(t.Context(), gov, manager, call); out.Action != policy.Continue || out.Reason != "" {
		t.Fatalf("decision after dedicated read = %+v, want allow", out)
	}
}

func TestDelegatedJevJudgmentsAndPreviews(t *testing.T) {
	registry := tools.New()
	shell := &countingTool{name: "shell"}
	web := &countingTool{name: "web_fetch"}
	registry.Register(shell)
	registry.Register(web)
	parent := runner.NewExecutor(registry)
	parent.SetProjectStore(t.TempDir())
	parent.SetPermissionMode(permission.ModeAuto)
	shellJudged, webJudged, executed := 0, 0, 0
	parent.SetBashAutoJudge(func(context.Context, string) (bool, bool) { shellJudged++; return false, true })
	parent.SetWebAutoJudge(func(context.Context, string) (bool, bool) { webJudged++; return true, true })
	parent.SetShellExecutedHook(func(string) { executed++ })
	var previews []protocol.StepEvent
	var approvals []protocol.ConfirmRequest
	cfg := RunConfig{
		ConfigurePermissions: parent.ChildPermissions(),
		ConfirmFn: func(req protocol.ConfirmRequest) protocol.ConfirmReply {
			approvals = append(approvals, req)
			return protocol.Deny()
		},
		OnToolCall: func(ev protocol.StepEvent) { previews = append(previews, ev) },
	}
	engine := &Engine{toolRegistry: registry}
	child, finish := engine.newExecutor(cfg)
	defer finish()
	result := child.ExecuteBatch(context.Background(), []core.ToolCallItem{{ID: "shell1", Name: "shell", Args: map[string]any{"command": "make all"}}})
	if len(result) != 1 || result[0].Error != "" || shell.calls != 1 || shellJudged != 1 || executed != 1 {
		t.Fatalf("shell delegation failed: results=%+v calls=%d judged=%d executed=%d", result, shell.calls, shellJudged, executed)
	}
	child.ExecuteBatch(context.Background(), []core.ToolCallItem{{ID: "web1", Name: "web_fetch", Args: map[string]any{"url": "https://example.com"}}})
	if webJudged != 1 || web.calls != 0 || len(approvals) != 1 {
		t.Fatalf("web gate not inherited: judged=%d ran=%d approvals=%+v", webJudged, web.calls, approvals)
	}
	if len(previews) != 2 || previews[0].CallID != "shell1" || previews[0].Action != protocol.StepActionToolPreview || previews[0].Decision != protocol.ToolDecisionJevSafe || previews[1].CallID != "web1" || previews[1].Decision != protocol.ToolDecisionJevURLRisky {
		t.Fatalf("missing delegated previews: %+v", previews)
	}
}

func TestSubagentPermissionHooksUseParentObserverAndChildActor(t *testing.T) {
	gov := policy.New()
	observed := 0
	if err := gov.Register(policy.Hook{Name: "denied", Point: policy.PermissionDenied, Run: func(_ context.Context, state policy.State) (*policy.Result, error) {
		observed++
		if state.Facts().ActorID != "task-child" {
			t.Errorf("actor=%q", state.Facts().ActorID)
		}
		return nil, nil
	}}); err != nil {
		t.Fatal(err)
	}
	engine := New(Config{LLM: &scriptedLLM{}, Tools: tools.New(testProxyTool{name: "shell"})})
	executor, cleanup := engine.newExecutor(RunConfig{SubagentID: "task-child", Policy: gov, ConfirmFn: func(protocol.ConfirmRequest) protocol.ConfirmReply { return protocol.Deny() }})
	defer cleanup()
	executor.SetPermissionPolicy(permission.PermissionsDecl{Ask: []string{"shell"}}, t.TempDir(), t.TempDir())
	result := executor.ExecuteBatch(t.Context(), []core.ToolCallItem{{ID: "call", Name: "shell", Args: map[string]any{"command": "fixture"}}})[0]
	if result.Error == "" || observed != 1 {
		t.Fatalf("events=%d result=%+v", observed, result)
	}
}

func TestSubagentWithoutApprovalHandlerDoesNotReportUserDenial(t *testing.T) {
	gov := policy.New()
	events := 0
	for _, point := range []policy.HookPoint{policy.PermissionRequest, policy.PermissionDenied} {
		if err := gov.Register(policy.Hook{Name: string(point), Point: point, Run: func(context.Context, policy.State) (*policy.Result, error) { events++; return nil, nil }}); err != nil {
			t.Fatal(err)
		}
	}
	engine := New(Config{LLM: &scriptedLLM{}, Tools: tools.New(testProxyTool{name: "shell"})})
	executor, cleanup := engine.newExecutor(RunConfig{SubagentID: "headless-child", Policy: gov})
	defer cleanup()
	executor.SetPermissionPolicy(permission.PermissionsDecl{Ask: []string{"shell"}}, t.TempDir(), t.TempDir())
	executor.ExecuteBatch(t.Context(), []core.ToolCallItem{{ID: "call", Name: "shell", Args: map[string]any{"command": "fixture"}}})
	if events != 0 {
		t.Fatalf("missing callback fabricated %d approval events", events)
	}
}

func TestIsolatedWorkspaceDoesNotShareFileState(t *testing.T) {
	parent := execution.NewExecutionState()
	root := t.TempDir()
	parentPath := filepath.Join(root, "parent.txt")
	childPath := filepath.Join(root, "child.txt")
	for _, path := range []string{parentPath, childPath} {
		if err := os.WriteFile(path, []byte("base"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	parent.FileCache.Put(parentPath, []string{"base"}, sha256.Sum256([]byte("base")))
	engine := &Engine{toolRegistry: tools.New()}
	child, cleanup := engine.newExecutor(RunConfig{IsolatedWorkspace: true, SubagentID: "isolated", ToolState: parent})
	state := child.ExecutionState()
	if _, ok := state.FileCache.Lines(parentPath, sha256.Sum256([]byte("base"))); ok {
		t.Fatal("inherited parent read state")
	}
	if state.Checkpoints != nil {
		t.Fatal("shared parent rewind")
	}
	state.FileCache.Put(childPath, []string{"base"}, sha256.Sum256([]byte("base")))
	cleanup()
	if _, ok := parent.FileCache.Lines(childPath, sha256.Sum256([]byte("base"))); ok {
		t.Fatal("merged isolated read state into parent")
	}
}

type failingInspect struct{ testProxyTool }

func (f failingInspect) Execute(context.Context, map[string]any) (core.ToolOutput, error) {
	return core.ToolOutput{}, errors.New("input missing")
}

func TestWorkerEscalatesAfterRepeatedFailure(t *testing.T) {
	call := func(id string) []types.StreamToken {
		return []types.StreamToken{{ToolCallDelta: &types.ToolCallDelta{ID: id, Name: "inspect", Arguments: "{}"}}}
	}
	model := &scriptedLLM{scripts: [][]types.StreamToken{call("one"), call("two"), {{Content: "input missing"}}, stageHandoff()}}
	engine := New(Config{LLM: model, Tools: tools.New(failingInspect{testProxyTool{"inspect"}})})
	result, err := engine.Run(t.Context(), RunConfig{Profile: Profile{Name: "worker", Tools: []string{"inspect"}}, Prompt: "inspect"})
	if err != nil || result.Status != StatusPartial || result.Handoff == nil {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	for i, messages := range model.messages {
		// Runtime hints stay in the cached history. Only count fresh insertions.
		count := 0
		for _, m := range messages {
			count += strings.Count(m.Content, "repeated_failure")
		}
		want := 0
		if i >= 2 {
			want = 1
		}
		if count != want {
			t.Fatalf("turn=%d unexpected guidance", i)
		}
	}
	last := model.messages[3]
	if !strings.Contains(last[len(last)-1].Content, "next_action") {
		t.Fatal("incorrect handoff guidance")
	}
}

func TestWorkerToolsApplyToBothProxyAndTarget(t *testing.T) {
	for _, target := range []string{taskToolName, "task_batch", "compose", submitResultToolName, "read"} {
		allowed := workerTools([]string{"proxy", target})
		call := core.ToolCallItem{Name: "proxy", EffectiveName: target}
		if profileAllowsCall(allowed, call) != (target == "read") {
			t.Errorf("unexpected worker access to %s", target)
		}
	}
}

func TestReviewSearchReadsThroughWorker(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "case.txt"), []byte("before\nneedle 中文\nafter\nnot included\n"), 0600); err != nil {
		t.Fatal(err)
	}
	registry := tools.New(&read.ReadTool{}, contextrefs.New())
	registry.SetWorkspace(workspace.New(dir, nil))
	state := execution.NewExecutionState()
	state.OutputStore = core.NewOutputStore(t.TempDir())
	cfg := RunConfig{ReviewOnly: true, SessionID: "parent", SubagentID: "child", AttemptID: "attempt", ToolState: state, Profile: Profile{Name: "executor", Tools: []string{"read", "context_refs"}}, Prompt: "review"}
	model := &scriptedLLM{scripts: [][]types.StreamToken{
		{{ToolCallDelta: &types.ToolCallDelta{ID: "open", Name: "read", Arguments: `{"path":"case.txt"}`}}},
		{{ToolCallDelta: &types.ToolCallDelta{ID: "lookup", Name: "context_refs", Arguments: `{"action":"find_read","query":"needle"}`}}},
		completionScript(),
	}}
	_, err := New(Config{LLM: model, Tools: registry}).Run(t.Context(), cfg)
	if err != nil || model.calls != 3 {
		t.Fatalf("calls=%d err=%v", model.calls, err)
	}
	for _, m := range model.messages[2] {
		if m.ToolCallID == "lookup" {
			if m.IsError || !strings.Contains(m.Content, "case.txt#") || !strings.Contains(m.Content, "2:needle 中文") || strings.Contains(m.Content, "not included") || m.ReadID != "" {
				t.Fatalf("unexpected preview %q", m.Content)
			}
			return
		}
	}
	t.Fatal("missing lookup")
}

func TestPreviewScope(t *testing.T) {
	var p readPreviews
	good := types.Message{Role: "tool", ReadID: "r", Content: "[a#1]\n1:needle"}
	p.replace([]types.Message{good, good, {Role: "tool", Content: "[b#2]\n1:needle"}, {Role: "tool", ReadID: "e", IsError: true, Content: "[e#1]\n1:needle"}, {Role: "assistant", Content: "needle"}})
	if got := p.find("needle"); got != "[a#1]\n1:needle\n" {
		t.Fatal(got)
	}
	p.replace(nil)
	if strings.Contains(p.find("needle"), "needle") {
		t.Fatal("stale read")
	}
}

func TestPreviewSearchLongLinesAndTruncation(t *testing.T) {
	var p readPreviews
	p.replace([]types.Message{{Role: "tool", ReadID: "id", Content: "[Tool output truncated. Full result: private]\n[file#abc]\n123:" + strings.Repeat("长", 300) + "needle\n"}})
	if got := p.find("needle"); !strings.Contains(got, "123:…needle") || strings.Contains(got, "private") {
		t.Fatal(got)
	}
	p.replace([]types.Message{{Role: "tool", ReadID: "id", Content: "[file#abc]\n1:n\n2:n\n3:n\n4:n\n5:n\n6:n\n7:n\n8:n\n9:n"}})
	if got := p.find(":n"); strings.Count(got, "[file#abc]") != 8 || !strings.Contains(got, "omitted") {
		t.Fatal(got)
	}
}

func TestWorkerCanReadAfterRecheckingAtIntervalBoundary(t *testing.T) {
	dir := t.TempDir()
	registry := tools.New(&read.ReadTool{})
	registry.SetWorkspace(workspace.New(dir, nil))
	model := &scriptedLLM{}
	for i, key := range "abcdefghabcdx" {
		name := string(key) + ".txt"
		if err := os.WriteFile(filepath.Join(dir, name), []byte("receipt "+string(key)), 0600); err != nil {
			t.Fatal(err)
		}
		model.scripts = append(model.scripts, []types.StreamToken{{ToolCallDelta: &types.ToolCallDelta{ID: fmt.Sprintf("read-%d", i), Name: "read", Arguments: fmt.Sprintf(`{"path":%q}`, name)}}})
	}
	model.scripts = append(model.scripts, completionScript())
	cfg := RunConfig{StepCheckpoint: 12, Profile: Profile{Name: "executor", MaxSteps: 24, Tools: []string{"read"}}, Prompt: "inspect"}
	result, err := New(Config{LLM: model, Tools: registry}).Run(t.Context(), cfg)
	if err != nil || result.Status != StatusCompleted || model.calls != 14 || !messagesContainText(model.messages[13], "receipt x") {
		t.Fatalf("steps=%d err=%v result=%+v", model.calls, err, result)
	}
}

func TestSharedSubagentAppendsModifiedFilesSummary(t *testing.T) {
	dir := t.TempDir()
	reg := tools.New()
	reg.SetWorkspace(workspace.New(dir, nil))
	run := &engineRun{engine: &Engine{toolRegistry: reg}, state: newRunState()}
	run.recordModifiedFile(map[string]any{"path": filepath.Join(dir, "pkg", "a.go")}, core.ToolCallResult{
		Evidence: protocol.ToolEvidence{FileChanged: true},
	})
	run.recordModifiedFile(map[string]any{"path": filepath.Join(dir, "pkg", "a.go")}, core.ToolCallResult{
		Evidence: protocol.ToolEvidence{FileChanged: true},
	})
	run.recordModifiedFile(map[string]any{"path": "pkg/b.go"}, core.ToolCallResult{
		Evidence: protocol.ToolEvidence{FileChanged: true},
	})
	run.recordModifiedFile(map[string]any{"path": "pkg/failed.go"}, core.ToolCallResult{
		Error:    "write failed",
		Evidence: protocol.ToolEvidence{FileChanged: true},
	})
	res := &Result{Content: "done"}
	run.appendSharedModifiedFiles(res)
	want := "done\n[Workspace files modified: pkg/a.go, pkg/b.go]"
	if res.Content != want {
		t.Fatalf("shared modified files = %q, want %q", res.Content, want)
	}
	// Isolated worktrees rely on [Worktree retained: ...] and must not duplicate the note.
	isoRun := &engineRun{engine: &Engine{toolRegistry: reg}, cfg: RunConfig{IsolatedWorkspace: true}, state: newRunState()}
	isoRun.recordModifiedFile(map[string]any{"path": "pkg/a.go"}, core.ToolCallResult{Evidence: protocol.ToolEvidence{FileChanged: true}})
	isoRes := &Result{Content: "done"}
	isoRun.appendSharedModifiedFiles(isoRes)
	if isoRes.Content != "done" {
		t.Fatalf("isolated run should not append shared modified files note: %q", isoRes.Content)
	}
}
