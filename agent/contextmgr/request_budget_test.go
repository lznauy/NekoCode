package contextmgr

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"nekocode/agent/contextmgr/internal/compaction"
	"nekocode/agent/contextmgr/token"
	httputil "nekocode/internal/httpx"
	"nekocode/provider/types"
)

func requireRequestBudgetError(t *testing.T, err error) *RequestBudgetError {
	t.Helper()
	var budget *RequestBudgetError
	if !errors.As(err, &budget) {
		t.Fatalf("want budget error, got %v", err)
	}
	return budget
}

func TestPrepareRequestCountsFinalRequestParts(t *testing.T) {
	for _, part := range []string{"tools", "runtime", "hint", "extra", "output", "calibration"} {
		t.Run(part, func(t *testing.T) {
			cfg := Config{ContextWindow: 2000, SystemPrompt: "small"}
			request := ModelRequest{OutputTokens: 100}
			huge := strings.Repeat("x", 10000)
			switch part {
			case "tools":
				request.Tools = []types.ToolDef{{Type: "function", Function: types.FunctionDef{Name: "search", Description: huge}}}
			case "runtime":
				cfg.RuntimePrompt = func() string { return huge }
			case "hint":
				request.PolicyHints = huge
			case "extra":
				request.ExtraMessages = []types.Message{{Role: "user", Content: huge}}
			case "output":
				request.OutputTokens = 2100
			}
			m := New(cfg)
			if part == "calibration" {
				m.RecordModelUsage(types.StreamUsage{PromptTokens: 2100})
			}
			messages, err := m.PrepareRequest(context.Background(), request)
			budget := requireRequestBudgetError(t, err)
			if messages != nil || budget.Total() <= budget.Window {
				t.Fatal("oversized request escaped")
			}
			if part == "tools" && budget.Tools < 2000 {
				t.Fatal("tool definitions omitted")
			}
			if part == "calibration" && budget.Calibration == 0 {
				t.Fatal("provider calibration ignored")
			}
			if part == "extra" && len(m.Snapshot().Messages) != 0 {
				t.Fatal("transient content persisted")
			}
		})
	}
}

