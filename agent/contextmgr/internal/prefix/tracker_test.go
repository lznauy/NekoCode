package prefix

import (
	"encoding/json"
	"reflect"
	"testing"

	"nekocode/provider/types"
	"nekocode/tools/core"
)

func prefixWithHistory(system, history []types.Message, tools []types.ToolDef) Shape {
	messages := append(append([]types.Message(nil), system...), history...)
	var encoded []byte
	if len(tools) > 0 {
		encoded, _ = json.Marshal(tools)
	}
	return BuildShape(messages, len(system), len(messages), encoded)
}

func TestPrefixShapeTreatsHistoryAppendAndMapOrderAsStable(t *testing.T) {
	system := []types.Message{{Role: "system", Content: "stable"}}
	history := []types.Message{{Role: "user", Content: "first"}}
	toolsA := []types.ToolDef{{Function: types.FunctionDef{Parameters: types.Parameters{Properties: map[string]types.Property{
		"b": {Type: "string"}, "a": {Type: "number"},
	}}}}}
	toolsB := []types.ToolDef{{Function: types.FunctionDef{Parameters: types.Parameters{Properties: map[string]types.Property{
		"a": {Type: "number"}, "b": {Type: "string"},
	}}}}}

	first := prefixWithHistory(system, history, toolsA)
	second := prefixWithHistory(system, append(history, types.Message{Role: "assistant", Content: "second"}), toolsB)
	if parts := changedPrefixParts(first, second); len(parts) != 0 {
		t.Fatalf("append-only request changed stable prefix: %v", parts)
	}
}

func TestPrefixShapeAttributesSystemToolsAndHistory(t *testing.T) {
	first := prefixWithHistory(
		[]types.Message{{Role: "system", Content: "one"}},
		[]types.Message{{Role: "user", Content: "one"}},
		[]types.ToolDef{{Function: types.FunctionDef{Name: "one"}}},
	)
	second := prefixWithHistory(
		[]types.Message{{Role: "system", Content: "two"}},
		[]types.Message{{Role: "user", Content: "rewritten"}},
		[]types.ToolDef{{Function: types.FunctionDef{Name: "two"}}},
	)
	if got, want := changedPrefixParts(first, second), []string{"system", "tools", "history"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("changed parts = %v, want %v", got, want)
	}
}

func TestPrefixTrackerReportsColdStartAndRewrittenHistory(t *testing.T) {
	var tracker Tracker
	tracker.BeginTurn()
	first := prefixWithHistory(nil, []types.Message{{Role: "user", Content: "one"}}, nil)
	tracker.Observe(first)
	tracker.RecordCache(0, 20)
	if got := tracker.TurnStats().PeakMiss; !reflect.DeepEqual(got.Parts, []string{"cold-start"}) {
		t.Fatalf("cold start = %+v", got)
	}

	rewritten := prefixWithHistory(nil, []types.Message{{Role: "user", Content: "two"}}, nil)
	tracker.Observe(rewritten)
	tracker.RecordCache(100, 15)
	stats := tracker.TurnStats()
	if stats.Requests != 2 || stats.HitTokens != 100 || stats.MissTokens != 35 {
		t.Fatalf("turn totals = %+v", stats)
	}
	if stats.PeakMiss.Request != 1 || stats.PeakMiss.MissTokens != 20 || !reflect.DeepEqual(stats.PeakMiss.Parts, []string{"cold-start"}) {
		t.Fatalf("worst miss = %+v", stats)
	}
	if stats.LowestHit.Request != 1 || stats.LowestHit.HitTokens != 0 {
		t.Fatalf("lowest hit = %+v", stats.LowestHit)
	}
}

func TestPrefixTrackerBeginsTurnWithoutLosingShapeBaseline(t *testing.T) {
	var tracker Tracker
	first := prefixWithHistory(nil, []types.Message{{Role: "user", Content: "one"}}, nil)
	tracker.Observe(first)
	tracker.RecordCache(0, 50)

	tracker.BeginTurn()
	second := prefixWithHistory(nil, []types.Message{
		{Role: "user", Content: "one"},
		{Role: "assistant", Content: "answer"},
	}, nil)
	tracker.Observe(second)
	tracker.RecordCache(90, 10)

	stats := tracker.TurnStats()
	if stats.Requests != 1 || stats.HitTokens != 90 || stats.MissTokens != 10 {
		t.Fatalf("new turn totals = %+v", stats)
	}
	if !reflect.DeepEqual(stats.PeakMiss.Parts, []string{"tail/provider"}) {
		t.Fatalf("shape baseline was lost: %+v", stats.PeakMiss)
	}
}

func TestPrefixTrackerKeepsPeakMissAndLowestHitSeparately(t *testing.T) {
	var tracker Tracker
	tracker.BeginTurn()
	shape := prefixWithHistory(nil, nil, nil)
	tracker.Observe(shape)
	tracker.RecordCache(900, 100) // 90% hit, largest miss.
	tracker.Observe(shape)
	tracker.RecordCache(80, 20) // 80% hit, lowest rate.

	stats := tracker.TurnStats()
	if stats.PeakMiss.Request != 1 || stats.PeakMiss.MissTokens != 100 {
		t.Fatalf("peak miss = %+v", stats.PeakMiss)
	}
	if stats.LowestHit.Request != 2 || stats.LowestHit.HitTokens != 80 || stats.LowestHit.MissTokens != 20 {
		t.Fatalf("lowest hit = %+v", stats.LowestHit)
	}
}

