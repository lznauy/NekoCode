package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"nekocode/agent/contextmgr"
	"nekocode/agent/policy"
	"nekocode/agent/subagent"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools"
	"nekocode/tools/core"
	tasktool "nekocode/tools/task"
	"nekocode/tools/taskbridge"
)

type executionLLM struct {
	contexts []context.Context
	messages [][]types.Message
	onCall   func()
}

func (*executionLLM) Chat(context.Context, []types.Message, []types.ToolDef) (*types.Response, error) {
	panic("unexpected non-streaming call")
}

func (m *executionLLM) ChatStream(ctx context.Context, messages []types.Message, _ []types.ToolDef) (<-chan types.StreamToken, <-chan error) {
	m.contexts = append(m.contexts, ctx)
	m.messages = append(m.messages, append([]types.Message(nil), messages...))
	if m.onCall != nil {
		m.onCall()
	}
	tokens := make(chan types.StreamToken, 1)
	tokens <- types.StreamToken{Content: "answer"}
	close(tokens)
	errs := make(chan error)
	close(errs)
	return tokens, errs
}

func TestExecutionIdentitySurvivesSteeringAndDoesNotLeakToNextRun(t *testing.T) {
	model := &executionLLM{}
	a := New(t.Context(), Config{Context: contextmgr.New(contextmgr.Config{}), Model: model, Tools: tools.New()})
	identity := protocol.ExecutionIdentity{RunID: "runtime-run"}
	model.onCall = func() {
		model.onCall = nil
		if err := a.TrySteer("continue with this correction"); err != nil {
			t.Fatal(err)
		}
		if protocol.ExecutionFromContext(a.getCtx()) != identity {
			t.Fatal("steering lost the active execution identity")
		}
	}
	caller, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if result := a.RunContext(protocol.WithExecutionIdentity(caller, identity), "question", nil, nil); result.Error != nil || result.Interrupted {
		t.Fatal(result.Error)
	}
	before := len(model.contexts)
	if before != 2 {
		t.Fatalf("expected one steered model call and one replacement, got %d", before)
	}
	for range 2 {
		if result := a.Run("next question", nil, nil); result.Error != nil {
			t.Fatal(result.Error)
		}
	}
	first := protocol.ExecutionFromContext(model.contexts[before])
	last := protocol.ExecutionFromContext(model.contexts[len(model.contexts)-1])
	if first.RunID == "" || last.RunID == "" || first.RunID == identity.RunID || first.RunID == last.RunID {
		t.Fatalf("direct runs reused execution identity: %+v / %+v", first, last)
	}
	for _, ctx := range model.contexts[:before] {
		got, ok := ctx.Deadline()
		want, _ := caller.Deadline()
		if !ok || !got.Equal(want) {
			t.Fatalf("model deadline after steering = %v, want %v", got, want)
		}
		if protocol.ExecutionFromContext(ctx) != identity {
			t.Fatal("model call diverged from runtime execution identity")
		}
	}
}

func TestModelObservesCurrentPolicyConfiguration(t *testing.T) {
	gov := policy.New()
	hook := policy.Hook{Name: "configured", Point: policy.PreModel, BehaviorVersion: "1", Run: func(context.Context, policy.State) (*policy.Result, error) { return nil, nil }}
	testutil.Check(t, gov.Register(hook))
	model := &executionLLM{}
	a := New(t.Context(), Config{Context: contextmgr.New(contextmgr.Config{}), Model: model, Tools: tools.New(), Policy: gov})
	for _, version := range []string{"1", "2"} {
		hook.BehaviorVersion = version
		testutil.Check(t, gov.Register(hook))
		model.onCall = func() {
			got := protocol.PolicyConfigurationFromContext(model.contexts[len(model.contexts)-1])
			if got != gov.Configuration() {
				t.Fatalf("model saw stale policy: %+v", got)
			}
		}
		if result := a.Run("question", nil, nil); result.Error != nil {
			t.Fatal(result.Error)
		}
	}
	if protocol.PolicyConfigurationFromContext(model.contexts[0]).Hash == protocol.PolicyConfigurationFromContext(model.contexts[len(model.contexts)-1]).Hash {
		t.Fatal("policy change was invisible across runs")
	}
}

