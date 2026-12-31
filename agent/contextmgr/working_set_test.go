package contextmgr

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"nekocode/provider/types"
	"nekocode/tools/core"
)

func appendWorkingSetBatch(t testing.TB, m *Manager, store *core.OutputStore, id, name string, isError bool) {
	t.Helper()
	output, err := store.BoundOutput(core.ToolOutput{Text: strings.Repeat(id+" evidence\n", 8000)}, core.MaxOutputBytes)
	if err != nil {
		t.Fatal(err)
	}
	m.AddAssistant(types.Message{Role: "assistant", ToolCalls: []types.ToolCall{{ID: id, Function: types.FunctionCall{Name: name, Arguments: `{}`}}}})
	m.AddToolResultsBatch([]ToolResultMsg{{ToolName: name, Message: types.Message{ToolCallID: id, Content: output.Text, ToolOutput: output.Artifact, IsError: isError, ReadID: "read-" + id}}})
}

func TestWorkingSetCheckpointShrinksOldArtifactsPreservingTraceAndRecentPairs(t *testing.T) {
	store := core.NewOutputStore(t.TempDir())
	m := New(Config{ContextWindow: 1_000_000})
	m.SetOutputStore(store)
	m.Add("user", "review code")
	for i := 0; i < 12; i++ {
		appendWorkingSetBatch(t, m, store, fmt.Sprint(i), "read", false)
	}
	m.ConfigureModel(ModelContext{Window: 60000, AutoCompactPercent: 80})
	before := m.Snapshot()
	request := ModelRequest{OutputTokens: 1000}
	projected, err := m.PrepareRequest(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	after := m.Snapshot()
	oldBytes, newBytes := 0, 0
	changed := 0
	for i, msg := range before.Messages {
		oldBytes += len(msg.Content)
		newBytes += len(after.Messages[i].Content)
		if msg.Content != after.Messages[i].Content {
			changed++
			if after.Messages[i].ReadID != "" {
				t.Fatal("shortened source preview retained edit authorization")
			}
			if msg.ToolOutput != after.Messages[i].ToolOutput {
				t.Fatal("artifact identity changed")
			}
			if _, err := os.ReadFile(after.Messages[i].ToolOutput.Path); err != nil {
				t.Fatal(err)
			}
		}
	}
	if changed == 0 || newBytes >= oldBytes {
		t.Fatalf("working context did not shrink: %d -> %d", oldBytes, newBytes)
	}
	if !reflect.DeepEqual(before.Transcript, after.Transcript) {
		t.Fatal("working-set checkpoint changed transcript")
	}
	// Each retained batch contains the call and matching result, unchanged.
	recent := workingSetRecentBatches * 2
	if !reflect.DeepEqual(before.Messages[len(before.Messages)-recent:], after.Messages[len(after.Messages)-recent:]) {
		t.Fatal("recent working context changed")
	}
	again, err := m.PrepareRequest(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(projected, again) {
		t.Fatal("unchanged request rewrote cached history again")
	}
	t.Logf("active message bytes: %d -> %d; archived results remain readable", oldBytes, newBytes)
}

func TestWorkingSetDoesNotShrinkErrorsOrUnrecoverableResults(t *testing.T) {
	store := core.NewOutputStore(t.TempDir())
	m := New(Config{ContextWindow: 1_000_000})
	m.SetOutputStore(store)
	appendWorkingSetBatch(t, m, store, "failure", "grep", true)
	appendWorkingSetBatch(t, m, store, "shell-err", "shell", true)
	foreign := core.NewOutputStore(t.TempDir())
	appendWorkingSetBatch(t, m, foreign, "foreign", "read", false)
	appendWorkingSetBatch(t, m, store, "missing", "read", false)
	appendWorkingSetBatch(t, m, store, "batch", "task_batch", false)
	for i := 0; i < 12; i++ {
		appendWorkingSetBatch(t, m, store, fmt.Sprint(i), "grep", false)
	}
	before := m.Snapshot()
	if err := os.Remove(before.Messages[7].ToolOutput.Path); err != nil {
		t.Fatal(err)
	}
	m.checkpointWorkingSet(10000)
	after := m.Snapshot()
	for _, i := range []int{1, 3, 5, 7, 9} {
		if before.Messages[i].Content != after.Messages[i].Content {
			t.Fatalf("protected result %d shrank", i)
		}
	}
	if reflect.DeepEqual(before.Messages, after.Messages) {
		t.Fatal("fixture did not trigger checkpoint")
	}
}

func TestWorkingSetShrinksOldArchivedShellLogsPreservingRecentAndErrors(t *testing.T) {
	store := core.NewOutputStore(t.TempDir())
	m := New(Config{ContextWindow: 1_000_000})
	m.SetOutputStore(store)
	appendWorkingSetBatch(t, m, store, "old-shell-ok", "shell", false)
	appendWorkingSetBatch(t, m, store, "old-shell-err", "shell", true)
	for i := 0; i < workingSetRecentBatches; i++ {
		appendWorkingSetBatch(t, m, store, fmt.Sprintf("recent-shell-%d", i), "shell", false)
	}
	before := m.Snapshot()
	if !m.checkpointWorkingSet(1000) {
		t.Fatal("expected old archived shell output to shrink")
	}
	after := m.Snapshot()
	if len(after.Messages[1].Content) >= len(before.Messages[1].Content) {
		t.Fatalf("old non-error shell result did not shrink: %d -> %d", len(before.Messages[1].Content), len(after.Messages[1].Content))
	}
	if after.Messages[3].Content != before.Messages[3].Content {
		t.Fatal("error shell result must not be shrunk")
	}
	recent := workingSetRecentBatches * 2
	if !reflect.DeepEqual(before.Messages[len(before.Messages)-recent:], after.Messages[len(after.Messages)-recent:]) {
		t.Fatal("recent shell batches must not be shrunk")
	}
}

func TestWorkingSetArchivesAndShrinksMediumUnarchivedShellLogsWithoutLeaks(t *testing.T) {
	storeDir := t.TempDir()
	store := core.NewOutputStore(storeDir)
	m := New(Config{ContextWindow: 1_000_000})
	m.SetOutputStore(store)
	// Typical 8KB shell output (< MaxOutputBytes 16KB) has no artifact path at delivery time.
	mediumLog := strings.Repeat("go test pass line\n", 450)
	m.AddAssistant(types.Message{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "sh-med", Function: types.FunctionCall{Name: "shell", Arguments: `{}`}}}})
	m.AddToolResultsBatch([]ToolResultMsg{{ToolName: "shell", Message: types.Message{ToolCallID: "sh-med", Content: mediumLog}}})
	for i := 0; i < workingSetRecentBatches; i++ {
		appendWorkingSetBatch(t, m, store, fmt.Sprintf("recent-%d", i), "shell", false)
	}

	// Aborted requireFull check must not leave any new orphan file on disk.
	entriesBefore, err := os.ReadDir(storeDir)
	if err != nil {
		t.Fatal(err)
	}
	if m.checkpointWorkingSetIfSufficient(1_000_000) {
		t.Fatal("expected huge deficit to abort requireFull checkpoint")
	}
	entriesAfterAbort, err := os.ReadDir(storeDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entriesAfterAbort) != len(entriesBefore) {
		t.Fatalf("aborted checkpoint leaked artifact file: %d -> %d", len(entriesBefore), len(entriesAfterAbort))
	}

	// Actual checkpoint persists the full 8KB log to disk and shrinks active context to 1KB preview.
	if !m.checkpointWorkingSet(500) {
		t.Fatal("expected medium unarchived shell log to shrink")
	}
	after := m.Snapshot()
	shrunk := after.Messages[1]
	if len(shrunk.Content) >= len(mediumLog) || shrunk.ToolOutput.Path == "" {
		t.Fatalf("expected archived preview, got len=%d path=%q", len(shrunk.Content), shrunk.ToolOutput.Path)
	}
	raw, err := os.ReadFile(shrunk.ToolOutput.Path)
	if err != nil || string(raw) != mediumLog {
		t.Fatalf("persisted artifact mismatch: err=%v len=%d", err, len(raw))
	}
}

