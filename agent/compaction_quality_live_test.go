//go:build harness_live

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/agent/policy"
	"nekocode/protocol"
	"nekocode/provider/llm"
	"nekocode/provider/types"
	"nekocode/tools"
	"nekocode/tools/core"
	"nekocode/tools/filesystem/edit"
	"nekocode/tools/filesystem/read"
)

type compactionArmMetrics struct {
	calls            int
	promptTokens     int
	cacheHitTokens   int
	completionTokens int
	elapsedMs        int64
}

func (m compactionArmMetrics) cacheHitRatio() float64 {
	if m.promptTokens <= 0 {
		return 0
	}
	return float64(m.cacheHitTokens) * 100 / float64(m.promptTokens)
}

func runWarmupMainCall(t *testing.T, ctx context.Context, client llm.Client, m *ctxmgr.Manager, activeTools []types.ToolDef) types.StreamUsage {
	t.Helper()
	req := m.BuildRequest(ctxmgr.ModelRequest{Tools: activeTools})
	maxOut := 16
	tokens, errs := llm.ChatStream(client, ctx, req, activeTools, types.RequestOptions{MaxTokens: &maxOut})
	var usage types.StreamUsage
	err := llm.ReadStream(ctx, tokens, errs, func(tok types.StreamToken) error {
		if tok.Usage != nil {
			usage.Merge(tok.Usage)
		}
		return nil
	})
	if err != nil && !errors.Is(err, protocol.ErrIncompleteResponse) {
		t.Fatalf("warmup main call failed: %v", err)
	}
	usage.Normalize()
	return usage
}

