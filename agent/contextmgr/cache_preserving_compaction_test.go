package contextmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"nekocode/protocol"
	"nekocode/provider/openai"
	"nekocode/provider/reasoning"
	"nekocode/provider/types"
	"nekocode/tools/core"
)

type cacheForkTestClient struct {
	requests  [][]types.Message
	tools     [][]types.ToolDef
	options   []types.RequestOptions
	replies   []types.StreamToken
	maxTokens int
	err       error
	onCall    func()
}

func (c *cacheForkTestClient) GetMaxTokens() int { return c.maxTokens }

func (c *cacheForkTestClient) Chat(context.Context, []types.Message, []types.ToolDef) (*types.Response, error) {
	return nil, errors.New("unexpected non-streaming Chat")
}

func (c *cacheForkTestClient) ChatWithOptions(context.Context, []types.Message, []types.ToolDef, types.RequestOptions) (*types.Response, error) {
	return nil, errors.New("unexpected non-streaming ChatWithOptions")
}

func (c *cacheForkTestClient) ChatStream(ctx context.Context, messages []types.Message, defs []types.ToolDef) (<-chan types.StreamToken, <-chan error) {
	return c.ChatStreamWithOptions(ctx, messages, defs, types.RequestOptions{})
}

func (c *cacheForkTestClient) ChatStreamWithOptions(ctx context.Context, messages []types.Message, defs []types.ToolDef, opts types.RequestOptions) (<-chan types.StreamToken, <-chan error) {
	c.requests = append(c.requests, types.CloneMessages(messages))
	c.tools = append(c.tools, append([]types.ToolDef(nil), defs...))
	c.options = append(c.options, opts)
	if c.onCall != nil {
		c.onCall()
	}
	tokens := make(chan types.StreamToken, 1)
	errs := make(chan error, 1)
	if c.err != nil {
		close(tokens)
		errs <- c.err
		close(errs)
		return tokens, errs
	}
	if len(c.replies) > 0 {
		tokens <- c.replies[0]
		c.replies = c.replies[1:]
	}
	close(tokens)
	close(errs)
	return tokens, errs
}