func TestWorkingSetKeepsIncompleteParallelBatchesAndUnarchivedResults(t *testing.T) {
	store := core.NewOutputStore(t.TempDir())
	m := New(Config{ContextWindow: 1_000_000})
	m.SetOutputStore(store)
	output, err := store.BoundOutput(core.ToolOutput{Text: strings.Repeat("code\n", 8000)}, core.MaxOutputBytes)
	if err != nil {
		t.Fatal(err)
	}
	m.AddAssistant(types.Message{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "a", Function: types.FunctionCall{Name: "read"}}, {ID: "b", Function: types.FunctionCall{Name: "read"}}}})
	m.AddToolResultsBatch([]ToolResultMsg{{ToolName: "read", Message: types.Message{ToolCallID: "a", Content: output.Text, ToolOutput: output.Artifact}}})
	m.AddAssistant(types.Message{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "plain", Function: types.FunctionCall{Name: "read"}}}})
	m.AddToolResultsBatch([]ToolResultMsg{{ToolName: "read", Message: types.Message{ToolCallID: "plain", Content: strings.Repeat("plain\n", 1000)}}})
	for i := 0; i < 12; i++ {
		appendWorkingSetBatch(t, m, store, fmt.Sprint(i), "read", false)
	}
	before := m.Snapshot()
	m.checkpointWorkingSet(10000)
	after := m.Snapshot()
	for _, i := range []int{1, 3} {
		if !reflect.DeepEqual(before.Messages[i], after.Messages[i]) {
			t.Fatal("incomplete or unrecoverable batch changed")
		}
	}
	// Saved reduced context can be restored, while the complete trace survives.
	reloaded := New(Config{})
	reloaded.SetOutputStore(store)
	reloaded.Restore(after)
	if !reflect.DeepEqual(reloaded.Snapshot().Transcript, after.Transcript) {
		t.Fatal("reload lost original trace")
	}
}

