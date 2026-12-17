package subagent

import (
	"context"
	"errors"
	"io"
	"testing"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/agent/contextmgr/token"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools"
)

func TestBuildResult(t *testing.T) {
	for _, tc := range []struct {
		name  string
		build func(string, AttemptUsage) *Result
		want  Status
	}{
		{"completed", buildResult, StatusCompleted},
		{"partial", buildPartialResult, StatusPartial},
		{"failed", buildFailedResult, StatusFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			usage := AttemptUsage{TotalTokens: 100, ToolUseCount: 3, DurationMs: 500, CacheHitTokens: 40, CacheMissTokens: 20}
			r := tc.build("task output", usage)
			if r.Status != tc.want || r.Content != "task output" || FormatResult(r) != r.Content {
				t.Fatalf("unexpected result: %+v", r)
			}
			if r.TotalTokens != usage.TotalTokens || r.ToolUseCount != usage.ToolUseCount || r.DurationMs != usage.DurationMs ||
				r.CacheHitTokens != usage.CacheHitTokens || r.CacheMissTokens != usage.CacheMissTokens {
				t.Fatalf("usage lost: %+v", r)
			}
		})
	}
}

func TestCompletedResultDoesNotInferSafetyFromText(t *testing.T) {
	content := "The log never stores credentials or .env data; rm -rf is only a quoted example."
	if got := FormatResult(buildResult(content, AttemptUsage{})); got != content {
		t.Fatalf("FormatResult = %q, want unchanged content", got)
	}
}

func TestRunSummaryMatchesExitAndFinalCheckpoint(t *testing.T) {
	toolCall := []types.StreamToken{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "inspect", Name: "inspect", Arguments: `{}`}}}
	for _, tc := range []struct {
		name                string
		scripts             [][]types.StreamToken
		errors              []error
		limit               int
		cancel, saveFailure bool
		want                protocol.RunSummary
	}{
		{name: "completed", scripts: [][]types.StreamToken{completionScript()}, want: protocol.RunSummary{StepCount: 1, StopReason: "completed"}},
		{name: "incomplete", scripts: [][]types.StreamToken{{{Content: "progress"}}, {{Content: "progress"}}, {{Content: "progress"}}}, want: protocol.RunSummary{StepCount: 3, StopReason: "incomplete"}},
		{name: "step limit", limit: 1, scripts: [][]types.StreamToken{toolCall, completionScript()}, want: protocol.RunSummary{StepCount: 2, StopReason: "step_limit"}},
		{name: "cancelled", cancel: true, want: protocol.RunSummary{StopReason: "cancelled"}},
		{name: "provider cancelled", scripts: [][]types.StreamToken{{}}, errors: []error{context.Canceled}, want: protocol.RunSummary{StepCount: 1, StopReason: "execution_error"}},
		{name: "provider timeout", scripts: [][]types.StreamToken{{}}, errors: []error{context.DeadlineExceeded}, want: protocol.RunSummary{StepCount: 1, StopReason: "execution_error"}},
		{name: "save failure", saveFailure: true, scripts: [][]types.StreamToken{completionScript()}, want: protocol.RunSummary{StepCount: 1, StopReason: "execution_error"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancel {
				cancel()
			}
			model := &scriptedLLM{scripts: tc.scripts, errors: tc.errors}
			var saved protocol.RunSummary
			result, err := New(Config{LLM: model, Tools: tools.New(testProxyTool{name: "inspect"})}).Run(ctx, RunConfig{
				Prompt: "inspect", Profile: Profile{Name: "test", Tools: []string{"inspect"}, MaxSteps: tc.limit},
				SaveContext: func(_ ctxmgr.ManagerSnapshot, status, _ string, usage AttemptUsage) error {
					if status != "running" {
						if usage.Summary.StopReason == "cancelled" && status != "interrupted" {
							t.Fatalf("cancelled summary saved as %q", status)
						}
						saved = usage.Summary
						if tc.saveFailure {
							return errors.New("save failed")
						}
					}
					return nil
				},
			})
			if result == nil || result.Summary != tc.want {
				t.Fatalf("result=%+v error=%v want=%+v", result, err, tc.want)
			}
			if !tc.saveFailure && saved != tc.want {
				t.Fatalf("saved=%+v want=%+v", saved, tc.want)
			}
		})
	}
}

func TestFinalCheckpointCommitsOutcomeOnlyOnSuccess(t *testing.T) {
	for _, mode := range []string{"cancelled error", "deadline error", "late context cancellation"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var cause error
			var saved protocol.RunSummary
			if mode == "cancelled error" {
				cause = context.Canceled
			}
			if mode == "deadline error" {
				cause = context.DeadlineExceeded
			}
			result, err := New(Config{LLM: &scriptedLLM{scripts: [][]types.StreamToken{completionScript()}}, Tools: tools.New()}).Run(ctx, RunConfig{
				Prompt: "inspect", Profile: Profile{Name: "test"},
				SaveContext: func(_ ctxmgr.ManagerSnapshot, status, _ string, usage AttemptUsage) error {
					if status == "running" {
						return nil
					}
					if cause == nil {
						saved = usage.Summary
						cancel()
					}
					return cause
				},
			})
			want := "execution_error"
			if mode == "late context cancellation" {
				want = "completed"
				if err != nil || result == nil || result.Status != StatusCompleted || saved != result.Summary {
					t.Fatalf("lost committed completion: %+v, %v", result, err)
				}
			}
			if result == nil || result.Summary.StopReason != want || result.Summary.StepCount != 1 {
				t.Fatalf("result=%+v err=%v", result, err)
			}
			wantStatus := "completed"
			if cause != nil {
				wantStatus = "failed"
			}
			if got := result.TerminalStatus(ctx, err); got != wantStatus {
				t.Fatalf("published status = %s, want %s", got, wantStatus)
			}
			if cause != nil && (!errors.Is(err, cause) || !protocol.EvidenceIncomplete(err)) {
				t.Fatalf("save failure cause lost: %v", err)
			}
		})
	}
}