func TestCachePreservingCompactionExactWirePrefixOverlap(t *testing.T) {
	type wirePayload struct {
		Messages []json.RawMessage `json:"messages"`
		Tools    []json.RawMessage `json:"tools"`
	}
	bodies := make(chan wirePayload, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req wirePayload
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		bodies <- req
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()

	wireClient := openai.New("", server.URL, "fixture")
	encodeWire := func(messages []types.Message, tools []types.ToolDef) wirePayload {
		t.Helper()
		if _, err := wireClient.Chat(t.Context(), messages, tools); err != nil {
			t.Fatal(err)
		}
		return <-bodies
	}

	activeTools := []types.ToolDef{{
		Type: "function",
		Function: types.FunctionDef{
			Name:        "lookup",
			Description: "Lookup a record",
			Parameters:  types.Parameters{Type: "object"},
		},
	}}

	forkClient := &cacheForkTestClient{
		replies: []types.StreamToken{{
			Content: "<summary>READ_ONLY. Lookup failed: ERR_PARCEL_72. Artifact: receipts/batch-64.json.</summary>",
			Usage:   &types.StreamUsage{PromptTokens: 2000, CompletionTokens: 30, CacheHitTokens: 1850, CacheUsageReported: true},
		}},
	}
	isolatedClient := &scopeReplayClient{
		replies: []types.StreamToken{{Content: "<summary>should not run</summary>"}},
	}

	var started, completed int
	m := New(Config{
		ContextWindow:      12000,
		AutoCompactPercent: 10,
		CompactionModel:    isolatedClient,
		PrefixCacheModel:   forkClient,
		Compaction: CompactionHooks{Observe: func(_ context.Context, ev protocol.CompactionEvent) {
			switch ev.Status {
			case protocol.CompactionStarted:
				started++
			case protocol.CompactionCompleted:
				completed++
			}
		}},
	})
	m.Restore(ManagerSnapshot{
		SystemPrompt: "Host policy marker SYSTEM-Q8. Follow the current user request.",
		Skills:       "Available skills: test-skill",
		Memory:       "MEMORY-K7",
		Archive:      "The handoff is READ_ONLY.",
		Messages: []types.Message{
			{Role: "user", Content: "Obtain exact failure code and artifact path.\n" + strings.Repeat("routine row: 7015 complete\n", 500)},
			{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "lookup-88", Type: "function", Function: types.FunctionCall{Name: "lookup", Arguments: "{}"}}}},
			{Role: "tool", ToolCallID: "lookup-88", IsError: true, Content: "Lookup failed: ERR_PARCEL_72", ToolOutput: protocol.ToolOutputArtifact{Path: "receipts/batch-64.json"}},
			{Role: "assistant", Content: "Recorded the outcome for handoff."},
			{Role: "user", Content: "Recent progress marker TAIL-Z9."},
			{Role: "assistant", Content: "Acknowledged."},
			{Role: "user", Content: "Continue to keep the recent progress."},
			{Role: "assistant", Content: "Understood."},
			{Role: "user", Content: "Wait for the next review."},
		},
	})

	mainMsgs := m.BuildRequest(ModelRequest{Tools: activeTools})
	mainWire := encodeWire(mainMsgs, activeTools)

	applied, err := m.AutoCompactIfNeeded(t.Context())
	if err != nil || !applied {
		t.Fatalf("AutoCompactIfNeeded: applied=%v err=%v", applied, err)
	}
	if len(forkClient.requests) != 1 || len(isolatedClient.requests) != 0 {
		t.Fatalf("expected 1 fork call and 0 isolated calls, got fork=%d isolated=%d", len(forkClient.requests), len(isolatedClient.requests))
	}
	if started != 1 || completed != 1 {
		t.Fatalf("events: started=%d completed=%d, want 1/1", started, completed)
	}

	forkWire := encodeWire(forkClient.requests[0], forkClient.tools[0])
	// Every message before the trailing summary instruction must match mainWire byte-for-byte.
	prefixLen := len(forkWire.Messages) - 1
	if prefixLen < 6 {
		t.Fatalf("expected substantial cached prefix, got %d messages", prefixLen)
	}
	for i := range prefixLen {
		if !bytes.Equal(mainWire.Messages[i], forkWire.Messages[i]) {
			t.Fatalf("wire prefix diverged at message %d:\nmain: %s\nfork: %s", i, mainWire.Messages[i], forkWire.Messages[i])
		}
	}
	// Tool definitions must also match byte-for-byte so provider KV cache hits.
	if len(forkWire.Tools) != len(mainWire.Tools) || !bytes.Equal(forkWire.Tools[0], mainWire.Tools[0]) {
		t.Fatalf("tool definitions diverged: fork=%s main=%s", forkWire.Tools, mainWire.Tools)
	}

	// Trailing summary directive must carry local metadata receipts while excluding recent tail.
	tailMsg := forkClient.requests[0][len(forkClient.requests[0])-1]
	if tailMsg.Role != "user" {
		t.Fatalf("trailing summary message role = %q, want user", tailMsg.Role)
	}
	for _, want := range []string{"tool_call_id=lookup-88", "is_error=true", "artifact=receipts/batch-64.json"} {
		if !strings.Contains(tailMsg.Content, want) {
			t.Fatalf("trailing instruction missing receipt %q:\n%s", want, tailMsg.Content)
		}
	}
	forkJSON, _ := json.Marshal(forkClient.requests[0])
	if bytes.Contains(forkJSON, []byte("TAIL-Z9")) {
		t.Fatal("cache-preserving fork leaked retained recent tail into summary request")
	}

	after := m.Snapshot()
	if !strings.Contains(after.Archive, "ERR_PARCEL_72") || !strings.Contains(after.Archive, "receipts/batch-64.json") {
		t.Fatalf("archive missing summary content: %q", after.Archive)
	}
	if len(after.Messages) == 0 || !strings.Contains(after.Messages[0].Content, "TAIL-Z9") {
		t.Fatalf("recent tail not preserved: %+v", after.Messages)
	}
}