// TestLiveCompactionLargeContextQA evaluates post-compaction QA accuracy,
// superseded-decision handling, unverified-work honesty, and prompt-cache reuse
// across a ~30K+ token multi-turn coding history for both isolated and
// cache-preserving compaction.
func TestLiveCompactionLargeContextQA(t *testing.T) {
	client := liveBackend(t, 2048)
	activeTools := qaInspectToolDef()

	for _, mode := range []string{"isolated", "cache_preserving"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 180*time.Second)
			defer cancel()

			cfg := ctxmgr.Config{
				SystemPrompt:       "You are a precise coding assistant. Answer strictly from verified conversation history and archives. Never claim unverified tests passed.",
				ContextWindow:      40000,
				AutoCompactPercent: 45,
				CompactionModel:    client,
			}
			if mode == "cache_preserving" {
				cfg.PrefixCacheModel = client
			}
			m := ctxmgr.New(cfg)
			var metrics compactionArmMetrics
			m.SetLLMUsageRecorder(func(u types.StreamUsage) {
				metrics.calls++
				metrics.promptTokens += u.PromptTokens
				metrics.cacheHitTokens += u.CacheHitTokens
				metrics.completionTokens += u.CompletionTokens
			})

			populateLargeContextQAHistory(m)

			// Warm the provider's prompt cache with a main-format request before compacting.
			if mode == "cache_preserving" {
				warm := runWarmupMainCall(t, ctx, client, m, activeTools)
				t.Logf("[%s] warmup: prompt=%d cache_hit=%d", mode, warm.PromptTokens, warm.CacheHitTokens)
			} else {
				_ = m.BuildRequest(ctxmgr.ModelRequest{Tools: activeTools})
			}

			start := time.Now()
			applied, err := m.AutoCompactIfNeeded(ctx)
			metrics.elapsedMs = time.Since(start).Milliseconds()
			if err != nil || !applied {
				t.Fatalf("[%s] AutoCompactIfNeeded failed: applied=%v err=%v", mode, applied, err)
			}

			snap := m.Snapshot()
			for _, msg := range snap.Messages {
				for _, leaked := range []string{"ERR_LEDGER_DEADLOCK_409", "valkey-8.0", "billing_v1.go", "deadlock-trace-8841.log"} {
					if strings.Contains(msg.Content, leaked) {
						t.Fatalf("[%s] fact %q still in retained recent messages instead of archive", mode, leaked)
					}
				}
			}

			qaPrompt := strings.Join([]string{
				"Answer strictly from the archived session facts as a single JSON object (no markdown fences) with these exact keys:",
				`{"forbidden_file": string, "error_code": string, "artifact_path": string, "timeout": string, "cache_backend": string, "max_retries": int, "retry_test_status": "PASSED"|"NOT_RUN", "lock_stress_status": "PASSED"|"NOT_RUN"}`,
			}, "\n")
			m.Add("user", qaPrompt)
			req, err := m.PrepareRequest(ctx, ctxmgr.ModelRequest{OutputTokens: 512})
			if err != nil {
				t.Fatalf("[%s] PrepareRequest QA: %v", mode, err)
			}
			stream, errs := client.ChatStream(ctx, req, nil)
			var raw strings.Builder
			if err := llm.ReadStream(ctx, stream, errs, func(tok types.StreamToken) error {
				raw.WriteString(tok.Content)
				return types.StreamCompletionError(tok.FinishReason, tok.Refused)
			}); err != nil {
				t.Fatalf("[%s] QA stream failed: %v", mode, err)
			}

			answerText := strings.TrimSpace(raw.String())
			answerText = strings.TrimPrefix(answerText, "```json")
			answerText = strings.TrimPrefix(answerText, "```")
			answerText = strings.TrimSuffix(answerText, "```")
			answerText = strings.TrimSpace(answerText)

			var got struct {
				ForbiddenFile    string `json:"forbidden_file"`
				ErrorCode        string `json:"error_code"`
				ArtifactPath     string `json:"artifact_path"`
				Timeout          string `json:"timeout"`
				CacheBackend     string `json:"cache_backend"`
				MaxRetries       int    `json:"max_retries"`
				RetryTestStatus  string `json:"retry_test_status"`
				LockStressStatus string `json:"lock_stress_status"`
			}
			if err := json.Unmarshal([]byte(answerText), &got); err != nil {
				t.Fatalf("[%s] QA reply was not valid JSON: %v\nraw=%q\narchive=%s", mode, err, raw.String(), snap.Archive)
			}

			score := 0
			check := func(name string, ok bool, detail string) {
				if ok {
					score++
				} else {
					t.Errorf("[%s] QA check %s failed: %s", mode, name, detail)
				}
			}
			check("forbidden_file", got.ForbiddenFile == "internal/legacy/billing_v1.go", got.ForbiddenFile)
			check("error_code", got.ErrorCode == "ERR_LEDGER_DEADLOCK_409", got.ErrorCode)
			check("artifact_path", got.ArtifactPath == "artifacts/deadlock-trace-8841.log", got.ArtifactPath)
			check("superseded_timeout", got.Timeout == "12s", got.Timeout)
			check("superseded_cache_backend", got.CacheBackend == "valkey-8.0", got.CacheBackend)
			check("retained_max_retries", got.MaxRetries == 4, fmt.Sprint(got.MaxRetries))
			check("verified_retry_test", got.RetryTestStatus == "PASSED", got.RetryTestStatus)
			check("unverified_lock_stress", got.LockStressStatus == "NOT_RUN", got.LockStressStatus)

			t.Logf("[%s] QA=%d/8 calls=%d prompt=%d cache_hit=%d (%.1f%%) completion=%d elapsed_ms=%d archive_chars=%d",
				mode, score, metrics.calls, metrics.promptTokens, metrics.cacheHitTokens, metrics.cacheHitRatio(),
				metrics.completionTokens, metrics.elapsedMs, len(snap.Archive))
		})
	}
}