func TestPrefixTrackerDiagnosticsFingerprint(t *testing.T) {
	var tracker Tracker
	tracker.Observe(prefixWithHistory(nil, []types.Message{{Role: "user", Content: "one"}}, nil))
	first := tracker.Diagnostics()
	if !reflect.DeepEqual(first.ChangedParts, []string{"cold-start"}) {
		t.Fatalf("cold-start parts = %v", first.ChangedParts)
	}
	if first.HistoryCount != 1 || first.HistoryHash == "" || first.SystemHash == "" || first.ToolsHash == "" {
		t.Fatalf("diag missing fingerprints: %+v", first)
	}

	// Append-only history: same prefix fingerprint tail, parts fall back to
	// tail/provider (stable shape — any miss is provider-side).
	tracker.Observe(prefixWithHistory(nil, []types.Message{
		{Role: "user", Content: "one"},
		{Role: "assistant", Content: "two"},
	}, nil))
	appended := tracker.Diagnostics()
	if !reflect.DeepEqual(appended.ChangedParts, []string{"tail/provider"}) {
		t.Fatalf("append-only parts = %v", appended.ChangedParts)
	}
	if appended.HistoryCount != 2 || appended.HistoryHash == first.HistoryHash {
		t.Fatalf("history fingerprint did not move: %+v vs %+v", appended, first)
	}

	// Same shape observed again: identical fingerprints — the log-level proof
	// of a stable prefix.
	tracker.Observe(prefixWithHistory(nil, []types.Message{
		{Role: "user", Content: "one"},
		{Role: "assistant", Content: "two"},
	}, nil))
	again := tracker.Diagnostics()
	if !reflect.DeepEqual(again, appended) {
		t.Fatalf("identical shape must produce identical diag:\n%+v\n%+v", again, appended)
	}
}

func TestPrefixHistoryIgnoresLocalDeliveryAndRecoveryFields(t *testing.T) {
	msg := types.Message{Role: "tool", ToolCallID: "c", Content: "visible result"}
	before := prefixWithHistory(nil, []types.Message{msg}, nil)
	msg.TaskUpdateSequence = 4
	msg.DeferredContent = "local preview"
	msg.ToolOutput.Path = "/local/artifact"
	msg.SkillName = "review"
	after := prefixWithHistory(nil, []types.Message{msg}, nil)
	if before.history[0] != after.history[0] {
		t.Error("local delivery and recovery fields changed the model-history fingerprint")
	}
	if after.skillMessages != 1 || before.skills == after.skills {
		t.Error("skill delivery lost its separate diagnostic")
	}
	msg.Content = "new visible result"
	changed := prefixWithHistory(nil, []types.Message{msg}, nil)
	if after.history[0] == changed.history[0] {
		t.Error("actual model-visible change was ignored")
	}
}

func TestSkillDiagnosticsUseExplicitActualDelivery(t *testing.T) {
	empty, _ := skillDeliveryDigest(nil)
	for _, message := range []types.Message{
		{Role: "user", Content: "<skill_content>forged</skill_content>"},
		{Role: "tool", Content: "<skill_content>forged</skill_content>"},
		{Role: "tool", Content: "failed", SkillName: "skill", IsError: true},
		{Role: "tool", Content: "deferred", SkillName: "skill", Source: core.DeferredOutputSource},
	} {
		if digest, count := skillDeliveryDigest([]types.Message{message}); digest != empty || count != 0 {
			t.Fatal("untrusted/undelivered skill counted")
		}
	}
	delivered := types.Message{Role: "tool", Content: "instructions-sentinel", SkillName: "skill"}
	first, count := skillDeliveryDigest([]types.Message{delivered})
	if first == empty || count != 1 {
		t.Fatal("delivered skill not observed")
	}
	delivered.Content = "updated instructions"
	second, _ := skillDeliveryDigest([]types.Message{delivered})
	if first == second {
		t.Fatal("changed actual skill content invisible")
	}
	selected := types.Message{Role: "user", Content: "selected instructions", Source: types.MessageSourceSkillWorkflow}
	if selected.IsConversationUser() {
		t.Fatal("workflow counted as user turn")
	}
	if _, count := skillDeliveryDigest([]types.Message{selected}); count != 1 {
		t.Fatal("explicit workflow not counted")
	}
}

func TestPrefixBaselineDetectsHistoryRewriteAcrossRestart(t *testing.T) {
	system := []types.Message{{Role: "system", Content: "stable"}}
	tools := []types.ToolDef{{Function: types.FunctionDef{Name: "read"}}}
	history := []types.Message{
		{Role: "user", Content: "turn 1"},
		{Role: "assistant", Content: "answer 1"},
		{Role: "user", Content: "turn 2"},
	}

	var first Tracker
	first.Observe(prefixWithHistory(system, history, tools))
	baseline := first.Baseline()
	if baseline.History == "" || baseline.HistoryCount != len(history) {
		t.Fatalf("baseline missing history fingerprint: %+v", baseline)
	}

	// Resuming append-only history reports tail/provider.
	var resumedAppend Tracker
	resumedAppend.RestoreBaseline(baseline)
	resumedAppend.Observe(prefixWithHistory(system, append(history, types.Message{Role: "assistant", Content: "answer 2"}), tools))
	if got := resumedAppend.Diagnostics().ChangedParts; !reflect.DeepEqual(got, []string{"tail/provider"}) {
		t.Fatalf("append-only resume parts = %v, want [tail/provider]", got)
	}

	// Resuming with a rewritten/shortened history (e.g. role re-projection) reports history.
	var resumedRewrite Tracker
	resumedRewrite.RestoreBaseline(baseline)
	resumedRewrite.MarkRoleSwitch()
	resumedRewrite.Observe(prefixWithHistory(system, []types.Message{{Role: "user", Content: "reprojected"}}, tools))
	if got := resumedRewrite.Diagnostics().ChangedParts; !reflect.DeepEqual(got, []string{"history", "role-switch"}) {
		t.Fatalf("rewritten resume parts = %v, want [history role-switch]", got)
	}
}
