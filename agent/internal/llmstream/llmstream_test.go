package llmstream

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"nekocode/internal/calllog"
	"nekocode/protocol"
	"nekocode/provider/types"
)

type fakeStreamClient struct {
	tokens []types.StreamToken
}

func (f *fakeStreamClient) Chat(context.Context, []types.Message, []types.ToolDef) (*types.Response, error) {
	return nil, nil
}
func (f *fakeStreamClient) ChatStream(context.Context, []types.Message, []types.ToolDef) (<-chan types.StreamToken, <-chan error) {
	tokens := make(chan types.StreamToken, len(f.tokens))
	errs := make(chan error)
	for _, token := range f.tokens {
		tokens <- token
	}
	close(tokens)
	close(errs)
	return tokens, errs
}
func (f *fakeStreamClient) SetMaxTokens(int)         {}
func (f *fakeStreamClient) GetMaxTokens() int        { return 0 }
func (f *fakeStreamClient) SetDisableThinking(bool)  {}
func (f *fakeStreamClient) GetDisableThinking() bool { return false }

func captureRecord(t *testing.T) *calllog.Record {
	t.Helper()
	var got calllog.Record
	origWrite := writeRecord
	writeRecord = func(rec calllog.Record) { got = rec }
	t.Cleanup(func() { writeRecord = origWrite })
	return &got
}

func TestWriteCallRecordAssemblesEvidence(t *testing.T) {
	got := captureRecord(t)

	start := time.Now().Add(-2 * time.Second)
	stream := &StreamResult{
		Usage:        types.StreamUsage{PromptTokens: 100, CacheHitTokens: 10, CacheMissTokens: 90, CompletionTokens: 5, ReasoningTokens: 2, CacheUsageReported: true},
		FirstTokenAt: start.Add(300 * time.Millisecond),
		Request: &types.RequestMeta{
			Model: "m", Protocol: "openai", BaseURL: "https://x",
			RequestedEffort: "high", EffectiveEffort: "high",
		},
	}
	opts := LLMCallOptions{
		Ctx:       protocol.WithExecutionIdentity(t.Context(), protocol.ExecutionIdentity{RunID: "run", AttemptID: "attempt"}),
		Source:    "main",
		SessionID: "session-a",
		Diagnostics: func() calllog.PrefixDiag {
			return calllog.PrefixDiag{
				ChangedParts: []string{"tail/provider"},
				SystemHash:   "s", ToolsHash: "t", HistoryCount: 3, HistoryHash: "h",
			}
		},
	}
	writeCallRecord(opts, stream, start, nil)

	if got.Source != "main" || got.SessionID != "session-a" || got.Model != "m" || got.Protocol != "openai" {
		t.Errorf("request evidence = %+v", got)
	}
	if got.Execution.RunID != "run" || got.Execution.AttemptID != "attempt" || got.CallID == "" {
		t.Fatalf("physical model call lost execution identity: %+v", got)
	}
	if got.RequestedEffort != "high" || got.EffectiveEffort != "high" {
		t.Errorf("reasoning evidence = %+v", got)
	}
	if got.TotalTokens != 105 || got.InTokens != 100 || got.CachedTokens != 10 || got.NewTokens != 90 || got.OutTokens != 5 || got.ReasoningTokens != 2 || got.Usage == "" {
		t.Errorf("usage evidence = %+v", got)
	}
	if got.TTFTMs != 300 || got.DurMs < 1000 {
		t.Errorf("timing = ttft %dms dur %dms", got.TTFTMs, got.DurMs)
	}
	if got.PrefixDiag == nil || len(got.PrefixDiag.ChangedParts) != 1 || got.PrefixDiag.HistoryCount != 3 || got.Err != "" {
		t.Errorf("diag = %+v", got.PrefixDiag)
	}
}

func TestWriteCallRecordOnFailureKeepsErr(t *testing.T) {
	got := captureRecord(t)

	writeCallRecord(LLMCallOptions{}, &StreamResult{}, time.Now(), errors.New("stream idle timeout: no tokens"), "stream")

	if got.Err != "stream idle timeout" || got.FailureStage != "stream" {
		t.Errorf("err = %q", got.Err)
	}
	if got.Source != "unknown" {
		t.Errorf("source default = %q", got.Source)
	}
}

