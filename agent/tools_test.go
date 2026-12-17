package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/agent/internal/toolpolicy"
	"nekocode/agent/mode"
	"nekocode/agent/policy"
	skill "nekocode/extension/skills"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	tools "nekocode/tools"
	"nekocode/tools/core"
	"nekocode/tools/permission"
)

type previewIsolationTool struct {
	evidenceCountingTool
	name string
}

func (f *previewIsolationTool) Name() string { return f.name }

func TestToolStartUsesPreparedPerCallPreviews(t *testing.T) {
	a := newTestAgent()
	a.deps.toolExecutor.SetPermissionMode(permission.ModeFull)
	for _, name := range []string{"first", "blocked", "second"} {
		a.deps.toolRegistry.RegisterWithOptions(&previewIsolationTool{name: name}, tools.RegistrationOptions{
			Preview: func(context.Context, map[string]any) string {
				if name == "blocked" {
					t.Error("blocked tool preview was generated")
				}
				return name + " preview"
			},
		})
	}
	a.deps.toolRegistry.RegisterWithOptions(&previewIsolationTool{name: "proxy"}, tools.RegistrationOptions{
		ResolveTarget: func(map[string]any) (tools.CallTarget, bool) {
			return tools.CallTarget{Name: "lookup", Args: map[string]any{"query": "topic", "_preview": "unverified target preview"}}, true
		},
		Preview: func(context.Context, map[string]any) string { return "authorized preview" },
	})
	testutil.Check(t, a.deps.gov.Register(policy.Hook{Name: "block-preview-fixture", Point: policy.PreToolUse, Run: func(_ context.Context, s policy.State) (*policy.Result, error) {
		if s.Facts().Tool.Name == "blocked" {
			return &policy.Result{Decision: &policy.Decision{Action: policy.Reject, Reason: "blocked by fixture"}}, nil
		}
		return nil, nil
	}}))
	shared := map[string]any{"value": "original"}
	calls := []core.ToolCallItem{
		{ID: "first", Name: "first", Args: shared},
		{ID: "blocked", Name: "blocked", Args: shared},
		{ID: "second", Name: "second", Args: shared},
		{ID: "proxy", Name: "proxy", Args: shared},
	}
	starts := make(map[string]string)
	a.toolRunner.executeAndFeedback(calls, "", func(ev protocol.StepEvent) {
		if ev.Action == protocol.StepActionToolStart || ev.Action == protocol.StepActionToolBlocked {
			starts[ev.CallID] = ev.Output
		}
	})
	for id, want := range map[string]string{"first": "first preview", "blocked": "blocked by fixture", "second": "second preview", "proxy": "authorized preview"} {
		if starts[id] != want {
			t.Errorf("start %s preview = %q, want %q", id, starts[id], want)
		}
	}
	if shared["_preview"] != nil {
		t.Fatal("preview preparation modified shared input arguments")
	}
}

func TestApplyPostToolHooksForwardsStopResult(t *testing.T) {
	a := newTestAgent()
	testutil.Check(t, a.deps.gov.Register(policy.Hook{
		Name:  "stop",
		Point: policy.PostToolBatch,
		Run: func(context.Context, policy.State) (*policy.Result, error) {
			stop := policy.StopCompleted
			return &policy.Result{Decision: &policy.Decision{Action: policy.Terminate, StopReason: stop}}, nil
		},
	}))

	results := a.deps.gov.RecordTools([]policy.ToolResult{{Name: "write"}})
	if !a.toolRunner.applyPolicyResults(results) {
		t.Fatal("expected PostToolBatch stop")
	}
	if a.run.stopReason != policy.StopCompleted {
		t.Fatalf("stopReason = %q, want %q", a.run.stopReason, policy.StopCompleted)
	}
}

func TestFilterToolCallsAppliesPreToolPolicyBlock(t *testing.T) {
	a := newTestAgent()
	testutil.Check(t, a.deps.gov.Register(policy.Hook{
		Name:  "block-read",
		Point: policy.PreToolUse,
		Run: func(_ context.Context, s policy.State) (*policy.Result, error) {
			return &policy.Result{Decision: &policy.Decision{Action: policy.Reject,
				Reason: "read blocked",
			}}, nil
		},
	}))

	filtered := a.toolRunner.filterToolCalls(t.Context(), []core.ToolCallItem{
		{Name: "read", Args: map[string]any{"path": "x.go"}},
	})

	if len(filtered.Allowed) != 0 {
		t.Fatalf("allowed = %d, want 0", len(filtered.Allowed))
	}
	if got := filtered.Blocked[0].Error; got != "read blocked" {
		t.Fatalf("blocked reason = %q, want read blocked", got)
	}
}

