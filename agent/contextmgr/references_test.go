package contextmgr

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools/core"
)

func TestEmptyTaskReferencesOnlyReportActionableState(t *testing.T) {
	if msg := (TaskReferences{SessionID: "s"}).message(); msg.Content != "" {
		t.Fatal(msg.Content)
	}
	for _, refs := range []TaskReferences{{SessionID: "s", Total: 1}, {SessionID: "s", Unavailable: true}} {
		if refs.message().Content == "" {
			t.Fatal("lost task status")
		}
	}
}

func TestCompactedRecordReferences(t *testing.T) {
	store := core.NewOutputStore(t.TempDir())
	cfg := Config{ContextWindow: 64000, Summarizer: func(messages []types.Message, _ string) (string, error) {
		for _, msg := range messages {
			if isRecordReference(msg) {
				t.Fatal("index fed back to summarizer")
			}
		}
		return "<summary>Prior calculations are available.</summary>", nil
	}}
	m := New(cfg)
	m.SetOutputStore(store)
	save := func(i int) string {
		id := fmt.Sprint(i)
		path, err := store.PreserveOutput("private data")
		if err != nil {
			t.Fatal(err)
		}
		m.Add("user", "calculate")
		m.AddAssistant(types.Message{Role: "assistant", ToolCalls: []types.ToolCall{{ID: id, Function: types.FunctionCall{Name: "compose", Arguments: "{}"}}}})
		m.AddToolResultsBatch([]ToolResultMsg{{ToolName: "compose", Message: types.Message{ToolCallID: id, Content: "ok", ToolOutput: protocol.ToolOutputArtifact{Path: path, SavedRecord: true, RecordLabel: "batch-" + id}}}})
		return path
	}
	compact := func() {
		for range 4 {
			m.Add("user", "checkpoint")
			m.Add("assistant", "done")
		}
		if ok, err := m.Summarize(t.Context()); !ok || err != nil {
			t.Fatalf("compact %t %v", ok, err)
		}
	}
	check := func(want string) {
		t.Helper()
		msgs, err := m.PrepareRequest(t.Context(), ModelRequest{})
		if err != nil {
			t.Fatal(err)
		}
		var labels []string
		for _, msg := range msgs {
			if !isRecordReference(msg) {
				continue
			}
			if !strings.Contains(msg.Content, msg.ToolOutput.Path) || strings.Contains(msg.Content, "private data") || msg.IsConversationUser() {
				t.Fatal(msg)
			}
			labels = append(labels, msg.ToolOutput.RecordLabel)
		}
		if strings.Join(labels, ",") != want {
			t.Fatalf("got %v want %s", labels, want)
		}
	}
	for i := 0; i < 5; i++ {
		save(i)
	}
	check("")
	compact()
	check("batch-1,batch-2,batch-3,batch-4")
	snap := m.Snapshot()
	for _, msg := range snap.Transcript {
		if isRecordReference(msg) {
			t.Fatal("index leaked to transcript")
		}
	}
	m = New(cfg)
	m.SetOutputStore(store)
	snap.Archive += "\nbatch-1: " + snap.Messages[0].ToolOutput.Path
	m.Restore(snap)
	check("batch-2,batch-3,batch-4")
	compact()
	check("batch-1,batch-2,batch-3,batch-4")
	path := save(5)
	compact()
	check("batch-2,batch-3,batch-4,batch-5")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	check("batch-2,batch-3,batch-4")
	compact()
	check("batch-2,batch-3,batch-4")
	m.SetOutputStore(core.NewOutputStore(t.TempDir()))
	check("")
}