func TestStreamOutputEstimateIsIndependentOfChunking(t *testing.T) {
	// 12 Latin characters and 3 CJK characters estimate to 5 tokens.
	for _, parts := range [][]string{{"abcd"}, {"a", "b", "c", "d"}} {
		var events []types.StreamToken
		for _, chunk := range parts {
			events = append(events, types.StreamToken{Content: chunk})
		}
		events = append(events, types.StreamToken{ReasoningContent: "中文本"},
			types.StreamToken{ToolCallDelta: &types.ToolCallDelta{Name: "read", Arguments: "abcd"}},
			types.StreamToken{ToolCallDelta: &types.ToolCallDelta{Name: "read"}})
		for _, tc := range []struct{ reported, want int }{{0, 5}, {3, 3}, {12, 12}} {
			client := fakeStreamClient{tokens: append(events, types.StreamToken{Usage: &types.StreamUsage{PromptTokens: 100, CompletionTokens: tc.reported}})}
			tokens, errs := client.ChatStream(t.Context(), nil, nil)
			var count, beforeReceipt int
			err := ConsumeStream(t.Context(), tokens, errs, &StreamResult{}, StreamCallbacks{
				AddTokens: func(prompt, completion int) {
					if prompt == 100 {
						beforeReceipt = count
					}
					count += completion
				},
			}, nil)
			if err != nil || beforeReceipt != 5 || count != tc.want {
				t.Fatalf("chunks=%d reported=%d before=%d after=%d err=%v", len(parts), tc.reported, beforeReceipt, count, err)
			}
		}
	}
}

func TestCallLLMReportsFinalPerCallUsage(t *testing.T) {
	client := &fakeStreamClient{tokens: []types.StreamToken{{Usage: &types.StreamUsage{
		PromptTokens: 100, CompletionTokens: 12, ReasoningTokens: 2,
		CacheHitTokens: 90, CacheMissTokens: 10, CacheUsageReported: true,
	}}}}
	var got types.StreamUsage
	_, err := CallLLM(client, LLMCallOptions{
		Ctx:       context.Background(),
		Callbacks: StreamCallbacks{OnUsage: func(usage types.StreamUsage) { got = usage }},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.TotalTokens != 112 || got.PromptTokens != 100 || got.CacheHitTokens != 90 || got.CacheMissTokens != 10 || got.CompletionTokens != 12 || got.ReasoningTokens != 2 {
		t.Fatalf("recorded call usage = %+v", got)
	}
}

func TestCallLLMPreservesReasoningSignature(t *testing.T) {
	client := &fakeStreamClient{tokens: []types.StreamToken{
		{ReasoningContent: "inspect first"},
		{ReasoningSignature: "sig"},
	}}
	result, err := CallLLM(client, LLMCallOptions{Ctx: context.Background()})
	if err != nil {
		t.Fatal(err)
	}
	if result.Reasoning != "inspect first" || result.ReasoningSignature != "sig" {
		t.Fatalf("reasoning round trip = %+v", result)
	}
}

// idleStreamClient keeps a physical request alive until its request context ends.
type idleStreamClient struct {
	fakeStreamClient
	requestDone chan struct{}
	emitToken   bool
}

func (c *idleStreamClient) ChatStream(ctx context.Context, _ []types.Message, _ []types.ToolDef) (<-chan types.StreamToken, <-chan error) {
	tokens := make(chan types.StreamToken, 1)
	errs := make(chan error, 1)
	if c.emitToken {
		tokens <- types.StreamToken{Content: "late"}
	}
	go func() {
		<-ctx.Done()
		errs <- ctx.Err()
		close(errs)
		close(tokens)
		close(c.requestDone)
	}()
	return tokens, errs
}

func TestAbandoningModelStreamCancelsOnlyCurrentRequest(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		t.Run(fmt.Sprintf("stopped=%v", stopped), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				rec := captureRecord(t)
				client := &idleStreamClient{requestDone: make(chan struct{}), emitToken: stopped}
				_, err := CallLLM(client, LLMCallOptions{Ctx: ctx, CheckDone: func() bool { return stopped }})
				if stopped {
					if !errors.Is(err, context.Canceled) || rec.FailureStage != "cancelled" {
						t.Fatalf("err=%v stage=%s", err, rec.FailureStage)
					}
				} else if err == nil || !strings.Contains(err.Error(), "stream idle timeout") || rec.FailureStage != "stream" {
					t.Fatalf("err=%v stage=%s", err, rec.FailureStage)
				}
				synctest.Wait()
				select {
				case <-client.requestDone:
				default:
					t.Fatal("abandoned provider request is still running")
				}
				if ctx.Err() != nil {
					t.Fatalf("parent run canceled: %v", ctx.Err())
				}
			})
		})
	}
}

type channelModel struct {
	fakeStreamClient
	tokens chan types.StreamToken
	errs   chan error
}

func (m *channelModel) ChatStream(context.Context, []types.Message, []types.ToolDef) (<-chan types.StreamToken, <-chan error) {
	return m.tokens, m.errs
}

