package subagent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/agent/policy"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools"
	"nekocode/tools/core"
	runner "nekocode/tools/executor"
	"nekocode/tools/shell"
	"nekocode/tools/workspace"
)

func TestExecutionIdentitySeparatesAttemptsAndPreservesParent(t *testing.T) {
	model := &scriptedLLM{scripts: [][]types.StreamToken{completionScript(), completionScript(), completionScript()}}
	engine := New(Config{LLM: model, Tools: tools.New()})
	parent := protocol.ExecutionIdentity{RunID: "parent-run", TaskID: "parent-task", AttemptID: "parent-attempt"}
	ctx := protocol.WithExecutionIdentity(t.Context(), parent)
	cfg := RunConfig{SubagentID: "task", Prompt: "check", Profile: Profile{Name: "explore"}}
	for _, id := range []string{"first-attempt", "second-attempt"} {
		cfg.AttemptID = id
		if _, err := engine.Run(ctx, cfg); err != nil {
			t.Fatal(err)
		}
	}
	first := protocol.ExecutionFromContext(model.contexts[0])
	second := protocol.ExecutionFromContext(model.contexts[1])
	if first.RunID != parent.RunID || second.RunID != parent.RunID || first.TaskID != cfg.SubagentID || first.AttemptID == "" || second.AttemptID == "" || first.AttemptID == second.AttemptID {
		t.Fatalf("child attempts reused or lost identity: %+v / %+v", first, second)
	}
	if protocol.ExecutionFromContext(ctx) != parent {
		t.Fatal("child mutated its parent's execution scope")
	}
	cfg.AttemptID = ""
	if _, err := engine.Run(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if got := protocol.ExecutionFromContext(model.contexts[2]); got != (protocol.ExecutionIdentity{RunID: parent.RunID, TaskID: cfg.SubagentID}) {
		t.Fatalf("engine invented or inherited a durable attempt: %+v", got)
	}
}

func TestSubagentPolicyDiagnosticUsesGuardNotParent(t *testing.T) {
	model := &scriptedLLM{scripts: [][]types.StreamToken{completionScript()}}
	engine := New(Config{LLM: model, Tools: tools.New()})
	parent := policy.New()
	testutil.Check(t, parent.Register(policy.Hook{Name: "custom-parent", Point: policy.PreModel, Run: func(context.Context, policy.State) (*policy.Result, error) { return nil, nil }}))
	ctx := protocol.WithPolicyConfiguration(t.Context(), parent.Configuration())
	if _, err := engine.Run(ctx, RunConfig{Prompt: "check", Profile: Profile{Name: "explore"}, Policy: parent}); err != nil {
		t.Fatal(err)
	}
	got := protocol.PolicyConfigurationFromContext(model.contexts[0])
	expected := newRunGuard().Configuration()
	if got != expected || got.Hash == parent.Configuration().Hash {
		t.Fatalf("subagent diagnostic inherited parent policy: %+v", got)
	}
}

func TestSubagentBindsActualProfileAndSkillRequest(t *testing.T) {
	model := &scriptedLLM{scripts: [][]types.StreamToken{completionScript(), completionScript()}}
	engine := New(Config{LLM: model, Tools: tools.New()})
	cfg := RunConfig{Prompt: "check", Profile: Profile{Name: "explore", Skills: []string{"selected"}}, SkillContents: []string{"workflow-sentinel"}}
	parent := protocol.WithProfileConfiguration(t.Context(), "parent-profile")
	for _, limit := range []int{1, 2} {
		cfg.Profile.MaxSteps = limit
		if _, err := engine.Run(parent, cfg); err != nil {
			t.Fatal(err)
		}
		ctx := model.contexts[len(model.contexts)-1]
		if protocol.ProfileConfigurationFromContext(ctx) != cfg.Profile.ConfigurationHash() {
			t.Fatal("subagent lost actual profile declaration")
		}
		present := false
		for _, msg := range model.messages[len(model.messages)-1] {
			if strings.Contains(msg.Content, "workflow-sentinel") {
				present = true
				if msg.Role != "user" || msg.Source != types.MessageSourceSkillWorkflow {
					t.Fatal("workflow diagnostic provenance lost")
				}
			}
		}
		if !present {
			t.Fatal("workflow missing from actual model request")
		}
	}
	if protocol.ProfileConfigurationFromContext(model.contexts[0]) == protocol.ProfileConfigurationFromContext(model.contexts[1]) {
		t.Fatal("profile limit change invisible")
	}
	if protocol.ProfileConfigurationFromContext(parent) != "parent-profile" {
		t.Fatal("child mutated parent diagnostic")
	}
}

func TestSubagentSamplesItsOwnAccess(t *testing.T) {
	model := &scriptedLLM{scripts: [][]types.StreamToken{completionScript()}}
	engine := New(Config{LLM: model, Tools: tools.New()})
	parent := protocol.WithAccessObservation(t.Context(), protocol.AccessObservation{Schema: 99, Mode: "parent"})
	cfg := RunConfig{Prompt: "check", Profile: Profile{Name: "explore"}, ConfigurePermissions: func(executor *runner.Executor) { executor.SetFullAccess(true) }}
	if _, err := engine.Run(parent, cfg); err != nil {
		t.Fatal(err)
	}
	got := protocol.AccessObservationFromContext(model.contexts[0])
	if got.Schema != 1 || got.Mode != "full" || got.WorkspaceHash == "" {
		t.Fatalf("child access missing: %+v", got)
	}
	if protocol.AccessObservationFromContext(parent).Mode != "parent" {
		t.Fatal("child mutated parent observation")
	}
}

func TestDelegatedSkillAdmissionsAreRecordedOncePerPreparedAttempt(t *testing.T) {
	model := &scriptedLLM{scripts: [][]types.StreamToken{{{Content: "progress"}}, completionScript(), {{Content: "progress"}}, completionScript()}}
	engine := New(Config{LLM: model, Tools: tools.New()})
	var latest ctxmgr.ManagerSnapshot
	var admissions []types.SkillDelivery
	cfg := RunConfig{SubagentID: "task", Prompt: "inspect", Profile: Profile{Name: "explore"}, SkillNames: []string{"resolved-review"}, SkillContents: []string{"workflow body"}, SaveContext: func(snap ctxmgr.ManagerSnapshot, _, _ string, _ AttemptUsage) error {
		latest = snap
		for _, m := range snap.Transcript {
			if m.SkillDelivery.Schema != 0 {
				admissions = append(admissions, m.SkillDelivery)
				if m.Content != "" {
					t.Fatal("workflow body duplicated in admission event")
				}
			}
		}
		return nil
	}}
	for _, attempt := range []string{"one", "two"} {
		cfg.AttemptID = attempt
		admissions = nil
		if _, err := engine.Run(t.Context(), cfg); err != nil {
			t.Fatal(err)
		}
		if len(admissions) != 1 {
			t.Fatalf("duplicate/missing admission for %s: %d", attempt, len(admissions))
		}
		d := admissions[0]
		if d.Name != "resolved-review" || d.Source != "delegated" || d.ContentHash != types.SkillContentHash("workflow body") {
			t.Fatalf("invalid delegated admission: %+v", d)
		}
		for _, m := range latest.Messages {
			if m.SkillDelivery.Schema != 0 {
				t.Fatal("admission-only record entered model context")
			}
		}
	}
	model = &scriptedLLM{}
	engine = New(Config{LLM: model, Tools: tools.New()})
	admissions = nil
	cfg.ContextWindow = 4000
	cfg.SkillContents = []string{strings.Repeat("x", 50000)}
	if _, err := engine.Run(t.Context(), cfg); err == nil {
		t.Fatal("oversized workflow accepted")
	}
	if len(admissions) != 0 {
		t.Fatal("failed request fabricated workflow admission")
	}
	if model.calls != 0 {
		t.Fatal("oversized request reached provider")
	}
	cfg.SkillNames = []string{"one", "two"}
	if _, err := engine.Run(t.Context(), cfg); err == nil {
		t.Fatal("mismatched resolved names accepted")
	}
}

func TestSubagentSavesReceiptWithOwnAttemptIdentity(t *testing.T) {
	registry := tools.New(testProxyTool{name: "inspect"})
	model := &scriptedLLM{scripts: [][]types.StreamToken{
		{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "same-call", Name: "inspect", Arguments: `{}`}}}, completionScript(),
	}}
	var evidence, observed protocol.ToolEvidence
	cfg := RunConfig{SessionID: "parent", SubagentID: "child", AttemptID: "child-attempt", Profile: Profile{Name: "custom", Tools: []string{"inspect"}}, OnToolCall: func(event protocol.StepEvent) {
		if event.Action == protocol.StepActionExecuteTool {
			observed = event.Evidence.Clone()
			event.Evidence.Executions[0].ID = "observer-mutated"
		}
	}, SaveContext: func(snapshot ctxmgr.ManagerSnapshot, _, _ string, _ AttemptUsage) error {
		for _, msg := range snapshot.Transcript {
			if msg.ToolCallID == "same-call" {
				evidence = msg.ToolEvidence
			}
		}
		return nil
	}}
	result, err := New(Config{LLM: model, Tools: registry}).Run(protocol.WithExecutionIdentity(t.Context(), protocol.ExecutionIdentity{RunID: "parent-run", AttemptID: "parent-attempt"}), cfg)
	if err != nil || result.Status != StatusCompleted {
		t.Fatalf("%+v %v", result, err)
	}
	if len(evidence.Executions) != 1 || evidence.Executions[0].Execution != (protocol.ExecutionIdentity{RunID: "parent-run", TaskID: "child", AttemptID: "child-attempt"}) {
		t.Fatalf("wrong child evidence: %+v", evidence)
	}
	if len(observed.Executions) != 1 || observed.Executions[0].ID != evidence.Executions[0].ID || observed.ReturnedHash != evidence.ReturnedHash || observed.Admission != "" || evidence.Admission == "" {
		t.Fatalf("delivery/admission boundary lost: observed=%+v transcript=%+v", observed, evidence)
	}
	for _, messages := range model.messages {
		for _, msg := range messages {
			if len(msg.ToolEvidence.Executions) > 0 {
				t.Fatal("evidence body entered child model request")
			}
		}
	}
}

