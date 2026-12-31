package token

import (
	"testing"

	"nekocode/provider/reasoning"
	"nekocode/provider/types"
)

func TestEstimateString_Empty(t *testing.T) {
	if n := EstimateString(""); n != 0 {
		t.Errorf("empty string = %d, want 0", n)
	}
}

func TestEstimateImageTokens(t *testing.T) {
	if got := EstimateImageTokens(types.MessageImage{Width: 1568, Height: 1568}); got != 1568*1568/750 {
		t.Fatalf("estimate = %d, want %d", got, 1568*1568/750)
	}
	if got := EstimateImageTokens(types.MessageImage{}); got != 1568*1568/750 {
		t.Fatalf("dimensionless estimate = %d, want the storage-cap fallback %d", got, 1568*1568/750)
	}
}

func TestEstimateTokensIncludesImages(t *testing.T) {
	without := EstimateTokens([]types.Message{{Role: "user", Content: "hi"}})
	with := EstimateTokens([]types.Message{{Role: "user", Content: "hi", Images: []types.MessageImage{{Path: "/tmp/a.png", Width: 800, Height: 600}}}})
	if with-without != 800*600/750 {
		t.Fatalf("image token delta = %d, want %d", with-without, 800*600/750)
	}
}

func TestEstimateModelTokensUsesReasoningReplayPolicy(t *testing.T) {
	plain := types.Message{Role: "assistant", Content: "answer", ReasoningContent: "a long private chain of thought"}
	toolCall := types.Message{Role: "assistant", ReasoningContent: "tool reasoning", ToolCalls: []types.ToolCall{{ID: "call-1"}}}
	settings := types.ReasoningSettings{Replay: reasoning.ReplayToolCalls}

	withoutReasoning := EstimateModelTokens([]types.Message{plain}, settings, false)
	if full := EstimateTokens([]types.Message{plain}); withoutReasoning >= full {
		t.Fatalf("plain reasoning was not excluded: model=%d full=%d", withoutReasoning, full)
	}
	if got, full := EstimateModelTokens([]types.Message{toolCall}, settings, false), EstimateTokens([]types.Message{toolCall}); got != full {
		t.Fatalf("tool-call reasoning estimate = %d, want full replay estimate %d", got, full)
	}
}

func TestEstimateModelTokensReplayToolCallsExcludesCompletedTurns(t *testing.T) {
	settings := types.ReasoningSettings{Replay: reasoning.ReplayToolCalls}
	longThinking := "deep historical chain of thought that should not be counted after turn completion"
	msgs := []types.Message{
		{Role: "user", Source: "user", Content: "turn 1"},
		{Role: "assistant", ReasoningContent: longThinking, ToolCalls: []types.ToolCall{{ID: "c1"}}},
		{Role: "tool", ToolCallID: "c1", Content: "ok"},
		{Role: "assistant", Content: "done"},
		{Role: "user", Source: "user", Content: "turn 2"},
		{Role: "assistant", ReasoningContent: "active thinking", ToolCalls: []types.ToolCall{{ID: "c2"}}},
		{Role: "tool", ToolCallID: "c2", Content: "ok"},
	}
	stripped := append([]types.Message(nil), msgs...)
	stripped[1].ReasoningContent = ""
	if got, want := EstimateModelTokens(msgs, settings, false), EstimateModelTokens(stripped, settings, false); got != want {
		t.Fatalf("completed-turn reasoning counted in model estimate: got=%d want=%d", got, want)
	}
	strippedActive := append([]types.Message(nil), msgs...)
	strippedActive[5].ReasoningContent = ""
	if got, withoutActive := EstimateModelTokens(msgs, settings, false), EstimateModelTokens(strippedActive, settings, false); got <= withoutActive {
		t.Fatalf("active-turn tool-call reasoning not counted: got=%d withoutActive=%d", got, withoutActive)
	}
}