func TestCachePreservingCompactionFallbackAndCancellation(t *testing.T) {
	fallbackReply := types.StreamToken{Content: "<summary>fallback archive ERR_PARCEL_72</summary>"}
	for _, tc := range []struct {
		name         string
		forkReply    types.StreamToken
		cancelOnCall bool
		steerOnCall  bool
		wantApplied  bool
		wantFallback int
	}{
		{
			name:         "tool_request_falls_back",
			forkReply:    types.StreamToken{ToolCallDelta: &types.ToolCallDelta{Name: "lookup"}},
			wantApplied:  true,
			wantFallback: 1,
		},
		{
			name:         "malformed_summary_falls_back",
			forkReply:    types.StreamToken{Content: "<summary>unclosed"},
			wantApplied:  true,
			wantFallback: 1,
		},
		{
			name:         "empty_reply_falls_back",
			forkReply:    types.StreamToken{},
			wantApplied:  true,
			wantFallback: 1,
		},
		{
			name:         "cancel_does_not_fallback",
			forkReply:    types.StreamToken{Content: "<summary>ignored</summary>"},
			cancelOnCall: true,
			wantApplied:  false,
			wantFallback: 0,
		},
		{
			name:         "steer_does_not_fallback",
			forkReply:    types.StreamToken{Content: "<summary>stale</summary>"},
			steerOnCall:  true,
			wantApplied:  false,
			wantFallback: 0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			isolated := &scopeReplayClient{replies: []types.StreamToken{fallbackReply}}
			fork := &cacheForkTestClient{replies: []types.StreamToken{tc.forkReply}}
			m := toolHistoryForSummary(isolated)
			m.state.prefixCacheModel = fork

			fork.onCall = func() {
				if tc.cancelOnCall {
					cancel()
				}
				if tc.steerOnCall {
					m.Add("user", "steered during compaction")
				}
			}

			applied, err := m.AutoCompactIfNeeded(ctx)
			if applied != tc.wantApplied || (err == nil) != tc.wantApplied {
				t.Fatalf("applied=%v err=%v, want applied=%v", applied, err, tc.wantApplied)
			}
			if len(fork.requests) != 1 || len(isolated.requests) != tc.wantFallback {
				t.Fatalf("calls: fork=%d isolated=%d, want fork=1 isolated=%d", len(fork.requests), len(isolated.requests), tc.wantFallback)
			}
			if tc.cancelOnCall && !errors.Is(err, context.Canceled) {
				t.Fatalf("expected context.Canceled, got %v", err)
			}
			if tc.steerOnCall {
				if !errors.Is(err, errCompactionChanged) {
					t.Fatalf("expected errCompactionChanged, got %v", err)
				}
				msgs := m.Snapshot().Messages
				if msgs[len(msgs)-1].Content != "steered during compaction" {
					t.Fatal("lost concurrent steered message")
				}
			}
		})
	}
}

func TestCachePreservingCompactionSkipsWhenWindowRequiresBatching(t *testing.T) {
	fork := &cacheForkTestClient{replies: []types.StreamToken{{Content: "<summary>should not be called</summary>"}}}
	isolated := &batchUsageClient{}
	m := New(Config{ContextWindow: 128000, CompactionModel: isolated, PrefixCacheModel: fork})
	m.ConfigureModel(ModelContext{Window: 128000, CompactionModel: isolated, PrefixCacheModel: fork, CompactionWindow: 16000})
	for _, msg := range summaryTestHistory(strings.Repeat("source ", 20000) + "SOURCE_TAIL") {
		m.Add(msg.Role, msg.Content)
	}
	applied, err := m.Summarize(t.Context())
	if err != nil || !applied {
		t.Fatalf("Summarize: applied=%v err=%v", applied, err)
	}
	if len(fork.requests) != 0 {
		t.Fatalf("fork should be skipped when single-shot prefix exceeds CompactionWindow, got %d calls", len(fork.requests))
	}
	if isolated.calls < 2 {
		t.Fatalf("expected multi-batch isolated compaction, got %d calls", isolated.calls)
	}
}