func TestSubagentNonExecutionRecordsKeepAttemptAndEventIdentity(t *testing.T) {
	for _, stage := range []string{"profile", "completion_protocol"} {
		t.Run(stage, func(t *testing.T) {
			name := "inspect"
			if stage == "completion_protocol" {
				name = submitResultToolName
			}
			final := completionScript()
			if stage == "completion_protocol" {
				final = []types.StreamToken{{ToolCallDelta: &types.ToolCallDelta{ID: "corrected", Name: submitResultToolName, Arguments: `{"summary":"done","outcome":"complete"}`}}}
			}
			model := &scriptedLLM{scripts: [][]types.StreamToken{
				{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "same-call", Name: name, Arguments: `{}`}}}, final,
			}}
			var event protocol.StepEvent
			var saved protocol.ToolNonExecution
			result, err := New(Config{LLM: model, Tools: tools.New(testProxyTool{name: "inspect"})}).Run(t.Context(), RunConfig{
				Prompt: "inspect", SubagentID: "child", AttemptID: "attempt", Profile: Profile{Name: "test"},
				OnToolCall: func(ev protocol.StepEvent) {
					if ev.Action == protocol.StepActionToolBlocked {
						event = ev
					}
				},
				SaveContext: func(snapshot ctxmgr.ManagerSnapshot, _, _ string, _ AttemptUsage) error {
					for _, msg := range snapshot.Transcript {
						if msg.ToolCallID == "same-call" {
							saved = msg.NonExecution
							if msg.ToolEvidence.Schema != 0 {
								t.Fatal("blocked call acquired execution receipt")
							}
						}
					}
					return nil
				},
			})
			if err != nil || result.Status != StatusCompleted {
				t.Fatalf("result=%+v err=%v", result, err)
			}
			if saved.Schema != 1 || saved != event.NonExecution || saved.Stage != stage || saved.Execution.TaskID != "child" || saved.Execution.AttemptID != "attempt" {
				t.Fatalf("saved=%+v event=%+v", saved, event)
			}
		})
	}
}