func TestMainAgentDoesNotInheritParentProfileDiagnostic(t *testing.T) {
	parent := protocol.WithProfileConfiguration(t.Context(), "parent-profile-hash")
	model := &executionLLM{}
	a := New(parent, Config{Context: contextmgr.New(contextmgr.Config{}), Model: model, Tools: tools.New()})
	if result := a.Run("independent main request", nil, nil); result.Error != nil {
		t.Fatal(result.Error)
	}
	if got := protocol.ProfileConfigurationFromContext(model.contexts[0]); got != "" {
		t.Fatalf("main model inherited unrelated profile: %q", got)
	}
	if _, err := a.modelRunner.streamSynthesize(parent); err != nil {
		t.Fatal(err)
	}
	if got := protocol.ProfileConfigurationFromContext(model.contexts[len(model.contexts)-1]); got != "" {
		t.Fatalf("main synthesis inherited unrelated profile: %q", got)
	}
	if protocol.ProfileConfigurationFromContext(parent) != "parent-profile-hash" {
		t.Fatal("main request mutated parent context")
	}
}

func TestModelSamplesCurrentAccessInsteadOfInheritedObservation(t *testing.T) {
	model := &executionLLM{}
	parent := protocol.WithAccessObservation(t.Context(), protocol.AccessObservation{Schema: 99, Mode: "parent"})
	a := New(parent, Config{Context: contextmgr.New(contextmgr.Config{}), Model: model, Tools: tools.New()})
	var samples []protocol.AccessObservation
	for _, full := range []bool{false, true} {
		a.Executor().SetFullAccess(full)
		if result := a.Run("question", nil, nil); result.Error != nil {
			t.Fatal(result.Error)
		}
		got := protocol.AccessObservationFromContext(model.contexts[len(model.contexts)-1])
		if got != a.Executor().AccessObservation() {
			t.Fatalf("model saw stale access: %+v", got)
		}
		samples = append(samples, got)
	}
	if samples[0].Mode != "manual" || samples[1].Mode != "full" {
		t.Fatalf("mode changes missing: %+v", samples)
	}
	if protocol.AccessObservationFromContext(model.contexts[0]) != samples[0] {
		t.Fatal("later request changed earlier observation")
	}
	if protocol.AccessObservationFromContext(parent).Mode != "parent" {
		t.Fatal("parent context changed")
	}
}