func TestWorkingSetPreservesWarmPrefixWhenInsufficientToAvoidSummary(t *testing.T) {
	store := core.NewOutputStore(t.TempDir())
	fork := &cacheForkTestClient{
		err: errors.New("simulated summary outage"),
	}
	m := New(Config{ContextWindow: 1_000_000, PrefixCacheModel: fork})
	m.SetOutputStore(store)
	m.Add("user", "inspect huge file")
	// Add 1 eligible old read preview (~3K tokens savable) plus plain user text
	// so total (~40K) exceeds the 50% threshold of 60K (deficit ~10K > 3K) while
	// still fitting inside the 60K window for cache-preserving fork.
	appendWorkingSetBatch(t, m, store, "old-read", "read", false)
	m.Add("user", strings.Repeat("non-artifact conversation payload ", 1800))
	for i := range workingSetRecentBatches {
		appendWorkingSetBatch(t, m, store, fmt.Sprintf("recent-%d", i), "read", false)
	}
	m.ConfigureModel(ModelContext{Window: 60000, AutoCompactPercent: 50, PrefixCacheModel: fork})

	before := m.Snapshot()
	applied, err := m.AutoCompactIfNeeded(t.Context())
	if applied || err == nil {
		t.Fatalf("expected summary error, got applied=%v err=%v", applied, err)
	}
	if len(fork.requests) != 1 {
		t.Fatalf("expected 1 cache-preserving fork attempt, got %d", len(fork.requests))
	}
	after := m.Snapshot()
	// Because working-set shrink could not avoid summary, history and ReadIDs must
	// remain completely untouched so the warm prefix cache is never broken in vain.
	if !reflect.DeepEqual(before.Messages, after.Messages) {
		t.Fatal("insufficient working-set checkpoint mutated warm history before summary")
	}
}

func TestPrepareRequestPassesActiveToolsToCachePreservingFork(t *testing.T) {
	activeTools := []types.ToolDef{{
		Type:     "function",
		Function: types.FunctionDef{Name: "read_file", Description: "Read a file", Parameters: types.Parameters{Type: "object"}},
	}}
	fork := &cacheForkTestClient{
		replies: []types.StreamToken{{Content: "<summary>preserved archive</summary>"}},
	}
	isolated := &scopeReplayClient{}
	m := toolHistoryForSummary(isolated)
	m.state.prefixCacheModel = fork

	msgs, err := m.PrepareRequest(t.Context(), ModelRequest{Tools: activeTools, OutputTokens: 1000})
	if err != nil || len(msgs) == 0 {
		t.Fatalf("PrepareRequest: len=%d err=%v", len(msgs), err)
	}
	if len(fork.requests) != 1 || len(isolated.requests) != 0 {
		t.Fatalf("expected 1 fork call and 0 isolated calls, got fork=%d isolated=%d", len(fork.requests), len(isolated.requests))
	}
	if len(fork.tools[0]) != 1 || fork.tools[0][0].Function.Name != "read_file" {
		t.Fatalf("fork did not receive active request tools: %+v", fork.tools[0])
	}
}

type blockingToolCallForkClient struct {
	called    int
	cancelled chan struct{}
}

func (c *blockingToolCallForkClient) Chat(context.Context, []types.Message, []types.ToolDef) (*types.Response, error) {
	return nil, errors.New("unexpected Chat")
}

