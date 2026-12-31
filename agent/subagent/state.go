package subagent

import (
	"context"
	"time"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/agent/internal/toolpolicy"
	"nekocode/agent/policy"
	"nekocode/agent/policy/builtin"
	submission "nekocode/agent/subagent/internal/handoff"
	runner "nekocode/tools/executor"
)

type runState struct {
	guidance         toolpolicy.Guidance
	progress         attemptProgress
	processWait      processWaitHistory
	writeDrafts      toolpolicy.WriteDrafts
	startTime        time.Time
	toolUseCount     int
	totalTokens      int
	lastText         string
	initialCacheHit  int
	initialCacheMiss int
	modifiedFiles    []string
	modifiedSeen     map[string]bool
}

func newRunState() *runState {
	return &runState{startTime: time.Now()}
}

func newRunGuard() *policy.Policy {
	guard := policy.New()
	builtin.Register(guard)
	return guard
}

func (s *runState) addTokens(notify func(int, int)) func(int, int) {
	return func(prompt, compl int) {
		s.totalTokens += prompt + compl
		if notify != nil {
			notify(prompt, compl)
		}
	}
}

func (s *runState) usage(status ctxmgr.Status) AttemptUsage {
	return AttemptUsage{
		TotalTokens:     s.totalTokens,
		ToolUseCount:    s.toolUseCount,
		DurationMs:      time.Since(s.startTime).Milliseconds(),
		CacheHitTokens:  status.CacheHit - s.initialCacheHit,
		CacheMissTokens: status.CacheMiss - s.initialCacheMiss,
		ContextTokens:   status.Tokens,
		ContextWindow:   status.Budget,
	}
}

type handoffPhase uint8

const (
	handoffWorking handoffPhase = iota
	handoffCorrecting
	handoffFinalizing
)

type engineRun struct {
	engine   *Engine
	ctx      context.Context
	cfg      RunConfig
	ctxMgr   *ctxmgr.Manager
	executor *runner.Executor
	state    *runState
	phase    func(string)
	log      func(string, ...any)

	step               int
	handoffPhase       handoffPhase
	finalizationReason string
	argumentRetry      bool // Ordinary batches only. Report repairs have their own bound.
	outputLimitRetry   bool // One bounded concise retry after hitting output token limit.
	handoffRetries     int
	plainReport        string // Latest standalone response, invalidated by further work.
	correction         *submission.Correction
	result             *Result
	err                error
}
