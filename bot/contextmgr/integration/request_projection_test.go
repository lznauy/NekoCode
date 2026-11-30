package integration_test

import (
	"reflect"
	"strings"
	"testing"

	"nekocode/bot/contextmgr"
	"nekocode/bot/provider/types"
	"nekocode/protocol"
)

func TestBuildTwoRoundsAppendsTaggedRuntimeContext(t *testing.T) {
	runtimePrompt := "runtime-one"
	m := contextmgr.New(contextmgr.Config{
		SystemPrompt: "stable", ContextWindow: 10_000,
		RuntimePrompt: func() string { return runtimePrompt },
	})
	m.Add("user", "request")
	tools := []types.ToolDef{{Function: types.FunctionDef{Name: "read"}}}

	first := m.BuildRequest(contextmgr.ModelRequest{Tools: tools})
	runtimePrompt = "runtime-two"
	m.SetHints("turn hint")
	second := m.BuildRequest(contextmgr.ModelRequest{Tools: tools})
	m.RecordModelUsage(types.StreamUsage{
		PromptTokens: 112, CacheHitTokens: 100, CacheMissTokens: 12, CacheUsageReported: true,
	})

	if len(second) != len(first)+2 {
		t.Fatalf("runtime and hint changes should append separate messages:\nfirst=%+v\nsecond=%+v", first, second)
	}
	for i := range first {
		if first[i].Role != second[i].Role || first[i].Content != second[i].Content {
			t.Fatalf("provider prefix changed at %d:\nfirst=%+v\nsecond=%+v", i, first[i], second[i])
		}
	}
	if second[len(second)-2].Source != types.MessageSourceRuntimeContext || second[len(second)-1].Source != types.MessageSourceHint {
		t.Fatalf("runtime state and hint were not split: %+v", second)
	}
	if strings.Contains(second[len(second)-1].Content, "runtime-two") {
		t.Fatalf("hint repeated runtime state: %+v", second[len(second)-1])
	}
	miss := m.Report().PrefixTurn.PeakMiss
	if miss.MissTokens != 12 || !reflect.DeepEqual(miss.Parts, []string{"tail/provider"}) {
		t.Fatalf("prefix diagnosis = %+v", miss)
	}
}

func TestToolLoopRequestKeepsPreviousRequestAsExactPrefix(t *testing.T) {
	m := contextmgr.New(contextmgr.Config{SystemPrompt: "stable", RuntimePrompt: func() string { return "<environment>cwd</environment>" }})
	m.Add("user", "inspect")
	tools := []types.ToolDef{{Function: types.FunctionDef{Name: "read"}}}
	first := m.BuildRequest(contextmgr.ModelRequest{Tools: tools})

	m.AddAssistant(types.Message{ToolCalls: []types.ToolCall{{
		ID: "call-1", Type: "function", Function: types.FunctionCall{Name: "read", Arguments: `{}`},
	}}})
	m.AddToolResultsBatch([]contextmgr.ToolResultMsg{{
		Message: types.Message{ToolCallID: "call-1", Content: "result"}, ToolName: "read",
	}})
	m.SetTodos([]protocol.TodoItem{{Content: "verify", Status: "pending"}})
	second := m.BuildRequest(contextmgr.ModelRequest{Tools: tools})

	if len(second) <= len(first) {
		t.Fatalf("tool loop did not grow history: first=%d second=%d", len(first), len(second))
	}
	for i := range first {
		if first[i].Role != second[i].Role || first[i].Content != second[i].Content ||
			first[i].ToolCallID != second[i].ToolCallID {
			t.Fatalf("request prefix changed at %d:\nfirst=%+v\nsecond=%+v", i, first[i], second[i])
		}
	}
}

func TestToolLoopReferencesChangeOnlyVolatileTail(t *testing.T) {
	m := contextmgr.New(contextmgr.Config{SystemPrompt: "stable"})
	m.Add("user", "inspect")
	request := contextmgr.ModelRequest{
		TaskReferences: contextmgr.TaskReferences{SessionID: "session", Items: []contextmgr.TaskReference{{ID: "task-1"}}},
	}
	first := m.BuildRequest(request)
	firstReference := -1
	for i, msg := range first {
		if msg.Source == types.MessageSourceContextData {
			firstReference = i
			break
		}
	}
	if firstReference < 0 {
		t.Fatal("first request omitted references")
	}

	m.AddAssistant(types.Message{ToolCalls: []types.ToolCall{{
		ID: "call-1", Type: "function", Function: types.FunctionCall{Name: "read", Arguments: `{}`},
	}}})
	m.AddToolResultsBatch([]contextmgr.ToolResultMsg{{
		Message: types.Message{ToolCallID: "call-1", Content: "result"}, ToolName: "read",
	}})
	request.TaskReferences.Items[0].ID = "task-2"
	second := m.BuildRequest(request)

	for i := 0; i < firstReference; i++ {
		if first[i].Role != second[i].Role || first[i].Content != second[i].Content || first[i].ToolCallID != second[i].ToolCallID {
			t.Fatalf("persistent prefix changed at %d:\nfirst=%+v\nsecond=%+v", i, first[i], second[i])
		}
	}
	if got := m.PrefixDiagnostics().ChangedParts; !reflect.DeepEqual(got, []string{"tail/provider"}) {
		t.Fatalf("reference refresh classified as persistent history change: %v", got)
	}
}

func TestPlainBuildStripsProviderRoutingMetadata(t *testing.T) {
	m := contextmgr.New(contextmgr.Config{SystemPrompt: "stable", RuntimePrompt: func() string { return "runtime" }})
	for _, message := range m.Build() {
		if message.Source != "" {
			t.Fatalf("plain Build leaked routing source %q", message.Source)
		}
	}
}
