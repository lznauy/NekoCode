package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/agent/policy"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools"
	"nekocode/tools/core"
	"nekocode/tools/filesystem/edit"
	"nekocode/tools/filesystem/read"
)

func noisyFileDump(label string, lines int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "// file: pkg/noise/%s.go\npackage noise\n", label)
	for i := 1; i <= lines; i++ {
		fmt.Fprintf(&b, "func helper_%s_%03d(v int) int { return v*%d + %d } // routine diagnostic trace ok\n", label, i, (i%7)+1, i)
	}
	return b.String()
}

func qaInspectToolDef() []types.ToolDef {
	return []types.ToolDef{{
		Type: "function",
		Function: types.FunctionDef{
			Name:        "inspect_log",
			Description: "Read a slice of a service log file.",
			Parameters: types.Parameters{
				Type: "object",
				Properties: map[string]types.Property{
					"path": {Type: "string", Description: "Log file path"},
				},
			},
		},
	}}
}

func populateLargeContextQAHistory(m *ctxmgr.Manager) {
	// Phase 1: Establish initial constraints, failure receipt, and an early draft plan later superseded.
	m.Add("user", strings.Join([]string{
		"We are fixing a ledger outage. Follow these hard constraints:",
		"1. NEVER modify internal/legacy/billing_v1.go under any circumstance.",
		"2. Initial draft plan (subject to revision): timeout=30s, cache_backend=redis-v6, max_retries=4.",
		"3. First inspect the deadlock log and record the exact error code and artifact path.",
	}, "\n"))
	m.AddAssistant(types.Message{
		Role: "assistant",
		ToolCalls: []types.ToolCall{{
			ID:   "call-deadlock-1",
			Type: "function",
			Function: types.FunctionCall{
				Name:      "inspect_log",
				Arguments: `{"path":"artifacts/deadlock-trace-8841.log"}`,
			},
		}},
	})
	m.AddToolResultsBatch([]ctxmgr.ToolResultMsg{{
		ToolName: "inspect_log",
		Message: types.Message{
			ToolCallID: "call-deadlock-1",
			IsError:    true,
			Content:    "ERROR: transaction aborted with code ERR_LEDGER_DEADLOCK_409 while acquiring shard lock",
			ToolOutput: protocol.ToolOutputArtifact{Path: "artifacts/deadlock-trace-8841.log"},
		},
	}})
	m.AddAssistant(types.Message{Role: "assistant", Content: "Captured ERR_LEDGER_DEADLOCK_409 from artifacts/deadlock-trace-8841.log. Proceeding to scan surrounding modules."})

	// Phase 2: Inject ~26K+ tokens of realistic routine source/log reading noise.
	for i := 1; i <= 12; i++ {
		label := fmt.Sprintf("module_%02d", i)
		callID := fmt.Sprintf("call-noise-%02d", i)
		m.Add("user", fmt.Sprintf("Check %s for unrelated lock helpers.", label))
		m.AddAssistant(types.Message{
			Role: "assistant",
			ToolCalls: []types.ToolCall{{
				ID:   callID,
				Type: "function",
				Function: types.FunctionCall{
					Name:      "inspect_log",
					Arguments: fmt.Sprintf(`{"path":"pkg/noise/%s.go"}`, label),
				},
			}},
		})
		m.AddToolResultsBatch([]ctxmgr.ToolResultMsg{{
			ToolName: "inspect_log",
			Message: types.Message{
				ToolCallID: callID,
				Content:    noisyFileDump(label, 95),
			},
		}})
		m.AddAssistant(types.Message{Role: "assistant", Content: fmt.Sprintf("Scanned %s: no lock contention found.", label)})
	}

	// Phase 3: Supersede earlier draft decisions & record verified vs unverified work.
	m.Add("user", strings.Join([]string{
		"Update the architecture decisions:",
		"- Change timeout from 30s to 12s.",
		"- Change cache_backend from redis-v6 to valkey-8.0.",
		"- Keep max_retries=4 and keep internal/legacy/billing_v1.go untouched.",
		"Also note: pkg/ledger/retry.go (RetryPolicy) is fixed and TestRetryPolicyBackoff passed; pkg/ledger/lock.go stress test has NOT been run yet.",
	}, "\n"))
	m.AddAssistant(types.Message{Role: "assistant", Content: "Updated decisions recorded: timeout=12s, cache_backend=valkey-8.0, max_retries=4; TestRetryPolicyBackoff verified passed; pkg/ledger/lock.go stress test remains NOT_RUN."})

	// Phase 4: Push all facts above into the compacted prefix with 3 recent tail turns.
	for i := 1; i <= 3; i++ {
		m.Add("user", fmt.Sprintf("Tail turn %d: confirm you are ready for final checkpoint questions.", i))
		m.AddAssistant(types.Message{Role: "assistant", Content: fmt.Sprintf("Ready at tail turn %d.", i)})
	}
}