func TestCompletionProtocolRejectionPreservesEffectiveToolIdentity(t *testing.T) {
	registry := tools.New()
	registry.RegisterWithOptions(testProxyTool{name: "capability"}, tools.RegistrationOptions{ResolveTarget: func(args map[string]any) (tools.CallTarget, bool) {
		return tools.CallTarget{Name: "mcp__demo__lookup", Args: args}, true
	}})
	manager := ctxmgr.New(ctxmgr.Config{})
	var event protocol.StepEvent
	run := &engineRun{engine: New(Config{Tools: registry}), ctx: t.Context(), ctxMgr: manager, cfg: RunConfig{OnToolCall: func(ev protocol.StepEvent) { event = ev }}}
	call := core.ToolCallItem{ID: "call", Name: "capability", Args: map[string]any{"draft": "private"}}
	skill := core.ToolCallItem{ID: "skill", Name: "skill", Args: map[string]any{"name": "private"}}
	run.rejectToolBatch([]core.ToolCallItem{skill, call}, "invalid completion batch")
	transcript := manager.Snapshot().Transcript
	if len(transcript) != 2 || transcript[0].SkillName != "" || event.ToolBatchIndex != 1 {
		t.Fatalf("rejected batch leaked arguments or lost order: %+v", transcript)
	}
	msg := transcript[1]
	if event.Action != protocol.StepActionToolBlocked || !event.IsError || event.ToolArgs != "" || len(event.ToolInput) != 0 {
		t.Fatalf("invalid draft rejection event: %+v", event)
	}
	if !msg.IsError || msg.Content != "invalid completion batch" || msg.NonExecution.Stage != "completion_protocol" {
		t.Fatalf("invalid rejection in transcript: %+v", msg)
	}
	record := msg.NonExecution
	if record.Tool != "mcp__demo__lookup" || event.ToolName != record.Tool || record != event.NonExecution {
		t.Fatalf("record=%+v event=%+v", record, event)
	}
}