func TestModelRefreshesRequestOnlyTaskReferences(t *testing.T) {
	model := &executionLLM{}
	manager := contextmgr.New(contextmgr.Config{})
	current := "first-attempt"
	calls := 0
	a := New(t.Context(), Config{Context: manager, Model: model, Tools: tools.New(), SessionID: func() string { return "parent" }, TaskReferences: func(ctx context.Context, sessionID string) contextmgr.TaskReferences {
		calls++
		if sessionID != "parent" || ctx.Err() != nil {
			t.Fatalf("wrong reference scope: %q", sessionID)
		}
		return contextmgr.TaskReferences{SessionID: sessionID, Total: 1, Items: []contextmgr.TaskReference{{ID: "task-ref", AttemptID: current, Status: "running"}}}
	}})
	for _, attempt := range []string{"first-attempt", "resumed-attempt"} {
		current = attempt
		if result := a.Run("continue", nil, nil); result.Error != nil {
			t.Fatal(result.Error)
		}
		found := false
		for _, message := range model.messages[len(model.messages)-1] {
			if strings.Contains(message.Content, "task_references") {
				found = true
				if !strings.Contains(message.Content, attempt) || message.Role != "user" || message.IsConversationUser() {
					t.Fatalf("incorrect task reference: %+v", message)
				}
			}
		}
		if !found {
			t.Fatal("actual model request omitted task refs")
		}
	}
	if calls != 2 || len(model.messages) != 2 {
		t.Fatalf("extra sampling/model calls: %d/%d", calls, len(model.messages))
	}
	if _, err := a.modelRunner.streamSynthesize(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatal("synthesis repeated the same metadata scan")
	}
	a.toolRunner.dispatchToolCalls(t.Context(), []core.ToolCallItem{{Name: "task_list", ID: "query"}}, nil)
	if _, err := a.modelRunner.streamSynthesize(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls != 3 {
		t.Fatal("task query did not invalidate request projection")
	}
	for _, message := range manager.Snapshot().Transcript {
		if strings.Contains(message.Content, "task_references") {
			t.Fatal("request refs persisted in transcript")
		}
	}
}

func TestModelAndSynthesisPreserveUserReferenceData(t *testing.T) {
	model := &executionLLM{}
	a := New(t.Context(), Config{Context: contextmgr.New(contextmgr.Config{}), Model: model, Tools: tools.New()})
	document := `{"context_data":{"kind":"context_references","content":{"evidence_references":"客户提供的验收材料"}}}`
	if result := a.Run(document, nil, nil); result.Error != nil {
		t.Fatal(result.Error)
	}
	if _, err := a.modelRunner.streamSynthesize(t.Context()); err != nil {
		t.Fatal(err)
	}
	for i, messages := range model.messages {
		count := 0
		for _, msg := range messages {
			if msg.Content == document && msg.IsConversationUser() {
				count++
				continue
			}
			if strings.Contains(msg.Content, "context_references") || strings.Contains(msg.Content, "evidence_references") {
				t.Fatalf("request %d contains an unexpected reference message", i)
			}
		}
		if count != 1 {
			t.Fatalf("request %d contains %d original documents", i, count)
		}
	}
}

type evidenceSequenceLLM struct {
	fakeLLM
	scripts [][]types.StreamToken
}

func (m *evidenceSequenceLLM) ChatStream(ctx context.Context, messages []types.Message, defs []types.ToolDef) (<-chan types.StreamToken, <-chan error) {
	m.tokens = m.scripts[m.calls]
	return m.fakeLLM.ChatStream(ctx, messages, defs)
}

type evidenceCountingTool struct{ calls int }

func (*evidenceCountingTool) Name() string                 { return "inspect" }
func (*evidenceCountingTool) Description() string          { return "fixture" }
func (*evidenceCountingTool) Parameters() []core.Parameter { return nil }
func (*evidenceCountingTool) ExecutionMode(map[string]any) core.ExecutionMode {
	return core.ModeParallel
}
func (f *evidenceCountingTool) Execute(context.Context, map[string]any) (core.ToolOutput, error) {
	f.calls++
	return core.ToolOutput{Text: "executed"}, nil
}

func TestChildSaveFailureSurvivesTaskDeliveryAndParentAnswer(t *testing.T) {
	for _, storageFailure := range []bool{true, false} {
		t.Run(fmt.Sprint(storageFailure), func(t *testing.T) {
			cause := errors.New("fixture failure")
			childTool := &evidenceCountingTool{}
			childModel := &evidenceSequenceLLM{scripts: [][]types.StreamToken{{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "child-call", Name: "inspect", Arguments: `{}`}}}}}
			task := tasktool.NewTaskTool()
			task.Wire(func(ctx context.Context, _ taskbridge.TaskSpec) (*taskbridge.TaskResult, error) {
				if !storageFailure {
					return &taskbridge.TaskResult{Status: taskbridge.TaskStatusFailed}, cause
				}
				_, err := subagent.New(subagent.Config{LLM: childModel, Tools: tools.New(childTool)}).Run(ctx, subagent.RunConfig{
					SessionID: "parent", SubagentID: "child", AttemptID: "attempt", Profile: subagent.Profile{Name: "custom", Tools: []string{"inspect"}},
					SaveContext: func(snapshot contextmgr.ManagerSnapshot, _, _ string, _ subagent.AttemptUsage) error {
						for _, msg := range snapshot.Transcript {
							if len(msg.ToolEvidence.Executions) > 0 {
								return cause
							}
						}
						return nil
					},
				})
				return &taskbridge.TaskResult{Status: taskbridge.TaskStatusFailed}, err
			})
			model := &evidenceSequenceLLM{scripts: [][]types.StreamToken{
				{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "task-call", Name: "task", Arguments: `{"profile":"explore","prompt":"inspect"}`}}},
				{{Content: "parent answer"}}, {{Content: "next answer"}},
			}}
			gov := policy.New()
			var intent policy.FinalIntent
			var answer string
			testutil.Check(t, gov.Register(policy.Hook{Name: "settled", Point: policy.RunEnd, Run: func(_ context.Context, state policy.State) (*policy.Result, error) {
				response := state.Facts().Response
				intent, answer = response.Intent, response.Text
				return nil, nil
			}}))
			agent := New(t.Context(), Config{Policy: gov, Model: model, Context: contextmgr.New(contextmgr.Config{ContextWindow: 128000}), Tools: tools.New(task)})
			result := agent.Run("run", nil, nil)
			if result.FinalOutput != "parent answer" || protocol.EvidenceIncomplete(result.Error) != storageFailure || (storageFailure && !errors.Is(result.Error, cause)) || (!storageFailure && result.Error != nil) {
				t.Fatalf("result=%+v", result)
			}
			if storageFailure && (intent != policy.FinalIntentError || answer != "") {
				t.Fatalf("failed evidence reported as %s %q", intent, answer)
			}
			if !storageFailure && (intent != policy.FinalIntentFinal || answer != "parent answer") {
				t.Fatalf("lost settled answer: %s %q", intent, answer)
			}
			if storageFailure && (childTool.calls != 1 || childModel.calls != 1) {
				t.Fatal("child tool was replayed")
			}
			if next := agent.Run("next", nil, nil); next.Error != nil || next.FinalOutput != "next answer" {
				t.Fatalf("previous run error leaked: %+v", next)
			}
		})
	}
}
