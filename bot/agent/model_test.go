package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"nekocode/bot/contextmgr"
	"nekocode/bot/policy"
	"nekocode/bot/provider/anthropic"
	"nekocode/bot/provider/openai"
	"nekocode/bot/provider/types"
	"nekocode/bot/reasoning"
	"nekocode/protocol"
)

type fakeLLM struct {
	messages []types.Message
	tokens   []types.StreamToken
	calls    int
}

func (f *fakeLLM) Chat(context.Context, []types.Message, []types.ToolDef) (*types.Response, error) {
	panic("Chat should not be called by model")
}

func (f *fakeLLM) ChatStream(ctx context.Context, messages []types.Message, tools []types.ToolDef) (<-chan types.StreamToken, <-chan error) {
	f.messages = messages
	f.calls++
	tokenCh := make(chan types.StreamToken, len(f.tokens))
	errCh := make(chan error, 1)
	for _, token := range f.tokens {
		tokenCh <- token
	}
	close(tokenCh)
	errCh <- nil
	close(errCh)
	return tokenCh, errCh
}

func (f *fakeLLM) SetMaxTokens(int) {}

func (f *fakeLLM) GetMaxTokens() int { return 0 }

func (f *fakeLLM) SetDisableThinking(bool) {}

func (f *fakeLLM) GetDisableThinking() bool { return false }

func TestWorkingStepReminderInModelRequest(t *testing.T) {
	a, llm := newTestAgentWithLLM(types.StreamToken{Content: "ok"})
	for _, tc := range []struct {
		remaining int
		present   bool
	}{{21, false}, {20, true}, {19, false}, {5, true}, {4, false}} {
		a.run.step = maxAgentSteps - tc.remaining
		a.run.todoBatches = 2
		if _, err := a.modelRunner.callLLMForTool(t.Context(), ""); err != nil {
			t.Fatal(err)
		}
		if messagesContain(llm.messages, "working steps left") != tc.present || a.run.todoBatches != 2 {
			t.Fatalf("remaining=%d reminder or todo counter incorrect", tc.remaining)
		}
	}
}

// failingLLM simulates a misconfigured model: the stream errors immediately
// on every call, so no assistant content ever reaches the context.
type failingLLM struct {
	fakeLLM
	calls int
}

func (f *failingLLM) ChatStream(context.Context, []types.Message, []types.ToolDef) (<-chan types.StreamToken, <-chan error) {
	f.calls++
	tokenCh := make(chan types.StreamToken)
	errCh := make(chan error, 1)
	errCh <- context.DeadlineExceeded
	close(tokenCh)
	close(errCh)
	return tokenCh, errCh
}

func newTestAgentWithLLM(tokens ...types.StreamToken) (*Agent, *fakeLLM) {
	a := newTestAgent()
	llm := &fakeLLM{tokens: tokens}
	a.deps.llmClient = llm
	return a, llm
}

func TestReasonAbsolutePathUsesModel(t *testing.T) {
	a, llm := newTestAgentWithLLM(types.StreamToken{Content: "answer"})
	result := a.modelRunner.reason("/tmp/example.py")
	if llm.calls != 1 || result.ActionInput != "answer" {
		t.Fatalf("result=%+v calls=%d", result, llm.calls)
	}
}

func TestReasonTextResponseStreamsAndClassifiesChat(t *testing.T) {
	a, _ := newTestAgentWithLLM(
		types.StreamToken{ReasoningContent: "thinking"},
		types.StreamToken{Content: "hello"},
		types.StreamToken{Content: " world"},
	)
	var streamedText, streamedReasoning string
	a.stream.text = func(delta string) { streamedText += delta }
	a.stream.reasoning = func(delta string) { streamedReasoning += delta }

	result := a.modelRunner.reason("hi")

	if result.ActionInput != "hello world" {
		t.Fatalf("ActionInput = %q, want hello world", result.ActionInput)
	}
	if result.ReasoningContent != "thinking" {
		t.Fatalf("response reasoning = %q, want thinking", result.ReasoningContent)
	}
	if streamedText != "hello world" {
		t.Fatalf("streamed text = %q, want hello world", streamedText)
	}
	if streamedReasoning != "thinking" {
		t.Fatalf("streamed reasoning = %q, want thinking", streamedReasoning)
	}
}

func TestReasonToolCallRecordsAssistantToolCall(t *testing.T) {
	a, _ := newTestAgentWithLLM(
		types.StreamToken{Content: "checking"},
		types.StreamToken{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "call-1", Name: "read", Arguments: `{"path":"main.go"}`}},
	)
	before := a.deps.ctxMgr.Len()

	result := a.modelRunner.reason("read main")

	if len(result.ToolCalls) != 1 {
		t.Fatalf("tool calls = %d, want 1", len(result.ToolCalls))
	}
	if result.ToolCalls[0].Name != "read" || result.ToolCalls[0].Args["path"] != "main.go" {
		t.Fatalf("unexpected tool call: %+v", result.ToolCalls[0])
	}
	if got := a.deps.ctxMgr.Len(); got != before+1 {
		t.Fatalf("context length = %d, want %d", got, before+1)
	}
}

func TestReasonDoesNotReusePreviousCallReasoning(t *testing.T) {
	a, llm := newTestAgentWithLLM(
		types.StreamToken{ReasoningContent: "first reasoning"},
		types.StreamToken{ReasoningSignature: "first signature"},
		types.StreamToken{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "call-1", Name: "read", Arguments: `{}`}},
	)
	a.deps.ctxMgr.ConfigureModel(contextmgr.ModelContext{
		Reasoning: types.ReasoningSettings{Replay: reasoning.ReplaySigned},
	})
	a.modelRunner.reason("first")

	llm.tokens = []types.StreamToken{
		{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "call-2", Name: "read", Arguments: `{}`}},
	}
	a.modelRunner.reason("second")

	messages := a.deps.ctxMgr.Build()
	last := messages[len(messages)-1]
	if last.ReasoningContent != "" || last.ReasoningSignature != "" {
		t.Fatalf("second call reused reasoning artifact: %+v", last)
	}
}