func (c *blockingToolCallForkClient) ChatStream(ctx context.Context, _ []types.Message, _ []types.ToolDef) (<-chan types.StreamToken, <-chan error) {
	c.called++
	toks := make(chan types.StreamToken)
	errs := make(chan error, 1)
	go func() {
		defer close(toks)
		defer close(errs)
		toks <- types.StreamToken{Content: "Let me check that file first..."}
		toks <- types.StreamToken{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "tc-1", Name: "read", Arguments: `{"path":"a.go"}`}}
		<-ctx.Done()
		close(c.cancelled)
	}()
	return toks, errs
}

func TestCachePreservingAbortsToolCallEarlyWithoutPollutingObserve(t *testing.T) {
	fork := &blockingToolCallForkClient{cancelled: make(chan struct{})}
	isolated := &cacheForkTestClient{replies: []types.StreamToken{{Content: "<summary>clean isolated archive</summary>"}}}

	var deltas []string
	var completedSummary string
	m := New(Config{
		ContextWindow:      2000,
		AutoCompactPercent: 10,
		CompactionModel:    isolated,
		PrefixCacheModel:   fork,
		Compaction: CompactionHooks{
			Observe: func(_ context.Context, ev protocol.CompactionEvent) {
				if ev.Status == protocol.CompactionDelta {
					deltas = append(deltas, ev.Delta)
				}
				if ev.Status == protocol.CompactionCompleted {
					completedSummary = ev.Summary
				}
			},
		},
	})
	for i := range 8 {
		m.Add("user", fmt.Sprintf("old turn %d %s", i, strings.Repeat("payload ", 20)))
		m.Add("assistant", fmt.Sprintf("ack %d", i))
	}

	applied, err := m.AutoCompactIfNeeded(t.Context())
	if err != nil || !applied {
		t.Fatalf("AutoCompactIfNeeded: applied=%v err=%v", applied, err)
	}
	if fork.called != 1 {
		t.Fatalf("expected 1 fork call, got %d", fork.called)
	}
	select {
	case <-fork.cancelled:
	default:
		t.Fatal("expected tool-call stream context to be cancelled immediately")
	}
	joinedDeltas := strings.Join(deltas, "")
	if strings.Contains(joinedDeltas, "Let me check") {
		t.Fatalf("preamble from aborted fork leaked into CompactionDelta: %q", joinedDeltas)
	}
	if completedSummary != "clean isolated archive" {
		t.Fatalf("completed summary = %q, want %q", completedSummary, "clean isolated archive")
	}
}

func TestIsolatedWorkingSetStillShrinksPartiallyWhenNoPrefixCache(t *testing.T) {
	store := core.NewOutputStore(t.TempDir())
	isolated := &cacheForkTestClient{err: errors.New("isolated outage")}
	m := New(Config{ContextWindow: 1_000_000, CompactionModel: isolated})
	m.SetOutputStore(store)
	m.Add("user", "inspect huge file")
	appendWorkingSetBatch(t, m, store, "old-read", "read", false)
	m.Add("user", strings.Repeat("non-artifact conversation payload ", 1800))
	for i := range workingSetRecentBatches {
		appendWorkingSetBatch(t, m, store, fmt.Sprintf("recent-%d", i), "read", false)
	}
	m.ConfigureModel(ModelContext{Window: 60000, AutoCompactPercent: 50, CompactionModel: isolated})

	beforeLen := len(m.Snapshot().Messages[2].Content)
	applied, err := m.AutoCompactIfNeeded(t.Context())
	if applied || err == nil {
		t.Fatalf("expected isolated summary outage, got applied=%v err=%v", applied, err)
	}
	afterLen := len(m.Snapshot().Messages[2].Content)
	if afterLen >= beforeLen {
		t.Fatalf("isolated-only mode should still shrink stale working-set preview before summarizing: before=%d after=%d", beforeLen, afterLen)
	}
}