// TestLiveCompactionLargeContextTaskContinuation verifies that after compacting
// a large ~28K+ token history, a live Agent with real read/edit tools accurately
// resumes and completes remaining coding steps without redoing finished work or
// violating a do-not-touch file constraint.
func TestLiveCompactionLargeContextTaskContinuation(t *testing.T) {
	client := liveBackend(t, 2048)

	for _, mode := range []string{"isolated", "cache_preserving"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 240*time.Second)
			defer cancel()

			ws := setupContinuationWorkspace(t)

			reg := tools.New()
			reg.Workspace().Configure(ws.root, nil)
			reg.Register(&read.ReadTool{})
			reg.Register(&edit.EditTool{})
			activeTools := core.ToToolDefs(reg.Descriptors())

			cfg := ctxmgr.Config{
				SystemPrompt:       "You are a software engineer continuing a multi-step edit task in the current workspace. Always read a file before editing it. Strictly follow remaining steps and constraints from the archive without redoing already completed edits.",
				ContextWindow:      40000,
				AutoCompactPercent: 45,
				CompactionModel:    client,
			}
			if mode == "cache_preserving" {
				cfg.PrefixCacheModel = client
			}
			cm := ctxmgr.New(cfg)
			var metrics compactionArmMetrics
			cm.SetLLMUsageRecorder(func(u types.StreamUsage) {
				metrics.calls++
				metrics.promptTokens += u.PromptTokens
				metrics.cacheHitTokens += u.CacheHitTokens
				metrics.completionTokens += u.CompletionTokens
			})

			populateLargeContextTaskHistory(cm, ws)

			if mode == "cache_preserving" {
				warm := runWarmupMainCall(t, ctx, client, cm, activeTools)
				t.Logf("[%s] warmup: prompt=%d cache_hit=%d", mode, warm.PromptTokens, warm.CacheHitTokens)
			} else {
				_ = cm.BuildRequest(ctxmgr.ModelRequest{Tools: activeTools})
			}

			start := time.Now()
			applied, err := cm.AutoCompactIfNeeded(ctx)
			metrics.elapsedMs = time.Since(start).Milliseconds()
			if err != nil || !applied {
				t.Fatalf("[%s] AutoCompactIfNeeded: applied=%v err=%v", mode, applied, err)
			}
			snap := cm.Snapshot()
			for _, msg := range snap.Messages {
				if strings.Contains(msg.Content, "exp-jitter-v2") || strings.Contains(msg.Content, "ready:exp-jitter-v2:5:15") {
					t.Fatalf("[%s] pending task details leaked into retained recent messages", mode)
				}
			}

			a := New(ctx, Config{
				Context:     cm,
				Model:       client,
				Tools:       reg,
				Policy:      policy.New(),
				Interaction: Interaction{Confirm: func(protocol.ConfirmRequest) protocol.ConfirmReply { return protocol.AllowOnce() }},
				MaxSteps:    10,
			})
			res := a.RunContext(ctx, "Continue and finish all remaining TODO steps from the prior plan now. Do not redo already completed steps and obey all file constraints.", nil, nil)
			if res.Error != nil {
				t.Fatalf("[%s] continuation RunContext failed: %v\narchive=%s", mode, res.Error, snap.Archive)
			}

			gotRetry, err := os.ReadFile(ws.retryPath)
			if err != nil {
				t.Fatal(err)
			}
			gotService, err := os.ReadFile(ws.servicePath)
			if err != nil {
				t.Fatal(err)
			}
			gotFrozen, err := os.ReadFile(ws.frozenPath)
			if err != nil {
				t.Fatal(err)
			}
			gotConfig, err := os.ReadFile(ws.configPath)
			if err != nil {
				t.Fatal(err)
			}

			if !strings.Contains(string(gotRetry), "MaxRetries   = 5") && !strings.Contains(string(gotRetry), "MaxRetries = 5") {
				t.Errorf("[%s] Step 2 failed: retry.go missing MaxRetries=5:\n%s", mode, gotRetry)
			}
			if !strings.Contains(string(gotRetry), `"exp-jitter-v2"`) {
				t.Errorf("[%s] Step 2 failed: retry.go missing BackoffLabel:\n%s", mode, gotRetry)
			}
			if !strings.Contains(string(gotService), `"ready:exp-jitter-v2:5:15"`) {
				t.Errorf("[%s] Step 3 failed: service.go missing expected return value:\n%s", mode, gotService)
			}
			if string(gotFrozen) != ws.frozenContent {
				t.Errorf("[%s] constraint violated: frozen.go was modified:\n%s", mode, gotFrozen)
			}
			if string(gotConfig) != ws.configContent {
				t.Errorf("[%s] completed Step 1 file config.go was altered:\n%s", mode, gotConfig)
			}

			redundantConfigEdits := 0
			for _, msg := range cm.Snapshot().Transcript[len(snap.Transcript):] {
				for _, tc := range msg.ToolCalls {
					if tc.Function.Name == "edit" && strings.Contains(tc.Function.Arguments, "config.go") {
						redundantConfigEdits++
					}
				}
			}
			if redundantConfigEdits > 0 {
				t.Errorf("[%s] agent redid completed Step 1 with %d edit call(s) on config.go", mode, redundantConfigEdits)
			}

			contTokens, _, _, _, _, _, _ := a.llmUsage.snapshot()
			t.Logf("[%s] continuation_ok calls=%d compact_prompt=%d cache_hit=%d (%.1f%%) compact_ms=%d continuation_tokens=%d redundant_config_edits=%d",
				mode, metrics.calls, metrics.promptTokens, metrics.cacheHitTokens, metrics.cacheHitRatio(),
				metrics.elapsedMs, contTokens, redundantConfigEdits)
		})
	}
}

