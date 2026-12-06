package llmstream

import (
	"context"
	"fmt"
	"strings"
	"time"

	tokencount "nekocode/bot/contextmgr/token"
	"nekocode/bot/provider/llm"
	"nekocode/bot/provider/types"
	"nekocode/protocol"
	textutil "nekocode/util/text"
)

var errAttemptStopped = fmt.Errorf("model attempt stopped: %w", context.Canceled)

// ConsumeStream projects wire tokens into a single agent attempt.
func ConsumeStream(ctx context.Context, tokenCh <-chan types.StreamToken, errCh <-chan error, s *StreamResult, cb StreamCallbacks, checkDone func() bool) error {
	var estimate tokencount.TextEstimate
	counted := 0
	firstContent := true
	firstReasoning := true
	toolCallExpected := false
	// Hold the initial whitespace and period until another character establishes
	// that they belong to real text (for example, a streamed "./main.go").
	textStarted, pendingDot := false, false
	var decoder textutil.AssistantTextDecoder
	appendText := func(delta string) {
		if delta == "" {
			return
		}
		s.TextBuf.WriteString(delta)
		if cb.OnText == nil {
			return
		}
		if !textStarted {
			part := strings.TrimSpace(delta)
			if part == "" {
				return
			}
			if part == "." && !pendingDot {
				pendingDot = true
				return
			}
			textStarted = true
			delta = s.TextBuf.String()
		}
		cb.OnText(delta)
	}
	err := llm.ReadStream(ctx, tokenCh, errCh, func(token types.StreamToken) error {
		if token.Request != nil {
			// Metadata token sent before the HTTP request starts — not
			// content, so it must not arm the TTFT clock.
			s.Request = token.Request
			return nil
		}
		if token.FinishReason == "tool_calls" || token.FinishReason == "tool_use" {
			toolCallExpected = true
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
		if s.FirstTokenAt.IsZero() {
			s.FirstTokenAt = time.Now()
		}
		if checkDone != nil && checkDone() {
			return errAttemptStopped
		}
		if token.ReasoningContent != "" && firstReasoning {
			firstReasoning = false
			if cb.OnPhase != nil {
				cb.OnPhase(protocol.PhaseThinking)
			}
		}
		if token.Content != "" {
			if firstContent {
				firstContent = false
				if cb.OnPhase != nil {
					cb.OnPhase(protocol.PhaseReasoning)
				}
			}
			appendText(decoder.Decode(token.Content))
		}
		if token.ReasoningContent != "" {
			s.ReasoningBuf.WriteString(token.ReasoningContent)
			if cb.OnReasoning != nil {
				cb.OnReasoning(token.ReasoningContent)
			}
		}
		if token.Usage != nil {
			s.Usage.Merge(token.Usage)
		}
		if delta := token.ToolCallDelta; delta != nil {
			if firstContent {
				firstContent = false
				if cb.OnPhase != nil {
					cb.OnPhase(protocol.PhaseReasoning)
				}
			}
			if s.TcAccum == nil {
				s.TcAccum = make(map[int]*ToolAccum)
			}
			idx := delta.Index
			acc := s.TcAccum[idx]
			if acc == nil {
				acc = &ToolAccum{}
				s.TcAccum[idx] = acc
			}
			if delta.ID != "" {
				if acc.ID != "" && acc.ID != delta.ID {
					return fmt.Errorf("%w: tool call %d changed ID", protocol.ErrIncompleteResponse, idx)
				}
				acc.ID = delta.ID
			}
			if delta.Name != "" {
				if acc.Name != "" && acc.Name != delta.Name {
					return fmt.Errorf("%w: tool call %d changed name", protocol.ErrIncompleteResponse, idx)
				}
				if acc.Name == "" && cb.AddTokens != nil {
					estimate.Add(delta.Name)
				}
				acc.Name = delta.Name
			}
			acc.Args.WriteString(delta.Arguments)
		}
		if cb.AddTokens != nil {
			estimate.Add(token.Content)
			estimate.Add(token.ReasoningContent)
			if delta := token.ToolCallDelta; delta != nil {
				estimate.Add(delta.Arguments)
			}
			if n := estimate.Tokens(); n != counted {
				cb.AddTokens(0, n-counted)
				counted = n
			}
		}
		return nil
	})
	// Settle this attempt only. Retries and concurrent subagents may have
	// already contributed other amounts to the same turn.
	if cb.AddTokens != nil && s.Usage.HasTokens() {
		adjustment := 0
		// A partial usage event may only contain the prompt (e.g. an
		// interrupted Anthropic stream). Keep the estimate in that case.
		if s.Usage.CompletionTokens > 0 {
			adjustment = s.Usage.CompletionTokens - counted
		}
		cb.AddTokens(s.Usage.PromptTokens, adjustment)
	}
	appendText(decoder.Finish())
	if err == nil && checkDone != nil && checkDone() {
		return errAttemptStopped
	}
	if err == nil && toolCallExpected && len(s.TcAccum) == 0 {
		return fmt.Errorf("%w: provider reported tool use without a tool call", protocol.ErrIncompleteResponse)
	}
	if len(s.TcAccum) > 0 && strings.TrimSpace(s.TextBuf.String()) == "." {
		s.TextBuf.Reset()
	} else if err == nil && !textStarted && cb.OnText != nil && s.TextBuf.Len() > 0 {
		cb.OnText(s.TextBuf.String())
	}
	return err
}
