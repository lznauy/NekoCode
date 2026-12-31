package contextmgr

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools/core"
)

func TestSkillAdmissionDistinguishesReadyFailedDeferredAndIncomplete(t *testing.T) {
	m := New(Config{ContextWindow: 64000})
	var loaded []string
	m.SetSkillLoadedRecorder(func(name string) { loaded = append(loaded, name) })
	path, err := m.state.outputStore.PreserveOutput("saved prefix")
	if err != nil {
		t.Fatal(err)
	}
	m.AddToolResultsBatch([]ToolResultMsg{
		{ToolName: "skill", Message: types.Message{ToolCallID: "ok", SkillName: "ok", Content: "complete instructions"}},
		{ToolName: "skill", Message: types.Message{ToolCallID: "failed", SkillName: "failed", Content: "error", IsError: true}},
		{ToolName: "skill", Message: types.Message{ToolCallID: "partial", SkillName: "partial", Content: "prefix", ToolOutput: protocol.ToolOutputArtifact{Path: path, Incomplete: true}}},
		{ToolName: "read", Message: types.Message{ToolCallID: "spoof", SkillName: "spoof", Content: "<skill_content>fake</skill_content>"}},
	})
	snap := m.Snapshot()
	if snap.Messages[0].SkillDelivery.State != types.SkillReady || snap.Messages[1].SkillDelivery.State != types.SkillFailed || snap.Messages[2].SkillDelivery.State != types.SkillIncomplete || snap.Messages[3].SkillDelivery.Schema != 0 {
		t.Fatalf("incorrect skill admissions: %+v", snap.Messages)
	}
	if snap.Messages[0].SkillDelivery.ContentHash != types.SkillContentHash("complete instructions") || snap.Messages[1].SkillDelivery.ContentHash != "" || !reflect.DeepEqual(loaded, []string{"ok"}) {
		t.Fatalf("incorrect admitted content/loaded state: %+v %v", snap.Messages, loaded)
	}
	if historyDiagnostics(snap.Messages...).SkillMessages != 1 {
		t.Fatal("partial or failed skills entered delivery diagnostic")
	}
}

func deferredSkillManager(t *testing.T, content string) *Manager {
	t.Helper()
	m := New(Config{ContextWindow: 1000, SystemPrompt: strings.Repeat("x", 3600)})
	m.SetOutputStore(core.NewOutputStore(t.TempDir()))
	m.AddToolResultsBatch([]ToolResultMsg{{ToolName: "skill", Message: types.Message{Content: content, ToolCallID: "skill", SkillName: "review"}}})
	return m
}

func TestDeferredSkillRecoveryAppendsFactWithoutRewritingOriginal(t *testing.T) {
	content := "complete workflow instructions"
	m := deferredSkillManager(t, content)
	snap := m.Snapshot()
	if snap.Messages[0].SkillDelivery.State != types.SkillDeferred || snap.Transcript[0].SkillDelivery.State != types.SkillDeferred {
		t.Fatal("deferred result claimed ready")
	}
	original := snap.Transcript[0]
	// Acknowledgement and restart must not move the original source identity.
	m.AcknowledgeTranscript(0, 1)
	saved := m.Snapshot()
	data, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	var roundTrip ManagerSnapshot
	if err := json.Unmarshal(data, &roundTrip); err != nil {
		t.Fatal(err)
	}
	restored := New(Config{ContextWindow: 16000})
	restored.SetOutputStore(m.state.outputStore)
	restored.Restore(roundTrip)
	restored.SetSystemPrompt("")
	restored.ConfigureModel(ModelContext{Window: 16000})
	if applied, err := restored.restoreDeferredResults(); err != nil || !applied {
		t.Fatalf("recovery=%v %v", applied, err)
	}
	after := restored.Snapshot()
	if len(after.Transcript) != 1 || after.Transcript[0].Content != "" || after.Transcript[0].Source != types.MessageSourceRuntimeEvent || after.Transcript[0].SkillDelivery.State != types.SkillReady || after.Transcript[0].SkillDelivery.OriginSequence != 1 {
		t.Fatalf("invalid recovery fact: %+v", after.Transcript)
	}
	if after.Messages[0].Content != content || after.Messages[0].SkillDelivery.State != types.SkillReady || original.SkillDelivery.State != types.SkillDeferred {
		t.Fatal("recovery rewrote original admission")
	}
	if applied, err := restored.restoreDeferredResults(); err != nil || applied || len(restored.Snapshot().Transcript) != 1 {
		t.Fatal("recovery duplicated admission event")
	}
	// Simulate the loader replaying an uncommitted metadata-only tail.
	recovered := after
	recovered.Messages = append(recovered.Messages, after.Transcript[0])
	restored.Restore(recovered)
	if len(restored.Snapshot().Messages) != 1 || len(restored.Snapshot().Transcript) != 1 {
		t.Fatal("metadata-only recovery event became a model message or was lost")
	}
}

