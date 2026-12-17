package subagent

import (
	"context"
	"errors"
	"strings"
	"testing"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools"
	"nekocode/tools/core"
)

func TestNewWiresEngineDependencies(t *testing.T) {
	registry := tools.New()
	engine := New(Config{Tools: registry})

	if engine == nil || engine.toolRegistry != registry {
		t.Fatal("New returned an engine without its tool registry")
	}
}

type scriptedLLM struct {
	contexts []context.Context
	scripts  [][]types.StreamToken
	errors   []error
	calls    int
	messages [][]types.Message
	tools    [][]types.ToolDef
}

func (f *scriptedLLM) Chat(context.Context, []types.Message, []types.ToolDef) (*types.Response, error) {
	panic("Chat should not be called by subagent")
}

func (f *scriptedLLM) ChatStream(ctx context.Context, messages []types.Message, toolDefs []types.ToolDef) (<-chan types.StreamToken, <-chan error) {
	f.contexts = append(f.contexts, ctx)
	index := f.calls
	f.calls++
	f.messages = append(f.messages, append([]types.Message(nil), messages...))
	f.tools = append(f.tools, append([]types.ToolDef(nil), toolDefs...))
	tokens := make(chan types.StreamToken, len(f.scripts[index]))
	errs := make(chan error, 1)
	for _, token := range f.scripts[index] {
		tokens <- token
	}
	close(tokens)
	if index < len(f.errors) {
		errs <- f.errors[index]
	}
	close(errs)
	return tokens, errs
}

func (f *scriptedLLM) SetMaxTokens(int)         {}
func (f *scriptedLLM) GetMaxTokens() int        { return 0 }
func (f *scriptedLLM) SetDisableThinking(bool)  {}
func (f *scriptedLLM) GetDisableThinking() bool { return false }

type testProxyTool struct{ name string }

func (t testProxyTool) Name() string        { return t.name }
func (t testProxyTool) Description() string { return "test proxy" }
func (t testProxyTool) Parameters() []core.Parameter {
	return nil
}
func (t testProxyTool) ExecutionMode(map[string]any) core.ExecutionMode {
	return core.ModeParallel
}
func (t testProxyTool) Execute(context.Context, map[string]any) (core.ToolOutput, error) {
	return core.ToolOutput{Text: "ok"}, nil
}

type countingTool struct {
	name  string
	calls int
}

func (t *countingTool) Name() string        { return t.name }
func (t *countingTool) Description() string { return "counting test tool" }
func (t *countingTool) Parameters() []core.Parameter {
	return nil
}
func (t *countingTool) ExecutionMode(map[string]any) core.ExecutionMode {
	return core.ModeParallel
}
func (t *countingTool) Execute(context.Context, map[string]any) (core.ToolOutput, error) {
	t.calls++
	return core.ToolOutput{Text: "ok"}, nil
}

