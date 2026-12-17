package contextmgr

import (
	"context"
	"strings"
	"testing"

	"nekocode/agent/contextmgr/internal/prefix"
	"nekocode/agent/contextmgr/token"
	"nekocode/internal/calllog"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools/core"
)

func TestSnapshotRestore(t *testing.T) {
	first := New(Config{SystemPrompt: "test prompt"})
	first.ConfigureModel(ModelContext{Window: 1_000_000})
	first.Add("user", "hello world")
	first.state.tracker.RecordPrompt(10_000)
	first.state.tracker.RecordCache(9_000, 1_000)
	first.state.tracker.RecordSubagent(300, 200, 100)
	first.state.compactCount = 2
	first.state.trimCount = 40

	snap := first.Snapshot()

	second := New(Config{SystemPrompt: "test prompt"})
	second.ConfigureModel(ModelContext{Window: 128_000})
	second.state.tracker.RecordSubagent(999, 999, 0)
	second.state.compactCount = 7
	second.Restore(snap)

	if got, want := len(second.Snapshot().Messages), len(first.Snapshot().Messages); got != want {
		t.Errorf("restored len = %d, want %d", got, want)
	}
	if got, want := len(second.Snapshot().Transcript), len(first.Snapshot().Transcript); got != want {
		t.Errorf("restored transcript len = %d, want %d", got, want)
	}
	if budget := second.Status().Budget; budget != 128_000 {
		t.Errorf("restored budget = %d, want active model budget 128000", budget)
	}
	tracker := second.state.tracker.Snapshot()
	// Cumulative cache hit/miss is a session-scoped diagnostic (it feeds the
	// /context "Session" line), so it survives a reload. The provider-calibrated
	// prompt count does not: the session may be resumed on another model.
	if tracker.CacheHitTokens != 9_000 || tracker.CacheMissTokens != 1_000 {
		t.Errorf("restored cache counters = %+v, want 9000/1000", tracker)
	}
	if tracker.LastPromptTokens != 0 {
		t.Errorf("restored prompt calibration = %d, want 0", tracker.LastPromptTokens)
	}
	if tracker.Sub != (token.SubStats{Count: 1, TotalTokens: 300, CacheHitTokens: 200, CacheMissTokens: 100}) {
		t.Errorf("restored sub-agent stats = %+v, want snapshot totals", tracker.Sub)
	}
	// Compaction counters describe the restored archive; zeroing them would
	// report an archive that no compaction produced.
	if got := second.Report(); got.CompactCount != 2 || got.Archived != 40 {
		t.Errorf("restored compaction counters = %d compactions / %d trimmed, want 2/40", got.CompactCount, got.Archived)
	}
}

func TestTaskUpdateReceiptSurvivesArchivedContext(t *testing.T) {
	manager := New(Config{})
	// The message containing sequence 9 has already been compacted into archive.
	manager.Restore(ManagerSnapshot{Archive: "prior user instructions", TaskUpdateSequence: 9})
	manager.AddTaskUpdate(9, "do not repeat the archived instruction")
	if len(manager.Snapshot().Messages) != 0 {
		t.Fatal("archived update reinserted")
	}
	manager.AddTaskUpdate(10, "new instruction")
	snap := manager.Snapshot()
	if snap.TaskUpdateSequence != 10 || len(snap.Messages) != 1 || snap.Messages[0].Content != "new instruction" {
		t.Fatalf("wrong receipt: %+v", snap)
	}
}

func TestTodoSnapshotRestoresWithoutAliasingOrSessionLeak(t *testing.T) {
	first := New(Config{})
	first.SetTodos([]protocol.TodoItem{{Content: "verify", Status: "pending"}})
	snap := first.Snapshot()
	snap.Todos[0].Content = "copy"
	if first.Todos()[0].Content != "verify" {
		t.Fatal("snapshot aliases live plan")
	}
	second := New(Config{})
	second.Restore(snap)
	snap.Todos[0].Content = "changed"
	if second.Todos()[0].Content != "copy" || second.Status().TasksDone {
		t.Fatal("restored plan lost or aliased")
	}
	second.Restore(ManagerSnapshot{})
	if second.Status().HasTasks {
		t.Fatal("previous session plan leaked")
	}
}