func TestPrefixForkSkipsWhenVisiblePrefixEmpty(t *testing.T) {
	fork := &cacheForkTestClient{replies: []types.StreamToken{{Content: "<summary>should not run</summary>"}}}
	isolated := &cacheForkTestClient{replies: []types.StreamToken{{Content: "<summary>isolated archive</summary>"}}}
	m := New(Config{ContextWindow: 2000, CompactionModel: isolated, PrefixCacheModel: fork})
	// Prefix contains only an orphan tool message that filterValidMessages drops.
	m.state.ctx.Messages = []types.Message{
		{Role: "tool", ToolCallID: "orphan-1", Content: "orphan output"},
		{Role: "user", Content: "turn 1"},
		{Role: "assistant", Content: "reply 1"},
		{Role: "user", Content: "turn 2"},
		{Role: "assistant", Content: "reply 2"},
		{Role: "user", Content: "turn 3"},
		{Role: "assistant", Content: "reply 3"},
	}

	snap, err := m.compactionInputWithTools(true, nil)
	if err != nil || snap == nil {
		t.Fatalf("compactionInputWithTools: snap=%v err=%v", snap, err)
	}
	if snap.prefixFork != nil {
		t.Fatalf("expected prefixFork=nil when visible prefix is empty and archive is empty")
	}
}

func TestPrefixForkRaisesOutputFloorForAutoReasoningModels(t *testing.T) {
	fork := &cacheForkTestClient{maxTokens: 32768, replies: []types.StreamToken{{Content: "<summary>ok</summary>"}}}
	isolated := &cacheForkTestClient{maxTokens: 2000, replies: []types.StreamToken{{Content: "<summary>ok</summary>"}}}
	m := New(Config{ContextWindow: 64000, CompactionModel: isolated, PrefixCacheModel: fork})
	m.ConfigureModel(ModelContext{
		Window:           64000,
		CompactionModel:  isolated,
		PrefixCacheModel: fork,
		Reasoning:        reasoning.Settings{Replay: reasoning.ReplayToolCalls}, // auto reasoning (Effort == "")
	})
	for i := range 8 {
		m.Add("user", fmt.Sprintf("turn %d", i))
		m.Add("assistant", fmt.Sprintf("reply %d", i))
	}
	snap, err := m.compactionInputWithTools(true, nil)
	if err != nil || snap == nil || snap.prefixFork == nil {
		t.Fatalf("expected viable prefixFork, got snap=%v err=%v", snap, err)
	}
	if snap.prefixFork.outputReserve != 2000 || snap.prefixFork.maxOutput != 16000 {
		t.Fatalf("auto-reasoning model should keep outputReserve=2000 and raise maxOutput=16000, got reserve=%d maxOut=%d",
			snap.prefixFork.outputReserve, snap.prefixFork.maxOutput)
	}
}

func TestPrefixForkExpandsMaxTokensOnOutputLimit(t *testing.T) {
	fork := &cacheForkTestClient{
		maxTokens: 32768,
		replies: []types.StreamToken{
			{FinishReason: "length", Usage: &types.StreamUsage{CompletionTokens: 16384, ReasoningTokens: 15000}},
			{Content: "<summary>expanded fork archive</summary>"},
		},
	}
	isolated := &cacheForkTestClient{maxTokens: 8192, replies: []types.StreamToken{{Content: "<summary>should not fallback</summary>"}}}
	m := New(Config{ContextWindow: 200000, CompactionModel: isolated, PrefixCacheModel: fork})
	m.ConfigureModel(ModelContext{
		Window:           200000,
		CompactionModel:  isolated,
		PrefixCacheModel: fork,
		Reasoning:        reasoning.Settings{Effort: "high"},
	})
	for i := range 8 {
		m.Add("user", fmt.Sprintf("turn %d", i))
		m.Add("assistant", fmt.Sprintf("reply %d", i))
	}
	applied, err := m.Summarize(t.Context())
	if err != nil || !applied {
		t.Fatalf("Summarize failed: applied=%v err=%v", applied, err)
	}
	if len(fork.options) != 2 || fork.options[0].MaxTokens == nil || fork.options[1].MaxTokens == nil {
		t.Fatalf("expected 2 fork calls with explicit MaxTokens, got %+v", fork.options)
	}
	if *fork.options[0].MaxTokens != 16384 || *fork.options[1].MaxTokens != 32768 {
		t.Fatalf("expected MaxTokens expansion 16384 -> 32768, got %d -> %d", *fork.options[0].MaxTokens, *fork.options[1].MaxTokens)
	}
	if len(isolated.requests) != 0 {
		t.Fatalf("expected cache-preserving fork to succeed without falling back, isolated calls=%d", len(isolated.requests))
	}
	if m.Snapshot().Archive != "expanded fork archive" {
		t.Fatalf("unexpected archive: %q", m.Snapshot().Archive)
	}
}