func TestGovernanceDecisionMatchesBlockedEventAndTranscript(t *testing.T) {
	a := newTestAgent()
	a.run.identity = protocol.ExecutionIdentity{RunID: "run"}
	a.deps.toolRegistry.Register(&todoReminderTool{})
	testutil.Check(t, a.deps.gov.Register(policy.Hook{Name: "deny", Point: policy.PreToolUse, Run: func(context.Context, policy.State) (*policy.Result, error) {
		return &policy.Result{Decision: &policy.Decision{Action: policy.Reject, Reason: "blocked"}}, nil
	}}))
	var event protocol.StepEvent
	a.toolRunner.executeAndFeedback([]core.ToolCallItem{{ID: "call", Name: "inspect"}}, "", func(ev protocol.StepEvent) {
		if ev.Action == protocol.StepActionToolBlocked {
			event = ev
		}
	})
	snap := a.deps.ctxMgr.Snapshot()
	if event.NonExecution.Schema != 1 || event.NonExecution.Stage != "governance" || event.NonExecution.Execution != a.run.identity || event.NonExecution != snap.Transcript[len(snap.Transcript)-1].NonExecution || snap.Transcript[len(snap.Transcript)-1].ToolEvidence.Schema != 0 {
		t.Fatal("governance decision lost or became physical execution")
	}
}

func TestFilterToolCallsUsesEffectiveDelegatedIdentity(t *testing.T) {
	a := newTestAgent()
	testutil.Check(t, a.deps.gov.Register(policy.Hook{
		Name:  "block-remote-delete",
		Point: policy.PreToolUse,
		Run: func(_ context.Context, s policy.State) (*policy.Result, error) {
			if s.Facts().Tool.Name != "mcp__github__delete_repository" {
				return nil, nil
			}
			return &policy.Result{Decision: &policy.Decision{Action: policy.Reject, Reason: "remote delete blocked"}}, nil
		},
	}))

	filtered := a.toolRunner.filterToolCalls(t.Context(), []core.ToolCallItem{{
		Name:          "capability",
		Args:          map[string]any{"action": "call"},
		EffectiveName: "mcp__github__delete_repository",
		EffectiveArgs: map[string]any{"repo": "demo"},
	}})
	if len(filtered.Allowed) != 0 || filtered.Blocked[0].Error != "remote delete blocked" {
		t.Fatalf("delegated policy identity was lost: %+v", filtered)
	}
}

func TestRecordToolResultsUsesEffectiveDelegatedIdentity(t *testing.T) {
	a := newTestAgent()
	var gotName string
	var gotRepo any
	testutil.Check(t, a.deps.gov.Register(policy.Hook{
		Name:  "capture-remote",
		Point: policy.PostToolUse,
		Run: func(_ context.Context, s policy.State) (*policy.Result, error) {
			gotName = s.Facts().Tool.Name
			gotRepo = s.Facts().Tool.Args["repo"]
			return nil, nil
		},
	}))
	calls := []core.ToolCallItem{{
		ID:            "1",
		Name:          "capability",
		Args:          map[string]any{"action": "call"},
		EffectiveName: "mcp__github__create_issue",
		EffectiveArgs: map[string]any{"repo": "demo"},
	}}
	a.toolRunner.recordToolResults(calls, nil, []core.ToolCallResult{{ID: "1", Name: "mcp__github__create_issue", Output: "ok"}})
	if gotName != "mcp__github__create_issue" || gotRepo != "demo" {
		t.Fatalf("post-tool identity = %q %v", gotName, gotRepo)
	}
}

