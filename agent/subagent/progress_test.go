package subagent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools"
	"nekocode/tools/core"
	"nekocode/tools/taskbridge"
)

func TestCheckpointNeedsFreshReceipts(t *testing.T) {
	var p attemptProgress
	observe := func(x protocol.ExecutionReceipt) {
		p.observe([]core.ToolCallResult{{Evidence: protocol.ToolEvidence{Executions: []protocol.ExecutionReceipt{x}}}})
	}
	x := protocol.ExecutionReceipt{Status: "success", Tool: "read", ArgumentsHash: "path", OutputHash: "before"}
	observe(x)
	if !p.advance() {
		t.Fatal("new read stopped")
	}
	observe(x)
	if p.advance() {
		t.Fatal("repeat extended")
	}
	x.OutputHash = "after"
	x.Artifact.Incomplete = true
	observe(x)
	if p.advance() {
		t.Fatal("incomplete artifact counted as progress")
	}
	x.Artifact.Incomplete = false
	observe(x)
	if !p.advance() {
		t.Fatal("changed file did not count")
	}
	x.Status = "failed"
	observe(x)
	if p.advance() {
		t.Fatal("failed read extended")
	}
	x.Status = "success"
	x.Process.State = "running"
	observe(x)
	if !p.advance() {
		t.Fatal("pending process was dropped")
	}
	observe(x)
	if p.advance() {
		t.Fatal("unbounded wait")
	}
}

func TestWorkerRecoversMalformedBatchWithoutRepeatingEffects(t *testing.T) {
	done, _ := json.Marshal(handoffArgs())
	call := func(id, name, args string) types.StreamToken {
		return types.StreamToken{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: id, Name: name, Arguments: args}}
	}
	for _, tc := range []struct {
		name     string
		limit    int
		badFinal bool
	}{{"working", 4, false}, {"handoff", 1, true}} {
		t.Run(tc.name, func(t *testing.T) {
			tool := &countingTool{name: "inspect"}
			valid := []types.StreamToken{call("good", "inspect", "{}")}
			malformed := []types.StreamToken{call("bad", submitResultToolName, "[")}
			scripts := [][]types.StreamToken{valid, malformed, {call("end", submitResultToolName, string(done))}}
			if !tc.badFinal {
				malformed[0].ToolCallDelta.Index = 1
				scripts[0], scripts[1] = append([]types.StreamToken{call("never", "inspect", "{}")}, malformed...), valid
			}
			llm := &scriptedLLM{scripts: scripts}
			result, err := New(Config{LLM: llm, Tools: tools.New(tool)}).Run(t.Context(), RunConfig{Profile: Profile{Name: "worker", Tools: []string{"inspect"}, MaxSteps: tc.limit}, Prompt: "inspect"})
			if err != nil || result.Status != StatusCompleted || tool.calls != 1 || llm.calls != 3 {
				t.Fatalf("result=%+v err=%v executions=%d turns=%d", result, err, tool.calls, llm.calls)
			}
		})
	}
}

// Exercise the actual loop boundary, including a stalled attempt that must
// never regain ordinary tool access on the subsequent handoff turn.
func TestAdaptiveCheckpointBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		step, checkpoint, limit int
		fresh                   bool
		reason                  string
	}{
		{"initial", 0, 12, 60, false, ""},
		{"early", 11, 12, 60, false, ""},
		{"fresh", 12, 12, 60, true, ""},
		{"stalled", 12, 12, 60, false, "progress_checkpoint"},
		{"explicit", 12, 0, 12, true, "step_limit"},
		{"role ceiling", 20, 12, 20, true, "step_limit"},
		{"final interval", 60, 12, 60, true, "step_limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := RunConfig{StepCheckpoint: tc.checkpoint, Profile: Profile{MaxSteps: tc.limit}}
			r := engineRun{engine: New(Config{}), ctx: t.Context(), cfg: cfg, step: tc.step, state: &runState{}, ctxMgr: New(Config{}).newContextManager(cfg), phase: func(string) {}, log: func(string, ...any) {}}
			r.state.progress.fresh = tc.fresh
			r.prepareHandoff()
			if r.finalizationReason != tc.reason {
				t.Fatalf("reason=%q", r.finalizationReason)
			}
			if tc.reason == "" {
				return
			}
			r.step++
			r.prepareHandoff()
			if r.handoffPhase != handoffFinalizing || r.finalizationReason != tc.reason || !r.workerRequest(r.reportOptions()).HandoffOnly {
				t.Fatal("ordinary execution reopened after handoff")
			}
		})
	}
}