func TestRunRequiresStructuredResultSubmission(t *testing.T) {
	llm := &scriptedLLM{scripts: [][]types.StreamToken{
		{{Content: "I have enough to answer."}},
		{{ToolCallDelta: &types.ToolCallDelta{
			Index: 0, ID: "result-1", Name: submitResultToolName,
			Arguments: `{"outcome":"complete","summary":"完整结论","evidence":["关键证据"],"files":["main.go"],"verification_checks":[{"name":"go test","status":"passed","evidence":"go test passed"}]}`,
		}}},
	}}
	engine := New(Config{LLM: llm, Tools: tools.New()})

	result, err := engine.Run(context.Background(), RunConfig{
		ForegroundInterval: DefaultForegroundInterval,
		Prompt:             "inspect the package",
		Profile:            Profile{Name: "explore", SystemPrompt: "test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if llm.calls != 2 {
		t.Fatalf("LLM calls = %d, want 2", llm.calls)
	}
	if result.Status != StatusCompleted || result.Handoff == nil || result.Handoff.Summary != "完整结论" {
		t.Fatalf("result = %+v", result)
	}
	for _, want := range []string{"完整结论", "关键证据", "go test passed"} {
		if !strings.Contains(result.Content, want) {
			t.Fatalf("formatted handoff = %q, missing %q", result.Content, want)
		}
	}
	if !toolDefsContain(llm.tools[0], submitResultToolName) {
		t.Fatalf("completion tool missing from tool defs: %+v", llm.tools[0])
	}
	if !messagesContainText(llm.messages[1], "I have enough to answer.") ||
		!messagesContainText(llm.messages[1], submitResultToolName) {
		t.Fatalf("protocol feedback missing from retry context: %+v", llm.messages[1])
	}
}

func TestRunReportsPartialAfterCompletionProtocolRetries(t *testing.T) {
	llm := &scriptedLLM{scripts: [][]types.StreamToken{
		{{Content: "first progress message"}},
		{{Content: "second progress message"}},
		{{Content: "third progress message"}},
	}}
	engine := New(Config{LLM: llm, Tools: tools.New()})

	result, err := engine.Run(context.Background(), RunConfig{
		Prompt:  "inspect the package",
		Profile: Profile{Name: "explore", SystemPrompt: "test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if llm.calls != maxCompletionProtocolRetries+1 {
		t.Fatalf("LLM calls = %d, want %d", llm.calls, maxCompletionProtocolRetries+1)
	}
	if result.Status != StatusPartial {
		t.Fatalf("status = %v, want partial", result.Status)
	}
	for _, want := range []string{"did not submit a structured result", "third progress message"} {
		if !strings.Contains(result.Content, want) {
			t.Fatalf("partial result = %q, missing %q", result.Content, want)
		}
	}
}

func TestRunRejectsMixedSubmitBatchWithoutExecutingTools(t *testing.T) {
	llm := &scriptedLLM{scripts: [][]types.StreamToken{
		{
			{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "result-1", Name: submitResultToolName, Arguments: `{"outcome":"complete","summary":"premature"}`}},
			{ToolCallDelta: &types.ToolCallDelta{Index: 1, ID: "inspect-1", Name: "inspect", Arguments: `{}`}},
		},
		{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "result-2", Name: submitResultToolName, Arguments: `{"outcome":"complete","summary":"complete"}`}}},
	}}
	inspect := &countingTool{name: "inspect"}
	engine := New(Config{LLM: llm, Tools: tools.New(inspect)})

	result, err := engine.Run(context.Background(), RunConfig{
		Prompt:  "inspect the package",
		Profile: Profile{Name: "explore", SystemPrompt: "test", Tools: []string{"inspect"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != StatusCompleted || result.Handoff == nil || result.Handoff.Summary != "complete" {
		t.Fatalf("result = %+v", result)
	}
	if inspect.calls != 0 {
		t.Fatalf("mixed completion batch executed %d ordinary tools", inspect.calls)
	}
	for _, callID := range []string{"result-1", "inspect-1"} {
		if !messagesContainToolResult(llm.messages[1], callID) {
			t.Fatalf("protocol rejection missing tool result for %s: %+v", callID, llm.messages[1])
		}
	}
}

func TestRunRejectsMalformedStructuredHandoff(t *testing.T) {
	llm := &scriptedLLM{scripts: [][]types.StreamToken{
		{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "result-1", Name: submitResultToolName, Arguments: `{"outcome":"complete","summary":"only a summary","evidence":null}`}}},
		{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "result-2", Name: submitResultToolName, Arguments: `{"evidence":[]}`}}},
	}}
	engine := New(Config{LLM: llm, Tools: tools.New()})

	result, err := engine.Run(context.Background(), RunConfig{
		ForegroundInterval: DefaultForegroundInterval,
		Prompt:             "inspect the package",
		Profile:            Profile{Name: "explore", SystemPrompt: "test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != StatusCompleted || result.Handoff == nil || result.Handoff.Summary != "only a summary" {
		t.Fatalf("result = %+v", result)
	}
	if messagesContainToolResult(llm.messages[1], "result-1") ||
		!messagesContainText(llm.messages[1], "requires field evidence to be an array") {
		t.Fatalf("missing structured-handoff rejection in retry context: %+v", llm.messages[1])
	}
}

func TestRunRejectsReservedCompletionToolCollision(t *testing.T) {
	collision := &countingTool{name: submitResultToolName}
	engine := New(Config{LLM: &scriptedLLM{}, Tools: tools.New(collision)})

	result, err := engine.Run(context.Background(), RunConfig{
		Prompt:  "inspect the package",
		Profile: Profile{Name: "explore", SystemPrompt: "test"},
	})
	if err == nil || !strings.Contains(err.Error(), "reserved lifecycle tool name") {
		t.Fatalf("result = %+v, err = %v", result, err)
	}
	if collision.calls != 0 {
		t.Fatalf("reserved-name collision tool executed %d times", collision.calls)
	}
}

func toolDefsContain(defs []types.ToolDef, name string) bool {
	for _, def := range defs {
		if def.Function.Name == name {
			return true
		}
	}
	return false
}

func messagesContainToolResult(messages []types.Message, callID string) bool {
	for _, message := range messages {
		if message.ToolCallID == callID && message.IsError {
			return true
		}
	}
	return false
}

func TestPendingUpdatesReachModelBeforeRequest(t *testing.T) {
	model := &scriptedLLM{scripts: [][]types.StreamToken{completionScript()}}
	engine := New(Config{LLM: model, Tools: tools.New()})
	calls := 0
	_, err := engine.Run(t.Context(), RunConfig{Prompt: "original", Profile: Profile{Name: "explore"}, PendingUpdates: func(apply func([]protocol.BackgroundUpdate) error) error {
		calls++
		return apply([]protocol.BackgroundUpdate{{Sequence: 1, Text: "user-update-sentinel"}})
	}})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, msg := range model.messages[0] {
		if msg.Role == "user" && strings.Contains(msg.Content, "user-update-sentinel") {
			found = true
		}
	}
	if !found || calls != 1 {
		t.Fatalf("update missing or repeated: found=%v calls=%d", found, calls)
	}
}

func TestPendingUpdateErrorStopsBeforeModel(t *testing.T) {
	model := &scriptedLLM{}
	engine := New(Config{LLM: model, Tools: tools.New()})
	sentinel := errors.New("update storage failed")
	_, err := engine.Run(t.Context(), RunConfig{Prompt: "original", Profile: Profile{Name: "explore"}, PendingUpdates: func(func([]protocol.BackgroundUpdate) error) error { return sentinel }})
	if !errors.Is(err, sentinel) || model.calls != 0 {
		t.Fatalf("err=%v calls=%d", err, model.calls)
	}
}

func TestTaskUpdateReceiptSurvivesCheckpointAndResume(t *testing.T) {
	model := &scriptedLLM{scripts: [][]types.StreamToken{completionScript(), completionScript()}}
	engine := New(Config{LLM: model, Tools: tools.New()})
	var saved ctxmgr.ManagerSnapshot
	cfg := RunConfig{Prompt: "original", Profile: Profile{Name: "explore"}, PendingUpdates: func(apply func([]protocol.BackgroundUpdate) error) error {
		return apply([]protocol.BackgroundUpdate{{Sequence: 1, Text: "persisted-update-sentinel"}})
	}, SaveContext: func(snap ctxmgr.ManagerSnapshot, _ string, _ string, _ AttemptUsage) error { saved = snap; return nil }}
	if _, err := engine.Run(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	if saved.TaskUpdateSequence != 1 {
		t.Fatalf("receipt not checkpointed: %d", saved.TaskUpdateSequence)
	}
	// Simulate a persisted transcript tail whose manifest receipt was not committed.
	saved.TaskUpdateSequence = 0
	// The runtime sidecar did not confirm consumption before the process stopped.
	cfg.ResumeContext = &saved
	if _, err := engine.Run(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, msg := range saved.Messages {
		if msg.Role == "user" && msg.Content == "persisted-update-sentinel" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("duplicate update after resume: %d", count)
	}
}

// Keep a real engine-level counterexample to the tempting but invalid probe
// that sends two different tasks' updates into one synthetic Manager.
func TestDistinctTasksKeepIndependentUpdateReceipts(t *testing.T) {
	model := &scriptedLLM{scripts: [][]types.StreamToken{completionScript(), completionScript()}}
	engine := New(Config{LLM: model, Tools: tools.New()})
	for _, task := range []string{"task-A", "task-B"} {
		_, err := engine.Run(t.Context(), RunConfig{SubagentID: task, Prompt: "inspect", Profile: Profile{Name: "executor"}, PendingUpdates: func(apply func([]protocol.BackgroundUpdate) error) error {
			return apply([]protocol.BackgroundUpdate{{Sequence: 1, Text: task + "-update"}})
		}})
		if err != nil {
			t.Fatal(err)
		}
	}
	for i, task := range []string{"task-A", "task-B"} {
		found := false
		for _, msg := range model.messages[i] {
			if strings.Contains(msg.Content, task+"-update") {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s update missing", task)
		}
	}
}
