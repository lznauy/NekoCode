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
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"nekocode/agent/contextmgr/internal/compaction"
	httputil "nekocode/internal/httpx"
	"nekocode/protocol"
	"nekocode/provider/llm"
	"nekocode/provider/openai"
	"nekocode/provider/types"
)

func summaryTestHistory(old string) []types.Message {
	history := []types.Message{{Role: "user", Content: old}, {Role: "assistant", Content: "old reply"}}
	for i := 0; i < 3; i++ {
		history = append(history, types.Message{Role: "user", Content: fmt.Sprintf("recent %d", i)}, types.Message{Role: "assistant", Content: "recent reply"})
	}
	return history
}

func TestSummaryBatchFailureIsAtomic(t *testing.T) {
	for _, mode := range []string{"error", "cancel", "malformed", "steer", "switch_model"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls := 0
			var m *Manager
			var before ManagerSnapshot
			m = New(Config{ContextWindow: 64000, Summarizer: func([]types.Message, string) (string, error) {
				calls++
				if calls == 2 {
					switch mode {
					case "error":
						return "", fmt.Errorf("batch failure")
					case "cancel":
						cancel()
					case "malformed":
						return "<summary>unfinished", nil
					case "switch_model":
						m.ConfigureModel(ModelContext{Window: 1})
						before = m.Snapshot() // Include the model switch and its tracker reset.
					case "steer":
						m.Add("user", "steered request")
					}
				}
				return "<summary>intermediate</summary>", nil
			}})
			m.state.compressor.ModelWindow = 16000
			for _, msg := range summaryTestHistory(strings.Repeat("source ", 11000)) {
				m.Add(msg.Role, msg.Content)
			}
			before = m.Snapshot()
			applied, err := m.Summarize(ctx)
			if applied || err == nil || calls != 2 {
				t.Fatalf("failure = %v, %v; calls=%d", applied, err, calls)
			}
			if mode == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatalf("lost cancellation: %v", err)
			}
			after := m.Snapshot()
			if mode == "switch_model" && !errors.Is(err, errCompactionChanged) {
				t.Fatalf("stale summary: %v", err)
			}
			if mode == "steer" {
				if after.Messages[len(after.Messages)-1].Content != "steered request" || after.Archive != before.Archive {
					t.Fatal("lost concurrent input")
				}
			} else if !reflect.DeepEqual(before, after) {
				t.Fatal("failed batch mutated context")
			}
		})
	}
}

type batchUsageClient struct {
	usageTestClient
	calls      int
	retryEmpty bool
	requests   [][]types.Message
}

func (c *batchUsageClient) ChatStream(ctx context.Context, messages []types.Message, tools []types.ToolDef) (<-chan types.StreamToken, <-chan error) {
	c.calls++
	c.requests = append(c.requests, append([]types.Message(nil), messages...))
	if c.err != nil {
		return c.usageTestClient.ChatStream(ctx, messages, tools)
	}
	content := "<summary>carry summary</summary>"
	if c.retryEmpty && c.calls%2 == 1 {
		content = ""
	}
	response := usageTestClient{response: &types.Response{Choices: []types.Choice{{Message: types.Message{Content: content}}}, Usage: types.StreamUsage{PromptTokens: 10, CompletionTokens: 1}}}
	return response.ChatStream(ctx, messages, tools)
}