func TestInterleavedDemandPlansSurviveRestore(t *testing.T) {
	m := New(Config{})
	m.SelectTodoGroup("A")
	m.SetTodos([]protocol.TodoItem{{Content: "A fix", Status: "pending"}})
	m.SelectTodoGroup("B")
	m.SetTodos([]protocol.TodoItem{{Content: "B verification", Status: "in_progress"}})
	snap := m.Snapshot()
	restored := New(Config{})
	restored.Restore(snap)
	restored.SelectTodoGroup("A")
	if got := restored.Todos(); len(got) != 1 || got[0].Content != "A fix" {
		t.Fatalf("A plan replaced by B: %+v", got)
	}
	restored.SetTodos([]protocol.TodoItem{{Content: "A fix", Status: "completed"}})
	restored.SelectTodoGroup("B")
	if got := restored.Todos(); len(got) != 1 || got[0].Status != "in_progress" {
		t.Fatalf("A completion changed B: %+v", got)
	}
	restored.SelectTodoGroup("new")
	if restored.Status().HasTasks {
		t.Fatal("new demand inherited an unrelated plan")
	}
}

func TestNestedMessageOwnership(t *testing.T) {
	m := New(Config{})
	images := []types.MessageImage{{Path: "image"}}
	assistant := types.Message{ToolCalls: []types.ToolCall{{ID: "call"}}}
	m.AddUser("look", images)
	m.AddAssistant(assistant)
	images[0].Path = "changed input"
	assistant.ToolCalls[0].ID = "changed input"
	snap := m.Snapshot()
	assertMessages := func(messages []types.Message) {
		t.Helper()
		if messages[0].Images[0].Path != "image" || messages[1].ToolCalls[0].ID != "call" {
			t.Fatalf("shared message data: %+v", messages)
		}
	}
	assertMessages(snap.Messages)
	m.Restore(snap)
	snap.Messages[1].ToolCalls[0].ID = "changed restore input"
	snap.Transcript[0].Images[0].Path = "changed restore input"
	exported := m.Snapshot()
	exported.Messages[0].Images[0].Path = "changed snapshot"
	_, tail, _ := m.TranscriptTail()
	tail[1].ToolCalls[0].ID = "changed transcript"
	for _, msg := range m.BuildRequest(ModelRequest{}) {
		if len(msg.Images) > 0 {
			msg.Images[0].Path = "changed projection"
		}
	}
	after := m.Snapshot()
	assertMessages(after.Messages)
	assertMessages(after.Transcript)
}

func TestToolEvidenceLivesOnlyInTranscriptWithInitialVisibleDigest(t *testing.T) {
	for _, deferred := range []bool{false, true} {
		t.Run(map[bool]string{false: "ready", true: "deferred"}[deferred], func(t *testing.T) {
			config := Config{ContextWindow: 10000}
			if deferred {
				config.SystemPrompt = strings.Repeat("x", 100000)
			}
			manager := New(config)
			manager.SetOutputStore(core.NewOutputStore(t.TempDir()))
			evidence := protocol.ToolEvidence{Schema: 1, ReturnedHash: "executor-digest", Executions: []protocol.ExecutionReceipt{{ID: "physical-uuid", Status: "success", OutputHash: "raw-digest"}}}
			manager.AddToolResultsBatch([]ToolResultMsg{{ToolName: "shell", Message: types.Message{ToolCallID: "call", Content: "returned content", ToolEvidence: evidence}}})
			snapshot := manager.Snapshot()
			active := snapshot.Messages[len(snapshot.Messages)-1]
			record := snapshot.Transcript[len(snapshot.Transcript)-1]
			if len(active.ToolEvidence.Executions) != 0 || len(record.ToolEvidence.Executions) != 1 || record.ToolEvidence.Executions[0].ID != "physical-uuid" {
				t.Fatal("evidence not confined to transcript")
			}
			expected := "ready"
			if deferred {
				expected = "deferred"
			}
			if record.ToolEvidence.Admission != expected || record.ToolEvidence.VisibleHash != core.EvidenceHash([]byte(active.Content)) || record.ToolEvidence.ReturnedHash != "executor-digest" {
				t.Fatalf("wrong admission: %+v", record.ToolEvidence)
			}
			evidence.Executions[0].ID = "caller mutation"
			if manager.Snapshot().Transcript[len(snapshot.Transcript)-1].ToolEvidence.Executions[0].ID != "physical-uuid" {
				t.Fatal("transcript retained caller-owned mutable slice")
			}
			restored := New(Config{})
			restored.Restore(snapshot)
			if got := restored.Snapshot().Transcript[len(snapshot.Transcript)-1].ToolEvidence; got.Executions[0].ID != "physical-uuid" || got.VisibleHash != record.ToolEvidence.VisibleHash {
				t.Fatal("restore rewrote execution evidence")
			}
		})
	}
}