func TestResultUsesPerCallUsageWithEstimateFallback(t *testing.T) {
	call := completionScript()[0].ToolCallDelta
	for _, tc := range []struct {
		name                       string
		scripts                    [][]types.StreamToken
		wantPrompt, wantCompletion int
	}{
		{"reported", [][]types.StreamToken{append(completionScript(), types.StreamToken{Usage: &types.StreamUsage{PromptTokens: 100, CompletionTokens: 10}})}, 100, 10},
		{"estimate", [][]types.StreamToken{completionScript()}, 0, token.EstimateString(call.Name + call.Arguments)},
		{"reported_less_than_estimate", [][]types.StreamToken{append(append([]types.StreamToken{{ReasoningContent: "inspect"}, {Content: "ready"}}, completionScript()...), types.StreamToken{Usage: &types.StreamUsage{PromptTokens: 10, CompletionTokens: 1}})}, 10, 1},
		{"multiple_calls", [][]types.StreamToken{
			{{Content: "inspecting"}, {Usage: &types.StreamUsage{PromptTokens: 20, CompletionTokens: 5}}},
			append(completionScript(), types.StreamToken{Usage: &types.StreamUsage{PromptTokens: 30, CompletionTokens: 6}}),
		}, 50, 11},
		{"mixed_calls", [][]types.StreamToken{
			{{Content: "inspecting"}},
			append(completionScript(), types.StreamToken{Usage: &types.StreamUsage{PromptTokens: 30, CompletionTokens: 6}}),
		}, 30, 6 + token.EstimateString("inspecting")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			llm := &scriptedLLM{scripts: tc.scripts}
			var prompt, completion int
			var saved AttemptUsage
			result, err := New(Config{LLM: llm, Tools: tools.New()}).Run(t.Context(), RunConfig{
				Prompt: "inspect and finish", Profile: Profile{Name: "explore"},
				AddTokens:   func(p, c int) { prompt += p; completion += c },
				SaveContext: func(_ ctxmgr.ManagerSnapshot, _, _ string, usage AttemptUsage) error { saved = usage; return nil },
			})
			if err != nil {
				t.Fatal(err)
			}
			want := tc.wantPrompt + tc.wantCompletion
			if result.TotalTokens != want || saved.TotalTokens != want || prompt != tc.wantPrompt || completion != tc.wantCompletion {
				t.Fatalf("result=%d saved=%d callback=%d/%d; want %d/%d", result.TotalTokens, saved.TotalTokens, prompt, completion, tc.wantPrompt, tc.wantCompletion)
			}
		})
	}
}

func TestResumeResultReportsOnlyCurrentRunCache(t *testing.T) {
	snapshot := ctxmgr.ManagerSnapshot{Tracker: token.State{CacheHitTokens: 100, CacheMissTokens: 50}}
	script := completionScript()
	script = append(script, types.StreamToken{Usage: &types.StreamUsage{PromptTokens: 30, CompletionTokens: 5, CacheHitTokens: 20, CacheMissTokens: 10, CacheUsageReported: true}})
	llm := &scriptedLLM{scripts: [][]types.StreamToken{script}}
	var persisted ctxmgr.ManagerSnapshot
	result, err := New(Config{LLM: llm, Tools: tools.New()}).Run(context.Background(), RunConfig{Prompt: "verify fix", Profile: Profile{Name: "explore"}, ResumeContext: &snapshot, SaveContext: func(s ctxmgr.ManagerSnapshot, _, _ string, _ AttemptUsage) error { persisted = s; return nil }})
	if err != nil {
		t.Fatal(err)
	}
	if result.CacheHitTokens != 20 || result.CacheMissTokens != 10 {
		t.Fatalf("current run cache hit/miss = %d/%d, want 20/10; prior run usage must not be charged to parent again", result.CacheHitTokens, result.CacheMissTokens)
	}
	if result.TotalTokens != 35 {
		t.Fatalf("current run tokens = %d, want 35", result.TotalTokens)
	}
	if persisted.Tracker.CacheHitTokens != 120 || persisted.Tracker.CacheMissTokens != 60 {
		t.Fatalf("persisted tracker lost cumulative usage: %+v", persisted.Tracker)
	}
}

func TestResultIncludesUsageFromRetriedCalls(t *testing.T) {
	llm := &scriptedLLM{
		scripts: [][]types.StreamToken{
			{{Content: "partial"}, {Usage: &types.StreamUsage{PromptTokens: 20, CompletionTokens: 5}}},
			append(completionScript(), types.StreamToken{Usage: &types.StreamUsage{PromptTokens: 30, CompletionTokens: 6}}),
		},
		errors: []error{io.ErrUnexpectedEOF},
	}
	result, err := New(Config{LLM: llm, Tools: tools.New()}).Run(t.Context(), RunConfig{
		Prompt: "inspect and finish", Profile: Profile{Name: "explore"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if llm.calls != 2 || result.TotalTokens != 61 {
		t.Fatalf("calls=%d tokens=%d; want 2 calls and 61 tokens", llm.calls, result.TotalTokens)
	}
}
