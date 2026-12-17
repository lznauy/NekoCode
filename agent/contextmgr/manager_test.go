package contextmgr

import (
	"context"
	"strings"
	"testing"

	"nekocode/internal/calllog"
	"nekocode/protocol"
	"nekocode/provider/types"
)

type usageTestClient struct {
	response *types.Response
	err      error
}

func (c *usageTestClient) Chat(context.Context, []types.Message, []types.ToolDef) (*types.Response, error) {
	return c.response, c.err
}

func (c *usageTestClient) ChatStream(context.Context, []types.Message, []types.ToolDef) (<-chan types.StreamToken, <-chan error) {
	tokens := make(chan types.StreamToken, 2)
	errs := make(chan error, 1)
	if c.response != nil {
		if len(c.response.Choices) > 0 {
			tokens <- types.StreamToken{Content: c.response.Choices[0].Message.Content}
		}
		tokens <- types.StreamToken{Usage: &c.response.Usage}
	}
	if c.err != nil {
		errs <- c.err
	}
	close(tokens)
	close(errs)
	return tokens, errs
}

func (*usageTestClient) SetMaxTokens(int)         {}
func (*usageTestClient) GetMaxTokens() int        { return 0 }
func (*usageTestClient) SetDisableThinking(bool)  {}
func (*usageTestClient) GetDisableThinking() bool { return true }
func (*usageTestClient) RequestMeta() types.RequestMeta {
	return types.RequestMeta{Model: "compact-model", Protocol: "openai", BaseURL: "https://secret@example.com/v1?key=secret"}
}

func TestNewBuildsLayeredContext(t *testing.T) {
	manager := New(Config{SystemPrompt: "system"})
	manager.Add("user", "hello")

	messages := manager.Build()
	if len(messages) != 3 || messages[0].Content != "system" || messages[1].Content != historicalDataContract || messages[2].Content != "hello" {
		t.Fatalf("Build() = %#v", messages)
	}
}

func TestSummarizerRecordsStreamingUsage(t *testing.T) {
	client := &usageTestClient{response: &types.Response{
		Choices: []types.Choice{{Message: types.Message{Content: "a complete summary"}}},
		Usage: types.StreamUsage{
			PromptTokens: 100, CompletionTokens: 20, ReasoningTokens: 5,
			CacheHitTokens: 80, CacheMissTokens: 20, CacheUsageReported: true,
		},
	}}
	m := New(Config{CompactionModel: client, Compaction: CompactionHooks{SessionID: func() string { return "session-compaction" }}})
	var recordedUsage types.StreamUsage
	m.SetLLMUsageRecorder(func(usage types.StreamUsage) { recordedUsage = usage })
	var recordedCall calllog.Record
	originalWrite := writeCompactionRecord
	writeCompactionRecord = func(rec calllog.Record) { recordedCall = rec }
	t.Cleanup(func() { writeCompactionRecord = originalWrite })

	identity := protocol.ExecutionIdentity{RunID: "run", TaskID: "child", AttemptID: "attempt"}
	ctx := protocol.WithExecutionIdentity(t.Context(), identity)
	snap, _ := m.compactionInput(true)
	summary, err := m.streamingSummarizer(ctx, snap, nil)(nil, "")
	if err != nil || summary != "a complete summary" {
		t.Fatalf("summary = %q, err = %v", summary, err)
	}
	if recordedUsage.TotalTokens != 120 || recordedUsage.ReasoningTokens != 5 {
		t.Fatalf("run usage = %+v", recordedUsage)
	}
	if recordedCall.Source != "compaction" || recordedCall.SessionID != "session-compaction" || recordedCall.Model != "compact-model" || recordedCall.TotalTokens != 120 || recordedCall.ReasoningTokens != 5 {
		t.Fatalf("calllog = %+v", recordedCall)
	}
	if recordedCall.BaseURL != "https://example.com" {
		t.Fatalf("calllog base URL was not sanitized: %q", recordedCall.BaseURL)
	}
	if recordedCall.Execution != identity || recordedCall.CallID == "" {
		t.Fatalf("compaction lost execution identity: %+v", recordedCall)
	}
}