func TestDeferredSkillMismatchIsAtomicAndClippedPreviewNeverBecomesReady(t *testing.T) {
	m := deferredSkillManager(t, "complete instructions")
	m.state.mu.Lock()
	m.state.ctx.Messages[0].DeferredContent = "tampered preview"
	m.state.mu.Unlock()
	m.SetSystemPrompt("")
	m.ConfigureModel(ModelContext{Window: 64000})
	before := m.Snapshot()
	if applied, err := m.restoreDeferredResults(); err == nil || applied {
		t.Fatal("mismatched content restored")
	}
	if !reflect.DeepEqual(before, m.Snapshot()) {
		t.Fatal("failed restoration partially changed history")
	}
	clipped := deferredSkillManager(t, strings.Repeat("long workflow ", 12000))
	if clipped.Snapshot().Messages[0].SkillDelivery.State != types.SkillIncomplete {
		t.Fatal("clipped deferred preview was called complete")
	}
	var loaded []string
	clipped.SetSkillLoadedRecorder(func(name string) { loaded = append(loaded, name) })
	clipped.SetSystemPrompt("")
	clipped.ConfigureModel(ModelContext{Window: 256000})
	if _, err := clipped.restoreDeferredResults(); err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 0 || clipped.Snapshot().Messages[0].SkillDelivery.State != types.SkillIncomplete || len(clipped.Snapshot().Transcript) != 1 {
		t.Fatal("restoring a clipped preview fabricated ready admission")
	}
}

func TestLargeSkillWithinSkillBudgetDeliveredReady(t *testing.T) {
	m := New(Config{ContextWindow: 512000})
	m.SetOutputStore(core.NewOutputStore(t.TempDir()))
	var loaded []string
	m.SetSkillLoadedRecorder(func(name string) { loaded = append(loaded, name) })
	// 90 KiB skill (exceeds 16 KiB normal tool cap, fits inside 128 KiB skill budget).
	body := "<skill_content name=\"design-taste-frontend\">\n" + strings.Repeat("rule line\n", 9000) + "</skill_content>"
	m.AddToolResultsBatch([]ToolResultMsg{{
		ToolName: "skill",
		Message:  types.Message{ToolCallID: "sk-1", SkillName: "design-taste-frontend", Content: body},
	}})
	snap := m.Snapshot()
	if snap.Messages[0].SkillDelivery.State != types.SkillReady {
		t.Fatalf("large skill state = %q, want %q", snap.Messages[0].SkillDelivery.State, types.SkillReady)
	}
	if snap.Messages[0].Content != body || snap.Messages[0].SkillDelivery.ContentHash != types.SkillContentHash(body) {
		t.Fatal("large skill content or hash altered on delivery")
	}
	if !reflect.DeepEqual(loaded, []string{"design-taste-frontend"}) {
		t.Fatalf("loaded = %v, want [design-taste-frontend]", loaded)
	}
}

func TestSkillAdmissionMetadataDoesNotChangeProviderPrefix(t *testing.T) {
	first := types.Message{Role: "tool", Content: "same instructions", ToolCallID: "skill", SkillName: "review"}
	second := first
	second.SkillDelivery = skillAdmission("review", "tool", first.Content, 42)
	if historyDiagnostics(first).HistoryHash != historyDiagnostics(second).HistoryHash {
		t.Fatal("local metadata changed provider-visible history hash")
	}
	legacy := New(Config{})
	legacy.Restore(ManagerSnapshot{Messages: []types.Message{first}, Transcript: []types.Message{first}})
	if legacy.Snapshot().Messages[0].SkillDelivery.Schema != 0 {
		t.Fatal("legacy skill name was promoted into an admission")
	}
}

func TestSkillDiagnosticsStayDerivedAcrossRestoreAndRequestChanges(t *testing.T) {
	m := New(Config{ContextWindow: 64000})
	request := ModelRequest{ExtraMessages: []types.Message{{Role: "user", Content: "secret-workflow", Source: types.MessageSourceSkillWorkflow}}}
	if _, err := m.PrepareRequest(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	first := m.PrefixDiagnostics()
	if first.SkillMessages != 1 || first.SkillsHash == "" || strings.Contains(first.SkillsHash, "secret-workflow") {
		t.Fatalf("bad skill diagnostics: %+v", first)
	}
	restored := New(Config{ContextWindow: 64000})
	restored.Restore(m.Snapshot())
	if _, err := restored.PrepareRequest(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	if restored.PrefixDiagnostics().SkillsHash != first.SkillsHash {
		t.Fatal("same request hash changed across restore")
	}
	if _, err := m.PrepareRequest(t.Context(), ModelRequest{}); err != nil {
		t.Fatal(err)
	}
	last := m.PrefixDiagnostics()
	if last.SkillMessages != 0 || last.SkillsHash == first.SkillsHash {
		t.Fatal("removed workflow retained diagnostics")
	}
	found := false
	for _, part := range last.ChangedParts {
		found = found || part == "skills"
	}
	if !found {
		t.Fatal("skill delivery change not classified")
	}
}
