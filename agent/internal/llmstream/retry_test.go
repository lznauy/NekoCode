package llmstream

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	modelbudget "nekocode/agent/budget"
	"nekocode/agent/contextmgr/token"
	"nekocode/internal/calllog"
	"nekocode/provider/openai"
	"nekocode/provider/types"
	"nekocode/tools/core"
)

// glmFakeClient simulates a thinking-switch model whose first call streams
// reasoning only (empty content) and whose retry returns a real answer.
type glmFakeClient struct {
	fakeStreamClient
	calls           int
	thinkingOff     bool
	responses       [][]types.StreamToken
	requestDisabled []bool
}

func (f *glmFakeClient) ChatWithOptions(ctx context.Context, messages []types.Message, tools []types.ToolDef, _ types.RequestOptions) (*types.Response, error) {
	return f.Chat(ctx, messages, tools)
}

func (f *glmFakeClient) ChatStreamWithOptions(ctx context.Context, messages []types.Message, tools []types.ToolDef, options types.RequestOptions) (<-chan types.StreamToken, <-chan error) {
	disabled := f.thinkingOff
	if options.DisableThinking != nil {
		disabled = *options.DisableThinking
	}
	f.requestDisabled = append(f.requestDisabled, disabled)
	return f.ChatStream(ctx, messages, tools)
}

func (f *glmFakeClient) ChatStream(context.Context, []types.Message, []types.ToolDef) (<-chan types.StreamToken, <-chan error) {
	tokens := make(chan types.StreamToken, len(f.responses[f.calls]))
	for _, token := range f.responses[f.calls] {
		tokens <- token
	}
	f.calls++
	close(tokens)
	errs := make(chan error)
	close(errs)
	return tokens, errs
}

func (f *glmFakeClient) SetDisableThinking(disable bool) { f.thinkingOff = disable }
func (f *glmFakeClient) GetDisableThinking() bool        { return f.thinkingOff }

// thinkingMode satisfies the optional ReasoningSettings probe like the real
// openai client does for GLM profiles.
func (f *glmFakeClient) ReasoningSettings() types.ReasoningSettings {
	return types.ReasoningSettings{ThinkingMode: "enabled", Disabled: f.thinkingOff}
}

// TestCallLLMWithRetryRecoversReasoningOnlyEmptyResponse covers the GLM
// failure mode: a stream that completes with reasoning but no content. The
// wrapper must retry once with thinking disabled and return the retry's
// answer.
func TestCallLLMWithRetryRecoversReasoningOnlyEmptyResponse(t *testing.T) {
	client := &glmFakeClient{responses: [][]types.StreamToken{
		{
			{ReasoningContent: "让我想想这张图……我看不到图片内容"},
			{FinishReason: "stop"},
		},
		{
			{Content: "这是 Moo日记 的启动页截图。"},
			{FinishReason: "stop"},
		},
	}}
	result, err := CallLLMWithRetry(context.Background(), client, func() LLMCallOptions {
		return LLMCallOptions{Ctx: context.Background()}
	})
	if err != nil {
		t.Fatal(err)
	}
	if client.calls != 2 {
		t.Fatalf("calls = %d, want 2 (original + thinking-disabled retry)", client.calls)
	}
	if result == nil || result.Text != "这是 Moo日记 的启动页截图。" {
		t.Fatalf("retry result = %#v", result)
	}
	if client.thinkingOff {
		t.Fatal("thinking must be restored after the retry")
	}
	if len(client.requestDisabled) != 2 || client.requestDisabled[0] || !client.requestDisabled[1] {
		t.Fatalf("request flags=%v", client.requestDisabled)
	}
}