func TestEvidenceDoesNotChangeProviderPrefixOrReturnAsActiveHistory(t *testing.T) {
	first := types.Message{Role: "tool", Content: "same model text", ToolCallID: "call"}
	second := first
	second.ToolEvidence = protocol.ToolEvidence{Schema: 1, Executions: []protocol.ExecutionReceipt{{ID: "metadata-only"}}}
	if historyDiagnostics(first).HistoryHash != historyDiagnostics(second).HistoryHash {
		t.Fatal("receipt invalidated provider prefix")
	}
	manager := New(Config{})
	manager.Restore(ManagerSnapshot{Messages: []types.Message{second}, Transcript: []types.Message{second}})
	snapshot := manager.Snapshot()
	if len(snapshot.Messages[0].ToolEvidence.Executions) != 0 || len(snapshot.Transcript[0].ToolEvidence.Executions) != 1 {
		t.Fatal("restore lost the transcript receipt or exposed it to the active context")
	}
}

func TestNonExecutionIsTranscriptOnlyAndSurvivesRestore(t *testing.T) {
	decision := core.NotExecuted(t.Context(), core.ToolCallItem{ID: "call", Name: "write"}, "governance", "blocked").NonExecution
	m := New(Config{})
	m.AddToolResultsBatch([]ToolResultMsg{{ToolName: "write", Message: types.Message{ToolCallID: "call", Content: "blocked", IsError: true, NonExecution: decision}}})
	snap := m.Snapshot()
	if snap.Messages[0].NonExecution.Schema != 0 || snap.Transcript[0].NonExecution != decision || snap.Transcript[0].ToolEvidence.Schema != 0 {
		t.Fatal("non-execution not separated from model/execution facts")
	}
	m.Restore(snap)
	if m.Snapshot().Transcript[0].NonExecution != decision {
		t.Fatal("restore lost decision")
	}
	plain := types.Message{Role: "tool", Content: "blocked", ToolCallID: "call"}
	withDecision := plain
	withDecision.NonExecution = decision
	if historyDiagnostics(plain).HistoryHash != historyDiagnostics(withDecision).HistoryHash {
		t.Fatal("decision changed model prefix")
	}
	m.Restore(ManagerSnapshot{Messages: []types.Message{withDecision}})
	if m.Snapshot().Messages[0].NonExecution.Schema != 0 || len(m.Snapshot().Transcript) != 0 {
		t.Fatal("context-only restore exposed local metadata or manufactured a transcript")
	}
}