func TestIsolatedCompactionExpandsMaxTokensOnOutputLimit(t *testing.T) {
	isolated := &cacheForkTestClient{
		maxTokens: 8192,
		replies: []types.StreamToken{
			{FinishReason: "length", Usage: &types.StreamUsage{CompletionTokens: 8192, ReasoningTokens: 7800}},
			{Content: "<summary>recovered isolated archive</summary>"},
		},
	}
	m := New(Config{ContextWindow: 200000, CompactionModel: isolated})
	for i := range 8 {
		m.Add("user", fmt.Sprintf("turn %d", i))
		m.Add("assistant", fmt.Sprintf("reply %d", i))
	}
	applied, err := m.Summarize(t.Context())
	if err != nil || !applied {
		t.Fatalf("Summarize failed: applied=%v err=%v", applied, err)
	}
	if len(isolated.options) != 2 || isolated.options[0].MaxTokens != nil || isolated.options[1].MaxTokens == nil || *isolated.options[1].MaxTokens != 16384 {
		t.Fatalf("expected isolated compaction to expand MaxTokens to 16384, got %+v", isolated.options)
	}
	if m.Snapshot().Archive != "recovered isolated archive" {
		t.Fatalf("unexpected archive: %q", m.Snapshot().Archive)
	}

	// When every expansion still hits length, error reports diagnostic token counters.
	alwaysTruncated := &cacheForkTestClient{
		maxTokens: 16384,
		replies: []types.StreamToken{
			{FinishReason: "length", Usage: &types.StreamUsage{CompletionTokens: 16384, ReasoningTokens: 16000}},
			{FinishReason: "length", Usage: &types.StreamUsage{CompletionTokens: 32768, ReasoningTokens: 32000}},
		},
	}
	m2 := New(Config{ContextWindow: 200000, CompactionModel: alwaysTruncated})
	for i := range 8 {
		m2.Add("user", fmt.Sprintf("turn %d", i))
		m2.Add("assistant", fmt.Sprintf("reply %d", i))
	}
	applied, err = m2.Summarize(t.Context())
	if applied || !errors.Is(err, protocol.ErrOutputTokenLimit) || !errors.Is(err, protocol.ErrIncompleteResponse) {
		t.Fatalf("expected ErrOutputTokenLimit, got applied=%v err=%v", applied, err)
	}
	if !strings.Contains(err.Error(), "max_tokens=32768") || !strings.Contains(err.Error(), "reasoning_tokens=32000") {
		t.Fatalf("expected diagnostic token counts in error, got: %v", err)
	}
	if got := nextCompactionMaxTokens(8192, 1000, 128000, 8192); got != 0 {
		t.Fatalf("nextCompactionMaxTokens must respect explicit ceiling 8192, got %d", got)
	}
}