// A model without a thinking switch never takes the retry path even when
// the response is reasoning-only.
func TestCallLLMWithRetrySkipsNonThinkingModel(t *testing.T) {
	plain := &fakeStreamClient{tokens: []types.StreamToken{
		{ReasoningContent: "…"},
		{FinishReason: "stop"},
	}}
	if retryEmptyContent(plain, &LLMCallResult{Reasoning: "…"}) {
		t.Fatal("model without a thinking switch must not take the retry path")
	}

	// Negative cases: content present, tool calls present, no reasoning,
	// thinking already disabled.
	glm := &glmFakeClient{}
	if retryEmptyContent(glm, &LLMCallResult{Text: "有正文", Reasoning: "…"}) {
		t.Fatal("non-empty Text must not retry")
	}
	if retryEmptyContent(glm, &LLMCallResult{Reasoning: "…", ToolCalls: []core.ToolCallItem{{}}}) {
		t.Fatal("tool-call responses are not empty")
	}
	if retryEmptyContent(glm, &LLMCallResult{}) {
		t.Fatal("no reasoning means a different failure, not the retry path")
	}
	glm.thinkingOff = true
	if retryEmptyContent(glm, &LLMCallResult{Reasoning: "…"}) {
		t.Fatal("already thinking-disabled must not retry again")
	}
	if retryEmptyContent(glm, nil) {
		t.Fatal("nil result must never retry")
	}
}

