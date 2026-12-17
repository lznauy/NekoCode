package llmstream

import (
	"context"
	"fmt"
	"strings"
	"time"

	tokencount "nekocode/agent/contextmgr/token"
	textutil "nekocode/internal/text"
	"nekocode/protocol"
	"nekocode/provider/llm"
	"nekocode/provider/types"
)

var errAttemptStopped = fmt.Errorf("model attempt stopped: %w", context.Canceled)

// Keep the initial whitespace and a lone period private until it is clear
// whether they introduce real text (for example, a streamed "./main.go").
type streamText struct {
	strings.Builder
	emitted bool
}

func (b *streamText) append(delta string, emit func(string)) {
	if delta == "" {
		return
	}
	b.WriteString(delta)
	if emit == nil {
		return
	}
	if !b.emitted {
		part := strings.TrimSpace(delta)
		if part == "" || part == "." && strings.TrimSpace(b.String()) == "." {
			return
		}
		delta, b.emitted = b.String(), true
	}
	emit(delta)
}

// Flush only text still held for disambiguation. A placeholder before a
// tool call is neither a preview nor part of the final answer.
func (b *streamText) finish(hasTools bool, emit func(string), err error) {
	if b.emitted || b.Len() == 0 {
		return
	}
	if hasTools && strings.TrimSpace(b.String()) == "." {
		b.Reset()
	} else if err == nil && emit != nil {
		emit(b.String())
	}
}

// ConsumeStream projects wire tokens into a single agent attempt.
func ConsumeStream(ctx context.Context, tokenCh <-chan types.StreamToken, errCh <-chan error, s *StreamResult, cb StreamCallbacks, checkDone func() bool) error {
	var estimate tokencount.TextEstimate
	counted := 0
	var outputStarted, toolCallExpected bool
	var decoder textutil.AssistantTextDecoder
	err := llm.ReadStream(ctx, tokenCh, errCh, func(token types.StreamToken) error {
		s.mergeMetadata(token)
		if checkDone != nil && checkDone() {
			return errAttemptStopped
		}
		if token.FinishReason == "tool_calls" || token.FinishReason == "tool_use" {
			toolCallExpected = true
		}
		if token.ReasoningContent != "" && s.ReasoningBuf.Len() == 0 && cb.OnPhase != nil {
			cb.OnPhase(protocol.PhaseThinking)
		}
		if !outputStarted && (token.Content != "" || token.ToolCallDelta != nil) {
			outputStarted = true
			if cb.OnPhase != nil {
				cb.OnPhase(protocol.PhaseReasoning)
			}
		}
		if token.Content != "" {
			s.TextBuf.append(decoder.Decode(token.Content), cb.OnText)
		}
		if token.ReasoningContent != "" {
			s.ReasoningBuf.WriteString(token.ReasoningContent)
			if cb.OnReasoning != nil {
				cb.OnReasoning(token.ReasoningContent)
			}
		}
		if delta := token.ToolCallDelta; delta != nil {
			name, err := s.addToolDelta(delta)
			if err != nil {
				return err
			}
			if cb.AddTokens != nil {
				estimate.Add(name)
				estimate.Add(delta.Arguments)
			}
		}
		if cb.AddTokens != nil {
			estimate.Add(token.Content)
			estimate.Add(token.ReasoningContent)
			if n := estimate.Tokens(); n != counted {
				cb.AddTokens(0, n-counted)
				counted = n
			}
		}
		return nil
	})
	cb.settleTokens(s.Usage, counted)
	// A stopped attempt can settle recorded usage but must not publish a
	// buffered escape sequence to a replacement response.
	if canceled := ctx.Err(); canceled != nil {
		return canceled
	}
	if err == errAttemptStopped || err == nil && checkDone != nil && checkDone() {
		return errAttemptStopped
	}
	s.TextBuf.append(decoder.Finish(), cb.OnText)
	if err == nil && toolCallExpected && len(s.TcAccum) == 0 {
		return fmt.Errorf("%w: provider reported tool use without a tool call", protocol.ErrIncompleteResponse)
	}
	s.TextBuf.finish(len(s.TcAccum) > 0, cb.OnText, err)
	return err
}

// Request facts, signatures and usage may accompany output or arrive alone.
// Only model output starts the first-token clock.
func (s *StreamResult) mergeMetadata(token types.StreamToken) {
	if token.Request != nil {
		s.Request = token.Request
	}
	if len(token.ReplayBlocks) != 0 {
		s.ReplayBlocks = token.ReplayBlocks
	}
	if len(token.SignedThinking) != 0 {
		s.SignedThinking = token.SignedThinking
	}
	if token.ReasoningSignature != "" {
		s.ReasoningSignature = token.ReasoningSignature
	}
	s.Usage.Merge(token.Usage)
	if s.FirstTokenAt.IsZero() && (token.Content != "" || token.ReasoningContent != "" || token.ToolCallDelta != nil) {
		s.FirstTokenAt = time.Now()
	}
}

// Settle this attempt only. Other retries and concurrent subagents may
// already have contributed to the same turn. With prompt-only usage, keep
// the live estimate for the interrupted completion.
func (cb StreamCallbacks) settleTokens(usage types.StreamUsage, counted int) {
	if cb.AddTokens == nil || !usage.HasTokens() {
		return
	}
	adjustment := 0
	if usage.CompletionTokens > 0 {
		adjustment = usage.CompletionTokens - counted
	}
	cb.AddTokens(usage.PromptTokens, adjustment)
}