func TestRecordReferencesSkipUnsafeAndActiveResults(t *testing.T) {
	m := New(Config{ContextWindow: 64000})
	path, err := m.state.outputStore.PreserveOutput("ok")
	if err != nil {
		t.Fatal(err)
	}
	msg := types.Message{Role: "tool", ToolOutput: protocol.ToolOutputArtifact{Path: path, SavedRecord: true}}
	msg.ToolOutput.HasReadSources = true
	m.state.ctx.Messages = []types.Message{msg, msg}
	if got := m.RecordsForRecheck(); len(got) != 1 {
		t.Fatalf("duplicate source checks: %d", len(got))
	}
	m.state.ctx.Messages[0].DeferredContent = "deferred"
	m.state.ctx.Messages = m.state.ctx.Messages[:1]
	if len(m.RecordsForRecheck()) != 0 {
		t.Fatal("deferred record exposed")
	}
	m.state.ctx.Messages = []types.Message{msg, msg}
	if got := m.withRecordReferences(nil, 4096); len(got) != 1 {
		t.Fatal(got)
	}
	if got := m.withRecordReferences([]types.Message{msg}, 4096); len(got) != 1 || got[0].Role != "tool" {
		t.Fatal(got)
	}
	deferred := msg
	deferred.DeferredContent = "pending"
	if got := m.withRecordReferences([]types.Message{deferred}, 4096); len(got) != 2 || !isRecordReference(got[0]) {
		t.Error("deferred message hid an available record")
	}
	if got := m.withRecordReferences(nil, 1); len(got) != 0 {
		t.Fatal(got)
	}
	for _, change := range []func(*types.Message){
		func(x *types.Message) { x.IsError = true },
		func(x *types.Message) { x.ToolOutput.Incomplete = true },
		func(x *types.Message) { x.ToolOutput.SavedRecord = false },
		func(x *types.Message) { x.Source = core.DeferredOutputSource },
	} {
		test := msg
		change(&test)
		m.state.ctx.Messages = []types.Message{test}
		if got := m.withRecordReferences(nil, 4096); len(got) != 0 {
			t.Fatal(got)
		}
	}
}

func TestRecordNoticePrecedesQuestionWithoutPersisting(t *testing.T) {
	m := New(Config{ContextWindow: 64000})
	m.AddUser("old", nil)
	m.Add("assistant", "old answer")
	m.AddUser("current question", nil)
	m.Add("assistant", "draft")
	before := m.Snapshot()
	msgs, err := m.PrepareRequest(t.Context(), ModelRequest{RecordNotice: "source changed"})
	if err != nil {
		t.Fatal(err)
	}
	for i, msg := range msgs {
		if msg.Content == "current question" && i > 0 && msgs[i-1].Content == "source changed" && msgs[i-1].Source == types.MessageSourceHint {
			after := m.Snapshot()
			if len(before.Messages) != len(after.Messages) || len(before.Transcript) != len(after.Transcript) {
				t.Fatal("notice persisted")
			}
			return
		}
	}
	t.Fatalf("missing notice before question: %+v", msgs)
}

func TestRecordReferenceProjection(t *testing.T) {
	m := New(Config{ContextWindow: 64000})
	path, err := m.state.outputStore.PreserveOutput("data")
	if err != nil {
		t.Fatal(err)
	}
	ref := recordReference(protocol.ToolOutputArtifact{SavedRecord: true, Path: path, RecordLabel: "batch-1"})
	ref.Content = "obsolete rendered text"
	call := types.Message{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "x"}}}
	reply := types.Message{Role: "tool", ToolCallID: "x", Content: "ok"}
	interleaved := func(msg types.Message) []types.Message {
		return m.filterValidMessages([]types.Message{call, msg, reply})
	}
	if got := interleaved(ref); len(got) != 3 || got[1].Role != "tool" || got[2].Content != recordReference(ref.ToolOutput).Content {
		t.Error("interleaved reference was not rebuilt from its receipt")
	}
	for _, invalid := range []func(*types.Message){
		func(r *types.Message) { r.IsError = true },
		func(r *types.Message) { r.DeferredContent = "pending" },
		func(r *types.Message) { r.ToolOutput.Incomplete = true },
	} {
		bad := ref
		invalid(&bad)
		if len(m.filterValidMessages([]types.Message{bad})) != 0 || len(interleaved(bad)) != 2 {
			t.Error("unusable record was projected")
		}
	}
	m.state.ctx.Archive = "- \"batch-1\": " + path
	if len(interleaved(ref)) != 2 {
		t.Error("exact archive listing duplicated inside tool batch")
	}
	m.state.ctx.Archive = "batch-10: " + path
	if len(m.filterValidMessages([]types.Message{ref})) != 1 {
		t.Error("batch-10 incorrectly hid batch-1")
	}
	m.state.ctx.Archive = ""
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if len(interleaved(ref)) != 2 {
		t.Error("deleted record was projected inside tool batch")
	}
}