func TestSynthesizeRecordsAssistantResponse(t *testing.T) {
	a, _ := newTestAgentWithLLM(types.StreamToken{Content: "final answer"})
	before := a.deps.ctxMgr.Len()

	output := a.modelRunner.synthesize()

	if output != "final answer" {
		t.Fatalf("output = %q, want final answer", output)
	}
	if got := a.deps.ctxMgr.Len(); got != before+1 {
		t.Fatalf("context length = %d, want %d", got, before+1)
	}
}

func TestIsGarbledToolCall(t *testing.T) {
	cases := []struct {
		text string
		want bool
	}{
		{"<invoke name=\"read\"></invoke>", true},
		{"{\"tool_calls\":[{}]}", true},
		// Provider-injected DSML wrapper: the live failure mode replayed the
		// fullwidth pipe variant as plain content.
		{"<｜｜DSML｜｜ calls> <｜｜DSML｜｜ invoke name=\"edit\">", true},
		{"<DSML calls> <DSML invoke name=\"edit\">", true},
		{"<parameter name=\"path\" string=\"true\">a.go</parameter>", true},
		// Prose that merely mentions the protocol must not be mistaken for a
		// leaked call. The observed false positive was a long report that
		// described "DSML 前缀处理" twice.
		{"内部事件包含 DSML、tool_calls 等标记吗？", false},
		{"llmstream 的 DSML 前缀处理（provider 在重试流里注入的工具调用包装）", false},
		{"正常回答\n\n### 验证\n\n```\ngo build ./...\n```", false},
		// Naming a tag is not emitting it: no name= follow-up, so prose stays
		// an answer even when it quotes the exact tag spellings.
		{"参数标签写作 `<parameter name=\"path\">`，和 `<invoke` 配对使用。", false},
		{"protocolMarkers 里现在有 \"<invoke\"、\"</invoke\"、\"<parameter\" 这些片段。", false},
		{"真实泄漏时模型会写出 invoke 标签，而不是走原生工具通道。", false},
		{"正文只要出现 tool_use 这个词，旧的子串检测就会误判。", false},
		// Markdown code means the model is showing the syntax, not calling.
		{"```xml\n<invoke name=\"read\"><parameter name=\"path\">a.go</parameter></invoke>\n```", false},
		{"```json\n{\"tool_calls\":[{\"name\":\"read\"}]}\n```", false},
		// Inline code is a quotation too. A report showing the JSON call in
		// backticks used to be classified as a leak because the JSON check
		// inspected the raw text.
		{"调用形如 `{\"tool_calls\":[{\"name\":\"read\",\"arguments\":\"{}\"}]}` 的结构。", false},
		// A real leaked call is a short wrapper, even when it repeats.
		{strings.Repeat("<parameter name=\"path\">x</parameter>", 20), true},
		// A large argument (a write payload) must not hide the leak behind
		// the length bound: the response still opens with a call wrapper.
		{"<invoke name=\"write\"><parameter name=\"content\">" + strings.Repeat("x", 2000), true},
		{strings.Repeat("没有任何标记的正文。", 3000), false},
		{"normal answer", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := isGarbledToolCall(tc.text); got != tc.want {
			t.Fatalf("isGarbledToolCall(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}

// garbledPrefix guards the truncated-reply path, where the stream was cut
// before any closing structure arrived. It must still reject text that only
// quotes a tag, and must recognise the fullwidth-pipe DSML variant.
func TestGarbledPrefix(t *testing.T) {
	cases := []struct {
		text string
		want bool
	}{
		{"<｜｜DSML｜｜ calls> <｜｜DSML｜｜ invoke name=\"edit\">", true},
		{"<invoke name=\"read\">", true},
		{"<parameter name=\"path\">a.go", true},
		// A truncated answer that merely quotes the tag inline is prose.
		{"正文里提到 `<parameter name=\"path\">` 只是说明。", false},
		// An opening code fence means the model is showing the syntax.
		{"```xml\n<invoke name=\"read\">", false},
		{"正常回答", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := garbledPrefix(tc.text); got != tc.want {
			t.Fatalf("garbledPrefix(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}

func TestGarbledToolCallKeepsMarkdownExamples(t *testing.T) {
	for _, text := range []string{
		"~~~xml\n<invoke name=\"read\"></invoke>\n~~~",
		"示例：``<invoke name=\"read\"></invoke>``",
		"```xml\n<invoke name=\"read\"><parameter name=\"x\">`value`</parameter></invoke>\n```",
	} {
		if isGarbledToolCall(text) {
			t.Errorf("quoted answer discarded: %q", text)
		}
	}
}

// A long answer that discusses the protocol used to be discarded as a leaked
// call, which then injected a format-correction hint. It must stay an answer
// all the way through the model runner.
func TestReasonReportMentioningProtocolStaysChat(t *testing.T) {
	a, _ := newTestAgentWithLLM(
		types.StreamToken{Content: "## 改动范围\n\n"},
		types.StreamToken{Content: "llmstream 的 DSML 前缀处理（provider 在重试流里注入的工具调用包装）\n"},
		types.StreamToken{Content: "正文只要出现 tool_use 这个词，旧的子串检测就会误判。"},
	)

	result := a.modelRunner.reason("总结一下改动")

	if result.GarbledToolCall {
		t.Fatal("prose mentioning the protocol must not be classified as a leaked call")
	}
	if result.Action != actionChat {
		t.Fatalf("action = %v, want chat", result.Action)
	}
	if result.ActionInput == "" {
		t.Fatal("ActionInput is empty; the answer was discarded")
	}
}

// The real failure mode must still be detected after streaming.
func TestReasonLeakedCallIsGarbled(t *testing.T) {
	a, _ := newTestAgentWithLLM(
		types.StreamToken{Content: `<invoke name="read">`},
		types.StreamToken{Content: `<parameter name="path">a.go</parameter></invoke>`},
	)
	streamed := ""
	a.BindOutput(Output{Text: func(delta string) { streamed += delta }, ResetText: func() { streamed = "" }})

	result := a.modelRunner.reason("read a.go")

	if !result.GarbledToolCall {
		t.Fatalf("leaked call not detected: %+v", result)
	}
	if result.ActionInput != "" {
		t.Fatalf("garbled text must not become output, got %q", result.ActionInput)
	}
	if streamed != "" {
		t.Fatalf("format-rejected text remains visible: %q", streamed)
	}
}

func TestNativeToolCallsOnlyRetractProtocolText(t *testing.T) {
	for _, text := range []string{"Let me check.", `<｜｜DSML｜｜ calls>`} {
		a, _ := newTestAgentWithLLM(
			types.StreamToken{Content: text},
			types.StreamToken{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "c1", Name: "read", Arguments: `{}`}},
		)
		visible := ""
		a.BindOutput(Output{Text: func(d string) { visible += d }, ResetText: func() { visible = "" }})
		result := a.modelRunner.reason("read a.go")
		want := text
		if strings.Contains(text, "DSML") {
			want = ""
		}
		if len(result.ToolCalls) != 1 || result.TextContent != want || visible != want {
			t.Fatalf("text=%q result=%+v visible=%q", text, result, visible)
		}
	}
}

func TestSynthesisWhitespaceIsNotPersisted(t *testing.T) {
	a, _ := newTestAgentWithLLM(types.StreamToken{Content: " \n\t"})
	before := a.deps.ctxMgr.Len()
	if got := a.modelRunner.synthesize(); got != fallbackSynthesize || a.run.finalPersisted || a.deps.ctxMgr.Len() != before {
		t.Fatalf("blank response treated as an answer: %q, persisted=%v", got, a.run.finalPersisted)
	}
}

// A leaked call cannot be used as the synthesized final answer either.
func TestSynthesizeRejectsLeakedCall(t *testing.T) {
	a, _ := newTestAgentWithLLM(types.StreamToken{Content: `<invoke name="edit"></invoke>`})

	if got := a.modelRunner.synthesize(); got != fallbackSynthesize {
		t.Fatalf("synthesize = %q, want fallback", got)
	}
}

// A quoted call inside markdown code is an answer, not a leak, so it may be
// used as the final text.
func TestUsableFinalTextAllowsQuotedCall(t *testing.T) {
	if !usableFinalText("```xml\n<invoke name=\"read\"></invoke>\n```") {
		t.Fatal("a code-fenced example must remain a usable final answer")
	}
	if usableFinalText("<invoke name=\"read\"></invoke>") {
		t.Fatal("a bare leaked call must not be a usable final answer")
	}
	if usableFinalText("") {
		t.Fatal("empty text must not be usable")
	}
}

type outputLimitedLLM struct {
	fakeLLM
	maxOutput int
}

func (f *outputLimitedLLM) GetMaxTokens() int { return f.maxOutput }

func TestRequestBudgetFailureStopsRunBeforeInference(t *testing.T) {
	a := newTestAgent()
	a.deps.ctxMgr = contextmgr.New(contextmgr.Config{SystemPrompt: "small", ContextWindow: 1000})
	llm := &outputLimitedLLM{maxOutput: 2000}
	a.deps.llmClient = llm
	result := a.Run("hello", nil, nil)
	var budget *contextmgr.RequestBudgetError
	if !errors.As(result.Error, &budget) || llm.calls != 0 {
		t.Fatalf("budget failure did not stop run: %v calls=%d", result.Error, llm.calls)
	}
	if budget.Output != 2000 {
		t.Fatal("configured output limit was not reserved")
	}
}

func TestSynthesisPromptIsInsideRequestBudget(t *testing.T) {
	a := newTestAgent()
	a.deps.ctxMgr = contextmgr.New(contextmgr.Config{SystemPrompt: strings.Repeat("x", 3000), ContextWindow: 1100})
	llm := &outputLimitedLLM{maxOutput: 200}
	a.deps.llmClient = llm
	if _, err := a.deps.ctxMgr.PrepareRequest(context.Background(), contextmgr.ModelRequest{OutputTokens: 200}); err != nil {
		t.Fatal("base request should fit", err)
	}
	_, err := a.modelRunner.streamSynthesize(context.Background())
	var budget *contextmgr.RequestBudgetError
	if !errors.As(err, &budget) || llm.calls != 0 {
		t.Fatalf("synthesis bypassed budget: %v calls=%d", err, llm.calls)
	}
}

func TestSynthesisBudgetErrorIsReportedAsRunFailure(t *testing.T) {
	a := newTestAgent()
	a.deps.ctxMgr = contextmgr.New(contextmgr.Config{SystemPrompt: strings.Repeat("x", 3000), ContextWindow: 1000})
	llm := &outputLimitedLLM{maxOutput: 200}
	a.deps.llmClient = llm
	result := a.loopRunner.finishRun(nil)
	var budget *contextmgr.RequestBudgetError
	if !errors.As(result.Error, &budget) || llm.calls != 0 || result.FinalOutput != "" {
		t.Fatalf("budget error hidden by synthesis fallback: %+v", result)
	}
}

func TestSteeringDuringBudgetCompactionDoesNotLeaveFatalError(t *testing.T) {
	a := newTestAgent()
	a.setSteeringRun("test-run")
	summaries := 0
	m := contextmgr.New(contextmgr.Config{ContextWindow: 4000, Summarizer: func([]types.Message, string) (string, error) {
		summaries++
		if summaries == 1 {
			if err := a.TrySteer("updated task"); err != nil {
				t.Fatal(err)
			}
		}
		return "<summary>older work</summary>", nil
	}})
	for i := 0; i < 8; i++ {
		m.Add("user", strings.Repeat("q", 800))
		m.Add("assistant", strings.Repeat("a", 800))
	}
	a.deps.ctxMgr = m
	llm := &outputLimitedLLM{maxOutput: 1500}
	llm.tokens = []types.StreamToken{{Content: "continued"}}
	a.deps.llmClient = llm
	first := a.modelRunner.reason("initial task")
	if !first.Interrupted || a.run.err != nil {
		t.Fatalf("steering became fatal: %+v err=%v", first, a.run.err)
	}
	if !a.turnRunner.retryAfterInterruptedReasoning(first) {
		t.Fatal("steering did not resume")
	}
	next := a.modelRunner.reason("updated task")
	if next.Interrupted || next.ActionInput != "continued" || a.run.err != nil || llm.calls != 1 {
		t.Fatalf("resumed request failed: %+v err=%v calls=%d", next, a.run.err, llm.calls)
	}
}

func TestRunCompactsAtMostOnceBeforeInference(t *testing.T) {
	a := newTestAgent()
	summaries := 0
	m := contextmgr.New(contextmgr.Config{ContextWindow: 4000, Summarizer: func([]types.Message, string) (string, error) {
		summaries++
		return "<summary>" + strings.Repeat("s", 8500) + "</summary>", nil
	}})
	for range 8 {
		m.Add("user", strings.Repeat("q", 800))
		m.Add("assistant", strings.Repeat("a", 800))
	}
	a.deps.ctxMgr = m
	llm := &outputLimitedLLM{maxOutput: 1500}
	a.deps.llmClient = llm
	result := a.Run("continue", nil, nil)
	var budget *contextmgr.RequestBudgetError
	if !errors.As(result.Error, &budget) || summaries != 1 || llm.calls != 0 {
		t.Fatalf("request retried compaction or escaped admission: %v summaries=%d calls=%d", result.Error, summaries, llm.calls)
	}
}

func TestSynthesisCannotBypassPreModelGuard(t *testing.T) {
	a, llm := newTestAgentWithLLM(types.StreamToken{Content: "must not generate"})
	a.deps.gov.Register(policy.Hook{Name: "deny-model", Point: policy.PreModel, Guard: true, Run: func(context.Context, policy.State) (*policy.Result, error) {
		return &policy.Result{Decision: &policy.Decision{Action: policy.Reject, Reason: "model denied"}}, nil
	}})
	before := a.deps.ctxMgr.Len()
	result := a.loopRunner.finishRun(nil)
	if result.Error == nil || result.FinalOutput != "" || llm.calls != 0 || a.deps.ctxMgr.Len() != before {
		t.Fatalf("synthesis bypassed pre-model guard: %+v calls=%d", result, llm.calls)
	}
}

func TestSynthesisCannotPublishRejectedFinal(t *testing.T) {
	a, llm := newTestAgentWithLLM(types.StreamToken{Content: "must not publish"})
	a.deps.gov.Register(policy.Hook{Name: "deny-final", Point: policy.Stop, Guard: true, Run: func(_ context.Context, s policy.State) (*policy.Result, error) {
		if s.Facts().Response.Text != "must not publish" {
			t.Error("synthesis text missing from facts")
		}
		return &policy.Result{Decision: &policy.Decision{Action: policy.Reject, Reason: "final denied"}}, nil
	}})
	before := a.deps.ctxMgr.Len()
	result := a.loopRunner.finishRun(nil)
	if result.Error == nil || result.FinalOutput != "" || llm.calls != 1 || a.deps.ctxMgr.Len() != before {
		t.Fatalf("synthesis bypassed final guard: %+v calls=%d", result, llm.calls)
	}
}

func TestSynthesisFallbackStillPassesFinalGuard(t *testing.T) {
	a, _ := newTestAgentWithLLM()
	a.deps.gov.Register(policy.Hook{Name: "fallback-guard", Point: policy.Stop, Guard: true, Run: func(_ context.Context, s policy.State) (*policy.Result, error) {
		if s.Facts().Response.Intent != policy.FinalIntentError || s.Facts().Response.Text != fallbackSynthesize {
			t.Error("fallback facts not exposed")
		}
		return &policy.Result{Decision: &policy.Decision{Action: policy.Reject, Reason: "no fallback"}}, nil
	}})
	if got := a.loopRunner.finishRun(nil); got.Error == nil || got.FinalOutput != "" {
		t.Fatalf("fallback bypassed guard: %+v", got)
	}
}

func TestSynthesisStopsWhenFinalHookInterrupts(t *testing.T) {
	a, _ := newTestAgentWithLLM(types.StreamToken{Content: "interrupted"})
	a.deps.gov.Register(policy.Hook{Name: "interrupt", Point: policy.Stop, Run: func(context.Context, policy.State) (*policy.Result, error) {
		reason := policy.StopInterrupted
		return &policy.Result{Decision: &policy.Decision{Action: policy.Terminate, StopReason: reason}}, nil
	}})
	if got := a.loopRunner.finishRun(nil); !got.Interrupted || a.run.finalPersisted {
		t.Fatalf("synthesis ignored interruption: %+v", got)
	}
}

func TestSteeringDuringPreModelDoesNotBecomeGuardRejection(t *testing.T) {
	a, llm := newTestAgentWithLLM(types.StreamToken{Content: "continued"})
	a.setSteeringRun("test-run")
	calls := 0
	a.deps.gov.Register(policy.Hook{Name: "steer", Point: policy.PreModel, Run: func(ctx context.Context, _ policy.State) (*policy.Result, error) {
		calls++
		if calls == 1 {
			if err := a.TrySteer("updated task"); err != nil {
				t.Fatal(err)
			}
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return nil, nil
	}})
	first := a.modelRunner.reason("initial task")
	if !first.Interrupted || a.run.err != nil || llm.calls != 0 {
		t.Fatalf("steering became rejection: %+v err=%v calls=%d", first, a.run.err, llm.calls)
	}
	if !a.turnRunner.retryAfterInterruptedReasoning(first) {
		t.Fatal("steering did not resume")
	}
	next := a.modelRunner.reason("updated task")
	if next.Interrupted || next.ActionInput != "continued" || llm.calls != 1 {
		t.Fatalf("resume failed: %+v calls=%d", next, llm.calls)
	}
}

func TestTokenLimitIsIncompleteRun(t *testing.T) {
	for _, reason := range []string{"length", "max_tokens"} {
		a, llm := newTestAgentWithLLM(types.StreamToken{Content: "partial answer"}, types.StreamToken{FinishReason: reason})
		result := a.loopRunner.runContext(t.Context(), "write a report", nil, nil)
		if result.Error == nil || result.StopReason != "incomplete" || result.FinalOutput != "" || llm.calls != 1 {
			t.Fatalf("reason=%s result=%+v calls=%d", reason, result, llm.calls)
		}
	}
}

func TestFilteredOrMalformedToolReplyCannotComplete(t *testing.T) {
	for _, tc := range []struct {
		name  string
		token types.StreamToken
	}{
		{"filtered", types.StreamToken{FinishReason: "content_filter"}},
		{"OpenAI missing calls", types.StreamToken{FinishReason: "tool_calls"}},
		{"Anthropic missing calls", types.StreamToken{FinishReason: "tool_use"}},
		{"missing ID", types.StreamToken{ToolCallDelta: &types.ToolCallDelta{Name: "read", Arguments: "{}"}}},
		{"blank name", types.StreamToken{ToolCallDelta: &types.ToolCallDelta{ID: "r", Name: " ", Arguments: "{}"}}},
		{"invalid JSON", types.StreamToken{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "r", Name: "read", Arguments: "{"}}},
		{"null arguments", types.StreamToken{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "r", Name: "read", Arguments: "null"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, llm := newTestAgentWithLLM(types.StreamToken{Content: "."}, tc.token)
			result := a.loopRunner.runContext(t.Context(), "check that", nil, nil)
			if result.Error == nil || result.FinalOutput != "" || result.StopReason != "incomplete" || llm.calls != 1 {
				t.Fatalf("reply=%+v calls=%d", result, llm.calls)
			}
			for _, message := range a.deps.ctxMgr.Snapshot().Transcript {
				if message.Role == "assistant" || message.Role == "tool" {
					t.Fatalf("incomplete response persisted a %s message", message.Role)
				}
			}
		})
	}
}

func TestOpenAIRefusalDeltaWithNormalStopIsIncomplete(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		io.WriteString(w, `data: {"choices":[{"delta":{"content":"I will check."}}]}

data: {"choices":[{"delta":{"refusal":"I cannot fulfill that request."}}]}

data: {"choices":[{"delta":{},"finish_reason":"stop"}]}

data: [DONE]

`)
	}))
	defer server.Close()
	a := newTestAgent()
	a.deps.llmClient = openai.New("", server.URL, "local-test-model")
	result := a.loopRunner.runContext(t.Context(), "review the request", nil, nil)
	if result.StopReason != "incomplete" || result.FinalOutput != "" || result.Error == nil || !strings.Contains(result.Error.Error(), "refusal") {
		t.Fatalf("provider refusal reported as answer: %+v", result)
	}
}

func TestInterruptedTurnKeepsPreviouslyDrainedSteering(t *testing.T) {
	a, _ := newTestAgentWithLLM(types.StreamToken{Content: "continued"})
	a.setSteeringRun("test-run")
	if err := a.TrySteer("preserve the original"); err != nil {
		t.Fatal(err)
	}
	a.deps.gov.Register(policy.Hook{Name: "second-steer", Point: policy.PreModel, Run: func(ctx context.Context, _ policy.State) (*policy.Result, error) {
		if err := a.TrySteer("use the smaller dataset"); err != nil {
			t.Fatal(err)
		}
		return nil, ctx.Err()
	}})
	if a.loopRunner.runTurn("initial", nil) {
		t.Fatal("expected retry")
	}
	snap := a.deps.ctxMgr.Snapshot()
	for _, messages := range [][]types.Message{snap.Messages, snap.Transcript} {
		if len(messages) < 2 || messages[len(messages)-2].Content != "preserve the original" || messages[len(messages)-1].Content != "use the smaller dataset" {
			t.Fatalf("lost steering: %+v", messages)
		}
	}
}

type detachedCancellationLLM struct{ fakeLLM }

func (f *detachedCancellationLLM) ChatStream(context.Context, []types.Message, []types.ToolDef) (<-chan types.StreamToken, <-chan error) {
	f.calls++
	tokens := make(chan types.StreamToken)
	close(tokens)
	errs := make(chan error, 1)
	errs <- context.Canceled
	close(errs)
	return tokens, errs
}

func TestDetachedProviderCancellationEndsRun(t *testing.T) {
	a := newTestAgent()
	llm := new(detachedCancellationLLM)
	a.deps.llmClient = llm
	result := a.Run("inspect", nil, nil)
	if llm.calls != 1 || result.Interrupted || !errors.Is(result.Error, context.Canceled) || result.StopReason != "execution_error" {
		t.Fatalf("calls=%d result=%+v", llm.calls, result)
	}
}

func TestReasoningWithoutDeliveryEndsIncomplete(t *testing.T) {
	a, llm := newTestAgentWithLLM(types.StreamToken{ReasoningContent: "considering"}, types.StreamToken{Content: "  "}, types.StreamToken{FinishReason: "stop"})
	result := a.Run("inspect", nil, nil)
	if llm.calls != 1 || result.StopReason != "incomplete" || result.FinalOutput != "" || len(a.deps.ctxMgr.Snapshot().Messages) != 0 {
		t.Fatalf("calls=%d result=%+v", llm.calls, result)
	}
}

func TestExplicitPreModelInterruptStopsWithoutProvider(t *testing.T) {
	a, llm := newTestAgentWithLLM(types.StreamToken{Content: "unused"})
	a.deps.gov.Register(policy.Hook{Name: "explicit-interrupt", Point: policy.PreModel, Run: func(context.Context, policy.State) (*policy.Result, error) {
		reason := policy.StopInterrupted
		return &policy.Result{Decision: &policy.Decision{Action: policy.Terminate, StopReason: reason}}, nil
	}})
	r := a.Run("request", nil, nil)
	if llm.calls != 0 || r.StopReason != "cancelled" || !r.Interrupted {
		t.Fatalf("calls=%d result=%+v", llm.calls, r)
	}
}

func TestAbortFlagBeforeContextCancellationEndsInterrupted(t *testing.T) {
	a, llm := newTestAgentWithLLM(types.StreamToken{Content: "unused"})
	a.deps.gov.Register(policy.Hook{Name: "abort-window", Point: policy.PreModel, Run: func(context.Context, policy.State) (*policy.Result, error) {
		// Hold Abort between publishing Finished and cancelling the context.
		a.life.Finished().Store(true)
		return nil, nil
	}})
	result := a.Run("inspect", nil, nil)
	if llm.calls != 1 || !result.Interrupted || result.Error != nil || result.StopReason != "cancelled" {
		t.Fatalf("calls=%d result=%+v", llm.calls, result)
	}
}

func TestCancellationDuringPartialSynthesis(t *testing.T) {
	for _, tc := range []struct {
		name   string
		abort  bool
		reason string
	}{{"provider", false, "execution_error"}, {"abort", true, "cancelled"}} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestAgent()
			a.deps.llmClient = new(detachedCancellationLLM)
			// Normal loop completion also sets Finished before requesting a summary.
			a.life.Finished().Store(true)
			a.run.partialCloseout = true
			if tc.abort {
				a.deps.gov.Register(policy.Hook{Name: "abort-summary", Point: policy.PreModel, Run: func(context.Context, policy.State) (*policy.Result, error) {
					a.Abort()
					return nil, nil
				}})
			}
			result := a.loopRunner.finishRun(nil)
			a.loopRunner.publishSummary(result, nil)
			var wantErr error
			if !tc.abort {
				wantErr = context.Canceled
			}
			if result.StopReason != tc.reason || result.Interrupted != tc.abort || !errors.Is(result.Error, wantErr) {
				t.Fatalf("unexpected synthesis result: %+v", result)
			}
		})
	}
}

func TestDotOnlyModelText(t *testing.T) {
	for _, tc := range []struct {
		name   string
		chunks []string
		tool   bool
		want   string
	}{
		{"tool placeholder", []string{" ", ".", "\n"}, true, ""},
		{"literal answer", []string{"."}, false, "."},
		{"colored tool placeholder", []string{"\x1b", "[3", "1m.", "\x1b[", "0m"}, true, ""},
		{"colon color tool placeholder", []string{"\x1b[38:2:", ":255:0:", "0m.", "\x1b[0m"}, true, ""},
		{"colored final period", []string{"\x1b[31m.\x1b[0m"}, false, "."},
		{"colored tool path", []string{"\x1b[31m.", "/main", ".go\x1b[0m"}, true, "./main.go"},
		{"incomplete escape", []string{"Done.", "\x1b[3"}, false, "Done.\x1b[3"},
		{"path", []string{" ", ".", "/main.go"}, true, " ./main.go"},
		{"ellipsis", []string{".", ".", "."}, false, "..."},
		{"sentence", []string{"Done", "."}, false, "Done."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var tokens []types.StreamToken
			for _, chunk := range tc.chunks {
				tokens = append(tokens, types.StreamToken{Content: chunk})
			}
			if tc.tool {
				tokens = append(tokens, types.StreamToken{ToolCallDelta: &types.ToolCallDelta{ID: "call", Name: "read", Arguments: "{}"}})
			}
			a, _ := newTestAgentWithLLM(tokens...)
			var visible strings.Builder
			a.stream.text = func(delta string) { visible.WriteString(delta) }
			got := a.modelRunner.reason("read")
			if visible.String() != tc.want {
				t.Fatalf("stream = %q, want %q", visible.String(), tc.want)
			}
			if tc.tool {
				messages := a.deps.ctxMgr.Snapshot().Transcript
				last := messages[len(messages)-1]
				if len(last.ToolCalls) != 1 || last.Content != tc.want || got.TextContent != tc.want {
					t.Fatalf("tool message = %+v, reasoning = %+v", last, got)
				}
			} else if got.ActionInput != tc.want || (got.Action == actionEmptyResponse) != (tc.want == "") {
				t.Fatalf("reasoning = %+v", got)
			}
		})
	}
}

func TestRunAcceptsLiteralPeriodAnswer(t *testing.T) {
	a, _ := newTestAgentWithLLM(types.StreamToken{Content: "."})
	result := a.Run("只回复一个英文句号", nil, nil)
	if result.Error != nil || result.FinalOutput != "." {
		t.Fatalf("output=%q error=%v", result.FinalOutput, result.Error)
	}
	messages := a.deps.ctxMgr.Snapshot().Transcript
	if got := messages[len(messages)-1].PublicAssistantText(); got != "." {
		t.Fatalf("replayed answer = %q", got)
	}
}

func TestConflictingStreamedToolCalls(t *testing.T) {
	first := types.ToolCallDelta{Index: 0, ID: "first", Name: "read", Arguments: "{}"}
	for _, second := range []types.ToolCallDelta{
		{Index: 1, ID: "first", Name: "glob", Arguments: "{}"},
		{Index: 0, ID: "second"},
		{Index: 0, Name: "glob"},
	} {
		a, _ := newTestAgentWithLLM(types.StreamToken{ToolCallDelta: &first}, types.StreamToken{ToolCallDelta: &second})
		before := a.deps.ctxMgr.Len()
		result := a.modelRunner.reason("check")
		if !errors.Is(a.run.err, protocol.ErrIncompleteResponse) || len(result.ToolCalls) != 0 || a.deps.ctxMgr.Len() != before {
			t.Fatalf("accepted conflicting delta %+v: result=%+v err=%v", second, result, a.run.err)
		}
	}
}

func TestOpenAIRejectsToolCallAfterStop(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `data: {"choices":[{"delta":{"content":"Done."},"finish_reason":"stop"}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"x","function":{"name":"read","arguments":"{}"}}]}}]}

data: [DONE]

`)
	}))
	defer server.Close()
	a := newTestAgent()
	a.deps.llmClient = openai.New("", server.URL, "local-test")
	before := a.deps.ctxMgr.Len()
	result := a.modelRunner.reason("check")
	if !errors.Is(a.run.err, protocol.ErrIncompleteResponse) || len(result.ToolCalls) != 0 || a.deps.ctxMgr.Len() != before {
		t.Fatalf("late call accepted: result=%+v err=%v", result, a.run.err)
	}
}

