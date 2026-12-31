package llmstream

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	modelbudget "nekocode/agent/budget"
	"nekocode/agent/contextmgr"
	"nekocode/agent/contextmgr/token"
	"nekocode/internal/calllog"
	logger "nekocode/internal/logging"
	"nekocode/internal/modelretry"
	"nekocode/protocol"
	"nekocode/provider/llm"
	"nekocode/provider/types"
	"nekocode/tools/core"
)

// StreamCallbacks holds per-token callbacks for ConsumeStream.
type StreamCallbacks struct {
	OnText      func(delta string)
	OnReasoning func(delta string)
	OnPhase     func(phase string)
	AddTokens   func(prompt, completion int)
	OnUsage     func(usage types.StreamUsage)
	// OnTextReset retracts the current response when an attempt is replaced.
	OnTextReset func()
}

// StreamResult accumulates the output of consuming a ChatStream.
type StreamResult struct {
	TextBuf            streamText
	ReasoningBuf       strings.Builder
	ReasoningSignature string
	ReplayBlocks       []types.ReplayBlock
	SignedThinking     []types.SignedThinkingBlock
	TcAccum            map[int]*ToolAccum
	Usage              types.StreamUsage
	Request            *types.RequestMeta
	FirstTokenAt       time.Time
}

// ToolAccum accumulates incremental tool call deltas for a single tool call.
type ToolAccum struct {
	ID   string
	Name string
	Args strings.Builder
}

// LLMCallResult holds the result of a single LLM stream call.
type LLMCallResult struct {
	Text               string
	Reasoning          string
	ReasoningSignature string
	ReplayBlocks       []types.ReplayBlock
	SignedThinking     []types.SignedThinkingBlock
	ToolCalls          []core.ToolCallItem
	Usage              types.StreamUsage
}

// LLMCallOptions configures a single LLM call.
type LLMCallOptions struct {
	inputEstimate int // Computed only for capped requests, reused if provider usage is missing.
	ContextWindow int // Optional active context window to bound output-limit escalation.
	Request       types.RequestOptions
	Ctx           context.Context
	Messages      []types.Message
	ToolDefs      []types.ToolDef
	Callbacks     StreamCallbacks
	CheckDone     func() bool
	// Source labels the call origin ("main", "synthesize", "subagent") in
	// the evidence log; Diagnostics reports the request's prefix fingerprint.
	Source      string
	SessionID   string
	Diagnostics func() calllog.PrefixDiag
}

// EstimateInput binds the provider-visible cost to this call. Once measured,
// messages and tool definitions must stay unchanged through admission.
func (opts *LLMCallOptions) EstimateInput(client llm.Client) (*token.RequestBudgetError, error) {
	vision, ok := client.(interface{ VisionEnabled() bool })
	budget, err := token.EstimateRequestBudget(opts.Messages, opts.ToolDefs, 0, 0, llm.ReasoningSettingsFor(client), !ok || vision.VisionEnabled(), 0)
	if err == nil {
		opts.inputEstimate = budget.Messages + budget.Tools
	}
	return budget, err
}

type chatStreamFailedError struct{}

func (chatStreamFailedError) Error() string         { return "chat stream failed" }
func (chatStreamFailedError) ErrorCategory() string { return "chat stream failed" }

var errChatStreamFailed error = chatStreamFailedError{}