func TestWorkingSetDoesNotRewriteWarmHistoryWithoutPressure(t *testing.T) {
	store := core.NewOutputStore(t.TempDir())
	m := New(Config{ContextWindow: 1_000_000})
	m.SetOutputStore(store)
	for i := 0; i < 12; i++ {
		appendWorkingSetBatch(t, m, store, fmt.Sprint(i), "read", false)
	}
	before := m.Snapshot()
	if _, err := m.PrepareRequest(context.Background(), ModelRequest{OutputTokens: 1000}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before.Messages, m.Snapshot().Messages) {
		t.Fatal("working-set optimization broke a warm prefix without pressure")
	}
}

func TestArtifactCheckpointCanAvoidSummaryModelCall(t *testing.T) {
	store := core.NewOutputStore(t.TempDir())
	m := New(Config{ContextWindow: 1_000_000})
	m.SetOutputStore(store)
	for i := 0; i < 12; i++ {
		m.Add("user", fmt.Sprintf("inspect part %d", i))
		appendWorkingSetBatch(t, m, store, fmt.Sprint(i), "read", false)
	}
	m.ConfigureModel(ModelContext{Window: 60000, AutoCompactPercent: 80})
	summaries := 0
	m.state.compressor.Summarizer = func([]types.Message, string) (string, error) {
		summaries++
		return "", fmt.Errorf("unexpected summary inference")
	}
	changed, err := m.AutoCompactIfNeeded(context.Background())
	if err != nil || !changed || summaries != 0 {
		t.Fatalf("artifact checkpoint did not avoid inference: changed=%v summaries=%d err=%v", changed, summaries, err)
	}
	if m.Snapshot().Archive != "" || m.Snapshot().CompactCount != 0 {
		t.Fatal("deterministic working-set change was mislabeled as model compaction")
	}
}