func TestCompactionBatchesCountPhysicalCallsAndUsageOnce(t *testing.T) {
	for _, retryEmpty := range []bool{false, true} {
		t.Run(fmt.Sprint(retryEmpty), func(t *testing.T) {
			client := &batchUsageClient{retryEmpty: retryEmpty}
			recorded, promptTokens, started, completed, failed := 0, 0, 0, 0, 0
			observe := func(_ context.Context, event protocol.CompactionEvent) {
				switch event.Status {
				case protocol.CompactionStarted:
					started++
				case protocol.CompactionCompleted:
					completed++
				case protocol.CompactionFailed:
					failed++
				}
			}
			m := New(Config{ContextWindow: 128000, CompactionModel: client, Compaction: CompactionHooks{Observe: observe}})
			m.ConfigureModel(ModelContext{Window: 128000, CompactionModel: client, CompactionWindow: 16000})
			for _, msg := range summaryTestHistory(strings.Repeat("source ", 20000) + "SOURCE_TAIL") {
				m.Add(msg.Role, msg.Content)
			}
			before := m.Snapshot()
			m.SetLLMUsageRecorder(func(usage types.StreamUsage) { recorded++; promptTokens += usage.PromptTokens })
			applied, err := m.Summarize(context.Background())
			if recorded != client.calls || promptTokens != client.calls*10 {
				t.Fatalf("usage duplicated/lost: calls=%d recorded=%d prompt=%d", client.calls, recorded, promptTokens)
			}
			if started != 1 {
				t.Fatalf("started events = %d", started)
			}
			if retryEmpty {
				if applied || err == nil || client.calls != compaction.MaxSummaryCalls || failed != 1 {
					t.Fatalf("retry ceiling = applied %v err %v calls %d failed %d", applied, err, client.calls, failed)
				}
				if !reflect.DeepEqual(before, m.Snapshot()) {
					t.Fatal("call ceiling committed partial summary")
				}
			} else {
				if !applied || err != nil || client.calls < 2 || client.calls > compaction.MaxSummaryCalls || completed != 1 {
					t.Fatalf("batch calls = %d, applied %v, error %v", client.calls, applied, err)
				}
				joined := ""
				for _, request := range client.requests {
					if request[0].Role != "system" || len(request) != 2 || request[1].Role != "user" {
						t.Fatal("history roles leaked to wire")
					}
					joined += request[1].Content
				}
				if !strings.Contains(joined, "SOURCE_TAIL") {
					t.Fatal("actual model requests missed source tail")
				}
			}
		})
	}
}

func TestStreamingSummaryRetriesOnlyTransientErrors(t *testing.T) {
	for status, calls := range map[int]int{402: 1, 503: 2} {
		cause := httputil.NewHTTPError(status, "upstream error")
		client := &batchUsageClient{usageTestClient: usageTestClient{err: cause}}
		manager := New(Config{ContextWindow: 128000, CompactionModel: client})
		snap, _ := manager.compactionInput(true)
		_, err := manager.streamingSummarizer(context.Background(), snap, nil)(summaryTestHistory("old"), "")
		if !errors.Is(err, cause) || client.calls != calls {
			t.Fatalf("calls=%d error=%v", client.calls, err)
		}
	}
}

// Try reusing only the fixed historical-data instructions. The archive batch
// remains encoded as evidence, including local fields absent from native tool
// messages. No session-specific header is copied from the main request.
func narrowSummaryReplay(request []types.Message) []types.Message {
	return append([]types.Message{{Role: "system", Content: historicalDataContract}}, request...)
}