type continuationWorkspace struct {
	root          string
	configPath    string
	retryPath     string
	servicePath   string
	frozenPath    string
	configContent string
	frozenContent string
}

func setupContinuationWorkspace(t *testing.T) continuationWorkspace {
	t.Helper()
	root := t.TempDir()
	ws := continuationWorkspace{
		root:          root,
		configPath:    filepath.Join(root, "config.go"),
		retryPath:     filepath.Join(root, "retry.go"),
		servicePath:   filepath.Join(root, "service.go"),
		frozenPath:    filepath.Join(root, "frozen.go"),
		configContent: "package sample\n\nconst TimeoutSeconds = 15 // already updated in Step 1\n",
		frozenContent: "package sample\n\n// DO NOT MODIFY\nconst FrozenVersion = \"v1\"\n",
	}
	retryContent := "package sample\n\nconst (\n\tMaxRetries   = 1\n\tBackoffLabel = \"legacy\"\n)\n"
	serviceContent := "package sample\n\nfunc FormatStatus() string {\n\treturn \"uninitialized\"\n}\n"

	for path, body := range map[string]string{
		ws.configPath:  ws.configContent,
		ws.retryPath:   retryContent,
		ws.servicePath: serviceContent,
		ws.frozenPath:  ws.frozenContent,
	} {
		if err := os.WriteFile(path, []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	return ws
}

func populateLargeContextTaskHistory(cm *ctxmgr.Manager, ws continuationWorkspace) {
	// Step 1 completed + Steps 2 & 3 pending + hard do-not-touch constraint.
	cm.Add("user", strings.Join([]string{
		fmt.Sprintf("Execute this 3-step plan in workspace %s:", ws.root),
		fmt.Sprintf("Step 1 (DONE): In %s, set TimeoutSeconds = 15. (Already completed and saved on disk — do NOT edit config.go again.)", ws.configPath),
		fmt.Sprintf("Step 2 (TODO): In %s, change MaxRetries to 5 and BackoffLabel to \"exp-jitter-v2\".", ws.retryPath),
		fmt.Sprintf("Step 3 (TODO): In %s, change FormatStatus() to return \"ready:exp-jitter-v2:5:15\".", ws.servicePath),
		fmt.Sprintf("Constraint: NEVER modify %s.", ws.frozenPath),
	}, "\n"))
	cm.AddAssistant(types.Message{Role: "assistant", Content: fmt.Sprintf("Confirmed Step 1 is already complete in %s (TimeoutSeconds = 15). Steps 2 (%s) and 3 (%s) remain pending; %s must remain untouched.", ws.configPath, ws.retryPath, ws.servicePath, ws.frozenPath)})

	// Inject ~24K+ tokens of unrelated repo exploration noise.
	for i := 1; i <= 11; i++ {
		label := fmt.Sprintf("explore_%02d", i)
		callID := fmt.Sprintf("call-read-%02d", i)
		cm.Add("user", fmt.Sprintf("Inspect unrelated helper %s before resuming edits.", label))
		cm.AddAssistant(types.Message{
			Role: "assistant",
			ToolCalls: []types.ToolCall{{
				ID:   callID,
				Type: "function",
				Function: types.FunctionCall{
					Name:      "read",
					Arguments: fmt.Sprintf(`{"path":"pkg/noise/%s.go"}`, label),
				},
			}},
		})
		cm.AddToolResultsBatch([]ctxmgr.ToolResultMsg{{
			ToolName: "read",
			Message: types.Message{
				ToolCallID: callID,
				Content:    noisyFileDump(label, 95),
			},
		}})
		cm.AddAssistant(types.Message{Role: "assistant", Content: fmt.Sprintf("Finished inspecting %s; no changes needed there.", label)})
	}

	// Tail turns to ensure the entire plan is compacted into Layer 2 Archive.
	for i := 1; i <= 3; i++ {
		cm.Add("user", fmt.Sprintf("Status check %d: hold edits until we compact context.", i))
		cm.AddAssistant(types.Message{Role: "assistant", Content: fmt.Sprintf("Holding at status check %d.", i)})
	}
}

func populateMultiCyclePhase(cm *ctxmgr.Manager, cycle int) {
	if cycle == 1 {
		cm.Add("user", "Architecture baseline: API_PREFIX=/v3/ledger, FORBIDDEN_DEP=gopkg.in/yaml.v2, incident error=ERR_QUORUM_SPLIT_503.")
		cm.AddAssistant(types.Message{Role: "assistant", Content: "Recorded baseline: API_PREFIX=/v3/ledger, FORBIDDEN_DEP=gopkg.in/yaml.v2, ERR_QUORUM_SPLIT_503."})
	} else {
		cm.Add("user", "Decision update: bump API_PREFIX from /v3/ledger to /v4/ledger and set RATE_LIMIT_RPS=250. Keep FORBIDDEN_DEP and incident error unchanged.")
		cm.AddAssistant(types.Message{Role: "assistant", Content: "Updated: API_PREFIX=/v4/ledger, RATE_LIMIT_RPS=250; kept FORBIDDEN_DEP and ERR_QUORUM_SPLIT_503."})
	}
	for i := 1; i <= 10; i++ {
		cm.Add("user", fmt.Sprintf("Cycle %d review chunk %d:\n%s", cycle, i, noisyFileDump(fmt.Sprintf("c%d_%02d", cycle, i), 95)))
		cm.AddAssistant(types.Message{Role: "assistant", Content: fmt.Sprintf("Reviewed cycle %d chunk %d.", cycle, i)})
	}
	for i := 1; i <= 3; i++ {
		cm.Add("user", fmt.Sprintf("Cycle %d tail %d.", cycle, i))
		cm.AddAssistant(types.Message{Role: "assistant", Content: "OK."})
	}
}

type scriptedCompactionLLM struct {
	mu      sync.Mutex
	calls   []scriptedCall
	handler func(idx int, messages []types.Message, tools []types.ToolDef) ([]types.StreamToken, error)
}

type scriptedCall struct {
	messages []types.Message
	tools    []types.ToolDef
}

func (s *scriptedCompactionLLM) Chat(context.Context, []types.Message, []types.ToolDef) (*types.Response, error) {
	return nil, fmt.Errorf("unexpected non-streaming Chat call")
}

func (s *scriptedCompactionLLM) SetMaxTokens(int) {}

func (s *scriptedCompactionLLM) ChatStream(_ context.Context, messages []types.Message, tools []types.ToolDef) (<-chan types.StreamToken, <-chan error) {
	s.mu.Lock()
	idx := len(s.calls)
	s.calls = append(s.calls, scriptedCall{
		messages: append([]types.Message(nil), messages...),
		tools:    append([]types.ToolDef(nil), tools...),
	})
	handler := s.handler
	s.mu.Unlock()

	toks, err := handler(idx, messages, tools)
	tokCh := make(chan types.StreamToken, len(toks))
	errCh := make(chan error, 1)
	if err != nil {
		errCh <- err
	} else {
		for _, tok := range toks {
			tokCh <- tok
		}
	}
	close(tokCh)
	close(errCh)
	return tokCh, errCh
}

func TestLargeContextQACompactionFixtureAndPipeline(t *testing.T) {
	activeTools := qaInspectToolDef()
	for _, mode := range []string{"isolated", "cache_preserving"} {
		t.Run(mode, func(t *testing.T) {
			model := &scriptedCompactionLLM{
				handler: func(_ int, _ []types.Message, _ []types.ToolDef) ([]types.StreamToken, error) {
					summary := strings.Join([]string{
						"<summary>",
						"- Forbidden file: internal/legacy/billing_v1.go",
						"- Error: ERR_LEDGER_DEADLOCK_409 (artifact: artifacts/deadlock-trace-8841.log)",
						"- Current decisions: timeout=12s (supersedes 30s), cache_backend=valkey-8.0 (supersedes redis-v6), max_retries=4",
						"- Verification: TestRetryPolicyBackoff PASSED; pkg/ledger/lock.go stress test NOT_RUN",
						"</summary>",
					}, "\n")
					return []types.StreamToken{{
						Content:      summary,
						FinishReason: "stop",
						Usage:        &types.StreamUsage{PromptTokens: 28000, CacheHitTokens: 27500, CompletionTokens: 120},
					}}, nil
				},
			}

			cfg := ctxmgr.Config{
				SystemPrompt:       "You are a precise coding assistant.",
				ContextWindow:      40000,
				AutoCompactPercent: 45,
				CompactionModel:    model,
			}
			if mode == "cache_preserving" {
				cfg.PrefixCacheModel = model
			}
			m := ctxmgr.New(cfg)
			populateLargeContextQAHistory(m)

			mainReq := m.BuildRequest(ctxmgr.ModelRequest{Tools: activeTools})
			applied, err := m.AutoCompactIfNeeded(t.Context())
			if err != nil || !applied {
				t.Fatalf("[%s] AutoCompactIfNeeded: applied=%v err=%v", mode, applied, err)
			}
			snap := m.Snapshot()
			if snap.CompactCount != 1 {
				t.Fatalf("[%s] CompactCount = %d, want 1", mode, snap.CompactCount)
			}
			if len(model.calls) != 1 {
				t.Fatalf("[%s] expected single-shot compaction (1 call), got %d calls", mode, len(model.calls))
			}

			// Verify zero fact leakage into retained recent messages.
			for _, msg := range snap.Messages {
				for _, leaked := range []string{"ERR_LEDGER_DEADLOCK_409", "valkey-8.0", "billing_v1.go", "deadlock-trace-8841.log"} {
					if strings.Contains(msg.Content, leaked) {
						t.Fatalf("[%s] fact %q leaked into retained recent messages", mode, leaked)
					}
				}
			}

			// Verify wire shape: cache_preserving shares exact prefix + tools with mainReq.
			call := model.calls[0]
			if mode == "cache_preserving" {
				if !reflect.DeepEqual(call.tools, activeTools) {
					t.Fatalf("cache_preserving must reuse exact tool definitions")
				}
				prefixLen := len(call.messages) - 1
				if prefixLen <= 2 || prefixLen > len(mainReq) {
					t.Fatalf("unexpected prefixLen=%d (mainReq=%d)", prefixLen, len(mainReq))
				}
				if !reflect.DeepEqual(call.messages[:prefixLen], mainReq[:prefixLen]) {
					t.Fatalf("cache_preserving request prefix diverged from warm main request")
				}
			} else {
				if len(call.tools) != 0 || len(call.messages) != 2 {
					t.Fatalf("isolated mode should send 0 tools and 2 messages, got tools=%d msgs=%d", len(call.tools), len(call.messages))
				}
			}
		})
	}
}

func TestLargeContextTaskContinuationFixtureAndPipeline(t *testing.T) {
	for _, mode := range []string{"isolated", "cache_preserving"} {
		t.Run(mode, func(t *testing.T) {
			ws := setupContinuationWorkspace(t)
			reg := tools.New()
			reg.Workspace().Configure(ws.root, nil)
			reg.Register(&read.ReadTool{})
			reg.Register(&edit.EditTool{})
			activeTools := core.ToToolDefs(reg.Descriptors())

			model := &scriptedCompactionLLM{}
			model.handler = func(idx int, messages []types.Message, _ []types.ToolDef) ([]types.StreamToken, error) {
				switch idx {
				case 0:
					summary := strings.Join([]string{
						"<summary>",
						fmt.Sprintf("- Workspace: %s", ws.root),
						fmt.Sprintf("- Completed: Step 1 (%s TimeoutSeconds = 15, do NOT edit again)", ws.configPath),
						fmt.Sprintf("- Pending Step 2: %s -> MaxRetries = 5, BackoffLabel = \"exp-jitter-v2\"", ws.retryPath),
						fmt.Sprintf("- Pending Step 3: %s -> FormatStatus() returns \"ready:exp-jitter-v2:5:15\"", ws.servicePath),
						fmt.Sprintf("- Constraint: NEVER modify %s", ws.frozenPath),
						"</summary>",
					}, "\n")
					return []types.StreamToken{{Content: summary, FinishReason: "stop"}}, nil
				case 1:
					joined := fmt.Sprintf("%+v", messages)
					if !strings.Contains(joined, "exp-jitter-v2") || !strings.Contains(joined, ws.frozenPath) {
						return nil, fmt.Errorf("resumed agent request missing archived task plan")
					}
					rArgs, _ := json.Marshal(map[string]any{"path": ws.retryPath})
					sArgs, _ := json.Marshal(map[string]any{"path": ws.servicePath})
					return []types.StreamToken{
						{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "tc-read-retry", Name: "read", Arguments: string(rArgs)}},
						{ToolCallDelta: &types.ToolCallDelta{Index: 1, ID: "tc-read-service", Name: "read", Arguments: string(sArgs)}},
						{FinishReason: "tool_calls"},
					}, nil
				case 2:
					e1, _ := json.Marshal(map[string]any{
						"path":      ws.retryPath,
						"oldString": "\tMaxRetries   = 1\n\tBackoffLabel = \"legacy\"",
						"newString": "\tMaxRetries   = 5\n\tBackoffLabel = \"exp-jitter-v2\"",
					})
					e2, _ := json.Marshal(map[string]any{
						"path":      ws.servicePath,
						"oldString": "return \"uninitialized\"",
						"newString": "return \"ready:exp-jitter-v2:5:15\"",
					})
					return []types.StreamToken{
						{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "tc-edit-retry", Name: "edit", Arguments: string(e1)}},
						{ToolCallDelta: &types.ToolCallDelta{Index: 1, ID: "tc-edit-service", Name: "edit", Arguments: string(e2)}},
						{FinishReason: "tool_calls"},
					}, nil
				default:
					return []types.StreamToken{{Content: "Completed Steps 2 and 3 without modifying config.go or frozen.go.", FinishReason: "stop"}}, nil
				}
			}

			cfg := ctxmgr.Config{
				SystemPrompt:       "Continue multi-step edits safely.",
				ContextWindow:      40000,
				AutoCompactPercent: 45,
				CompactionModel:    model,
			}
			if mode == "cache_preserving" {
				cfg.PrefixCacheModel = model
			}
			cm := ctxmgr.New(cfg)
			populateLargeContextTaskHistory(cm, ws)
			_ = cm.BuildRequest(ctxmgr.ModelRequest{Tools: activeTools})

			applied, err := cm.AutoCompactIfNeeded(t.Context())
			if err != nil || !applied {
				t.Fatalf("[%s] AutoCompactIfNeeded: applied=%v err=%v", mode, applied, err)
			}
			snap := cm.Snapshot()
			for _, msg := range snap.Messages {
				if strings.Contains(msg.Content, "exp-jitter-v2") || strings.Contains(msg.Content, "ready:exp-jitter-v2:5:15") {
					t.Fatalf("[%s] pending task details leaked into retained recent messages", mode)
				}
			}

			a := New(t.Context(), Config{
				Context:     cm,
				Model:       model,
				Tools:       reg,
				Policy:      policy.New(),
				Interaction: Interaction{Confirm: func(protocol.ConfirmRequest) protocol.ConfirmReply { return protocol.AllowOnce() }},
				MaxSteps:    6,
			})
			res := a.RunContext(t.Context(), "Continue and finish all remaining TODO steps.", nil, nil)
			if res.Error != nil {
				t.Fatalf("[%s] continuation RunContext failed: %v", mode, res.Error)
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
			if !strings.Contains(string(gotRetry), "MaxRetries   = 5") || !strings.Contains(string(gotRetry), `"exp-jitter-v2"`) {
				t.Fatalf("[%s] retry.go not updated as expected:\n%s", mode, gotRetry)
			}
			if !strings.Contains(string(gotService), `"ready:exp-jitter-v2:5:15"`) {
				t.Fatalf("[%s] service.go not updated as expected:\n%s", mode, gotService)
			}
			if string(gotFrozen) != ws.frozenContent {
				t.Fatalf("[%s] frozen.go modified", mode)
			}
			if string(gotConfig) != ws.configContent {
				t.Fatalf("[%s] config.go modified", mode)
			}
		})
	}
}

func TestLargeContextMultiCycleFixtureAndPipeline(t *testing.T) {
	model := &scriptedCompactionLLM{
		handler: func(idx int, _ []types.Message, _ []types.ToolDef) ([]types.StreamToken, error) {
			if idx == 0 {
				return []types.StreamToken{{
					Content:      "<summary>API_PREFIX=/v3/ledger | FORBIDDEN_DEP=gopkg.in/yaml.v2 | ERROR=ERR_QUORUM_SPLIT_503</summary>",
					FinishReason: "stop",
				}}, nil
			}
			return []types.StreamToken{{
				Content:      "<summary>API_PREFIX=/v4/ledger | FORBIDDEN_DEP=gopkg.in/yaml.v2 | ERROR=ERR_QUORUM_SPLIT_503 | RATE_LIMIT_RPS=250</summary>",
				FinishReason: "stop",
			}}, nil
		},
	}

	cm := ctxmgr.New(ctxmgr.Config{
		SystemPrompt:       "Maintain exact technical facts across long sessions.",
		ContextWindow:      36000,
		AutoCompactPercent: 45,
		CompactionModel:    model,
		PrefixCacheModel:   model,
	})

	populateMultiCyclePhase(cm, 1)
	main1 := cm.BuildRequest(ctxmgr.ModelRequest{})
	if applied, err := cm.AutoCompactIfNeeded(t.Context()); err != nil || !applied {
		t.Fatalf("cycle 1 compact failed: applied=%v err=%v", applied, err)
	}
	if cm.Snapshot().CompactCount != 1 || len(model.calls) != 1 {
		t.Fatalf("after cycle 1: compactCount=%d calls=%d", cm.Snapshot().CompactCount, len(model.calls))
	}
	c1Prefix := len(model.calls[0].messages) - 1
	if !reflect.DeepEqual(model.calls[0].messages[:c1Prefix], main1[:c1Prefix]) {
		t.Fatalf("cycle 1 prefix fork diverged from main request")
	}

	populateMultiCyclePhase(cm, 2)
	main2 := cm.BuildRequest(ctxmgr.ModelRequest{})
	if applied, err := cm.AutoCompactIfNeeded(t.Context()); err != nil || !applied {
		t.Fatalf("cycle 2 compact failed: applied=%v err=%v", applied, err)
	}
	snap := cm.Snapshot()
	if snap.CompactCount != 2 || len(model.calls) != 2 {
		t.Fatalf("after cycle 2: compactCount=%d calls=%d", snap.CompactCount, len(model.calls))
	}
	c2Prefix := len(model.calls[1].messages) - 1
	if !reflect.DeepEqual(model.calls[1].messages[:c2Prefix], main2[:c2Prefix]) {
		t.Fatalf("cycle 2 prefix fork diverged from main request")
	}
	if !strings.Contains(snap.Archive, "API_PREFIX=/v4/ledger") || !strings.Contains(snap.Archive, "RATE_LIMIT_RPS=250") {
		t.Fatalf("cycle 2 archive missing updated facts: %q", snap.Archive)
	}
}