func TestMalformedWireFieldsCannotCommit(t *testing.T) {
	const toolStart = `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"a","name":"read","input":{}}}`
	const toolStop = `{"type":"content_block_stop","index":0}`
	const messageStop = `{"type":"message_stop"}`
	const firstCall = `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"read"}}]}}]}`
	for _, tc := range []struct {
		name      string
		anthropic bool
		frames    []string
	}{
		{"openai ambiguous choice", false, []string{`{"choices":[{"index":0,"delta":{"content":"A"}},{"index":1,"delta":{"content":"B"}}]}`, `{"choices":[{"index":null,"delta":{"content":"X"}}]}`, "[DONE]"}},
		{"openai unindexed choice in mixed stream", false, []string{`{"choices":[{"index":1,"delta":{"content":"B"}}]}`, `{"choices":[{"delta":{"content":"X"}}]}`, "[DONE]"}},
		{"openai null index", false, []string{firstCall, `{"choices":[{"delta":{"tool_calls":[{"index":null,"function":{"arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`, "[DONE]"}},
		{"openai missing index", false, []string{firstCall, `{"choices":[{"delta":{"tool_calls":[{"function":{"arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`, "[DONE]"}},
		{"openai malformed finish", false, []string{`{"choices":[{"delta":{"content":"partial"}}]}`, `{"choices":[{"delta":{"content":{}},"finish_reason":"length"}]}`, "[DONE]"}},
		{"anthropic malformed terminal JSON", true, []string{`{"type":"content_block_delta","delta":{"type":"text_delta","text":"partial"}}`, `{"type":"message_delta","delta":{"stop_reason":"max_tokens"}`, messageStop}},
		{"anthropic ambiguous input", true, []string{`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"a","name":"read","input":{"path":"sample.txt"}}}`, `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"limit\":2}"}}`, toolStop, messageStop}},
		{"anthropic missing index", true, []string{toolStart, `{"type":"content_block_delta","delta":{"type":"input_json_delta","partial_json":"{}"}}`, toolStop, messageStop}},
		{"anthropic null stop index", true, []string{toolStart, `{"type":"content_block_stop","index":null}`, messageStop}},
		{"anthropic missing text", true, []string{`{"type":"content_block_delta","delta":{"type":"text_delta","text":"partial"}}`, `{"type":"content_block_delta","delta":{"type":"text_delta"}}`, messageStop}},
		{"anthropic null text", true, []string{`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"partial"}}`, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":null}}`, toolStop, messageStop}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				for _, frame := range tc.frames {
					io.WriteString(w, "data: "+frame+"\n\n")
				}
			}))
			defer server.Close()
			a := newTestAgent()
			if tc.anthropic {
				a.deps.llmClient = anthropic.New("", server.URL, "local")
			} else {
				a.deps.llmClient = openai.New("", server.URL, "local")
			}
			before := a.deps.ctxMgr.Len()
			r := a.modelRunner.reason("check")
			if !errors.Is(a.run.err, protocol.ErrIncompleteResponse) || r.ActionInput != "" || len(r.ToolCalls) != 0 || a.deps.ctxMgr.Len() != before {
				t.Fatalf("result=%+v err=%v", r, a.run.err)
			}
			if tc.name == "openai malformed finish" && !strings.Contains(a.run.err.Error(), "token limit") {
				t.Fatalf("lost truncation reason: %v", a.run.err)
			}
		})
	}
}