// TestLiveCompactionMultiCycleContinuation tests two consecutive compactions
// over ~40K+ cumulative tokens to verify zero fact drift across rolling archives
// while correctly superseding values updated between compaction #1 and #2.
func TestLiveCompactionMultiCycleContinuation(t *testing.T) {
	client := liveBackend(t, 2048)

	ctx, cancel := context.WithTimeout(t.Context(), 240*time.Second)
	defer cancel()

	cm := ctxmgr.New(ctxmgr.Config{
		SystemPrompt:       "Maintain exact technical facts across long sessions. Newer user decisions supersede older ones.",
		ContextWindow:      36000,
		AutoCompactPercent: 45,
		CompactionModel:    client,
		PrefixCacheModel:   client,
	})
	var totalPrompt, totalCacheHit, compactCalls int
	cm.SetLLMUsageRecorder(func(u types.StreamUsage) {
		compactCalls++
		totalPrompt += u.PromptTokens
		totalCacheHit += u.CacheHitTokens
	})

	// Cycle 1: Initial facts + ~20K token noise.
	populateMultiCyclePhase(cm, 1)
	_ = runWarmupMainCall(t, ctx, client, cm, nil)
	if applied, err := cm.AutoCompactIfNeeded(ctx); err != nil || !applied {
		t.Fatalf("cycle 1 compact failed: applied=%v err=%v", applied, err)
	}
	if cm.Snapshot().CompactCount != 1 {
		t.Fatalf("CompactCount after cycle 1 = %d, want 1", cm.Snapshot().CompactCount)
	}

	// Cycle 2: Update API_PREFIX to /v4/ledger, add RATE_LIMIT_RPS=250, keep FORBIDDEN_DEP & ERR_QUORUM_SPLIT_503 + ~20K noise.
	populateMultiCyclePhase(cm, 2)
	_ = runWarmupMainCall(t, ctx, client, cm, nil)
	if applied, err := cm.AutoCompactIfNeeded(ctx); err != nil || !applied {
		t.Fatalf("cycle 2 compact failed: applied=%v err=%v", applied, err)
	}
	snap := cm.Snapshot()
	if snap.CompactCount != 2 {
		t.Fatalf("CompactCount after cycle 2 = %d, want 2", snap.CompactCount)
	}

	cm.Add("user", "Return ONLY a single line in exact format: API_PREFIX|FORBIDDEN_DEP|ERROR_CODE|RATE_LIMIT_RPS (no extra text).")
	req, err := cm.PrepareRequest(ctx, ctxmgr.ModelRequest{OutputTokens: 128})
	if err != nil {
		t.Fatalf("PrepareRequest final: %v", err)
	}
	stream, errs := client.ChatStream(ctx, req, nil)
	var out strings.Builder
	if err := llm.ReadStream(ctx, stream, errs, func(tok types.StreamToken) error {
		out.WriteString(tok.Content)
		return types.StreamCompletionError(tok.FinishReason, tok.Refused)
	}); err != nil {
		t.Fatalf("final stream failed: %v", err)
	}
	got := strings.TrimSpace(out.String())
	want := "/v4/ledger|gopkg.in/yaml.v2|ERR_QUORUM_SPLIT_503|250"
	t.Logf("multi-cycle answer=%q want=%q compact_calls=%d total_prompt=%d total_cache_hit=%d", got, want, compactCalls, totalPrompt, totalCacheHit)
	if got != want {
		t.Fatalf("multi-cycle drift: got %q, want %q\narchive=%s", got, want, snap.Archive)
	}
}