func TestWorkingSetPreservesProviderCalibrationAndUsage(t *testing.T) {
	store := core.NewOutputStore(t.TempDir())
	m := New(Config{ContextWindow: 1_000_000})
	m.SetOutputStore(store)
	for i := 0; i < 12; i++ {
		appendWorkingSetBatch(t, m, store, fmt.Sprint(i), "read", false)
	}
	// Provider framing/tokenization can cost more than the local estimator.
	// Narrowing visible results must not erase that known positive correction.
	const correction = 20000
	m.state.tracker.RecordPrompt(m.totalTokenEstimate() + correction)
	m.state.tracker.RecordCache(1234, 567)
	if !m.checkpointWorkingSet(10000) {
		t.Fatal("fixture did not shrink")
	}
	if got := m.state.tracker.PromptEstimate() - m.totalTokenEstimate(); got != correction {
		t.Fatalf("provider calibration lost: correction=%d, want %d", got, correction)
	}
	if hit, miss := m.state.tracker.CacheStats(); hit != 1234 || miss != 567 {
		t.Fatalf("usage changed: hit=%d miss=%d", hit, miss)
	}
}

func TestWorkingSetReusedCallIDsAvoidUnnecessarySummary(t *testing.T) {
	store := core.NewOutputStore(t.TempDir())
	m := New(Config{ContextWindow: 1_000_000})
	m.SetOutputStore(store)
	for i := 0; i < 12; i++ {
		m.Add("user", fmt.Sprintf("inspect part %d", i))
		appendWorkingSetBatch(t, m, store, "read-1", "read", false)
	}
	before := m.Snapshot()
	m.ConfigureModel(ModelContext{Window: 60000, AutoCompactPercent: 80})
	summaries := 0
	m.state.compressor.Summarizer = func([]types.Message, string) (string, error) {
		summaries++
		return "", fmt.Errorf("unexpected summary inference")
	}
	changed, err := m.AutoCompactIfNeeded(t.Context())
	if err != nil || !changed || summaries != 0 {
		t.Fatalf("settled batches with reused IDs: changed=%v summaries=%d err=%v", changed, summaries, err)
	}
	after := m.Snapshot()
	if reflect.DeepEqual(before.Messages, after.Messages) || !reflect.DeepEqual(before.Transcript, after.Transcript) {
		t.Fatal("expected shorter working context and a complete original transcript")
	}
	for i := len(after.Messages) - 3*workingSetRecentBatches; i < len(after.Messages); i++ {
		if !reflect.DeepEqual(before.Messages[i], after.Messages[i]) {
			t.Fatalf("recent record %d changed", i)
		}
	}
}

func TestWorkingSetDoesNotPairResultsAcrossTurns(t *testing.T) {
	store := core.NewOutputStore(t.TempDir())
	m := New(Config{ContextWindow: 1_000_000})
	m.SetOutputStore(store)
	output, err := store.BoundOutput(core.ToolOutput{Text: strings.Repeat("old evidence\n", 8000)}, core.MaxOutputBytes)
	if err != nil {
		t.Fatal(err)
	}
	m.AddAssistant(types.Message{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "orphan", Function: types.FunctionCall{Name: "read", Arguments: "{}"}}}})
	m.Add("user", "continue in a new exchange")
	m.AddToolResultsBatch([]ToolResultMsg{{ToolName: "read", Message: types.Message{ToolCallID: "orphan", Content: output.Text, ToolOutput: output.Artifact}}})
	for i := 0; i < 12; i++ {
		appendWorkingSetBatch(t, m, store, fmt.Sprint(i), "read", false)
	}
	before := m.Snapshot()
	if !m.checkpointWorkingSet(10000) {
		t.Fatal("fixture did not reach checkpoint")
	}
	if !reflect.DeepEqual(before.Messages[2], m.Snapshot().Messages[2]) {
		t.Fatal("unpaired old result was treated as a settled read")
	}
}

