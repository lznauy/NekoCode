package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"nekocode/agent/contextmgr"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools"
)

type outputLimitAgentClient struct {
	calls    int
	messages [][]types.Message
	streams  [][]types.StreamToken
}

func (c *outputLimitAgentClient) GetMaxTokens() int        { return 65536 }
func (c *outputLimitAgentClient) GetMaxOutputCeiling() int { return 65536 }

func (c *outputLimitAgentClient) Chat(context.Context, []types.Message, []types.ToolDef) (*types.Response, error) {
	return nil, errors.New("unexpected Chat")
}

func (c *outputLimitAgentClient) ChatStream(_ context.Context, messages []types.Message, _ []types.ToolDef) (<-chan types.StreamToken, <-chan error) {
	c.calls++
	c.messages = append(c.messages, types.CloneMessages(messages))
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

func TestAgentRetriesOnceWithConciseHintOnOutputLimit(t *testing.T) {
	client := &outputLimitAgentClient{
		streams: [][]types.StreamToken{
			{{FinishReason: "length", Usage: &types.StreamUsage{CompletionTokens: 65536, ReasoningTokens: 65536}}},
			{{Content: "concise final answer", FinishReason: "stop"}},
		},
	}
	ag := New(t.Context(), Config{
		Model:    client,
		Context:  contextmgr.New(contextmgr.Config{ContextWindow: 1048576}),
		Tools:    tools.New(),
		MaxSteps: 5,
	})
	res := ag.Run("explain this architecture", nil, nil)
	if res.Error != nil || res.FinalOutput != "concise final answer" {
		t.Fatalf("expected concise retry to recover, res=%+v", res)
	}
	if client.calls != 2 {
		t.Fatalf("expected 2 model calls, got %d", client.calls)
	}
	foundHint := false
	for _, msg := range client.messages[1] {
		if strings.Contains(msg.Content, "output token limit") {
			foundHint = true
			break
		}
	}
	if !foundHint {
		t.Fatalf("expected concise retry hint in second request: %+v", client.messages[1])
	}

	// Repeated truncation stops cleanly after the single bounded retry.
	alwaysFull := &outputLimitAgentClient{
		streams: [][]types.StreamToken{
			{{FinishReason: "length", Usage: &types.StreamUsage{CompletionTokens: 65536, ReasoningTokens: 65536}}},
			{{FinishReason: "length", Usage: &types.StreamUsage{CompletionTokens: 65536, ReasoningTokens: 64000}}},
		},
	}
	ag2 := New(t.Context(), Config{
		Model:    alwaysFull,
		Context:  contextmgr.New(contextmgr.Config{ContextWindow: 1048576}),
		Tools:    tools.New(),
		MaxSteps: 5,
	})
	res2 := ag2.Run("still too long", nil, nil)
	if !errors.Is(res2.Error, protocol.ErrOutputTokenLimit) || alwaysFull.calls != 2 {
		t.Fatalf("expected bounded stop with ErrOutputTokenLimit after 2 calls, calls=%d err=%v", alwaysFull.calls, res2.Error)
	}
	if !strings.Contains(res2.Error.Error(), "reasoning_tokens=64000") {
		t.Fatalf("expected reasoning_tokens diagnostic in error: %v", res2.Error)
	}
}