func TestSignedThinkingSurvivesTranscriptReplay(t *testing.T) {
	frames := []string{
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"before"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"redacted_thinking","data":"opaque"}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"thinking","thinking":"one","signature":"first"}}`,
		`{"type":"content_block_stop","index":2}`,
		`{"type":"content_block_start","index":3,"content_block":{"type":"thinking","thinking":""}}`,
		`{"type":"content_block_delta","index":3,"delta":{"type":"thinking_delta","thinking":"two"}}`,
		`{"type":"content_block_delta","index":3,"delta":{"type":"signature_delta","signature":"second"}}`,
		`{"type":"content_block_stop","index":3}`,
		`{"type":"content_block_start","index":4,"content_block":{"type":"tool_use","id":"r","name":"read","input":{}}}`,
		`{"type":"content_block_stop","index":4}`,
		`{"type":"content_block_start","index":5,"content_block":{"type":"text","text":"after"}}`,
		`{"type":"content_block_stop","index":5}`,
		`{"type":"message_stop"}`,
	}
	requests := make(chan []byte, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		requests <- body
		for _, frame := range frames {
			io.WriteString(w, "data: "+frame+"\n\n")
		}
	}))
	defer server.Close()
	client := anthropic.New("", server.URL, "local")
	client.SetReasoningSettings(types.ReasoningSettings{Replay: reasoning.ReplaySigned})
	a := newTestAgent()
	a.deps.llmClient = client
	result := a.modelRunner.reason("check")
	if a.run.err != nil || len(result.ToolCalls) != 1 {
		t.Fatalf("result=%+v err=%v", result, a.run.err)
	}
	<-requests
	data, err := json.Marshal(a.deps.ctxMgr.Snapshot().Transcript)
	if err != nil {
		t.Fatal(err)
	}
	var restored []types.Message
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	tokens, errs := client.ChatStream(t.Context(), restored, nil)
	for range tokens {
	}
	if err := <-errs; err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Messages []struct {
			Role    string
			Content json.RawMessage
		}
	}
	if err := json.Unmarshal(<-requests, &wire); err != nil {
		t.Fatal(err)
	}
	var blocks []struct{ Type, Thinking, Signature, Text, Data string }
	if err := json.Unmarshal(wire.Messages[len(wire.Messages)-1].Content, &blocks); err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, b := range blocks {
		kinds = append(kinds, b.Type)
	}
	if !slices.Equal(kinds, []string{"text", "redacted_thinking", "thinking", "thinking", "tool_use", "text"}) || blocks[0].Text != "before" || blocks[1].Data != "opaque" || blocks[5].Text != "after" {
		t.Fatalf("unexpected replay order or data: %+v", blocks)
	}
	var signed []types.SignedThinkingBlock
	for _, b := range blocks {
		if b.Type == "thinking" {
			signed = append(signed, types.SignedThinkingBlock{Text: b.Thinking, Signature: b.Signature})
		}
	}
	want := []types.SignedThinkingBlock{{Text: "one", Signature: "first"}, {Text: "two", Signature: "second"}}
	if !slices.Equal(signed, want) {
		t.Fatalf("replayed blocks = %+v", signed)
	}
}

func TestOpenAIKeepsPrimaryChoice(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `data: {"choices":[{"index":0,"delta":{"content":"A"}}]}