func TestEngineWaitsForManagedProcessWithoutInferencePolling(t *testing.T) {
	command := &shell.ShellTool{}
	command.SetInitialWait(200 * time.Millisecond)
	command.SetSessionID("worker")
	t.Cleanup(func() {
		if err := command.Shutdown(); err != nil {
			t.Error(err)
		}
	})
	// Start one real process before the worker decides to await its outcome.
	// The command outlives shell's initial observation window.
	initial, err := command.ExecuteWithPermission(t.Context(), map[string]any{"command": "sleep 0.5; printf 'final evidence'", "name": "work", "sandbox_mode": "host"}, core.PermissionRequest{Capabilities: []string{core.CapProcessHost}})
	if err != nil {
		t.Fatal(err)
	}
	if initial.Process.State != "running" {
		t.Fatalf("fixture did not leave a managed process: %+v", initial.Process)
	}
	args, _ := json.Marshal(map[string]any{"action": "wait", "task": "work"})
	model := &scriptedLLM{scripts: [][]types.StreamToken{
		{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "await", Name: "process", Arguments: string(args)}}}, completionScript(),
	}}
	registry := tools.New()
	registry.SetWorkspace(workspace.New(t.TempDir(), nil))
	registry.Register(shell.NewProcessTool(command))
	result, err := New(Config{LLM: model, Tools: registry}).Run(t.Context(), RunConfig{SubagentID: "worker", Prompt: "Wait for final evidence.", Profile: Profile{Name: "executor", Tools: []string{"process"}}})
	if err != nil || result.Status != StatusCompleted || model.calls != 2 {
		t.Fatalf("worker made extra inference calls while waiting: calls=%d result=%+v err=%v", model.calls, result, err)
	}
	found := false
	for _, msg := range model.messages[1] {
		if msg.Role == "tool" && msg.ToolCallID == "await" {
			found = strings.Contains(msg.Content, "final evidence") && !strings.Contains(msg.Content, "wait_timeout")
		}
	}
	if !found {
		t.Fatal("worker resumed without terminal evidence")
	}
}