func TestPrepareRequestCompactsOnceAndRebuilds(t *testing.T) {
	for _, summaryFits := range []bool{true, false} {
		calls := 0
		summary := "<summary>older work</summary>"
		if !summaryFits {
			summary = "<summary>" + strings.Repeat("x", 20000) + "</summary>"
		}
		m := New(Config{ContextWindow: 4000, Summarizer: func([]types.Message, string) (string, error) { calls++; return summary, nil }})
		for i := 0; i < 8; i++ {
			m.Add("user", strings.Repeat("q", 800))
			m.Add("assistant", strings.Repeat("a", 800))
		}
		request := ModelRequest{OutputTokens: 1500, ExtraMessages: []types.Message{{Role: "user", Content: "request-only workflow"}}}
		messages, err := m.PrepareRequest(context.Background(), request)
		if calls != 1 {
			t.Fatalf("summary calls=%d, want one", calls)
		}
		if !summaryFits {
			_ = requireRequestBudgetError(t, err)
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, msg := range messages {
			if msg.Content == "request-only workflow" {
				count++
			}
		}
		if m.Report().PrefixTurn.Requests != 1 {
			t.Fatal("pre-compaction draft was counted as a model request")
		}
		if count != 1 || len(m.Snapshot().Messages) >= 16 {
			t.Fatal("request not rebuilt correctly")
		}
		for _, msg := range m.Snapshot().Messages {
			if msg.Content == "request-only workflow" {
				t.Fatal("extra message persisted")
			}
		}
	}
}

func TestPrepareRequestChecksImageTokensForActiveModel(t *testing.T) {
	m := New(Config{ContextWindow: 2000})
	m.ConfigureModel(ModelContext{Window: 2000, Vision: true})
	m.AddUser("image", []types.MessageImage{{Width: 1000, Height: 1000}})
	_, err := m.PrepareRequest(context.Background(), ModelRequest{OutputTokens: 1000})
	_ = requireRequestBudgetError(t, err)
	m.ConfigureModel(ModelContext{Window: 2000, Vision: false})
	if _, err := m.PrepareRequest(context.Background(), ModelRequest{OutputTokens: 1000}); err != nil {
		t.Fatal("non-vision request charged for image", err)
	}
}

func TestPrepareRequestExactBoundary(t *testing.T) {
	m := New(Config{ContextWindow: 2000, SystemPrompt: "small"})
	messages := m.BuildRequest(ModelRequest{})
	budget, err := token.EstimateRequestBudget(messages, nil, 2000, 100, types.ReasoningSettings{}, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	output := 100 + 2000 - budget.Total()
	if _, err := m.PrepareRequest(context.Background(), ModelRequest{OutputTokens: output}); err != nil {
		t.Fatal(err)
	}
	_, err = m.PrepareRequest(context.Background(), ModelRequest{OutputTokens: output + 1})
	_ = requireRequestBudgetError(t, err)
}

func TestPrepareRequestCancellationDuringCompaction(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m := New(Config{ContextWindow: 4000, Summarizer: func([]types.Message, string) (string, error) { cancel(); return "<summary>older work</summary>", nil }})
	for i := 0; i < 8; i++ {
		m.Add("user", strings.Repeat("q", 800))
		m.Add("assistant", strings.Repeat("a", 800))
	}
	_, err := m.PrepareRequest(ctx, ModelRequest{OutputTokens: 1500})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("lost cancellation: %v", err)
	}
	var budget *RequestBudgetError
	if errors.As(err, &budget) {
		t.Fatal("cancellation must not be tagged as a fatal budget error")
	}
}

type budgetSummaryClient struct {
	usageTestClient
	calls int
}

func (c *budgetSummaryClient) GetMaxTokens() int { return 3000 }
func (c *budgetSummaryClient) ChatStream(ctx context.Context, msgs []types.Message, tools []types.ToolDef) (<-chan types.StreamToken, <-chan error) {
	c.calls++
	return c.usageTestClient.ChatStream(ctx, msgs, tools)
}
func TestSummaryRequestBudgetStopsBeforeProviderCall(t *testing.T) {
	client := &budgetSummaryClient{}
	m := New(Config{CompactionModel: client})
	m.ConfigureModel(ModelContext{CompactionModel: client, CompactionWindow: 2000})
	snap, _ := m.compactionInput(true)
	_, err := m.streamingSummarizer(context.Background(), snap, nil)([]types.Message{{Role: "user", Content: "small"}}, "")
	budget := requireRequestBudgetError(t, err)
	if budget.Output != 3000 || client.calls != 0 {
		t.Fatalf("summary request escaped budget: calls=%d output=%d", client.calls, budget.Output)
	}
}

func TestRequestBudgetDraftsDoNotCountAsRequests(t *testing.T) {
	m := New(Config{ContextWindow: 2000, SystemPrompt: "small"})
	request := ModelRequest{OutputTokens: 100}
	if _, err := m.PrepareRequest(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	baseline := m.Snapshot().PrefixBaseline
	rejected := request
	rejected.Tools = []types.ToolDef{{Type: "function", Function: types.FunctionDef{Name: "large", Description: strings.Repeat("x", 20000)}}}
	if _, err := m.PrepareRequest(context.Background(), rejected); err == nil {
		t.Fatal("oversized draft accepted")
	}
	if m.Report().PrefixTurn.Requests != 1 || m.Snapshot().PrefixBaseline != baseline {
		t.Fatal("rejected draft polluted request accounting")
	}
	if _, err := m.PrepareRequest(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if m.Report().PrefixTurn.Requests != 2 {
		t.Fatal("accepted request was not counted")
	}
}

func TestSummaryBudgetUsesFormattedRequest(t *testing.T) {
	history := []types.Message{{Role: "tool", Content: strings.Repeat("x", 100000)}}
	_, _, err := compaction.PrepareRequest(history, "", 10000, &budgetSummaryClient{})
	if err == nil {
		t.Fatal("full source input bypassed summary budget")
	}
	_ = requireRequestBudgetError(t, err)
}

func TestCompactionUsesActualRequestOutputReserve(t *testing.T) {
	m := New(Config{ContextWindow: 4000, Summarizer: func([]types.Message, string) (string, error) { return "<summary>earlier work completed</summary>", nil }})
	for range 8 {
		m.Add("user", strings.Repeat("q", 800))
		m.Add("assistant", strings.Repeat("a", 800))
	}
	m.Add("user", strings.Repeat("r", 12000))
	messages, err := m.PrepareRequest(t.Context(), ModelRequest{OutputTokens: 100})
	if err != nil {
		t.Fatalf("request fitting its actual output reserve was rejected: %v", err)
	}
	if m.Report().CompactCount != 1 {
		t.Fatal("old history was not compacted")
	}
	budget, err := token.EstimateRequestBudget(messages, nil, 4000, 100, types.ReasoningSettings{}, false, 0)
	if err != nil || budget.Total() > budget.Window {
		t.Fatalf("actual request did not fit: %+v, %v", budget, err)
	}
}

func TestCompactionRejectsActualOutputOverflowBeforeCommit(t *testing.T) {
	m := New(Config{ContextWindow: 4000, Summarizer: func([]types.Message, string) (string, error) { return "<summary>earlier work completed</summary>", nil }})
	for range 8 {
		m.Add("user", strings.Repeat("q", 800))
		m.Add("assistant", strings.Repeat("a", 800))
	}
	m.Add("user", strings.Repeat("r", 8000))
	before := m.Snapshot()
	_, err := m.PrepareRequest(t.Context(), ModelRequest{OutputTokens: 2000})
	if err == nil {
		t.Fatal("oversized actual output reserve was admitted")
	}
	after := m.Snapshot()
	if after.Archive != before.Archive || len(after.Messages) != len(before.Messages) || m.Report().CompactCount != 0 {
		t.Fatal("output overflow committed compressed state before rejection")
	}
	for i := range before.Messages {
		if before.Messages[i].Content != after.Messages[i].Content {
			t.Fatal("output overflow changed source history")
		}
	}
}

func TestPrepareRequestReportsSummaryPaymentFailure(t *testing.T) {
	upstream := httputil.NewHTTPError(402, "Insufficient Balance")
	m := New(Config{ContextWindow: 4000, Summarizer: func([]types.Message, string) (string, error) { return "", upstream }})
	for i := 0; i < 8; i++ {
		m.Add("user", strings.Repeat("q", 800))
		m.Add("assistant", strings.Repeat("a", 800))
	}
	_, err := m.PrepareRequest(context.Background(), ModelRequest{OutputTokens: 1500})
	budget := requireRequestBudgetError(t, err)
	if !errors.Is(err, upstream) || !strings.HasPrefix(err.Error(), "automatic compaction failed: summary provider requires payment") || !strings.Contains(err.Error(), budget.Details()) || strings.Contains(err.Error(), "compact history") {
		t.Fatalf("unexpected payment failure: %v", err)
	}
}

func TestPrepareRequestCompactsSingleLongUserTurn(t *testing.T) {
	called := false
	m := New(Config{SystemPrompt: "system", ContextWindow: 16000, Summarizer: func([]types.Message, string) (string, error) {
		called = true
		return "<summary>Original delegated task, completed evidence, and outstanding work are retained.</summary>", nil
	}})
	m.Add("user", "delegated task")
	for i := 0; i < 20; i++ {
		m.AddAssistant(types.Message{Content: strings.Repeat("completed analysis ", 800)})
		m.Add("user", "notification", types.MessageSourceRuntimeEvent)
	}
	messages, err := m.PrepareRequest(t.Context(), ModelRequest{})
	if err != nil || !called || len(messages) == 0 {
		t.Fatalf("called=%v messages=%d err=%v", called, len(messages), err)
	}
}

func TestCompletionOnlyUsagePreservesPendingPromptEstimate(t *testing.T) {
	m := New(Config{ContextWindow: 10000})
	m.RecordModelUsage(types.StreamUsage{PromptTokens: 1500})
	m.Add("user", strings.Repeat("x", 500))
	before := m.Status().Tokens
	if before <= 1500 {
		t.Fatalf("new message did not increase estimate: %d", before)
	}
	m.RecordModelUsage(types.StreamUsage{CompletionTokens: 16})
	if got := m.Status().Tokens; got != before {
		t.Fatalf("completion-only report changed estimate from %d to %d", before, got)
	}
	m.RecordModelUsage(types.StreamUsage{PromptTokens: 1750})
	if got := m.Status().Tokens; got != 1750 {
		t.Fatalf("fresh prompt usage: %d", got)
	}
}

func TestPrepareRequestRejectsOverflowingOutputReserve(t *testing.T) {
	maxInt := int(^uint(0) >> 1)
	for _, window := range []int{2000, maxInt} {
		m := New(Config{ContextWindow: window})
		m.Add("user", "hello")
		messages, err := m.PrepareRequest(t.Context(), ModelRequest{OutputTokens: maxInt})
		if err == nil || messages != nil {
			t.Errorf("window %d admitted output reserve %d plus input", window, maxInt)
		} else if budget := requireRequestBudgetError(t, err); budget.Total() < maxInt {
			t.Errorf("overflowed total %d", budget.Total())
		}
	}
}

func TestRequestBudgetRechecksToolsAfterCompaction(t *testing.T) {
	tools := []types.ToolDef{{Type: "function", Function: types.FunctionDef{Name: "inspect"}}}
	m := New(Config{ContextWindow: 4000, Summarizer: func([]types.Message, string) (string, error) {
		tools[0].Function.Description = strings.Repeat("x", 20000)
		return "<summary>older work</summary>", nil
	}})
	for range 8 {
		m.Add("user", strings.Repeat("q", 800))
		m.Add("assistant", strings.Repeat("a", 800))
	}
	_, err := m.PrepareRequest(t.Context(), ModelRequest{OutputTokens: 1500, Tools: tools})
	if budget := requireRequestBudgetError(t, err); budget.Tools < 5000 || m.Report().PrefixTurn.Requests != 0 {
		t.Fatalf("stale tool cost or accepted draft: %+v", budget)
	}
}

func TestToolFingerprintMatchesBudgetProjection(t *testing.T) {
	for _, tools := range [][]types.ToolDef{nil, {}, {{Type: "function", Function: types.FunctionDef{Name: "inspect", Description: "查看 <file>"}}}} {
		m := New(Config{ContextWindow: 10000})
		req := ModelRequest{Tools: tools, OutputTokens: 100}
		if _, err := m.PrepareRequest(t.Context(), req); err != nil {
			t.Fatal(err)
		}
		data := []byte("[]")
		want := 0
		if len(tools) > 0 {
			var err error
			data, err = json.Marshal(tools)
			if err != nil {
				t.Fatal(err)
			}
			want = token.EstimateString(string(data)) + 8*len(tools)
		}
		if got := m.Snapshot().PrefixBaseline.Tools; got != fmt.Sprintf("%x", sha256.Sum256(data)) {
			t.Fatalf("tool digest=%s for %s", got, data)
		}
		req.OutputTokens = 10000
		_, err := m.PrepareRequest(t.Context(), req)
		if got := requireRequestBudgetError(t, err).Tools; got != want {
			t.Fatalf("tool tokens=%d, want %d", got, want)
		}
	}
}

func BenchmarkToolBudgetProjection(b *testing.B) {
	m := New(Config{SystemPrompt: "inspect", ContextWindow: 200000})
	req := ModelRequest{OutputTokens: 1000}
	for range 64 {
		req.Tools = append(req.Tools, types.ToolDef{Type: "function", Function: types.FunctionDef{Name: "inspect", Description: strings.Repeat("schema 描述 ", 64), Parameters: types.Parameters{Properties: map[string]types.Property{"path": {Type: "string"}}}}})
	}
	ctx := b.Context()
	b.ReportAllocs()
	for b.Loop() {
		if _, err := m.PrepareRequest(ctx, req); err != nil {
			b.Fatal(err)
		}
	}
}