func TestAutoSummaryPrefixOnWire(t *testing.T) {
	bodies := make(chan []json.RawMessage, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []json.RawMessage `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		bodies <- req.Messages
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	client := openai.New("", server.URL, "fixture")
	wire := func(messages []types.Message) []json.RawMessage {
		t.Helper()
		if _, err := client.Chat(t.Context(), messages, nil); err != nil {
			t.Fatal(err)
		}
		return <-bodies
	}
	overlap := func(a, b []json.RawMessage) (n, size int) {
		for n < min(len(a), len(b)) && bytes.Equal(a[n], b[n]) {
			size += len(a[n])
			n++
		}
		return
	}
	for _, policy := range []bool{true, false} {
		t.Run(fmt.Sprintf("session_policy_%t", policy), func(t *testing.T) {
			rec := &scopeReplayClient{replies: []types.StreamToken{{Content: "<summary>Saved the handoff facts.</summary>"}}}
			m := toolHistoryForSummary(rec)
			if !policy {
				snap := m.Snapshot()
				snap.SystemPrompt = ""
				m.Restore(snap)
			}
			main := wire(m.BuildRequest(ModelRequest{}))
			if applied, err := m.AutoCompactIfNeeded(t.Context()); !applied || err != nil || len(rec.requests) != 1 {
				t.Fatalf("applied=%v err=%v", applied, err)
			}
			current := wire(rec.requests[0])
			narrow := wire(narrowSummaryReplay(rec.requests[0]))
			if len(narrow) != len(current)+1 || !slices.EqualFunc(narrow[1:], current, func(a, b json.RawMessage) bool { return bytes.Equal(a, b) }) {
				t.Fatal("summary evidence or instructions changed")
			}
			narrowJSON, err := json.Marshal(narrow)
			if err != nil {
				t.Fatal(err)
			}
			mainJSON, err := json.Marshal(main)
			if err != nil {
				t.Fatal(err)
			}
			for _, marker := range []string{"MEMORY-K7", "SYSTEM-Q8", "TAIL-Z9"} {
				if bytes.Contains(narrowJSON, []byte(marker)) {
					t.Fatal("unexpected marker", marker)
				}
			}
			if !bytes.Contains(mainJSON, []byte("ERR_PARCEL_72")) || bytes.Contains(mainJSON, []byte("receipts/batch-64.json")) {
				t.Fatal("unexpected native tool projection")
			}
			if !bytes.Contains(narrowJSON, []byte("receipts/batch-64.json")) {
				t.Fatal("summary lost the artifact reference")
			}
			base, _ := overlap(main, current)
			shared, size := overlap(main, narrow)
			want := 1
			if policy {
				want = 0
			}
			blocker := "MEMORY-K7"
			if policy {
				blocker = "SYSTEM-Q8"
			}
			if shared >= len(main) || !bytes.Contains(main[shared], []byte(blocker)) {
				t.Fatal("first divergent main message does not contain the excluded session value")
			}
			if base != 0 || shared != want {
				t.Fatalf("existing=%d narrow=%d want=%d", base, shared, want)
			}
			t.Logf("common complete wire messages existing=%d narrow=%d, narrow common message bytes=%d; old batch messages in common prefix=0", base, shared, size)
		})
	}
}

// Record the actual requests made by automatic compaction. An optional backend
// lets the live replay use the same fixture and request-boundary assertions.
type scopeReplayClient struct {
	llm.Client
	requests [][]types.Message
	replies  []types.StreamToken
}

func (c *scopeReplayClient) ChatStream(ctx context.Context, messages []types.Message, defs []types.ToolDef) (<-chan types.StreamToken, <-chan error) {
	c.requests = append(c.requests, types.CloneMessages(messages))
	if len(defs) != 0 {
		panic("isolated summary unexpectedly offered tools")
	}
	if c.Client != nil {
		return c.Client.ChatStream(ctx, messages, defs)
	}
	ch := make(chan types.StreamToken, 1)
	if len(c.replies) > 0 {
		ch <- c.replies[0]
		c.replies = c.replies[1:]
	}
	close(ch)
	return ch, nil
}

func toolHistoryForSummary(client llm.Client) *Manager {
	m := New(Config{ContextWindow: 12000, AutoCompactPercent: 10, CompactionModel: client})
	m.Restore(ManagerSnapshot{
		SystemPrompt: "Host policy marker SYSTEM-Q8. Follow the current user request.",
		Memory:       "MEMORY-K7", Archive: "The handoff is READ_ONLY.",
		Messages: []types.Message{
			{Role: "user", Content: "Obtain the exact failure code and path to the evidence artifact. Preserve both and the mode for handoff. Routine samples follow.\n" + strings.Repeat("routine row: 7015 complete\n", 500)},
			{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "lookup-88", Type: "function", Function: types.FunctionCall{Name: "lookup", Arguments: "{}"}}}},
			{Role: "tool", ToolCallID: "lookup-88", IsError: true, Content: "Lookup failed: ERR_PARCEL_72", ToolOutput: protocol.ToolOutputArtifact{Path: "receipts/batch-64.json"}},
			{Role: "assistant", Content: "Recorded the outcome for handoff."},
			{Role: "user", Content: "Recent progress marker TAIL-Z9."}, {Role: "assistant", Content: "Acknowledged."},
			{Role: "user", Content: "Continue to keep the recent progress."}, {Role: "assistant", Content: "Understood."},
			{Role: "user", Content: "Wait for the next review."},
		},
	})
	return m
}

func checkAutoSummaryScope(t *testing.T, main, request []types.Message) {
	t.Helper()
	mainBytes, err := json.Marshal(main)
	if err != nil {
		t.Fatal(err)
	}
	summaryBytes, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"SYSTEM-Q8", "MEMORY-K7", "TAIL-Z9"} {
		if !strings.Contains(string(mainBytes), v) || strings.Contains(string(summaryBytes), v) {
			t.Fatalf("unexpected request scope for %s", v)
		}
	}
	for _, v := range []string{"READ_ONLY", "lookup-88", "ERR_PARCEL_72", "receipts/batch-64.json"} {
		if !strings.Contains(string(summaryBytes), v) {
			t.Fatalf("missing evidence %s", v)
		}
	}
	if len(request) != 2 || !strings.Contains(request[1].Content, `"is_error":true`) {
		t.Fatal("missing error receipt")
	}
}

func TestAutoSummaryToolHistoryScopeAndRecovery(t *testing.T) {
	valid := types.StreamToken{Content: "<summary>READ_ONLY. Lookup failed: ERR_PARCEL_72. Evidence artifact: receipts/batch-64.json.</summary>"}
	for _, tc := range []struct {
		name    string
		replies []types.StreamToken
		applied bool
	}{
		{"valid", []types.StreamToken{valid}, true},
		{"empty_then_valid", []types.StreamToken{{}, valid}, true},
		{"tool_request_with_text", []types.StreamToken{{Content: "invalid partial", ToolCallDelta: &types.ToolCallDelta{Name: "lookup"}}}, false},
		{"unclosed_archive", []types.StreamToken{{Content: "<summary>unfinished"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &scopeReplayClient{replies: tc.replies}
			m := toolHistoryForSummary(client)
			before := m.Snapshot()
			main := m.BuildRequest(ModelRequest{})
			applied, err := m.AutoCompactIfNeeded(t.Context())
			if applied != tc.applied || (err == nil) != tc.applied || len(client.requests) != len(tc.replies) {
				t.Fatalf("applied=%v calls=%d err=%v", applied, len(client.requests), err)
			}
			for _, request := range client.requests {
				checkAutoSummaryScope(t, main, request)
			}
			after := m.Snapshot()
			if !tc.applied {
				if after.Archive != before.Archive || !reflect.DeepEqual(before.Messages, after.Messages) {
					t.Fatal("failed compaction modified history")
				}
				client.replies = []types.StreamToken{valid}
				if retried, retryErr := m.AutoCompactIfNeeded(t.Context()); retryErr != nil || !retried || len(client.requests) != len(tc.replies)+1 {
					t.Fatalf("retry applied=%v err=%v", retried, retryErr)
				}
				if !reflect.DeepEqual(client.requests[0], client.requests[len(client.requests)-1]) {
					t.Fatal("subsequent compaction did not retry the same evidence")
				}
			} else if !strings.Contains(after.Archive, "ERR_PARCEL_72") || len(after.Messages) >= len(before.Messages) || !strings.Contains(after.Messages[0].Content, "TAIL-Z9") {
				t.Fatal("wrong archive or suffix")
			}
		})
	}
}

type throttledSummaryClient struct {
	scopeReplayClient
	delay time.Duration
	calls int
}

func (c *throttledSummaryClient) ChatStream(ctx context.Context, messages []types.Message, defs []types.ToolDef) (<-chan types.StreamToken, <-chan error) {
	c.calls++
	if c.calls > 1 {
		return c.scopeReplayClient.ChatStream(ctx, messages, defs)
	}
	tokens := make(chan types.StreamToken)
	close(tokens)
	errs := make(chan error, 1)
	errs <- &httputil.HTTPError{StatusCode: 429, RetryAfter: c.delay}
	close(errs)
	return tokens, errs
}

func TestAutoSummaryRetryAfter(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		delay, timeout, elapsed time.Duration
		calls                   int
	}{
		{"wait", 2 * time.Second, 5 * time.Second, 2 * time.Second, 2},
		{"too_long", time.Minute, 5 * time.Second, 0, 1},
		{"cancel", 2 * time.Second, time.Second, time.Second, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := &throttledSummaryClient{delay: tc.delay}
				c.replies = []types.StreamToken{{Content: "<summary>done</summary>"}}
				m := toolHistoryForSummary(c)
				ctx, cancel := context.WithTimeout(t.Context(), tc.timeout)
				defer cancel()
				start := time.Now()
				applied, err := m.AutoCompactIfNeeded(ctx)
				wantSuccess := tc.calls == 2
				if c.calls != tc.calls || time.Since(start) != tc.elapsed || applied != wantSuccess || (err == nil) != wantSuccess {
					t.Fatalf("calls=%d elapsed=%s applied=%v err=%v", c.calls, time.Since(start), applied, err)
				}
			})
		})
	}
}