func TestSmallDeficitBatchShrinksAllEligiblePreviewsToPreventCacheThrashing(t *testing.T) {
	store := core.NewOutputStore(t.TempDir())
	m := New(Config{ContextWindow: 1_000_000})
	m.SetOutputStore(store)
	for i := 0; i < workingSetRecentBatches+2; i++ {
		appendWorkingSetBatch(t, m, store, fmt.Sprint(i), "read", false)
	}
	before := m.Snapshot()
	if m.checkpointWorkingSet(0) {
		t.Fatal("changed a warm prefix without pressure")
	}
	// A small deficit still shrinks all eligible old previews in one batch so
	// subsequent turns stay append-only instead of busting prefix cache every turn.
	m.ConfigureModel(ModelContext{Window: (m.estimatedTokens() - 100) * 100 / 80, AutoCompactPercent: 80})
	m.state.compressor.Summarizer = func([]types.Message, string) (string, error) {
		t.Fatal("recoverable previews should suffice")
		return "", nil
	}
	if changed, err := m.AutoCompactIfNeeded(t.Context()); !changed || err != nil {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	after := m.Snapshot()
	if len(after.Messages[1].Content) >= len(before.Messages[1].Content) ||
		len(after.Messages[3].Content) >= len(before.Messages[3].Content) ||
		!reflect.DeepEqual(after.Messages[4:], before.Messages[4:]) ||
		!reflect.DeepEqual(after.Transcript, before.Transcript) {
		t.Fatal("expected all eligible old previews to shrink in one batch while preserving recent batches and transcript")
	}
}

func TestUnansweredToolRequestTracksSettledBatches(t *testing.T) {
	call := func(id string) types.ToolCall {
		return types.ToolCall{ID: id, Function: types.FunctionCall{Name: "read"}}
	}
	history := []types.Message{
		{Role: "user", Source: "user", Content: "original"},
		{Role: "assistant", ToolCalls: []types.ToolCall{call("a"), call("b")}},
		{Role: "tool", ToolCallID: "b", Content: "second"},
		{Role: "tool", ToolCallID: "a", Content: "first"},
		{Role: "assistant", ToolCalls: []types.ToolCall{call("a")}},
		{Role: "tool", ToolCallID: "a", Content: "failed", IsError: true},
	}
	for i := range history {
		history[i].Actor.RunID = "old"
	}
	if request, ok := UnansweredToolRequest(history); !ok || request != "original" {
		t.Fatal(request, ok)
	}
	for _, change := range []func([]types.Message){
		func(h []types.Message) { h[2].ToolCallID = "a" },
		func(h []types.Message) { h[1].ToolCalls = []types.ToolCall{call("a"), call("a")} },
		func(h []types.Message) { h[2].Actor.Revision = "different" },
		func(h []types.Message) { h[3].DeferredContent = "hidden" },
		func(h []types.Message) { h[0].Source = types.MessageSourceRuntimeEvent },
		func(h []types.Message) { h[4].ToolCalls = nil },
	} {
		clone := types.CloneMessages(history)
		change(clone)
		if _, ok := UnansweredToolRequest(clone); ok {
			t.Fatal("accepted broken batch")
		}
	}
}

func TestWorkingSetCoversRequestDeficitBeforeSummary(t *testing.T) {
	for _, handoff := range []bool{false, true} {
		t.Run(fmt.Sprintf("handoff=%t", handoff), func(t *testing.T) {
			store := core.NewOutputStore(t.TempDir())
			summaries := 0
			m := New(Config{ContextWindow: 60000, Summarizer: func([]types.Message, string) (string, error) {
				summaries++
				return "", fmt.Errorf("unnecessary summary")
			}})
			m.SetOutputStore(store)
			m.Add("user", "review code")
			for i := 0; i < workingSetRecentBatches+5; i++ {
				appendWorkingSetBatch(t, m, store, fmt.Sprint(i), "read", false)
			}
			before := m.Snapshot()
			req := ModelRequest{OutputTokens: 1000, HandoffOnly: handoff}
			_, _, estimate, pressure, err := m.budgetedProjection(req, nil)
			if err != nil || pressure != 0 {
				t.Fatalf("fixture: pressure=%d err=%v", pressure, err)
			}
			// Fixed request costs leave a deficit larger than one old preview,
			// even though history alone is below the auto-compaction threshold.
			req.OutputTokens += estimate.Remaining() + 8000
			messages, err := m.PrepareRequest(t.Context(), req)
			if err != nil || len(messages) == 0 || summaries != 0 {
				t.Fatalf("summary calls=%d err=%v", summaries, err)
			}
			after := m.Snapshot()
			if !reflect.DeepEqual(before.Transcript, after.Transcript) || len(before.Messages) != len(after.Messages) {
				t.Fatal("lost original history")
			}
			shortened := 0
			for i, msg := range after.Messages {
				if msg.Content != before.Messages[i].Content {
					shortened++
				}
			}
			if shortened != 5 {
				t.Fatalf("expected all 5 eligible previews to shrink in one batch, got %d", shortened)
			}
		})
	}
}

func BenchmarkWarmAutoCompaction(b *testing.B) {
	m := New(Config{ContextWindow: 1_000_000})
	for range 256 {
		m.Add("user", "inspect the previous change")
		m.AddAssistant(types.Message{Content: "checked"})
	}
	b.ReportAllocs()
	for b.Loop() {
		if changed, err := m.AutoCompactIfNeeded(b.Context()); changed || err != nil {
			b.Fatalf("changed=%t err=%v", changed, err)
		}
	}
}

func BenchmarkWorkingSetCheckpoint(b *testing.B) {
	for _, name := range []string{"shell", "read"} {
		b.Run(name, func(b *testing.B) {
			store := core.NewOutputStore(b.TempDir())
			m := New(Config{ContextWindow: 1_000_000})
			m.SetOutputStore(store)
			for i := range 24 {
				appendWorkingSetBatch(b, m, store, fmt.Sprint(i), name, false)
			}
			first := m.state.ctx.Messages[1]
			estimate := m.totalTokenEstimate() + 1000
			b.ReportAllocs()
			for b.Loop() {
				m.state.ctx.Messages[1] = first
				m.state.tracker.RecordPrompt(estimate)
				if m.checkpointWorkingSet(1) != (name == "read") {
					b.Fatal("unexpected preview replacement")
				}
			}
		})
	}
}

func TestWorkingSetCalibrationAfterMultiplePreviews(t *testing.T) {
	for _, offset := range []int{-5000, 0, 5000} {
		t.Run(fmt.Sprint(offset), func(t *testing.T) {
			store := core.NewOutputStore(t.TempDir())
			m := New(Config{ContextWindow: 1_000_000})
			m.SetOutputStore(store)
			for i := range workingSetRecentBatches + 3 {
				appendWorkingSetBatch(t, m, store, fmt.Sprintf("索引%d", i), "read", false)
			}
			m.state.tracker.RecordPrompt(m.totalTokenEstimate() + offset)
			m.Add("user", "follow-up")
			before := m.totalTokenEstimate()
			calibration := max(0, m.state.tracker.PromptEstimate()-before)
			if !m.checkpointWorkingSet(1_000_000) {
				t.Fatal("no eligible previews")
			}
			after := m.totalTokenEstimate()
			if after >= before || m.state.tracker.PromptEstimate() != after+calibration {
				t.Fatalf("before=%d after=%d calibration=%d tracker=%d", before, after, calibration, m.state.tracker.PromptEstimate())
			}
			state := m.state.tracker.Snapshot()
			if m.checkpointWorkingSet(1_000_000) || m.state.tracker.Snapshot() != state {
				t.Fatal("second checkpoint changed calibration")
			}
		})
	}
}

func TestWarmCompactionStillChecksDeferredResults(t *testing.T) {
	m := New(Config{ContextWindow: 1_000_000})
	m.Add("user", "small request")
	if snap, err := m.compactionInput(false); err != nil || snap != nil {
		t.Fatal("warm history copied", err)
	}
	m.Add("tool", core.DeferredOutput, core.DeferredOutputSource)
	if changed, err := m.AutoCompactIfNeeded(t.Context()); changed || err == nil || !strings.Contains(err.Error(), core.DeferredOutput) {
		t.Fatalf("changed=%t error=%v", changed, err)
	}
	if snap, err := m.compactionInput(true); err != nil || snap == nil || len(snap.history) != 2 {
		t.Fatal("manual recovery lost history", err)
	}
}

func TestWorkingSetHysteresisPreservesWarmPrefixOnTinySavings(t *testing.T) {
	store := core.NewOutputStore(t.TempDir())
	fork := &cacheForkTestClient{replies: []types.StreamToken{{Content: "<summary>clean archive</summary>"}}}
	m := New(Config{ContextWindow: 1_000_000, PrefixCacheModel: fork})
	m.SetOutputStore(store)
	// Build a large window context (~805K tokens on 1M window) with only ONE
	// eligible old read (~3K tokens savable). Busting an 800K warm prefix to
	// save 3K tokens would immediately hit compaction on the next turn.
	appendWorkingSetBatch(t, m, store, "tiny-old", "read", false)
	m.Add("user", strings.Repeat("steady conversation history ", 110_000))
	for i := range workingSetRecentBatches {
		appendWorkingSetBatch(t, m, store, fmt.Sprintf("recent-%d", i), "read", false)
	}
	m.ConfigureModel(ModelContext{Window: 1_000_000, AutoCompactPercent: 80, PrefixCacheModel: fork})

	before := m.Snapshot()
	if m.checkpointWorkingSetIfSufficient(500) {
		t.Fatal("expected hysteresis to skip tiny 3K shrink on 1M window when prefix-cache summary is available")
	}
	if !reflect.DeepEqual(before.Messages, m.Snapshot().Messages) {
		t.Fatal("aborted hysteresis check mutated history")
	}
}

func TestWorkingSetPreventsPrefixCacheThrashingReplay(t *testing.T) {
	// Replay of the real-session cache-thrashing pattern: history accumulates
	// many large retrieval results until crossing the 80% threshold, then new
	// tool turns keep arriving. Batch shrinking must mutate old history at most
	// once rather than every turn.
	store := core.NewOutputStore(t.TempDir())
	fork := &cacheForkTestClient{replies: []types.StreamToken{{Content: "<summary>should not compact while working set has headroom</summary>"}}}
	m := New(Config{ContextWindow: 400_000, AutoCompactPercent: 80, PrefixCacheModel: fork})
	m.SetOutputStore(store)
	m.Add("user", "deep architecture audit")
	// Seed reads right up to ~79% of the 400K window (~316K tokens, below 320K auto-compact threshold)
	// while leaving >16 KiB turn delivery budget so new 16 KiB reads are not deferred.
	for i := 0; i < 77; i++ {
		appendWorkingSetBatch(t, m, store, fmt.Sprintf("seed-%d", i), "read", false)
	}
	m.ConfigureModel(ModelContext{Window: 400_000, AutoCompactPercent: 80, PrefixCacheModel: fork})

	prefixMutations := 0
	prevPrefix := types.CloneMessages(m.Snapshot().Messages)
	for turn := 0; turn < 20; turn++ {
		appendWorkingSetBatch(t, m, store, fmt.Sprintf("turn-%d", turn), "read", false)
		if _, err := m.PrepareRequest(t.Context(), ModelRequest{OutputTokens: 1000}); err != nil {
			t.Fatalf("turn %d PrepareRequest: %v", turn, err)
		}
		cur := m.Snapshot().Messages
		if !reflect.DeepEqual(prevPrefix, cur[:len(prevPrefix)]) {
			prefixMutations++
		}
		prevPrefix = types.CloneMessages(cur)
	}
	if prefixMutations != 1 {
		t.Fatalf("prefix mutated %d times across 20 turns (cache thrashing regression); want exactly 1 batch shrink", prefixMutations)
	}
	if len(fork.requests) != 0 {
		t.Fatalf("expected working-set batch shrink to absorb growth without summary calls, got %d", len(fork.requests))
	}
}
