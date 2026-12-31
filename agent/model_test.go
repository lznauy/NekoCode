package agent

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"nekocode/agent/contextmgr"
	"nekocode/agent/policy"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/provider/reasoning"
	"nekocode/provider/types"
	"nekocode/tools"
	"nekocode/tools/core"
)

type fakeLLM struct {
	tools    []types.ToolDef
	messages []types.Message
	tokens   []types.StreamToken
	calls    int
}

func (f *fakeLLM) Chat(context.Context, []types.Message, []types.ToolDef) (*types.Response, error) {
	panic("Chat should not be called by model")
}

func (f *fakeLLM) ChatStream(ctx context.Context, messages []types.Message, tools []types.ToolDef) (<-chan types.StreamToken, <-chan error) {
	f.messages = messages
	f.tools = tools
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
	a.stream.Text = func(delta string) { streamedText += delta }
	a.stream.Reason = func(delta string) { streamedReasoning += delta }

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

func TestSynthesisWhitespaceIsNotPersisted(t *testing.T) {
	a, _ := newTestAgentWithLLM(types.StreamToken{Content: " \n\t"})
	before := a.deps.ctxMgr.Len()
	if got := a.modelRunner.synthesize(); got != fallbackSynthesize || (a.run.finalText != "") || a.deps.ctxMgr.Len() != before {
		t.Fatalf("blank response treated as an answer: %q, persisted=%v", got, (a.run.finalText != ""))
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
	testutil.Check(t, a.deps.gov.Register(policy.Hook{Name: "deny-model", Point: policy.PreModel, Guard: true, Run: func(context.Context, policy.State) (*policy.Result, error) {
		return &policy.Result{Decision: &policy.Decision{Action: policy.Reject, Reason: "model denied"}}, nil
	}}))
	before := a.deps.ctxMgr.Len()
	result := a.loopRunner.finishRun(nil)
	if result.Error == nil || result.FinalOutput != "" || llm.calls != 0 || a.deps.ctxMgr.Len() != before {
		t.Fatalf("synthesis bypassed pre-model guard: %+v calls=%d", result, llm.calls)
	}
}

func TestSynthesisCannotPublishRejectedFinal(t *testing.T) {
	a, llm := newTestAgentWithLLM(types.StreamToken{Content: "must not publish"})
	testutil.Check(t, a.deps.gov.Register(policy.Hook{Name: "deny-final", Point: policy.Stop, Guard: true, Run: func(_ context.Context, s policy.State) (*policy.Result, error) {
		if s.Facts().Response.Text != "must not publish" {
			t.Error("synthesis text missing from facts")
		}
		return &policy.Result{Decision: &policy.Decision{Action: policy.Reject, Reason: "final denied"}}, nil
	}}))
	before := a.deps.ctxMgr.Len()
	result := a.loopRunner.finishRun(nil)
	if result.Error == nil || result.FinalOutput != "" || llm.calls != 1 || a.deps.ctxMgr.Len() != before {
		t.Fatalf("synthesis bypassed final guard: %+v calls=%d", result, llm.calls)
	}
}

func TestSynthesisFallbackStillPassesFinalGuard(t *testing.T) {
	a, _ := newTestAgentWithLLM()
	testutil.Check(t, a.deps.gov.Register(policy.Hook{Name: "fallback-guard", Point: policy.Stop, Guard: true, Run: func(_ context.Context, s policy.State) (*policy.Result, error) {
		if s.Facts().Response.Intent != policy.FinalIntentError || s.Facts().Response.Text != fallbackSynthesize {
			t.Error("fallback facts not exposed")
		}
		return &policy.Result{Decision: &policy.Decision{Action: policy.Reject, Reason: "no fallback"}}, nil
	}}))
	if got := a.loopRunner.finishRun(nil); got.Error == nil || got.FinalOutput != "" {
		t.Fatalf("fallback bypassed guard: %+v", got)
	}
}

func TestSynthesisStopsWhenFinalHookInterrupts(t *testing.T) {
	a, _ := newTestAgentWithLLM(types.StreamToken{Content: "interrupted"})
	testutil.Check(t, a.deps.gov.Register(policy.Hook{Name: "interrupt", Point: policy.Stop, Run: func(context.Context, policy.State) (*policy.Result, error) {
		reason := policy.StopInterrupted
		return &policy.Result{Decision: &policy.Decision{Action: policy.Terminate, StopReason: reason}}, nil
	}}))
	if got := a.loopRunner.finishRun(nil); !got.Interrupted || (a.run.finalText != "") {
		t.Fatalf("synthesis ignored interruption: %+v", got)
	}
}

func TestSteeringDuringPreModelDoesNotBecomeGuardRejection(t *testing.T) {
	a, llm := newTestAgentWithLLM(types.StreamToken{Content: "continued"})
	a.setSteeringRun("test-run")
	calls := 0
	testutil.Check(t, a.deps.gov.Register(policy.Hook{Name: "steer", Point: policy.PreModel, Run: func(ctx context.Context, _ policy.State) (*policy.Result, error) {
		calls++
		if calls == 1 {
			if err := a.TrySteer("updated task"); err != nil {
				t.Fatal(err)
			}
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return nil, nil
	}}))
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
		result := a.RunContext(t.Context(), "write a report", nil, nil)
		if result.Error == nil || result.StopReason != "incomplete" || result.FinalOutput != "" || llm.calls != 1+maxOutputLimitRetries {
			t.Fatalf("reason=%s result=%+v calls=%d", reason, result, llm.calls)
		}
	}
}

func TestFilteredOrMalformedToolReplyCannotComplete(t *testing.T) {
	for _, tc := range []struct {
		name      string
		token     types.StreamToken
		wantCalls int
	}{
		{"filtered", types.StreamToken{FinishReason: "content_filter"}, 1},
		{"OpenAI missing calls", types.StreamToken{FinishReason: "tool_calls"}, 1},
		{"Anthropic missing calls", types.StreamToken{FinishReason: "tool_use"}, 1},
		{"missing ID", types.StreamToken{ToolCallDelta: &types.ToolCallDelta{Name: "read", Arguments: "{}"}}, 1},
		{"blank name", types.StreamToken{ToolCallDelta: &types.ToolCallDelta{ID: "r", Name: " ", Arguments: "{}"}}, 1},
		{"invalid JSON", types.StreamToken{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "r", Name: "read", Arguments: "{"}}, 1 + maxToolBatchRepairs},
		{"null arguments", types.StreamToken{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "r", Name: "read", Arguments: "null"}}, 1 + maxToolBatchRepairs},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, llm := newTestAgentWithLLM(types.StreamToken{Content: "."}, tc.token)
			result := a.RunContext(t.Context(), "check that", nil, nil)
			if result.Error == nil || result.FinalOutput != "" || result.StopReason != "incomplete" || llm.calls != tc.wantCalls {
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
			a.stream.Text = func(delta string) { visible.WriteString(delta) }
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
	if got := a.modelRunner.synthesize(); got != "" || !errors.Is(a.run.err, protocol.ErrIncompleteResponse) || (a.run.finalText != "") || a.deps.ctxMgr.Len() != before {
		t.Fatalf("synthesis = %q, persisted = %v, err = %v", got, (a.run.finalText != ""), a.run.err)
	}
}

type synthesizeToolCheckLLM struct {
	receivedTools [][]types.ToolDef
	responses     [][]types.StreamToken
}

func (c *synthesizeToolCheckLLM) Chat(context.Context, []types.Message, []types.ToolDef) (*types.Response, error) {
	return nil, errors.New("unused")
}

func (c *synthesizeToolCheckLLM) ChatStream(_ context.Context, _ []types.Message, defs []types.ToolDef) (<-chan types.StreamToken, <-chan error) {
	c.receivedTools = append(c.receivedTools, append([]types.ToolDef(nil), defs...))
	var batch []types.StreamToken
	if len(c.responses) > 0 {
		batch = c.responses[0]
		c.responses = c.responses[1:]
	}
	toks := make(chan types.StreamToken, len(batch))
	for _, tok := range batch {
		toks <- tok
	}
	close(toks)
	errs := make(chan error)
	close(errs)
	return toks, errs
}

type dummySynthTool struct{}

func (dummySynthTool) Name() string        { return "read" }
func (dummySynthTool) Description() string { return "read a file" }
func (dummySynthTool) Parameters() []core.Parameter {
	return nil
}
func (dummySynthTool) ExecutionMode(map[string]any) core.ExecutionMode { return core.ModeParallel }
func (dummySynthTool) Execute(context.Context, map[string]any) (core.ToolOutput, error) {
	return core.ToolOutput{}, nil
}

func TestSynthesizePreservesToolsForCacheAndFallsBackWithoutTools(t *testing.T) {
	// 1. Happy path: keeps active tool definitions so provider KV cache stays warm.
	llm1 := &synthesizeToolCheckLLM{
		responses: [][]types.StreamToken{{{Content: "final warm summary", FinishReason: "stop"}}},
	}
	a1 := New(t.Context(), Config{Context: contextmgr.New(contextmgr.Config{}), Model: llm1, Tools: tools.New(dummySynthTool{})})
	msg, err := a1.modelRunner.streamSynthesize(t.Context())
	if err != nil || msg.Content != "final warm summary" {
		t.Fatalf("warm synthesize: msg=%+v err=%v", msg, err)
	}
	if len(llm1.receivedTools) != 1 || len(llm1.receivedTools[0]) != 1 {
		t.Fatalf("expected 1 call preserving active tool defs, got %+v", llm1.receivedTools)
	}

	// 2. Fallback path: if model ignores directive and requests a tool, retry without tool definitions.
	llm2 := &synthesizeToolCheckLLM{
		responses: [][]types.StreamToken{
			{
				{Content: "Let me check..."},
				{ToolCallDelta: &types.ToolCallDelta{ID: "tc-1", Name: "read", Arguments: "{}"}},
				{FinishReason: "tool_calls"},
			},
			{
				{Content: "tool-free fallback summary", FinishReason: "stop"},
			},
		},
	}
	resets := 0
	a2 := New(t.Context(), Config{Context: contextmgr.New(contextmgr.Config{}), Model: llm2, Tools: tools.New(dummySynthTool{}), Output: Output{ResetText: func() { resets++ }}})
	msg, err = a2.modelRunner.streamSynthesize(t.Context())
	if err != nil || msg.Content != "tool-free fallback summary" {
		t.Fatalf("fallback synthesize: msg=%+v err=%v", msg, err)
	}
	if len(llm2.receivedTools) != 2 || len(llm2.receivedTools[0]) != 1 || len(llm2.receivedTools[1]) != 0 || resets != 1 {
		t.Fatalf("expected fallback from 1 tool to 0 tools with 1 reset, got tools=%+v resets=%d", llm2.receivedTools, resets)
	}
}