func TestDraftForExistingFileRelativeToActiveWorkspace(t *testing.T) {
	a := newTestAgent()
	dir := t.TempDir()
	a.deps.toolRegistry.Workspace().Configure(dir, nil)
	const name = "relative_draft_target.txt"
	if err := os.WriteFile(filepath.Join(dir, name), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	filtered := a.toolRunner.filterToolCalls(t.Context(), []core.ToolCallItem{{Name: "write", Args: map[string]any{"path": name, "content": "replacement"}}})
	if len(filtered.Allowed) != 0 || !strings.Contains(filtered.Blocked[0].Error, "reuse=") {
		t.Fatalf("expected blocked write with draft: %+v", filtered)
	}
}

func TestFilterToolCallsReadBeforeWrite(t *testing.T) {
	const header = "package main\n"
	const file = header + "\nfunc main() {\n\tmessage := \"hello\"\n\tprintln(message)\n}\n"
	for _, tc := range []struct {
		name, tool, content, prior, oldText, newText string
		allow                                        bool
	}{
		{name: "unread write", tool: "write", content: header},
		{name: "unread short edit", tool: "edit", content: header, oldText: "main", newText: "app"},
		{name: "unread long edit", tool: "edit", content: file, oldText: strings.TrimSuffix(file, "\n"), newText: header},
		{name: "write after read", tool: "write", content: header, prior: "read", allow: true},
		{name: "new file", tool: "write", allow: true},
		{name: "edit after write", tool: "edit", content: header, prior: "write", oldText: header, newText: header + "\nfunc main() {}\n", allow: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestAgent()
			path := filepath.Join(t.TempDir(), "main.go")
			if tc.content != "" {
				if err := os.WriteFile(path, []byte(tc.content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if tc.prior != "" {
				a.deps.gov.RecordTool(policy.ToolResult{Name: tc.prior, Args: map[string]any{"path": path}})
			}
			args := map[string]any{"path": path}
			if tc.tool == "edit" {
				args["oldString"], args["newString"] = tc.oldText, tc.newText
			}
			got := a.toolRunner.filterToolCalls(t.Context(), []core.ToolCallItem{{Name: tc.tool, Args: args}})
			if tc.allow {
				if len(got.Allowed) != 1 || len(got.Blocked) != 0 {
					t.Fatalf("expected allowed %s, got %+v", tc.tool, got)
				}
			} else if len(got.Allowed) != 0 || len(got.Blocked) != 1 || !strings.Contains(got.Blocked[0].Error, "ledger 中没有该文件的读取记录") {
				t.Fatalf("expected read-before-write rejection, got %+v", got)
			}
		})
	}
}

func TestToolBatchKeepsBlockedAndDispatchedResultsInOrder(t *testing.T) {
	calls := []core.ToolCallItem{
		{ID: "1", Name: "read", Args: map[string]any{"path": "a.go"}},
		{ID: "2", Name: "write", Args: map[string]any{"path": "b.go"}},
		{ID: "3", Name: "shell", Args: map[string]any{"command": "false"}},
		{ID: "4", Name: "edit", Args: map[string]any{"path": "c.go"}},
	}
	blocked := core.NotExecuted(t.Context(), calls[1], "governance", "blocked")
	refused := core.NotExecuted(t.Context(), calls[3], "mode", "executor refused")
	filtered := filteredCalls{AllowedIdx: []int{0, 2, 3}, Blocked: blockedCalls{1: blocked}}
	results := filtered.mergeResults([]core.ToolCallResult{
		{ID: "1", Name: "read", Output: "read ok"},
		{ID: "3", Name: "shell", Error: "command failed: exit status 1"},
		refused,
	})

	var events []protocol.StepEvent
	toolpolicy.EmitResults(calls, results, filtered.AllowedIdx, func(ev protocol.StepEvent) {
		events = append(events, ev)
	})
	if len(events) != 3 || events[0].CallID != "1" || events[1].CallID != "3" || events[2].CallID != "4" {
		t.Fatalf("unexpected completion events: %+v", events)
	}
	if events[0].Output != "read ok" || events[0].IsError || !events[1].IsError || !events[2].IsError || events[2].NonExecution != refused.NonExecution {
		t.Fatalf("incorrect completion results: %+v", events)
	}

	msgs := toolpolicy.Messages(calls, results, nil)
	if len(msgs) != len(calls) {
		t.Fatalf("got %d messages for %d calls", len(msgs), len(calls))
	}
	for i, text := range []string{"read ok", "blocked", "command failed: exit status 1", "executor refused"} {
		m := msgs[i].Message
		if m.ToolCallID != calls[i].ID || m.Content != text || m.IsError != (i != 0) {
			t.Fatalf("message %d: %+v", i, m)
		}
	}
	if msgs[1].Message.NonExecution != blocked.NonExecution || msgs[3].Message.NonExecution != refused.NonExecution {
		t.Fatal("non-execution records lost or reordered")
	}
}

func TestEmitStartCallbacksMarksBlockedCalls(t *testing.T) {
	var events []string
	var blockedOutput string
	calls := []core.ToolCallItem{
		{Name: "read", Args: map[string]any{"path": "x.go"}},
		{Name: "write", Args: map[string]any{"path": "x.go", "_preview": "preview should not show"}},
	}
	blocked := core.NotExecuted(t.Context(), calls[1], "governance", "blocked")
	emitStartCallbacks(calls, blockedCalls{1: blocked}, func(ev protocol.StepEvent) {
		wire, err := json.Marshal(ev)
		if err != nil || strings.Contains(string(wire), "ToolBatchIndex") {
			t.Fatalf("batch position escaped into event JSON: %s (%v)", wire, err)
		}
		if ev.ToolBatchIndex != len(events) {
			t.Fatalf("batch position %d, want %d", ev.ToolBatchIndex, len(events))
		}
		events = append(events, string(ev.Action)+":"+ev.ToolName)
		if ev.Action == protocol.StepActionToolBlocked {
			blockedOutput = ev.Output
		}
	})

	if got, want := strings.Join(events, ","), "tool_start:read,tool_blocked:write"; got != want {
		t.Fatalf("events = %q, want %q", got, want)
	}
	if blockedOutput != "blocked" {
		t.Fatalf("blocked output = %q, want reason", blockedOutput)
	}
}

func TestEmitStartCallbacksUsesEffectiveDelegatedIdentity(t *testing.T) {
	var got protocol.StepEvent
	emitStartCallbacks([]core.ToolCallItem{{
		ID:            "1",
		Name:          "capability",
		Args:          map[string]any{"action": "call"},
		EffectiveName: "mcp__github__create_issue",
		EffectiveArgs: map[string]any{"repo": "demo"},
	}}, nil, func(ev protocol.StepEvent) { got = ev })
	if got.ToolName != "mcp__github__create_issue" || !strings.Contains(got.ToolArgs, "demo") {
		t.Fatalf("start callback identity = %+v", got)
	}
}

func TestSkillLoadedStateFollowsContextDelivery(t *testing.T) {
	for _, deferred := range []bool{false, true} {
		name := "immediate"
		if deferred {
			name = "deferred_reload"
		}
		t.Run(name, func(t *testing.T) {
			a := newTestAgent()
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: delivery-test\ndescription: test\n---\nComplete instructions."), 0600); err != nil {
				t.Fatal(err)
			}
			mgr := skill.NewWithDirs(a.deps.ctxMgr, a.deps.toolRegistry, 128000, []string{dir})
			mgr.Reload()
			if deferred {
				a.deps.ctxMgr.SetSystemPrompt(strings.Repeat("x", 512000))
			}
			a.toolRunner.executeAndFeedback([]core.ToolCallItem{{ID: "skill-call", Name: "skill", Args: map[string]any{"name": "delivery-test"}}}, "", nil)
			snap := a.deps.ctxMgr.Snapshot()
			var delivered bool
			for _, msg := range snap.Messages {
				if msg.ToolCallID == "skill-call" {
					if msg.IsError {
						t.Fatalf("skill failed: %s", msg.Content)
					}
					delivered = msg.Source != core.DeferredOutputSource
				}
			}
			if delivered == deferred {
				t.Fatal("fixture delivery status is wrong")
			}
			if !deferred {
				if !mgr.LoadedSet()["delivery-test"] {
					t.Fatal("successfully delivered skill was not marked loaded")
				}
				return
			}
			if mgr.LoadedSet()["delivery-test"] {
				t.Fatal("deferred skill marked loaded before delivery")
			}
			data, err := json.Marshal(snap)
			if err != nil {
				t.Fatal(err)
			}
			var loaded ctxmgr.ManagerSnapshot
			if err := json.Unmarshal(data, &loaded); err != nil {
				t.Fatal(err)
			}
			restored := ctxmgr.New(ctxmgr.Config{ContextWindow: 128000})
			restored.SetOutputStore(a.deps.toolExecutor.ExecutionState().OutputStore)
			restoredMgr := skill.NewWithDirs(restored, a.deps.toolRegistry, 128000, []string{dir})
			restoredMgr.Reload()
			restored.Restore(loaded)
			restored.SetSystemPrompt("small")
			if _, err := restored.Summarize(context.Background()); err != nil {
				t.Fatal(err)
			}
			if !restoredMgr.LoadedSet()["delivery-test"] {
				t.Fatal("restored delivery was not marked loaded")
			}
		})
	}
}

func TestCanonicalStopCancelsEntireToolBatch(t *testing.T) {
	a := newTestAgent()
	testutil.Check(t, a.deps.gov.Register(policy.Hook{Name: "terminate", Point: policy.PreToolUse, Run: func(_ context.Context, s policy.State) (*policy.Result, error) {
		if s.Facts().Tool.Name == "write" {
			return &policy.Result{Decision: &policy.Decision{Action: policy.Terminate, Reason: "stop now"}}, nil
		}
		return nil, nil
	}}))
	out := a.toolRunner.filterToolCalls(t.Context(), []core.ToolCallItem{{Name: "read"}, {Name: "write"}, {Name: "edit"}})
	if !a.run.hookStopped || len(out.Allowed) != 0 || len(out.Blocked) != 3 || a.run.err == nil {
		t.Fatalf("filter=%+v error=%v", out, a.run.err)
	}
}

func TestCompletionEvidenceObserverCannotChangeTranscriptReceipt(t *testing.T) {
	evidence := protocol.ToolEvidence{Schema: 1, Executions: []protocol.ExecutionReceipt{{ID: "physical", Tool: "shell", Status: "error"}}, ReturnedHash: "delivery"}
	var observed protocol.ToolEvidence
	calls := []core.ToolCallItem{{ID: "call", Name: "shell"}}
	results := []core.ToolCallResult{{ID: "call", Name: "shell", Error: "failed", Evidence: evidence}}
	toolpolicy.EmitResults(calls, results, []int{0}, func(event protocol.StepEvent) {
		observed = event.Evidence.Clone()
		event.Evidence.Executions[0].ID = "observer-mutated"
	})
	if len(observed.Executions) != 1 || observed.Executions[0].ID != "physical" || observed.ReturnedHash != "delivery" || observed.Admission != "" {
		t.Fatalf("wrong delivery: %+v", observed)
	}
	messages := toolpolicy.Messages(calls, results, nil)
	if messages[0].Message.ToolEvidence.Executions[0].ID != "physical" || evidence.Executions[0].ID != "physical" {
		t.Fatal("observer modified authoritative receipt")
	}
}

func TestCoordinatorBlocksBeforeToolHooksAndPreviews(t *testing.T) {
	a := newTestAgent()
	a.deps.toolExecutor.SetFullAccess(true)
	d, _ := mode.Resolve(mode.SuperAgent)
	if _, err := a.deps.toolExecutor.BindInteractionMode(d.Snapshot); err != nil {
		t.Fatal(err)
	}
	previews, hooks := 0, 0
	a.deps.toolRegistry.RegisterWithOptions(&previewIsolationTool{name: "forbidden"}, tools.RegistrationOptions{
		Preview: func(context.Context, map[string]any) string { previews++; return "private content" },
	})
	for _, point := range []policy.HookPoint{policy.PreToolUse, policy.PostToolUse} {
		testutil.Check(t, a.deps.gov.Register(policy.Hook{Name: string(point), Point: point, Run: func(context.Context, policy.State) (*policy.Result, error) { hooks++; return nil, nil }}))
	}
	blocked := false
	a.toolRunner.executeAndFeedback([]core.ToolCallItem{{ID: "forbidden", Name: "forbidden"}}, "", func(ev protocol.StepEvent) {
		if ev.Action == protocol.StepActionToolBlocked {
			blocked = true
			if ev.NonExecution.Stage != "mode" {
				t.Errorf("mode block mislabeled %q", ev.NonExecution.Stage)
			}
		}
	})
	if previews != 0 || hooks != 0 || !blocked {
		t.Fatalf("blocked tool triggered front-end operations: previews=%d hooks=%d blocked=%v", previews, hooks, blocked)
	}
}

func TestUnknownToolIsNotReportedAsModeRestriction(t *testing.T) {
	for _, id := range []mode.ID{mode.Plan, mode.SuperAgent} {
		t.Run(string(id), func(t *testing.T) {
			a := newTestAgent()
			definition, _ := mode.Resolve(id)
			if _, err := a.deps.toolExecutor.BindInteractionMode(definition.Snapshot); err != nil {
				t.Fatal(err)
			}
			filtered := a.toolRunner.filterToolCalls(t.Context(), []core.ToolCallItem{{ID: "unknown", Name: "does_not_exist"}})
			if filtered.Blocked[0].NonExecution.Stage != "dispatch" || filtered.Blocked[0].Error == "" {
				t.Fatalf("unknown tool misclassified: %+v", filtered)
			}
		})
	}
}