func TestEstimateModelTokensChargesImagesOnlyOnVision(t *testing.T) {
	msg := []types.Message{{Role: "user", Content: "hi", Images: []types.MessageImage{{Path: "/tmp/a.png", Width: 800, Height: 600}}}}
	nonVision := EstimateModelTokens(msg, types.ReasoningSettings{}, false)
	vision := EstimateModelTokens(msg, types.ReasoningSettings{}, true)
	if vision-nonVision != 800*600/750 {
		t.Fatalf("vision delta = %d, want %d", vision-nonVision, 800*600/750)
	}
}

func TestEstimateString_ASCII(t *testing.T) {
	// 16 ASCII chars → 16/4 = 4 tokens
	n := EstimateString("hello world test!")
	if n < 3 || n > 5 {
		t.Errorf("16-char ASCII = %d, want ~4", n)
	}
}

func TestEstimateString_CJK(t *testing.T) {
	// 3 CJK chars → (3*2+2)/3 = 8/3 ≈ 2 tokens
	n := EstimateString("你好吗")
	if n < 1 || n > 3 {
		t.Errorf("3-char CJK = %d, want ~2", n)
	}
}

func TestEstimateString_Mixed(t *testing.T) {
	n := EstimateString("hello世界")
	if n <= 0 {
		t.Error("mixed string should produce tokens > 0")
	}
}

func TestEstimateTokens_Empty(t *testing.T) {
	if n := EstimateTokens(nil); n != 0 {
		t.Errorf("nil = %d, want 0", n)
	}
	if n := EstimateTokens([]types.Message{}); n != 0 {
		t.Errorf("empty = %d, want 0", n)
	}
}

func TestEstimateTokens_WithToolCalls(t *testing.T) {
	msgs := []types.Message{
		{Role: "assistant", Content: "let me check", ToolCalls: []types.ToolCall{
			{ID: "tc1", Function: types.FunctionCall{Name: "read", Arguments: `{"path":"/x"}`}},
		}},
	}
	n := EstimateTokens(msgs)
	if n <= 0 {
		t.Error("messages with tool calls should have tokens")
	}
}

func TestEstimateTokens_MultipleMessages(t *testing.T) {
	msgs := []types.Message{
		{Role: "system", Content: "you are helpful"},
		{Role: "user", Content: "hello"},
	}
	n1 := EstimateTokens(msgs[:1])
	n2 := EstimateTokens(msgs)
	if n2 <= n1 {
		t.Errorf("2 msgs (%d) should have more tokens than 1 (%d)", n2, n1)
	}
}

func TestEstimateSignedReplayExcludesUnsignedThinking(t *testing.T) {
	settings := types.ReasoningSettings{Replay: reasoning.ReplaySigned}
	msg := types.Message{Role: "assistant", Content: "ok", ReplayBlocks: []types.ReplayBlock{
		{Type: "redacted_thinking", Data: "opaque data"}, {Type: "text", TextBytes: 2},
	}}
	want := EstimateModelTokens([]types.Message{msg}, settings, false)
	msg.ReasoningContent = "unsigned thinking that the next request omits"
	if got := EstimateModelTokens([]types.Message{msg}, settings, false); got != want {
		t.Fatalf("estimated %d tokens, want %d", got, want)
	}
	projected := types.ProjectReasoning([]types.Message{msg}, settings)
	if projected[0].ReasoningContent != "" || len(projected[0].ReplayBlocks) != 2 || msg.ReasoningContent == "" {
		t.Fatalf("projected signed history: %+v", projected)
	}
}

func TestRequestBudgetAddsFramingOnlyToModelInput(t *testing.T) {
	messages := []types.Message{
		{Role: "user", Content: "看图", Images: []types.MessageImage{{Width: 800, Height: 600}}},
		{Role: "assistant", ReasoningContent: "tool reasoning", ToolCalls: []types.ToolCall{{ID: "call-01"}}},
		{Role: "tool", ToolCallID: "call-01", Content: "ok"},
	}
	for _, vision := range []bool{true, false} {
		for _, settings := range []types.ReasoningSettings{{}, {Replay: reasoning.ReplayToolCalls}} {
			got, err := EstimateRequestBudget(messages, nil, 4096, 100, settings, vision, 1500)
			if err != nil {
				t.Fatal(err)
			}
			want := EstimateModelTokens(messages, settings, vision) + 8*len(messages) + EstimateString("call-01")
			if got.Messages != want || got.Calibration != 1500-want {
				t.Fatalf("got %+v, want %d message tokens", got, want)
			}
		}
	}
}