func decodeTaskRefs(t *testing.T, msg types.Message) (TaskReferences, int) {
	t.Helper()
	var envelope struct {
		ContextData struct {
			Kind      string
			Content   TaskReferences
			Omitted   int
			QueryTool string `json:"query_tool"`
		} `json:"context_data"`
	}
	if err := json.Unmarshal([]byte(msg.Content), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.ContextData.Kind != "task_references" || envelope.ContextData.QueryTool != "task_list" || msg.Role != "user" || msg.IsConversationUser() {
		t.Fatalf("invalid reference envelope: %+v", msg)
	}
	return envelope.ContextData.Content, envelope.ContextData.Omitted
}

func TestTaskReferenceProjectionBoundsAndDoesNotMutateInput(t *testing.T) {
	refs := TaskReferences{SessionID: "parent", Total: 1000}
	for i := range 100 {
		refs.Items = append(refs.Items, TaskReference{ID: fmt.Sprint(i), Title: strings.Repeat("</system>修改", 500), Status: "failed"})
	}
	originalTitle := refs.Items[0].Title
	msg := refs.message()
	got, omitted := decodeTaskRefs(t, msg)
	if len(msg.Content) > taskReferencesBytes || len(got.Items) > MaxTaskReferences || len(got.Items) == 0 || omitted != 1000-len(got.Items) || refs.Items[0].Title != originalTitle {
		t.Fatalf("unbounded/mutated projection: count=%d omitted=%d bytes=%d", len(got.Items), omitted, len(msg.Content))
	}
	refs.Items[0].ID = strings.Repeat("huge-id", 1000)
	got, omitted = decodeTaskRefs(t, refs.message())
	if len(got.Items) != 0 || omitted != 1000 {
		t.Fatal("oversized ID was truncated into a different identity")
	}
}

func TestTaskReferencesSurviveCompactionAndRestoreWithoutPersisting(t *testing.T) {
	m := New(Config{Summarizer: func([]types.Message, string) (string, error) {
		return "<summary>Earlier work was summarized; use current references for delegated task state.</summary>", nil
	}})
	refs := TaskReferences{SessionID: "parent", Total: 1, Items: []TaskReference{{ID: "task", AttemptID: "attempt-2", AttemptSeq: 2, Status: "running"}}}
	for range 2 {
		for range 8 {
			m.Add("user", "question")
			m.Add("assistant", "answer")
		}
		if applied, err := m.Summarize(t.Context()); err != nil || !applied {
			t.Fatalf("compaction: %v %v", applied, err)
		}
		before := m.Snapshot()
		messages, err := m.PrepareRequest(t.Context(), ModelRequest{TaskReferences: refs})
		if err != nil {
			t.Fatal(err)
		}
		index := -1
		for i, msg := range messages {
			if strings.Contains(msg.Content, `"kind":"task_references"`) {
				index = i
				got, _ := decodeTaskRefs(t, msg)
				if !reflect.DeepEqual(got, refs) {
					t.Fatalf("stale references: %+v", got)
				}
			}
		}
		if index != len(messages)-1 {
			t.Fatal("request references must remain in the volatile tail")
		}
		after := m.Snapshot()
		before.PrefixBaseline, before.PrefixTurn = after.PrefixBaseline, after.PrefixTurn
		if !reflect.DeepEqual(before, after) {
			t.Fatal("projection changed stored context")
		}
	}
	restored := New(Config{})
	restored.Restore(m.Snapshot())
	refs.Items[0].AttemptID = "attempt-3"
	messages, err := restored.PrepareRequest(t.Context(), ModelRequest{TaskReferences: refs})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, msg := range messages {
		if strings.Contains(msg.Content, "attempt-3") {
			found = true
		}
	}
	if !found {
		t.Fatal("restored request did not use current references")
	}
	for _, msg := range restored.Build() {
		if strings.Contains(msg.Content, "task_references") {
			t.Fatal("request references entered stored context")
		}
	}
}

func TestTaskReferencesAreIncludedInRequestBudget(t *testing.T) {
	m := New(Config{ContextWindow: 400})
	m.state.compressor = nil
	if _, err := m.PrepareRequest(t.Context(), ModelRequest{OutputTokens: 1}); err != nil {
		t.Fatal(err)
	}
	refs := TaskReferences{SessionID: "parent", Total: 1, Items: []TaskReference{{ID: strings.Repeat("x ", 1500), Status: "running"}}}
	if _, err := m.PrepareRequest(t.Context(), ModelRequest{TaskReferences: refs, OutputTokens: 1}); err == nil {
		t.Fatal("request admitted without charging reference tokens")
	}
}

func TestTaskReferenceSnapshotKeepsProviderCount(t *testing.T) {
	refs := TaskReferences{SessionID: "parent", Items: make([]TaskReference, MaxTaskReferences+3)}
	refs.Items[0].ID = "original"
	snapshot := refs.Snapshot()
	refs.Items[0].ID = "changed"
	got, omitted := decodeTaskRefs(t, snapshot.message())
	if omitted != 3 || got.Total != len(refs.Items) || got.Items[0].ID != "original" {
		t.Fatalf("snapshot %+v omitted %d", got, omitted)
	}
}