func TestToolEvidenceSnapshotAndRestoreDoNotShareReceiptSlices(t *testing.T) {
	record := func() types.Message {
		return types.Message{Role: "tool", ToolCallID: "call", Content: "result", ToolEvidence: protocol.ToolEvidence{Schema: 1, Executions: []protocol.ExecutionReceipt{{ID: "original", Status: "error"}}}}
	}
	for _, view := range []string{"snapshot", "tail", "restore"} {
		t.Run(view, func(t *testing.T) {
			manager := New(Config{})
			source := record()
			switch view {
			case "snapshot", "tail":
				manager.AddToolResultsBatch([]ToolResultMsg{{ToolName: "shell", Message: source}})
				var exported []types.Message
				if view == "snapshot" {
					exported = manager.Snapshot().Transcript
				} else {
					_, exported, _ = manager.TranscriptTail()
				}
				exported[0].ToolEvidence.Executions[0].ID = "caller-changed"
			case "restore":
				manager.Restore(ManagerSnapshot{Transcript: []types.Message{source}})
				source.ToolEvidence.Executions[0].ID = "caller-changed"
			}
			snapshot := manager.Snapshot()
			if got := snapshot.Transcript[0].ToolEvidence.Executions[0].ID; got != "original" {
				t.Fatalf("caller mutated authoritative receipt: %s", got)
			}
		})
	}
}

func historyDiagnostics(messages ...types.Message) calllog.PrefixDiag {
	var tracker prefix.Tracker
	tracker.Observe(prefix.BuildShape(messages, 0, len(messages), nil))
	return tracker.Diagnostics()
}

func TestArtifactEvidenceAtPreviewBoundary(t *testing.T) {
	store := core.NewOutputStore(t.TempDir())
	path, err := store.PreserveOutput(strings.Repeat("文", core.MaxOutputBytes))
	if err != nil {
		t.Fatal(err)
	}
	artifact := protocol.ToolOutputArtifact{Path: path, SavedRecord: true}
	for _, tc := range []struct {
		name  string
		extra int
		deny  bool
		want  string
	}{
		{"exact", 0, false, "ready"},
		{"over", 1, false, "budgeted"},
		{"grant failed", 1, true, "deferred"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := New(Config{ContextWindow: 100000})
			m.SetOutputStore(store)
			content := strings.Repeat("x", core.MaxOutputBytes-len(core.ArtifactHeader(artifact))+tc.extra)
			r := ToolResultMsg{ToolName: "shell", Message: types.Message{ToolCallID: "call", Content: content, ToolOutput: artifact, ToolEvidence: protocol.ToolEvidence{Schema: 1, Executions: []protocol.ExecutionReceipt{{ID: "exec"}}}}}
			if tc.deny {
				r.AllowOutputFile = func(string) error { return context.Canceled }
			}
			m.AddToolResultsBatch([]ToolResultMsg{r})
			s := m.Snapshot()
			got := s.Transcript[len(s.Transcript)-1]
			active := s.Messages[len(s.Messages)-1]
			if got.ToolEvidence.Admission != tc.want || got.ToolEvidence.VisibleHash != core.EvidenceHash([]byte(active.Content)) || got.Content != core.ArtifactHeader(artifact)+content {
				t.Fatalf("admission=%+v", got.ToolEvidence)
			}
			if tc.deny {
				if active.ToolOutput.Path != "" || active.DeferredContent != "" || strings.Contains(active.Content, path) {
					t.Fatal("failed grant exposed artifact")
				}
			} else if active.Content != core.ArtifactHeader(artifact)+core.LimitOutput(content, core.MaxOutputBytes-len(core.ArtifactHeader(artifact))) {
				t.Fatal("preview changed")
			}
		})
	}
}

func BenchmarkArtifactAdmission(b *testing.B) {
	store := core.NewOutputStore(b.TempDir())
	content := strings.Repeat("x", 12000)
	path, err := store.PreserveOutput(content)
	if err != nil {
		b.Fatal(err)
	}
	r := ToolResultMsg{ToolName: "shell", Message: types.Message{ToolCallID: "call", Content: content, ToolOutput: protocol.ToolOutputArtifact{Path: path}, ToolEvidence: protocol.ToolEvidence{Schema: 1, Executions: []protocol.ExecutionReceipt{{ID: "exec"}}}}}
	b.ReportAllocs()
	for b.Loop() {
		m := New(Config{ContextWindow: 100000})
		m.SetOutputStore(store)
		m.AddToolResultsBatch([]ToolResultMsg{r})
	}
}