func TestProgressCheckpointDoesNotInjectReviewHints(t *testing.T) {
	for _, review := range []bool{true, false} {
		cfg := RunConfig{ReviewOnly: review, StepCheckpoint: 12, Profile: Profile{MaxSteps: 60}}
		r := engineRun{ctx: t.Context(), cfg: cfg, state: newRunState(), ctxMgr: New(Config{}).newContextManager(cfg)}
		for _, step := range []int{0, 11, 12, 24} {
			r.step = step
			r.state.progress.fresh = true
			r.prepareHandoff()
			if r.handoffPhase != handoffWorking {
				t.Fatal("checkpoint interrupted work")
			}
			if _, tail, _ := r.ctxMgr.TranscriptTail(); len(tail) > 0 {
				t.Fatalf("unexpected checkpoint messages: %+v", tail)
			}
		}
	}
}

func TestProgressCountsEntireCheckpointInterval(t *testing.T) {
	var p attemptProgress
	observe := func(key string) {
		p.observe([]core.ToolCallResult{{Evidence: protocol.ToolEvidence{Executions: []protocol.ExecutionReceipt{{
			Status: "success", Tool: "read", ArgumentsHash: key, OutputHash: "same",
		}}}}})
	}
	for _, key := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "a", "b", "c", "d"} {
		observe(key)
	}
	if !p.advance() {
		t.Fatal("four rechecks erased eight new reads in this interval")
	}
	for range 12 {
		observe("a")
	}
	if p.advance() {
		t.Fatal("a full interval of repeats extended the attempt")
	}
}

func TestProgressContinuesBeyondWindow(t *testing.T) {
	var p attemptProgress
	for i := 0; i < progressWindow*2+1; i++ {
		x := protocol.ExecutionReceipt{Status: "success", Tool: "read", ArgumentsHash: "path", OutputHash: strconv.Itoa(i)}
		results := []core.ToolCallResult{{Evidence: protocol.ToolEvidence{Executions: []protocol.ExecutionReceipt{x}}}}
		p.observe(results)
		if !p.advance() || p.seen.Len() > progressWindow {
			t.Fatalf("new result %d", i)
		}
		p.observe(results)
		if p.advance() {
			t.Fatalf("repeat counted at %d", i)
		}
	}
}

// Read only tool receipts from a local session. No prompts, arguments, output,
// paths or session IDs enter the report. This cannot predict the next turn.
func TestReplayProgressCheckpoints(t *testing.T) {
	dir := os.Getenv("NEKO_REPLAY_SESSION")
	if dir == "" {
		t.Skip("set NEKO_REPLAY_SESSION to replay an existing session")
	}
	entries, err := os.ReadDir(filepath.Join(dir, "subagents"))
	if err != nil {
		t.Fatal(err)
	}
	var total, limit, eligible, stalled, reached int
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, "subagents", entry.Name(), "transcript.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		var batch []core.ToolCallResult
		var p attemptProgress
		steps := 0
		total++
		stopped := false
		for _, line := range strings.Split(string(data), "\n") {
			if line == "" {
				continue
			}
			var row struct {
				Message struct {
					Role     string
					Content  string
					Evidence protocol.ToolEvidence `json:"tool_evidence"`
				}
			}
			if err := json.Unmarshal([]byte(line), &row); err != nil {
				t.Fatal(err)
			}
			m := row.Message
			if m.Role == "tool" {
				batch = append(batch, core.ToolCallResult{Evidence: m.Evidence})
				continue
			}
			if len(batch) > 0 {
				steps++
				p.observe(batch)
				batch = nil
				if steps%taskbridge.DefaultBackgroundSteps == 0 && !p.advance() && !stopped {
					stopped = true
					stalled++
				}
			}
			if m.Role == "user" && strings.HasPrefix(m.Content, "[Sub-agent stage handoff] Reason: step_limit.") {
				limit++
				if steps >= taskbridge.DefaultBackgroundSteps {
					reached++
				}
				if !stopped && steps < 5*taskbridge.DefaultBackgroundSteps {
					eligible++
				}
				break
			}
		}
	}
	t.Logf("tasks=%d old_step_handoffs=%d reached_checkpoint=%d within_adaptive_default=%d stalled=%d", total, limit, reached, eligible, stalled)
}
