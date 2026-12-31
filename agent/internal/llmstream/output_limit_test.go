package llmstream

import (
	"context"
	"errors"
	"strings"
	"testing"

	"nekocode/internal/calllog"
	"nekocode/protocol"
	"nekocode/provider/types"
)

type outputLimitTestClient struct {
	maxTokens int
	ceiling   int
	options   []types.RequestOptions
	streams   [][]types.StreamToken
}

func (c *outputLimitTestClient) GetMaxTokens() int        { return c.maxTokens }
func (c *outputLimitTestClient) GetMaxOutputCeiling() int { return c.ceiling }

func (c *outputLimitTestClient) Chat(context.Context, []types.Message, []types.ToolDef) (*types.Response, error) {
	return nil, errors.New("unexpected Chat")
}

func (c *outputLimitTestClient) ChatWithOptions(context.Context, []types.Message, []types.ToolDef, types.RequestOptions) (*types.Response, error) {
	return nil, errors.New("unexpected ChatWithOptions")
}

func (c *outputLimitTestClient) ChatStream(ctx context.Context, messages []types.Message, tools []types.ToolDef) (<-chan types.StreamToken, <-chan error) {
	return c.ChatStreamWithOptions(ctx, messages, tools, types.RequestOptions{})
}

func (c *outputLimitTestClient) ChatStreamWithOptions(_ context.Context, _ []types.Message, _ []types.ToolDef, opts types.RequestOptions) (<-chan types.StreamToken, <-chan error) {
	c.options = append(c.options, opts)
	var batch []types.StreamToken
	if len(c.streams) > 0 {
		batch = c.streams[0]
		c.streams = c.streams[1:]
	}
	tokens := make(chan types.StreamToken, len(batch))
	for _, tok := range batch {
		tokens <- tok
	}
	close(tokens)
	errs := make(chan error)
	close(errs)
	return tokens, errs
}

func TestCallLLMWithRetryEscalatesOutputLimit(t *testing.T) {
	client := &outputLimitTestClient{
		maxTokens: 65536,
		ceiling:   131072,
		streams: [][]types.StreamToken{
			{
				{Content: "partial draft"},
				{FinishReason: "length", Usage: &types.StreamUsage{PromptTokens: 350000, CompletionTokens: 65536, ReasoningTokens: 60000}},
			},
			{
				{Content: "complete answer", FinishReason: "stop", Usage: &types.StreamUsage{PromptTokens: 350000, CompletionTokens: 70000, ReasoningTokens: 62000}},
			},
		},
	}
	resets := 0
	result, err := CallLLMWithRetry(t.Context(), client, func() LLMCallOptions {
		return LLMCallOptions{
			Ctx:           t.Context(),
			ContextWindow: 1048576,
			Messages:      []types.Message{{Role: "user", Content: "solve"}},
			Callbacks:     StreamCallbacks{OnTextReset: func() { resets++ }},
		}
	})
	if err != nil || result == nil || result.Text != "complete answer" {
		t.Fatalf("expected escalation to recover, result=%+v err=%v", result, err)
	}
	if resets != 1 {
		t.Fatalf("expected partial streamed text to be reset once, got %d", resets)
	}
	if len(client.options) != 2 || client.options[0].MaxTokens != nil || client.options[1].MaxTokens == nil || *client.options[1].MaxTokens != 131072 {
		t.Fatalf("expected escalation to 131072, got options=%+v", client.options)
	}
}

func TestCallLLMWithRetryRespectsWindowRoomAndReportsDiagnostics(t *testing.T) {
	client := &outputLimitTestClient{
		maxTokens: 65536,
		ceiling:   131072,
		streams: [][]types.StreamToken{
			{
				{FinishReason: "length", Usage: &types.StreamUsage{PromptTokens: 960000, CompletionTokens: 65536, ReasoningTokens: 65536}},
			},
			{
				{FinishReason: "length", Usage: &types.StreamUsage{PromptTokens: 960000, CompletionTokens: 78091, ReasoningTokens: 78000}},
			},
		},
	}
	_, err := CallLLMWithRetry(t.Context(), client, func() LLMCallOptions {
		return LLMCallOptions{
			Ctx:           t.Context(),
			ContextWindow: 1048576,
			Messages:      []types.Message{{Role: "user", Content: "solve"}},
		}
	})
	if !errors.Is(err, protocol.ErrOutputTokenLimit) || !protocol.OnlyIncompleteResponse(err) {
		t.Fatalf("expected ErrOutputTokenLimit, got %v", err)
	}
	// Remaining room = 1048576 - 960000 - 10485 = 78091 (< 131072).
	if len(client.options) != 2 || client.options[1].MaxTokens == nil || *client.options[1].MaxTokens != 78091 {
		t.Fatalf("expected room-bounded escalation to 78091, got %+v", client.options)
	}
	if !strings.Contains(err.Error(), "max_tokens=78091") || !strings.Contains(err.Error(), "reasoning_tokens=78000") {
		t.Fatalf("missing token diagnostics in error: %v", err)
	}

	// Explicit handoff Request.MaxTokens must never be overridden.
	fixed := 4096
	handoffClient := &outputLimitTestClient{
		maxTokens: 32768,
		ceiling:   131072,
		streams: [][]types.StreamToken{
			{{FinishReason: "length", Usage: &types.StreamUsage{CompletionTokens: 4096, ReasoningTokens: 4000}}},
		},
	}
	_, err = CallLLMWithRetry(t.Context(), handoffClient, func() LLMCallOptions {
		return LLMCallOptions{
			Ctx:           t.Context(),
			ContextWindow: 1048576,
			Request:       types.RequestOptions{MaxTokens: &fixed},
			Messages:      []types.Message{{Role: "user", Content: "handoff"}},
		}
	})
	if !errors.Is(err, protocol.ErrOutputTokenLimit) || len(handoffClient.options) != 1 {
		t.Fatalf("handoff explicit MaxTokens should not escalate: calls=%d err=%v", len(handoffClient.options), err)
	}
	if got := calllog.ErrorSummary(errChatStreamFailed); got != "chat stream failed" {
		t.Fatalf("calllog.ErrorSummary(errChatStreamFailed) = %q, want %q", got, "chat stream failed")
	}
}