data: {"choices":[{"index":1,"delta":{"tool_calls":[{"index":0,"id":"other","function":{"name":"read","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}

data: {"choices":[{"index":1,"delta":{"content":"other"}},{"index":0,"delta":{"content":"B"},"finish_reason":"stop"}]}

data: [DONE]

`)
	}))
	defer server.Close()
	a := newTestAgent()
	a.deps.llmClient = openai.New("", server.URL, "local")
	r := a.modelRunner.reason("check")
	if a.run.err != nil || r.ActionInput != "AB" || len(r.ToolCalls) != 0 {
		t.Fatalf("result=%+v err=%v", r, a.run.err)
	}
}

func TestSynthesisPreservesSignedBlocks(t *testing.T) {
	signed := []types.SignedThinkingBlock{{Text: "sample", Signature: "sig"}}
	layout := []types.ReplayBlock{{Type: "thinking"}, {Type: "text", TextBytes: 7}}
	a, _ := newTestAgentWithLLM(types.StreamToken{ReasoningContent: "sample", Content: "summary"}, types.StreamToken{SignedThinking: signed, ReplayBlocks: layout})
	if got := a.modelRunner.synthesize(); got != "summary" {
		t.Fatal(got)
	}
	transcript := a.deps.ctxMgr.Snapshot().Transcript
	msg := transcript[len(transcript)-1]
	if msg.ReasoningSignature != "sig" || !slices.Equal(msg.SignedThinking, signed) || !slices.Equal(msg.ReplayBlocks, layout) {
		t.Fatalf("saved summary=%+v", msg)
	}
}

func TestSynthesisRejectsUnfinishedToolRequest(t *testing.T) {
	a, _ := newTestAgentWithLLM(types.StreamToken{Content: "I will read the report."},
		types.StreamToken{ToolCallDelta: &types.ToolCallDelta{ID: "a", Name: "read", Arguments: "{}"}},
		types.StreamToken{FinishReason: "tool_calls"})
	before := a.deps.ctxMgr.Len()
	if got := a.modelRunner.synthesize(); got != "" || !errors.Is(a.run.err, protocol.ErrIncompleteResponse) || a.run.finalPersisted || a.deps.ctxMgr.Len() != before {
		t.Fatalf("synthesis = %q, persisted = %v, err = %v", got, a.run.finalPersisted, a.run.err)
	}
}
