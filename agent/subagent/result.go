package subagent

import (
	"context"

	"nekocode/protocol"
)

type Status int

const (
	StatusCompleted Status = iota
	StatusFailed
	StatusPartial
)

type Result struct {
	Summary         protocol.RunSummary
	Status          Status
	Content         string
	TotalTokens     int
	ToolUseCount    int
	DurationMs      int64
	CacheHitTokens  int
	CacheMissTokens int
	Handoff         *Handoff
}

type Handoff = protocol.TaskReport

// VerificationCheck records worker-reported coverage, not a host verdict.
type VerificationCheck = protocol.TaskReviewCheck

// TerminalStatus is shared by the durable checkpoint and both worker hosts.
// Once a result exists, only the sampled stop reason can mark it cancelled.
func (r *Result) TerminalStatus(ctx context.Context, err error) string {
	switch {
	case r == nil && ctx.Err() != nil, r != nil && r.Summary.StopReason == "cancelled":
		return "interrupted"
	case err != nil || r == nil || r.Status == StatusFailed:
		return "failed"
	case r.Status == StatusPartial:
		return "partial"
	default:
		return "completed"
	}
}

func FormatResult(r *Result) string {
	return r.Content
}

func newResult(status Status, content string, meta AttemptUsage) *Result {
	return &Result{
		Status:          status,
		Content:         content,
		TotalTokens:     meta.TotalTokens,
		ToolUseCount:    meta.ToolUseCount,
		DurationMs:      meta.DurationMs,
		CacheHitTokens:  meta.CacheHitTokens,
		CacheMissTokens: meta.CacheMissTokens,
	}
}

func buildResult(rawOutput string, meta AttemptUsage) *Result {
	return newResult(StatusCompleted, rawOutput, meta)
}

func buildHandoffResult(handoff Handoff, meta AttemptUsage) *Result {
	status := StatusCompleted
	if len(handoff.Unfinished) > 0 {
		status = StatusPartial
	}
	result := newResult(status, handoff.HandoffText(), meta)
	copy := handoff.Clone()
	result.Handoff = &copy
	return result
}

func buildPartialResult(lastText string, meta AttemptUsage) *Result {
	return newResult(StatusPartial, lastText, meta)
}

func buildFailedResult(errMsg string, meta AttemptUsage) *Result {
	return newResult(StatusFailed, errMsg, meta)
}