func TestPrefixForkReceiptsExcludeDroppedOrphanToolResults(t *testing.T) {
	fork := &cacheForkTestClient{replies: []types.StreamToken{{Content: "<summary>ok</summary>"}}}
	m := New(Config{ContextWindow: 64000, PrefixCacheModel: fork})
	m.state.ctx.Messages = []types.Message{
		{Role: "user", Content: "early task"},
		{Role: "assistant", Content: "early reply"},
		{Role: "tool", ToolCallID: "orphan-err", IsError: true, Content: "dropped orphan", ToolOutput: protocol.ToolOutputArtifact{Path: "/tmp/orphan.log"}},
		{Role: "user", Content: "turn 1"},
		{Role: "assistant", Content: "reply 1"},
		{Role: "user", Content: "turn 2"},
		{Role: "assistant", Content: "reply 2"},
		{Role: "user", Content: "turn 3"},
		{Role: "assistant", Content: "reply 3"},
	}

	snap, err := m.compactionInputWithTools(true, nil)
	if err != nil || snap == nil || snap.prefixFork == nil {
		t.Fatalf("expected viable prefixFork, got snap=%v err=%v", snap, err)
	}
	instruction := snap.prefixFork.messages[len(snap.prefixFork.messages)-1].Content
	if strings.Contains(instruction, "orphan-err") || strings.Contains(instruction, "/tmp/orphan.log") {
		t.Fatalf("metadata receipts leaked dropped orphan tool result: %q", instruction)
	}
}

func TestPrefixForkOutputReserveRespectsSmallWindowWhenModelWindowUnset(t *testing.T) {
	// For ContextWindow=4000 and unset CompactionWindow, outputReserve is 1000 tokens.
	// A ~1500-token <summary> from fork must be rejected and fall back to isolated.
	oversized := "<summary>" + strings.Repeat("verbose archive detail ", 350) + "</summary>"
	fork := &cacheForkTestClient{replies: []types.StreamToken{{Content: oversized}}}
	isolated := &cacheForkTestClient{replies: []types.StreamToken{{Content: "<summary>compact fallback</summary>"}}}
	m := New(Config{ContextWindow: 4000, CompactionModel: isolated, PrefixCacheModel: fork})
	for i := range 8 {
		m.Add("user", fmt.Sprintf("turn %d", i))
		m.Add("assistant", fmt.Sprintf("reply %d", i))
	}

	applied, err := m.Summarize(t.Context())
	if err != nil || !applied {
		t.Fatalf("Summarize: applied=%v err=%v", applied, err)
	}
	if len(fork.requests) != 1 || len(isolated.requests) != 1 {
		t.Fatalf("expected fork rejection + isolated fallback, got fork=%d isolated=%d", len(fork.requests), len(isolated.requests))
	}
	if m.Snapshot().Archive != "compact fallback" {
		t.Fatalf("archive = %q, want %q", m.Snapshot().Archive, "compact fallback")
	}
}

func TestPrefixForkRunsEvenWhenToolPrunerConfigured(t *testing.T) {
	fork := &cacheForkTestClient{replies: []types.StreamToken{{Content: "<summary>warm prefix archive</summary>"}}}
	isolated := &cacheForkTestClient{replies: []types.StreamToken{{Content: "<summary>isolated archive</summary>"}}}
	pruner := &fakePruner{ok: true, pruned: []bool{true}}
	m := New(Config{ContextWindow: 64000, CompactionModel: isolated, PrefixCacheModel: fork, ToolPruner: pruner})
	for i := range 8 {
		m.Add("user", fmt.Sprintf("turn %d", i))
		m.Add("assistant", fmt.Sprintf("reply %d", i))
	}

	applied, err := m.Summarize(t.Context())
	if err != nil || !applied {
		t.Fatalf("Summarize: applied=%v err=%v", applied, err)
	}
	if len(fork.requests) != 1 || len(isolated.requests) != 0 {
		t.Fatalf("expected prefixFork to preserve warm KV cache even with ToolPruner configured, got fork=%d isolated=%d", len(fork.requests), len(isolated.requests))
	}
	if m.Snapshot().Archive != "warm prefix archive" {
		t.Fatalf("archive = %q, want %q", m.Snapshot().Archive, "warm prefix archive")
	}
}