func TestCallLLMReadsUnbufferedErrorBeforeTokenClosure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		model := &channelModel{tokens: make(chan types.StreamToken), errs: make(chan error)}
		want := errors.New("provider failed")
		record := captureRecord(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() {
			defer close(model.tokens)
			defer close(model.errs)
			model.tokens <- types.StreamToken{Content: "partial"}
			select {
			case model.errs <- want:
			case <-ctx.Done():
			}
		}()
		result, err := CallLLM(model, LLMCallOptions{Ctx: ctx})
		cancel()
		if !errors.Is(err, want) || result.Text != "partial" || record.FailureStage != "completion" {
			t.Fatalf("text=%q err=%v stage=%s", result.Text, err, record.FailureStage)
		}
	})
}

func TestCallLLMHonorsCancellationWhileProviderIsSilent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		record := captureRecord(t)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		start := time.Now()
		model := &channelModel{tokens: make(chan types.StreamToken), errs: make(chan error)}
		_, err := CallLLM(model, LLMCallOptions{Ctx: ctx})
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != time.Second || record.FailureStage != "cancelled" {
			t.Fatalf("returned after %v with %v, stage=%s", time.Since(start), err, record.FailureStage)
		}
	})
}

func TestLaterStopCannotCompleteTruncatedToolCall(t *testing.T) {
	model := &fakeStreamClient{tokens: []types.StreamToken{
		{ToolCallDelta: &types.ToolCallDelta{ID: "edit", Name: "edit", Arguments: "{}"}},
		{FinishReason: "length"},
		{FinishReason: "stop"},
	}}
	result, err := CallLLM(model, LLMCallOptions{Ctx: t.Context()})
	if !errors.Is(err, protocol.ErrIncompleteResponse) || len(result.ToolCalls) != 0 {
		t.Fatalf("calls=%v, err=%v", result.ToolCalls, err)
	}
}

func TestStreamMetadataAndOutputCanShareAChunk(t *testing.T) {
	req := &types.RequestMeta{Model: "example"}
	client := fakeStreamClient{tokens: []types.StreamToken{
		{Request: req, Content: "./file", Usage: &types.StreamUsage{PromptTokens: 30}},
		{Usage: &types.StreamUsage{CompletionTokens: 2}, FinishReason: "stop"},
	}}
	tokens, errs := client.ChatStream(t.Context(), nil, nil)
	var stream StreamResult
	var visible strings.Builder
	err := ConsumeStream(t.Context(), tokens, errs, &stream, StreamCallbacks{
		OnText: func(d string) { visible.WriteString(d) },
	}, nil)
	if err != nil || stream.Request != req || stream.FirstTokenAt.IsZero() || stream.Usage.TotalTokens != 32 || visible.String() != "./file" || stream.TextBuf.String() != visible.String() {
		t.Fatalf("output=%q usage=%+v request=%v first=%v err=%v", visible.String(), stream.Usage, stream.Request, stream.FirstTokenAt, err)
	}
}

func TestMetadataDoesNotStartFirstTokenClock(t *testing.T) {
	client := fakeStreamClient{tokens: []types.StreamToken{
		{Request: &types.RequestMeta{}}, {Usage: &types.StreamUsage{PromptTokens: 100}}, {FinishReason: "stop"},
	}}
	tokens, errs := client.ChatStream(t.Context(), nil, nil)
	var stream StreamResult
	if err := ConsumeStream(t.Context(), tokens, errs, &stream, StreamCallbacks{}, nil); err != nil || !stream.FirstTokenAt.IsZero() || stream.Usage.PromptTokens != 100 {
		t.Fatalf("usage=%+v first=%v err=%v", stream.Usage, stream.FirstTokenAt, err)
	}
}

func TestCallLLMWaitsForRequestFailureWithoutTokenChannel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		model := &channelModel{errs: make(chan error, 1)}
		want := errors.New("request failed")
		record := captureRecord(t)
		sent := make(chan struct{})
		defer func() { <-sent }()
		go func() {
			defer close(sent)
			time.Sleep(time.Second)
			model.errs <- want
			close(model.errs)
		}()
		result, err := CallLLM(model, LLMCallOptions{Ctx: t.Context()})
		if !errors.Is(err, want) || result != nil || record.FailureStage != "request" {
			t.Errorf("result=%v err=%v stage=%s", result, err, record.FailureStage)
		}
	})
}

func TestStoppedStreamCannotPublishPendingEscape(t *testing.T) {
	client := fakeStreamClient{tokens: []types.StreamToken{
		{Content: "done\x1b["}, {Usage: &types.StreamUsage{CompletionTokens: 8}},
	}}
	tokens, errs := client.ChatStream(t.Context(), nil, nil)
	var stream StreamResult
	var visible strings.Builder
	err := ConsumeStream(t.Context(), tokens, errs, &stream, StreamCallbacks{
		OnText: func(d string) { visible.WriteString(d) },
	}, func() bool { return visible.Len() > 0 })
	if !errors.Is(err, context.Canceled) || visible.String() != "done" || stream.Usage.CompletionTokens != 8 {
		t.Fatalf("text=%q usage=%+v err=%v", visible.String(), stream.Usage, err)
	}
}