// CallLLM executes a single LLM stream call and returns the result. Every
// call — success or failure — leaves one structured record in the evidence
// log (calllog.Write).
func CallLLM(client llm.Client, opts LLMCallOptions) (*LLMCallResult, error) {
	if opts.inputEstimate == 0 && modelbudget.Tokens(opts.Ctx).Limit > 0 {
		if _, err := opts.EstimateInput(client); err != nil {
			return nil, err
		}
	}
	if err := modelbudget.AdmitWithInput(opts.Ctx, opts.inputEstimate); err != nil {
		return nil, err
	}

	start := time.Now()
	requestCtx, cancel := context.WithCancel(opts.Ctx)
	defer cancel()
	tokenCh, errCh := llm.ChatStream(client, requestCtx, opts.Messages, opts.ToolDefs, opts.Request)
	// A failed request can provide only a terminal error channel. Read it
	// with the same cancellation and idle deadline as an ordinary response.
	var stream StreamResult
	err := ConsumeStream(requestCtx, tokenCh, errCh, &stream, opts.Callbacks, opts.CheckDone)
	if tokenCh == nil {
		if err == nil {
			err = errChatStreamFailed
		}
		writeCallRecord(opts, &stream, start, err, "request")
		return nil, err
	}
	failureStage := "completion"
	if errors.Is(err, llm.ErrStreamIdle) {
		failureStage = "stream"
	} else if err != nil && (requestCtx.Err() != nil || errors.Is(err, errAttemptStopped)) {
		failureStage = "cancelled"
	}
	// Preserve partial output so a replacement attempt can retract its preview.
	result := &LLMCallResult{
		Text:               stream.TextBuf.String(),
		Reasoning:          stream.ReasoningBuf.String(),
		ReasoningSignature: stream.ReasoningSignature, ReplayBlocks: stream.ReplayBlocks, SignedThinking: stream.SignedThinking,
		Usage: stream.Usage,
	}
	// The legacy signature field can describe only a single reasoning string.
	if len(result.SignedThinking) > 0 {
		result.ReasoningSignature = types.SingleThinkingSignature(result.SignedThinking, result.Reasoning)
	}
	if err == nil {
		result.ToolCalls, err = stream.CollectToolCalls()
	}
	if errors.Is(err, protocol.ErrOutputTokenLimit) {
		limit := llm.MaxOutputTokensFor(client)
		if opts.Request.MaxTokens != nil && *opts.Request.MaxTokens > 0 {
			limit = *opts.Request.MaxTokens
		}
		if limit > 0 || stream.Usage.CompletionTokens > 0 || stream.Usage.ReasoningTokens > 0 {
			err = fmt.Errorf("%w (max_tokens=%d, completion_tokens=%d, reasoning_tokens=%d)",
				err, limit, stream.Usage.CompletionTokens, stream.Usage.ReasoningTokens)
		}
	}
	if opts.Callbacks.OnUsage != nil && stream.Usage.HasTokens() {
		opts.Callbacks.OnUsage(stream.Usage)
	}
	writeCallRecord(opts, &stream, start, err, failureStage)
	return result, err
}

// writeRecord is a seam for tests.
var writeRecord = calllog.Write

// writeCallRecord assembles and appends one privacy-safe per-call usage record.
func writeCallRecord(opts LLMCallOptions, stream *StreamResult, start time.Time, callErr error, failureStage ...string) {
	rec := calllog.NewRecord(opts.Ctx, opts.Source, opts.SessionID, start)
	rec.SetOutcome(stream.Usage, stream.Request, callErr)
	modelbudget.ChargeTokens(opts.Ctx, rec.TotalTokens, *rec.UsageReported, func() int {
		n := opts.inputEstimate + token.EstimateString(stream.TextBuf.String()) + token.EstimateString(stream.ReasoningBuf.String())
		for _, tool := range stream.TcAccum {
			n += token.EstimateString(tool.Args.String()) + token.EstimateString(tool.Name)
		}
		return n
	})
	if callErr != nil && len(failureStage) > 0 {
		rec.FailureStage = failureStage[0]
	}
	if !stream.FirstTokenAt.IsZero() {
		rec.TTFTMs = stream.FirstTokenAt.Sub(start).Milliseconds()
	}
	if opts.Diagnostics != nil {
		if diag := opts.Diagnostics(); !diag.IsZero() {
			rec.PrefixDiag = &diag
		}
	}
	writeRecord(rec)
}

// CallLLMWithRetry calls CallLLM, rebuilding the call options on every
// retryable failure via buildOptions.
func CallLLMWithRetry(ctx context.Context, client llm.Client, buildOptions func() LLMCallOptions) (*LLMCallResult, error) {
	var result *LLMCallResult
	var lastOptions LLMCallOptions
	err := WithRetry(ctx, func() error {
		opts := buildOptions()
		lastOptions = opts
		if result != nil && result.Text != "" && opts.Callbacks.OnTextReset != nil {
			opts.Callbacks.OnTextReset()
		}
		var err error
		result, err = CallLLM(client, opts)
		return err
	})
	if err != nil {
		// Output-limit escalation: if the default max_tokens truncated a turn
		// (common with high/max reasoning effort) and the model ceiling plus
		// remaining context window allow a larger output budget, retry once
		// with an expanded per-request max_tokens override.
		if nextLimit := escalatedOutputLimit(client, lastOptions, result, err); nextLimit > 0 && ctx.Err() == nil {
			logger.Log("llmstream: output token limit reached, retrying once with max_tokens=%d", nextLimit)
			retryOpts := buildOptions()
			if result != nil && result.Text != "" && retryOpts.Callbacks.OnTextReset != nil {
				retryOpts.Callbacks.OnTextReset()
			}
			retryOpts.Request.MaxTokens = &nextLimit
			retry, retryErr := CallLLM(client, retryOpts)
			if retryErr != nil {
				if retry != nil && retry.Text != "" && retryOpts.Callbacks.OnTextReset != nil {
					retryOpts.Callbacks.OnTextReset()
				}
				return retry, retryErr
			}
			result = retry
			err = nil
		} else {
			return result, err
		}
	}
	// Reasoning-only retry: GLM-style thinking models occasionally end a
	// stream with reasoning but no content and finish=stop — a "successful"
	// call, so the network-level retry never fires, and the turn collapses
	// into an empty answer. One immediate retry with thinking disabled gets
	// a straight answer. Only models declaring a thinking switch take this
	// path; without the profile the disabled request carries no switch and
	// the retry would be a pointless duplicate call.
	if retryEmptyContent(client, result) && (lastOptions.Request.DisableThinking == nil || !*lastOptions.Request.DisableThinking) {
		logger.Log("llmstream: reasoning-only empty response, retrying once with thinking disabled")
		retryOpts := buildOptions()
		disabled := true
		retryOpts.Request.DisableThinking = &disabled
		retry, retryErr := CallLLM(client, retryOpts)
		if retryErr != nil {
			if retry != nil && retry.Text != "" && retryOpts.Callbacks.OnTextReset != nil {
				retryOpts.Callbacks.OnTextReset()
			}
			return result, retryErr
		}
		return retry, nil
	}
	return result, nil
}