func TestSummarizerHandlesNilResponse(t *testing.T) {
	m := New(Config{CompactionModel: &usageTestClient{}})
	originalWrite := writeCompactionRecord
	writeCompactionRecord = func(calllog.Record) {}
	t.Cleanup(func() { writeCompactionRecord = originalWrite })

	snap, _ := m.compactionInput(true)
	if _, err := m.streamingSummarizer(context.Background(), snap, nil)(nil, ""); err == nil {
		t.Fatal("nil response should return an error")
	}
}

func TestManagerReport(t *testing.T) {
	baseSystemTokens := New(Config{SystemPrompt: "system", ContextWindow: 10_000}).Report().SystemPrompt
	m := New(Config{
		SystemPrompt: "system", ContextWindow: 10_000,
		RuntimePrompt: func() string { return "runtime environment metadata" },
	})
	m.Add("user", "hello")
	m.AddAssistant(types.Message{Content: "world"})
	m.BuildRequest(ModelRequest{})
	m.Add("user", "<workspace_event/>", types.MessageSourceRuntimeEvent)
	m.AddToolResultsBatch([]ToolResultMsg{{
		Message: types.Message{Content: "result", ToolCallID: "call_1"}, ToolName: "read",
	}})
	report := m.Report()
	if report.Budget != 10_000 || report.SystemPrompt == 0 {
		t.Fatalf("report budget/system = %+v", report)
	}
	if report.SystemPrompt != baseSystemTokens || report.SysInjections != 2 {
		t.Fatalf("runtime context should be a tagged user injection: base=%d report=%+v", baseSystemTokens, report)
	}
	if report.UserMessages != 1 || report.AssistantMsgs != 1 || report.ToolResults != 1 {
		t.Fatalf("report message counts = %+v", report)
	}
}

func TestSideQuestionEvidence(t *testing.T) {
	cm := New(Config{ContextWindow: 64000, SystemPrompt: "private-system"})
	input := protocol.InputWithImageAttachments("public [Image #1]", []protocol.ImageAttachment{{Label: "[Image #1]", Path: "/private-path.png"}}, true)
	cm.AddUser(input, nil)
	cm.AddTaskUpdate(1, "private-update")
	call := func(id string) types.ToolCall {
		return types.ToolCall{ID: id, Function: types.FunctionCall{Name: "read", Arguments: "private-args"}}
	}
	result := func(id, content string) ToolResultMsg {
		return ToolResultMsg{ToolName: "read", Message: types.Message{ToolCallID: id, Content: content}}
	}
	cm.AddAssistant(types.Message{ToolCalls: []types.ToolCall{call("a")}})
	cm.AddToolResultsBatch([]ToolResultMsg{result("a", "settled")})
	cm.AddAssistant(types.Message{ToolCalls: []types.ToolCall{call("b"), call("c")}})
	cm.AddToolResultsBatch([]ToolResultMsg{result("b", "private-partial")})
	msgs, err := cm.SideQuestionMessages("status?", 1024)
	if err != nil {
		t.Fatal(err)
	}
	var body string
	for _, msg := range msgs {
		body += msg.Content
	}
	if strings.Contains(body, "private-") || !strings.Contains(body, "settled") || !strings.Contains(body, "public") {
		t.Fatal(body)
	}
	failed := result("c", "failed result")
	failed.Message.IsError = true
	cm.AddToolResultsBatch([]ToolResultMsg{failed})
	msgs, err = cm.SideQuestionMessages("status?", 1024)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 || !strings.Contains(msgs[1].Content, "result 1/2") || !strings.Contains(msgs[1].Content, "tool_error:read batch 2 result 2/2") {
		t.Fatalf("missing result identity: %+v", msgs)
	}
	if _, err := cm.SideQuestionMessages(strings.Repeat("x", 4097), 1024); err == nil {
		t.Fatal("oversized question")
	}
}