func TestCallLLMWithRetryRespectsProviderCooldown(t *testing.T) {
	var calls atomic.Int32
	var ready atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			ready.Store(time.Now().Add(time.Second).UnixNano())
			w.Header().Set("Retry-After", "1")
			http.Error(w, "cooling down", http.StatusTooManyRequests)
			return
		}
		if time.Now().UnixNano() < ready.Load() {
			http.Error(w, "still cooling down", http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"OK\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()
	result, err := CallLLMWithRetry(t.Context(), openai.New("local", server.URL, "fixture"), func() LLMCallOptions {
		return LLMCallOptions{Ctx: t.Context(), Messages: []types.Message{{Role: "user", Content: "Reply OK"}}}
	})
	if err != nil || result == nil || result.Text != "OK" || calls.Load() != 2 {
		t.Fatalf("calls=%d, result=%+v, err=%v", calls.Load(), result, err)
	}
}

func TestTokenCapStopsReasoningOnlyRetry(t *testing.T) {
	for _, limit := range []int{5, 6} {
		ctx := modelbudget.BeginTokens(t.Context(), &limit)
		c := &glmFakeClient{responses: [][]types.StreamToken{
			{{ReasoningContent: "x", Usage: &types.StreamUsage{PromptTokens: 3, CompletionTokens: 2}, FinishReason: "stop"}},
			{{Content: "ok", Usage: &types.StreamUsage{PromptTokens: 3, CompletionTokens: 1}, FinishReason: "stop"}},
		}}
		_, err := CallLLMWithRetry(ctx, c, func() LLMCallOptions { return LLMCallOptions{Ctx: ctx} })
		usage := modelbudget.Tokens(ctx)
		if limit == 5 && (!errors.Is(err, modelbudget.ErrTokenLimit) || c.calls != 1 || usage.Used != 5) {
			t.Fatal(err, c.calls, usage)
		}
		if limit == 6 && (err != nil || c.calls != 2 || usage.Used != 9 || usage.Overage != 3) {
			t.Fatal(err, c.calls, usage)
		}
	}
}

func TestTokenCapUsesWireInput(t *testing.T) {
	n := 128
	ctx := modelbudget.BeginTokens(t.Context(), &n)
	c := &glmFakeClient{responses: [][]types.StreamToken{{{Content: "ok", FinishReason: "stop"}}}}
	opts := LLMCallOptions{Ctx: ctx, Messages: []types.Message{{Role: "assistant", Content: "hi", ReasoningContent: strings.Repeat("private", 1000)}}}
	if _, err := CallLLM(c, opts); err != nil || c.calls != 1 {
		t.Fatalf("non-replayed reasoning blocked request: %v", err)
	}
	if u := modelbudget.Tokens(ctx); u.Estimated == 0 || u.Used >= int64(n) {
		t.Fatal(u)
	}
	opts.Messages = []types.Message{{Role: "tool", ToolCallID: strings.Repeat("id", 1000)}}
	if _, err := CallLLM(c, opts); !errors.Is(err, modelbudget.ErrTokenLimit) || c.calls != 1 {
		t.Fatalf("tool call ID skipped: %v", err)
	}
}

func TestAdmissionCountsThinkingRetryButDoesNotLogDeniedRequest(t *testing.T) {
	budget, _ := modelbudget.New(2) // one ordinary request; one coordinator reserve
	ctx := modelbudget.WithBudget(t.Context(), budget)
	client := &glmFakeClient{responses: [][]types.StreamToken{{{ReasoningContent: "reasoning only"}}}}
	records := 0
	old := writeRecord
	writeRecord = func(calllog.Record) { records++ }
	defer func() { writeRecord = old }()
	result, err := CallLLMWithRetry(ctx, client, func() LLMCallOptions { return LLMCallOptions{Ctx: ctx} })
	if !errors.Is(err, modelbudget.ErrExhausted) || result == nil || client.calls != 1 || records != 1 || budget.Snapshot().Admitted != 1 {
		t.Fatalf("retry overran budget: calls=%d records=%d err=%v", client.calls, records, err)
	}
	_, err = CallLLM(client, LLMCallOptions{Ctx: ctx})
	if !errors.Is(err, modelbudget.ErrExhausted) || records != 1 {
		t.Fatalf("denial generated a physical record: %v %d", err, records)
	}
}

func TestReportedTokensAreAdvisoryAcrossCalls(t *testing.T) {
	budget, err := modelbudget.NewWithLimits(20, false, 10)
	if err != nil {
		t.Fatal(err)
	}
	ctx := modelbudget.WithBudget(t.Context(), budget)
	usage := types.StreamUsage{PromptTokens: 12, CompletionTokens: 3}
	client := &glmFakeClient{responses: [][]types.StreamToken{{{Content: "first", Usage: &usage}}, {{Content: "second"}}}}
	for range 2 {
		if _, err := CallLLM(client, LLMCallOptions{Ctx: ctx}); err != nil {
			t.Fatal(err)
		}
	}
	if s := budget.Snapshot(); s.ObservedTokens != 15 || s.Admitted != 2 {
		t.Fatalf("unexpected budget: %+v", s)
	}
}

type measuredInputClient struct {
	glmFakeClient
	estimates int
}

func (c *measuredInputClient) VisionEnabled() bool {
	c.estimates++
	return true
}

func TestPlannedInputStillChecksLiveBudget(t *testing.T) {
	limit := 10000
	ctx := modelbudget.BeginTokens(t.Context(), &limit)
	client := &measuredInputClient{}
	client.responses = [][]types.StreamToken{{{Content: "done"}}}
	opts := LLMCallOptions{Ctx: ctx, Messages: []types.Message{{Role: "user", Content: "inspect"}}, ToolDefs: []types.ToolDef{{Type: "function", Function: types.FunctionDef{Name: "inspect"}}}}
	estimate, err := opts.EstimateInput(client)
	if err != nil {
		t.Fatal(err)
	}
	input := estimate.Messages + estimate.Tools
	if _, err := CallLLM(client, opts); err != nil {
		t.Fatal(err)
	}
	used := int(modelbudget.Tokens(ctx).Used)
	if used != input+token.EstimateString("done") {
		t.Fatalf("missing usage charged %d for %d input tokens", used, input)
	}
	// A sibling leaves exactly the input cost, with no room for output.
	modelbudget.ChargeTokens(ctx, limit-used-input, true, nil)
	if _, err := CallLLM(client, opts); !errors.Is(err, modelbudget.ErrTokenLimit) || client.calls != 1 || client.estimates != 1 {
		t.Fatalf("calls=%d estimates=%d err=%v", client.calls, client.estimates, err)
	}
}