func TestTracker_RecordPrompt(t *testing.T) {
	var tr Tracker
	tr.RecordPrompt(1000)
	if tr.PromptEstimate() <= 0 {
		t.Error("after RecordUsage, PromptEstimate should use API data")
	}
}

func TestTracker_AddNew(t *testing.T) {
	var tr Tracker
	tr.RecordPrompt(1000) // calibrate
	tr.AddNew(400)        // ~100 new tokens
	if tr.PromptEstimate() <= 1000 {
		t.Error("AddNew should increase estimate beyond baseline")
	}
}

func TestTracker_ResetOnRecord(t *testing.T) {
	var tr Tracker
	tr.RecordPrompt(100)
	tr.AddNew(1000) // add pending tokens
	estBefore := tr.PromptEstimate()
	tr.RecordPrompt(200) // new API call resets pending
	if tr.PromptEstimate() >= estBefore {
		t.Error("new RecordUsage should reset newMessageTokens, lowering estimate")
	}
}

func TestTracker_CacheStats(t *testing.T) {
	var tr Tracker
	h, m := tr.CacheStats()
	if h != 0 || m != 0 {
		t.Error("initial cache stats should be zero")
	}
	tr.RecordCache(100, 50)
	h, m = tr.CacheStats()
	if h != 100 || m != 50 {
		t.Errorf("after record: hit=%d miss=%d, want 100/50", h, m)
	}
}

func TestTracker_CacheHitRatio(t *testing.T) {
	var tr Tracker
	if r := tr.CacheHitRatio(); r != 0 {
		t.Error("initial ratio should be 0")
	}
	tr.RecordCache(75, 25)
	if r := tr.CacheHitRatio(); r != 0.75 {
		t.Errorf("ratio = %f, want 0.75", r)
	}
}

func TestTracker_NoAPIData(t *testing.T) {
	var tr Tracker
	if tr.PromptEstimate() != 0 {
		t.Error("without API data, PromptEstimate should be 0")
	}
}

func TestTrackerResetModelClearsPromptCalibration(t *testing.T) {
	var tracker Tracker
	tracker.RecordPrompt(1000)
	tracker.RecordCache(800, 200)
	tracker.AddEstimated(50)
	tracker.ResetModel()
	if got := tracker.PromptEstimate(); got != 0 {
		t.Fatalf("prompt estimate after model reset = %d, want 0", got)
	}
	if hit, miss := tracker.CacheStats(); hit != 0 || miss != 0 {
		t.Fatalf("cache after model reset = %d/%d, want 0/0", hit, miss)
	}
}

func TestTrackerSnapshotRestore(t *testing.T) {
	var tr Tracker
	tr.RecordPrompt(1000)
	tr.AddNew(400)
	tr.RecordCache(75, 25)
	tr.RecordSubagent(300, 20, 10)

	var restored Tracker
	restored.Restore(tr.Snapshot())

	hit, miss := restored.CacheStats()
	if hit != 75 || miss != 25 {
		t.Fatalf("cache stats = %d/%d, want 75/25", hit, miss)
	}
	if got := restored.PromptEstimate(); got != 1100 {
		t.Fatalf("prompt estimate = %d, want 1100", got)
	}
	sub := restored.SubStats()
	if sub.Count != 1 || sub.TotalTokens != 300 || sub.CacheHitTokens != 20 || sub.CacheMissTokens != 10 {
		t.Fatalf("sub stats = %+v", sub)
	}
}