// retryEmptyContent reports whether result is a completed reasoning-only
// response worth one thinking-disabled retry.
func retryEmptyContent(client llm.Client, result *LLMCallResult) bool {
	if result == nil || client == nil || !llm.SupportsRequestOptions(client) {
		return false
	}
	settings := llm.ReasoningSettingsFor(client)
	if settings.ThinkingMode == "" || settings.Disabled {
		return false
	}
	return strings.TrimSpace(result.Text) == "" &&
		strings.TrimSpace(result.Reasoning) != "" &&
		len(result.ToolCalls) == 0
}

// escalatedOutputLimit returns a larger per-request max_tokens when a call was
// stopped by ErrOutputTokenLimit below the model's safe ceiling and remaining
// context window. Returns 0 when escalation is unavailable or unsafe.
func escalatedOutputLimit(client llm.Client, opts LLMCallOptions, result *LLMCallResult, err error) int {
	if client == nil || !errors.Is(err, protocol.ErrOutputTokenLimit) || !llm.SupportsRequestOptions(client) {
		return 0
	}
	// Do not override a handoff-shrunk explicit limit.
	if opts.Request.MaxTokens != nil {
		return 0
	}
	current := llm.MaxOutputTokensFor(client)
	ceiling := llm.MaxOutputCeilingFor(client)
	if current <= 0 || ceiling <= current {
		return 0
	}
	if budget := modelbudget.FromContext(opts.Ctx); budget != nil && budget.Snapshot().WorkRemaining <= 0 {
		return 0
	}
	if opts.ContextWindow > 0 {
		inputTokens := opts.inputEstimate
		if result != nil && result.Usage.PromptTokens > inputTokens {
			inputTokens = result.Usage.PromptTokens
		}
		if inputTokens == 0 {
			if budget, estErr := opts.EstimateInput(client); estErr == nil {
				inputTokens = budget.Messages + budget.Tools
			}
		}
		safety := max(32, opts.ContextWindow/100)
		room := opts.ContextWindow - inputTokens - safety
		if room < ceiling {
			ceiling = room
		}
	}
	next := min(current*2, ceiling)
	if next <= current {
		return 0
	}
	return next
}

// WithRetry runs fn under the provider-default retry policy, logging each
// retryable attempt.
func WithRetry(ctx context.Context, fn func() error) error {
	var attempt int
	return modelretry.Retry(ctx, modelretry.Default(), func() error {
		err := fn()
		if err != nil && modelretry.IsRetryable(err) {
			attempt++
			logger.Log("retry %d: %v", attempt, err)
		}
		return err
	})
}

// PrepareRequest reserves the same handoff budget for coordinators and workers.
// Only clients that honor per-request limits can use a reduced output window.
func PrepareRequest(ctx context.Context, client llm.Client, mgr *contextmgr.Manager, req contextmgr.ModelRequest) ([]types.Message, types.RequestOptions, error) {
	var opts types.RequestOptions
	if req.HandoffOnly && llm.SupportsRequestOptions(client) {
		messages, limit, err := mgr.PrepareHandoffRequest(ctx, req)
		if limit != req.OutputTokens {
			opts.MaxTokens = &limit
		}
		return messages, opts, err
	}
	messages, err := mgr.PrepareRequest(ctx, req)
	return messages, opts, err
}
